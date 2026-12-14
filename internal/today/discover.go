package today

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/gitinfra"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/proc"
)

// ErrNoList means that nothing says where the repositories are.
var ErrNoList = errors.New("git-infra is not installed, so nothing says where your repositories are")

// ErrNothing means that there was no repository to look at. A report about none
// would read as one where nothing happened.
var ErrNothing = errors.New("no repository to look at")

type repository struct {
	name string
	path string
}

// discover lists the repositories to look at: those that git-infra knows, plus
// the ones beside them that it does not. With a directory, only what is in it.
// What is listed and cannot be looked at is in problems.
func discover(ctx context.Context, binDir, dir string) (repos []repository, retired int, problems []string, err error) {
	seen := map[string]bool{}
	gitDirs := map[string]bool{} // of the repositories looked at
	var elsewhere []repository   // work trees, with the path of the repository that owns them
	subdirs := func(dir string) []string {
		list, err := readSubdirs(dir)
		if err != nil {
			problems = append(problems, output.Clean(err.Error()))
		}
		return list
	}
	add := func(name, path string) {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || seen[real] {
			return
		}
		if !isRepository(real) {
			if owner := ownerOf(real); owner != "" {
				seen[real] = true
				elsewhere = append(elsewhere, repository{name: name, path: owner})
			}
			return
		}
		seen[real] = true
		if dir, err := gitDirOf(real); err == nil {
			if dir, err = filepath.EvalSymlinks(dir); err == nil {
				gitDirs[dir] = true
			}
		}
		repos = append(repos, repository{name: name, path: real})
	}

	// The owner of a work tree reports on it, when it is looked at too.
	orphans := func() {
		for _, tree := range elsewhere {
			if !seen[tree.path] && !gitDirs[tree.path] {
				problems = append(problems, output.Clean(tree.name+": a work tree, and its repository "+tree.path+" is not one of those looked at"))
			}
		}
		sort.Strings(problems)
	}

	// A directory that says it is a repository and is not one is not passed over.
	broken := func(name, path string) bool {
		if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
			return false
		}
		dir, err := gitDirOf(path)
		if err == nil {
			_, err = os.Lstat(filepath.Join(dir, "HEAD")) // a link to a branch without commits leads nowhere yet
		}
		if err != nil {
			problems = append(problems, output.Clean(name+": its .git is not a git repository: "+err.Error()))
		}
		return err != nil
	}

	if dir != "" {
		if _, err := os.ReadDir(dir); err != nil {
			return nil, 0, nil, err
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, 0, nil, err
		}
		if !broken(filepath.Base(abs), abs) {
			add(filepath.Base(abs), abs)
		}
		for _, child := range subdirs(abs) {
			if broken(filepath.Base(child), child) {
				continue
			}
			add(filepath.Base(child), child)
			if !isRepository(child) {
				for _, grandchild := range subdirs(child) {
					add(filepath.Base(child)+"/"+filepath.Base(grandchild), grandchild)
				}
			}
		}
		orphans()
		return repos, 0, problems, nil
	}

	known, err := gitInfraList(ctx, binDir)
	if err != nil {
		return nil, 0, nil, err
	}
	// The plain list leaves the retired ones out, and they would come back as
	// neighbours that git-infra does not know.
	gone, err := gitInfraList(ctx, binDir, "--decomm", "1")
	if err != nil {
		return nil, 0, nil, err
	}
	known = append(known, gone...)
	parents := map[string]bool{}
	for _, k := range known {
		path := expandHome(k.Path)
		if !filepath.IsAbs(path) {
			continue // an entry that never had a directory here
		}
		if k.Decommissioned {
			if real, err := filepath.EvalSymlinks(path); err == nil {
				seen[real] = true
				retired++
			}
			continue
		}
		parents[filepath.Dir(path)] = true
		if _, err := os.Stat(path); err != nil {
			problems = append(problems, output.Clean(k.Name)+": git-infra lists it, and "+output.Clean(err.Error()))
			continue
		}
		if real, err := filepath.EvalSymlinks(path); err == nil && !seen[real] {
			if broken(k.Name, real) {
				seen[real] = true
			} else if isRepository(real) || ownerOf(real) != "" {
				add(k.Name, real)
			} else if dir, err := gitDirOf(real); err == nil && dir == real {
				problems = append(problems, output.Clean(k.Name)+": git-infra lists it, and it is a bare repository without work trees, which fab does not look at")
			} else {
				problems = append(problems, output.Clean(k.Name)+": git-infra lists it, and it is not a git repository")
			}
		}
	}
	for parent := range parents {
		for _, child := range subdirs(parent) {
			if real, err := filepath.EvalSymlinks(child); err == nil && !seen[real] && !broken(filepath.Base(child), real) {
				add(filepath.Base(child), child)
			}
		}
	}
	orphans()
	sort.Slice(repos, func(i, j int) bool { return repos[i].name < repos[j].name })
	return repos, retired, problems, nil
}

type infraRepo struct {
	Name           string                  `json:"name"`
	Path           string                  `json:"path"`
	Decommissioned gitinfra.Decommissioned `json:"decommissioned"`
}

func gitInfraList(ctx context.Context, binDir string, filter ...string) ([]infraRepo, error) {
	bin, err := installer.LookBinary(binDir, "git-infra")
	if err != nil {
		return nil, ErrNoList
	}
	bin, args := netguard.Wrap(bin, append([]string{"list", "--json"}, filter...))
	cmd := proc.OwnGroup(exec.CommandContext(ctx, bin, args...))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git-infra list: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	var repos []infraRepo
	if err := json.Unmarshal(out.Bytes(), &repos); err != nil {
		return nil, fmt.Errorf("parse git-infra list: %w", err)
	}
	return repos, nil
}

// isRepository is true for a main work tree and for a bare repository that has
// linked ones. In a linked work tree and in a submodule .git is a file: the
// repository that owns them reports on them. It is a file in a main work tree too
// when the git directory is kept elsewhere (git init --separate-git-dir).
func isRepository(path string) bool {
	dir, err := gitDirOf(path)
	if err != nil {
		return false
	}
	if dir == path { // bare
		_, err := os.Stat(filepath.Join(dir, "worktrees"))
		return err == nil
	}
	if dir == filepath.Join(path, ".git") {
		return true
	}
	// The git directory of a linked work tree has no objects of its own.
	_, err = os.Stat(filepath.Join(dir, "objects"))
	return err == nil && !strings.Contains(filepath.ToSlash(dir), "/.git/modules/")
}

// ownerOf returns the repository that a linked work tree or a submodule belongs
// to, "" for anything else.
func ownerOf(path string) string {
	dir, err := gitDirOf(path)
	if err != nil || dir == path {
		return ""
	}
	git := ""
	if raw, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
		if git = strings.TrimSpace(string(raw)); !filepath.IsAbs(git) {
			git = filepath.Join(dir, git)
		}
	} else if i := strings.Index(filepath.ToSlash(dir), "/.git/modules/"); i >= 0 {
		git = dir[:i] + "/.git"
	}
	if git == "" {
		return ""
	}
	if filepath.Base(git) == ".git" {
		git = filepath.Dir(git)
	}
	if real, err := filepath.EvalSymlinks(git); err == nil {
		return real
	}
	return git
}

func readSubdirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != ".git" {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

func expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}
