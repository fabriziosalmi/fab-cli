package dispatch

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBuildSeatbeltProfile(t *testing.T) {
	prof := BuildSeatbeltProfile("/Users/tester", "/tmp/work", "/tmp/jailtmp", true, false)
	for _, want := range []string{
		"(version 1)",
		"(deny file-read* file-write* (subpath \"/Users/tester/.ssh\"))",
		"(deny file-read* file-write* (subpath \"/Users/tester/.config/fab\"))",
		"(deny file-write*)",
		"(deny network-outbound)",
	} {
		if !strings.Contains(prof, want) {
			t.Fatalf("expected profile to contain %q, got:\n%s", want, prof)
		}
	}
}

// Online, the jail has no rule on the network, and these two have to be its own.
func TestTheJailStartsNothingOutsideItself(t *testing.T) {
	for _, offline := range []bool{true, false} {
		if prof := BuildSeatbeltProfile("/Users/tester", "/tmp/work", "/tmp/jailtmp", false, offline); !strings.Contains(prof, "(deny lsopen)") || !strings.Contains(prof, "(deny job-creation)") {
			t.Errorf("offline=%v: a child can have macOS start something for it", offline)
		}
	}
}

func TestExecWithOptionsSeatbeltJail(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Seatbelt test only runs on darwin")
	}
	if _, err := exec.LookPath("sandbox-exec"); err != nil {
		t.Skip("sandbox-exec not available")
	}

	workDir := t.TempDir()
	outsideDir := t.TempDir()

	// 1. Writing inside workDir MUST succeed.
	insideFile := filepath.Join(workDir, "allowed.txt")
	var stdout, stderr bytes.Buffer
	code, err := ExecWithOptions("/bin/sh", []string{"-c", "echo ok > " + insideFile}, ExecOptions{
		ScrubEnv:    true,
		Jail:        true,
		JailWorkDir: workDir,
	}, strings.NewReader(""), &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("expected write inside workDir to succeed, code=%d err=%v stderr=%s", code, err, stderr.String())
	}

	// 2. Break-test: writing outside workDir MUST be denied by macOS Seatbelt.
	escapeFile := filepath.Join(outsideDir, "escape.txt")
	stdout.Reset()
	stderr.Reset()
	code, err = ExecWithOptions("/bin/sh", []string{"-c", "echo escaped > " + escapeFile}, ExecOptions{
		ScrubEnv:    true,
		Jail:        true,
		JailWorkDir: workDir,
	}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("unexpected exec error: %v", err)
	}
	if code == 0 {
		t.Fatalf("Seatbelt jail failed to block write outside workspace (%s)", escapeFile)
	}
	if _, statErr := os.Stat(escapeFile); statErr == nil {
		t.Fatalf("escape file %s was created despite Seatbelt jail", escapeFile)
	}
}

func TestJailRefusesAWorkspaceThatHoldsACredentialStore(t *testing.T) {
	home := t.TempDir()
	store := filepath.Join(home, "dot", "stow", ".aws")
	plain := filepath.Join(home, "project")
	for _, dir := range []string{store, plain} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(store, filepath.Join(home, ".aws")); err != nil {
		t.Fatal(err)
	}
	if err := checkJailWorkDir(home, filepath.Join(home, "dot")); err == nil || !strings.Contains(err.Error(), "credential store is inside it") {
		t.Errorf("got %v", err)
	}
	inside := filepath.Join(store, "sso")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkJailWorkDir(home, inside); err == nil || !strings.Contains(err.Error(), "it is inside a credential store") {
		t.Errorf("inside a credential store: %v", err)
	}
	if err := checkJailWorkDir(home, plain); err != nil {
		t.Errorf("a plain project is fine: %v", err)
	}
}

// The check above counts only if the jail makes it: nothing may start in a
// workspace that holds the whole home.
func TestNothingStartsInARefusedWorkspace(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt is part of macOS")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	started := filepath.Join(home, "started")
	for _, work := range []string{home, filepath.Dir(home)} {
		code, err := ExecWithOptions("/usr/bin/touch", []string{started}, ExecOptions{Jail: true, JailWorkDir: work}, nil, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "contains your home directory") {
			t.Errorf("%s: code %d, %v", work, code, err)
		}
		if _, err := os.Stat(started); err == nil {
			t.Fatal("the command ran")
		}
	}
}
