// Package git runs git for the packages that read repositories.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/netguard"
)

// settings override the configuration of the repository where it would let git
// miss an edit (checkStat, trustctime, showUntrackedFiles) or start programs of its own (fsmonitor).
var settings = []string{
	"-c", "core.fsmonitor=false", "-c", "core.checkStat=default", "-c", "core.trustctime=true",
	"-c", "status.showUntrackedFiles=normal", "-c", "add.ignoreErrors=false", "-c", "advice.addEmbeddedRepo=false",
}

// Run runs git in dir. The GIT_* variables of the caller are dropped: inside a
// hook they point git at another index or another repository.
//
// Nothing that fab asks git needs the network, and a repository can name filters
// that git starts, so git runs without it whatever the posture is. No hook runs.
func Run(ctx context.Context, dir string, env []string, stdin []byte, args ...string) (string, error) {
	bin, err := exec.LookPath("git")
	if err != nil {
		return "", err
	}
	full := append([]string{"-C", dir}, settings...)
	// rev-parse starts no hook, and it is how fab asks where the hooks are.
	if args[0] != "rev-parse" {
		full = append(full, "-c", "core.hooksPath=/dev/null")
	}
	bin, full = netguard.Wrap(bin, append(full, args...))
	cmd := exec.CommandContext(ctx, bin, full...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	// Replaced objects would show one commit and push another.
	cmd.Env = append(append(cmd.Env, "LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"), env...)
	cmd.Stdin = bytes.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return "", errors.New(strings.TrimPrefix(strings.SplitN(msg, "\n", 2)[0], "fatal: "))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return out.String(), nil
}

// Top returns the top of the work tree that holds dir, "" when there is none. A
// repository that git refuses to read is an error: what it is stays unknown.
func Top(ctx context.Context, dir string) (string, error) {
	out, err := Run(ctx, dir, nil, nil, "rev-parse", "--show-toplevel")
	if err == nil {
		return strings.TrimRight(out, "\n"), nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	real, linkErr := filepath.EvalSymlinks(dir)
	if linkErr != nil {
		return "", linkErr
	}
	for p := real; ; p = filepath.Dir(p) {
		if _, statErr := os.Lstat(filepath.Join(p, ".git")); statErr == nil {
			return "", fmt.Errorf("cannot read the repository %s: %w", p, err)
		}
		if p == filepath.Dir(p) {
			return "", nil
		}
	}
}

// MainName returns the name of the repository that dir is a linked work tree of,
// "" when it is not one. A linked work tree has a directory name of its own
// ("demo-fix"), and nothing else knows the repository by it.
func MainName(ctx context.Context, dir string) string {
	out, err := Run(ctx, dir, nil, nil, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return ""
	}
	gitDir, common, ok := strings.Cut(strings.TrimRight(out, "\n"), "\n")
	if !ok || gitDir == common {
		return ""
	}
	if filepath.Base(common) == ".git" {
		common = filepath.Dir(common)
	}
	return strings.TrimSuffix(filepath.Base(common), ".git")
}
