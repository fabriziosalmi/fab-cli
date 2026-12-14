package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/netguard"
)

func sh(t *testing.T, dir, script string) string {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-ec", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sh(t, dir, "git init -q; echo one > a.txt; git add -A; git commit -qm one")
	return dir
}

// A repository can name programs that git starts. They get no network, and the
// hooks do not run at all.
func TestWhatARepositoryMakesGitStartIsConfined(t *testing.T) {
	dir := repo(t)
	// A UDP connect sends nothing, and is enough to see whether it is allowed.
	probe := filepath.Join(t.TempDir(), "probe")
	script := `#!/usr/bin/perl
use Socket;
socket(my $s, PF_INET, SOCK_DGRAM, 0) or die;
open(my $f, ">>", "$0.out");
print $f (connect($s, sockaddr_in(9, inet_aton("192.0.2.1"))) ? "allowed\n" : "denied\n");
close $f;
print while <STDIN>;
`
	if err := os.WriteFile(probe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	hooked := filepath.Join(t.TempDir(), "hooked")
	sh(t, dir, "git config filter.x.clean '"+probe+"'; echo '*.txt filter=x' > .gitattributes")
	if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", "post-index-change"), []byte("#!/bin/sh\ntouch '"+hooked+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	watched := filepath.Join(t.TempDir(), "watched")
	monitor := filepath.Join(t.TempDir(), "monitor")
	if err := os.WriteFile(monitor, []byte("#!/bin/sh\ntouch '"+watched+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sh(t, dir, "git config core.fsmonitor '"+monitor+"'")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), dir, nil, nil, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(watched); err == nil {
		t.Error("the file monitor of the repository ran")
	}
	raw, err := os.ReadFile(probe + ".out")
	if err != nil {
		t.Skip("the filter did not run: ", err)
	}
	if netguard.Status().Enforced() && strings.Contains(string(raw), "allowed") {
		t.Errorf("the filter could open a connection: %s", raw)
	}
	if _, err := os.Stat(hooked); err == nil {
		t.Error("a hook ran")
	}
}

func TestReplacedObjectsAreNotFollowed(t *testing.T) {
	dir := repo(t)
	sh(t, dir, "echo two > a.txt; git commit -qam two; git replace HEAD HEAD~1")
	if out, err := Run(context.Background(), dir, nil, nil, "show", "HEAD:a.txt"); err != nil || out != "two\n" {
		t.Fatalf("got %q %v, want what the commit really holds", out, err)
	}
}

func TestTop(t *testing.T) {
	ctx, dir := context.Background(), repo(t)
	sh(t, dir, "mkdir -p x/y")
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if top, err := Top(ctx, filepath.Join(dir, "x", "y")); err != nil || top != real {
		t.Errorf("below the top: %q %v", top, err)
	}
	if top, err := Top(ctx, t.TempDir()); err != nil || top != "" {
		t.Errorf("outside git: %q %v", top, err)
	}
	if top, err := Top(ctx, filepath.Join(dir, "nowhere")); err == nil {
		t.Errorf("a directory that is not there: %q", top)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Top(stopped, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if top, err := Top(ctx, filepath.Join(dir, "x")); err == nil {
		t.Errorf("a repository that git cannot read: %q", top)
	}
}
