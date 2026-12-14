// Package guard puts in a repository a pre-push hook that asks fab whether the
// pushed code was tested. It never touches a hook that fab did not write.
package guard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/git"
)

// script is the whole hook. It is the same in every repository, so that fab can
// tell its own hook from one that somebody changed. When fab is gone exec fails,
// and git stops the push: no answer is not a yes.
const script = `#!/bin/sh
# fab guard: a push needs a valid 'fab ship' receipt. Remove it with: fab guard off
PATH="$PATH:$HOME/.local/bin"
exec fab guard push "$@"
`

// States of the hook.
const (
	On    = "on"
	Off   = "off"
	Other = "other" // there is a pre-push hook, and it is not the one fab writes
)

// ErrNotOurs means that the hook in the way was not written by fab.
var ErrNotOurs = errors.New("the repository has a pre-push hook of its own")

// Hook is the pre-push hook of a repository. All its work trees share it.
type Hook struct {
	Path string
}

// Find returns the place of the hook of the repository that contains dir. It
// fails when git takes the hooks from outside the repository, where the hook
// would act on other ones, or from its tracked files.
func Find(ctx context.Context, dir string) (*Hook, error) {
	out, err := git.Run(ctx, dir, nil, nil, "rev-parse", "--path-format=absolute", "--git-common-dir", "--git-path", "hooks")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		return nil, fmt.Errorf("cannot read the git layout of %s", dir)
	}
	common, hooks := resolve(lines[0]), resolve(lines[1])
	if rel, err := filepath.Rel(common, hooks); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("git takes the hooks of this repository from %s (core.hooksPath), which is not only its own", hooks)
	}
	return &Hook{Path: filepath.Join(hooks, "pre-push")}, nil
}

// resolve follows the links of the part of path that exists.
func resolve(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	if parent := filepath.Dir(path); parent != path {
		return filepath.Join(resolve(parent), filepath.Base(path))
	}
	return path
}

// State tells whether the hook is there and whose it is.
func (h *Hook) State() (string, error) {
	info, err := os.Lstat(h.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return Off, nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return Other, nil
	}
	raw, err := os.ReadFile(h.Path)
	if err != nil {
		return "", err
	}
	// Without the permission to run, git skips the hook.
	if string(raw) != script || info.Mode().Perm()&0o100 == 0 {
		return Other, nil
	}
	return On, nil
}

// Install writes the hook. Doing it twice is not an error.
func (h *Hook) Install() error {
	switch state, err := h.State(); {
	case err != nil:
		return err
	case state == On:
		return nil
	case state == Other:
		return ErrNotOurs
	}
	if err := os.MkdirAll(filepath.Dir(h.Path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(h.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(script)
	if err := errors.Join(werr, f.Close()); err != nil {
		_ = os.Remove(h.Path)
		return err
	}
	return nil
}

// Remove takes the hook away, if it is the one that fab writes.
func (h *Hook) Remove() error {
	switch state, err := h.State(); {
	case err != nil:
		return err
	case state == Off:
		return nil
	case state == Other:
		return ErrNotOurs
	}
	return os.Remove(h.Path)
}

// Update is a ref that a push wants to change.
type Update struct {
	Ref    string // as it is called here
	Commit string
}

// ParseUpdates reads what git writes to a pre-push hook: one line for each ref,
// "<local ref> <local id> <remote ref> <remote id>". Deletions are left out,
// they send no code. A line it does not understand is an error, not a pass.
func ParseUpdates(input string) ([]Update, error) {
	var out []Update
	for _, line := range strings.Split(strings.TrimSpace(input), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) != 4 || len(f[1]) < 40 {
			return nil, fmt.Errorf("unexpected line from git: %q", line)
		}
		if strings.Trim(f[1], "0") == "" {
			continue
		}
		out = append(out, Update{Ref: f[0], Commit: f[1]})
	}
	return out, nil
}
