package receipt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/git"
)

type gitDirs struct {
	common  string // shared by all the work trees of the repository
	fab     string
	index   string
	objects string
}

// Snapshot identifies the content of the work tree: tracked files as they are on
// disk, plus new files that git does not ignore.
type Snapshot struct {
	Commit string
	Tree   string
	Dirty  bool
}

func locate(ctx context.Context, dir string) (string, gitDirs, error) {
	out, err := git.Run(ctx, dir, nil, nil, "rev-parse", "--path-format=absolute",
		"--show-toplevel", "--git-common-dir", "--git-path", "fab", "--git-path", "index", "--git-path", "objects")
	if err != nil {
		return "", gitDirs{}, err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 5 {
		return "", gitDirs{}, fmt.Errorf("cannot read the git layout of %s", dir)
	}
	return lines[0], gitDirs{common: lines[1], fab: lines[2], index: lines[3], objects: lines[4]}, nil
}

// copyIndex copies an index with its stat cache, so git only reads the files that
// changed. The time goes with it: git does not trust the cache for a file as
// recent as the index, and a copy that looks newer would end that doubt.
func copyIndex(from, to string) error {
	f, err := os.Open(from) // one file for both: git replaces the index, it does not write in it
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, raw, 0o600); err != nil {
		return err
	}
	return os.Chtimes(to, info.ModTime(), info.ModTime())
}

// objects holds the blobs of uncommitted content. They stay out of the object
// database of the repository, which fab never writes to.
func (s *Store) objects() string { return filepath.Join(s.dir, "objects") }

func (s *Store) objectEnv() []string {
	return []string{"GIT_OBJECT_DIRECTORY=" + s.objects(), "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + alternate(s.git.objects)}
}

// alternate writes a path for a list that git splits at every colon.
func alternate(path string) string {
	if !strings.Contains(path, ":") && !strings.HasPrefix(path, `"`) {
		return path
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
}

// Snapshot computes the tree id of the work tree on a private copy of the index:
// the index and the object database of the repository are not touched.
func (s *Store) Snapshot(ctx context.Context) (Snapshot, error) {
	if err := os.MkdirAll(s.objects(), 0o700); err != nil {
		return Snapshot{}, err
	}
	tmp, err := os.MkdirTemp(s.dir, "index-")
	if err != nil {
		return Snapshot{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	index := filepath.Join(tmp, "index")
	if err := copyIndex(s.git.index, index); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Snapshot{}, err
	}
	env := append(s.objectEnv(), "GIT_INDEX_FILE="+index)

	if err := s.unhide(ctx, env); err != nil {
		return Snapshot{}, err
	}
	if _, err := git.Run(ctx, s.root, env, nil, "add", "-A"); err != nil {
		return Snapshot{}, err
	}
	if err := s.nestedReposAreClean(ctx, env); err != nil {
		return Snapshot{}, err
	}
	if err := allOnDisk(ctx, s.root, env, ""); err != nil {
		return Snapshot{}, err
	}
	tree, err := git.Run(ctx, s.root, env, nil, "write-tree")
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Tree: strings.TrimSpace(tree), Dirty: true}
	if commit, err := git.Run(ctx, s.root, nil, nil, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err == nil {
		snap.Commit = strings.TrimSpace(commit)
		head, err := s.TreeOf(ctx, snap.Commit)
		if err != nil {
			return Snapshot{}, err
		}
		snap.Dirty = head != snap.Tree
	}
	return snap, nil
}

// unhide clears the assume-unchanged and skip-worktree marks, on the private
// index: with them git reports an edited file as untouched.
func (s *Store) unhide(ctx context.Context, env []string) error {
	out, err := git.Run(ctx, s.root, env, nil, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	var assumed, skipped []string
	for _, entry := range strings.Split(out, "\x00") {
		if len(entry) < 3 {
			continue
		}
		mark, path := entry[0], entry[2:]
		if mark >= 'a' && mark <= 'z' {
			assumed = append(assumed, path)
		}
		// One that is not on disk is for allOnDisk to refuse.
		if _, err := os.Lstat(filepath.Join(s.root, path)); err == nil && (mark == 'S' || mark == 's') {
			skipped = append(skipped, path)
		}
	}
	if err := s.unmark(ctx, env, "--no-assume-unchanged", assumed); err != nil {
		return err
	}
	return s.unmark(ctx, env, "--no-skip-worktree", skipped)
}

// allOnDisk refuses a work tree that lacks files which its tree has: the tests
// ran without them. A sparse checkout leaves files out, and a submodule that was
// never fetched is an empty directory. In a submodule, named by prefix, a file
// that git was told not to look at is refused too, and so is any change: nothing
// else would see it when the submodule above has "ignore = all" for this one.
func allOnDisk(ctx context.Context, dir string, env []string, prefix string) error {
	out, err := git.Run(ctx, dir, env, nil, "ls-files", "-s", "-v", "-z")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(out, "\x00") {
		// <mark> <mode> <object> <stage>TAB<path>
		info, name, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		mark, path := info[0], filepath.Join(dir, name)
		if mark == 'S' || mark == 's' {
			if _, err := os.Lstat(path); err != nil {
				return fmt.Errorf("%s is not on disk, so the tests cannot have seen it: run 'git sparse-checkout disable' first", prefix+name)
			}
		}
		if prefix != "" && (mark == 'S' || mark >= 'a' && mark <= 'z') {
			return fmt.Errorf("git is told not to look at %s (assume-unchanged or skip-worktree), and a receipt cannot vouch for it", prefix+name)
		}
		if strings.HasPrefix(info[1:], " 160000 ") {
			if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
				return fmt.Errorf("the submodule %s is not on disk, so the tests cannot have seen it: run 'git submodule update --init --recursive' first", prefix+name)
			}
			if err := allOnDisk(ctx, path, nil, prefix+name+"/"); err != nil {
				return err
			}
		}
	}
	if prefix == "" {
		return nil
	}
	out, err = git.Run(ctx, dir, env, nil, "status", "--porcelain", "-z", "--ignore-submodules=none")
	if err == nil && out != "" {
		err = fmt.Errorf("the nested repository %s has uncommitted changes, which a receipt cannot cover", strings.TrimSuffix(prefix, "/"))
	}
	return err
}

func (s *Store) unmark(ctx context.Context, env []string, flag string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	_, err := git.Run(ctx, s.root, env, []byte(strings.Join(paths, "\x00")+"\x00"), "update-index", flag, "-z", "--stdin")
	return err
}

// nestedReposAreClean refuses submodules with uncommitted changes: the tree only
// holds their commit id, so it would vouch for content it does not cover. With
// "ignore = all" a recent git does not even take the commit id that is checked out.
func (s *Store) nestedReposAreClean(ctx context.Context, env []string) error {
	out, err := git.Run(ctx, s.root, env, nil, "status", "--porcelain=v2", "-z", "--no-renames", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(out, "\x00") {
		// 1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>, where <sub> is S<commit><modified><untracked>
		f := strings.SplitN(entry, " ", 9)
		if len(f) != 9 || f[0] != "1" || f[2][0] != 'S' {
			continue
		}
		if f[2][2:] != ".." {
			return fmt.Errorf("the nested repository %s has uncommitted changes, which a receipt cannot cover", f[8])
		}
		if f[2][1] == 'C' {
			return fmt.Errorf("the nested repository %s is at another commit than the one recorded, and its settings tell git to ignore that (ignore = all)", f[8])
		}
	}
	return nil
}

// TreeOf returns the tree id of a commit.
func (s *Store) TreeOf(ctx context.Context, rev string) (string, error) {
	out, err := git.Run(ctx, s.root, nil, nil, "rev-parse", "--verify", "-q", "--end-of-options", rev+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("%q is not a commit of this repository", rev)
	}
	return strings.TrimSpace(out), nil
}

// Changed lists the paths that differ between two trees.
func (s *Store) Changed(ctx context.Context, from, to string) ([]string, error) {
	out, err := git.Run(ctx, s.root, s.objectEnv(), nil, "diff-tree", "-r", "-z", "--name-only", "--no-renames", from, to)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}
