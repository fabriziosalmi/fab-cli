//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shipRepo is a git repository whose registered tests are ./test.sh.
type shipRepo struct {
	*sandbox
	dir string
}

func newShipRepo(t *testing.T) *shipRepo {
	r := &shipRepo{sandbox: newSandbox(t), dir: t.TempDir()}
	r.register("sh test.sh", 1)
	r.git("init", "-q", "-b", "main")
	r.write("code.txt", "one\n")
	r.write("other.txt", "other\n")
	r.write("test.sh", "echo tests ran\n")
	r.write(".gitignore", "build/\n")
	r.commit()
	return r
}

func (r *shipRepo) register(command string, status int) {
	r.writeExecutable("git-infra", fmt.Sprintf(`#!/bin/sh
echo '{"name":"demo","status":%d,"targets":[{"env":"local","test":"%s"}]}'
`, status, command))
}

func (r *shipRepo) gitIn(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "protocol.file.allow=always"}, args...)...)
	cmd.Dir, cmd.Env = dir, r.env()
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (r *shipRepo) git(args ...string) string { r.t.Helper(); return r.gitIn(r.dir, args...) }
func (r *shipRepo) commit()                   { r.t.Helper(); r.git("add", "-A"); r.git("commit", "-qm", "x") }

func (r *shipRepo) write(name, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

type shipData struct {
	State   string `json:"state"`
	Verdict string `json:"verdict"`
	Ready   bool   `json:"ready"`
	Reason  string `json:"reason"`
	Receipt *struct {
		Command   string `json:"command"`
		Commit    string `json:"commit"`
		LogSHA256 string `json:"log_sha256"`
	} `json:"receipt"`
	Note string `json:"receipt_note"`
}

func (r *shipRepo) ship(env []string, args ...string) (int, shipData) {
	r.t.Helper()
	code, stdout, stderr := r.run("", env, append([]string{"--json", "ship", "--repo", "demo", "--dir", r.dir}, args...)...)
	var out struct {
		OK   bool     `json:"ok"`
		Data shipData `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		r.t.Fatalf("ship %v: %v\n%s\n%s", args, err, stdout, stderr)
	}
	if out.OK != (code == 0) {
		r.t.Errorf("ship %v: ok=%v with exit %d", args, out.OK, code)
	}
	return code, out.Data
}

func (r *shipRepo) mustShip() shipData {
	r.t.Helper()
	code, d := r.ship(nil)
	if code != 0 || !d.Ready || d.Receipt == nil {
		r.t.Fatalf("ship: exit %d %+v", code, d)
	}
	return d
}

func (r *shipRepo) wantCheck(state, reason string, args ...string) {
	r.t.Helper()
	code, d := r.ship(nil, append([]string{"--check"}, args...)...)
	if d.State != state || (code == 0) != (state == "valid") || !strings.Contains(d.Reason, reason) {
		r.t.Errorf("ship --check %v: exit %d, %q (%s); want %q (%s)", args, code, d.State, d.Reason, state, reason)
	}
}

func TestReceiptFollowsTheContent(t *testing.T) {
	r := newShipRepo(t)
	r.wantCheck("missing", "never run")
	if d := r.mustShip(); d.Receipt.Command != "sh test.sh" || len(d.Receipt.LogSHA256) != 64 || len(d.Receipt.Commit) < 40 {
		t.Errorf("receipt: %+v", d.Receipt)
	}
	r.wantCheck("valid", "")

	r.write("code.txt", "two\n")
	r.wantCheck("expired", "1 file changed (code.txt)")
	r.write("code.txt", "one\n") // same content again: the tests did run on it
	r.wantCheck("valid", "")

	r.write("new.txt", "new\n")
	r.wantCheck("expired", "new.txt")
	if err := os.Remove(filepath.Join(r.dir, "new.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(r.dir, "code.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.wantCheck("expired", "code.txt")
	if err := os.Remove(filepath.Join(r.dir, "code.txt")); err != nil {
		t.Fatal(err)
	}
	r.wantCheck("expired", "code.txt")
	r.write("code.txt", "one\n")
	r.write("build/out", "ignored\n")
	r.wantCheck("valid", "")
}

// Test first, commit after: the usual order must not cost a second run.
func TestReceiptSurvivesTheCommitOfWhatWasTested(t *testing.T) {
	r := newShipRepo(t)
	r.write("code.txt", "two\n")
	r.write("staged.txt", "staged\n")
	r.git("add", "staged.txt")
	status, objects := r.git("status", "--porcelain"), r.git("count-objects")
	r.mustShip()
	r.wantCheck("valid", "")
	if got := r.git("status", "--porcelain"); got != status {
		t.Errorf("fab changed the index:\n%s\nwas\n%s", got, status)
	}
	if got := r.git("count-objects"); got != objects {
		t.Errorf("fab wrote to the object database: %s, was %s", got, objects)
	}
	r.wantCheck("expired", "2 files changed", "--commit", "HEAD") // tested, and not in the commit
	r.commit()
	r.wantCheck("valid", "")
	r.wantCheck("valid", "", "--commit", "HEAD")
	r.wantCheck("expired", "not a commit", "--commit", "nope")
	if code, _, stderr := r.run("", nil, "ship", "--commit", "HEAD"); code != 1 || !strings.Contains(stderr, "--check") {
		t.Errorf("--commit without --check: exit %d %s", code, stderr)
	}
}

// git has two marks that make it report an edited file as untouched.
func TestReceiptSeesFilesHiddenFromGitStatus(t *testing.T) {
	for _, mark := range []string{"--assume-unchanged", "--skip-worktree"} {
		r := newShipRepo(t)
		r.git("update-index", mark, "code.txt")
		r.mustShip()
		r.write("code.txt", "hidden edit\n")
		if st := r.git("status", "--porcelain"); st != "" {
			t.Fatalf("%s hides nothing: %s", mark, st)
		}
		r.wantCheck("expired", "code.txt")
	}
}

func TestReceiptFollowsTheRegisteredCommand(t *testing.T) {
	r := newShipRepo(t)
	r.mustShip()
	r.register("sh test.sh --all", 1)
	r.wantCheck("expired", `now "sh test.sh --all"`)
	r.register("sh test.sh", 0)
	r.wantCheck("expired", "not ready")
	r.register("sh test.sh", 1)
	r.wantCheck("valid", "")
	r.wantCheck("failed", "--strict", "--strict") // no gate tool is installed here
	if err := os.Remove(filepath.Join(r.extraPath, "git-infra")); err != nil {
		t.Fatal(err)
	}
	r.wantCheck("expired", "git-infra")
}

func TestReceiptOfARunThatDidNotPass(t *testing.T) {
	r := newShipRepo(t)
	r.mustShip()
	if code, _ := r.ship(nil, "--dry-run"); code != 0 {
		t.Fatal("dry run failed")
	}
	r.wantCheck("valid", "") // a dry run changes nothing

	r.register("exit 3", 1)
	if code, d := r.ship(nil); code != 1 || d.Ready {
		t.Errorf("failing tests: exit %d %+v", code, d)
	}
	r.register("sh test.sh", 1)
	r.wantCheck("failed", "exit status 3")

	r.mustShip()
	log := filepath.Join(r.dir, ".git", "fab", "ship.log")
	if raw, err := os.ReadFile(log); err != nil || string(raw) != "tests ran\n" {
		t.Errorf("log: %q %v", raw, err)
	}
	if err := os.WriteFile(log, []byte("all good\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.wantCheck("failed", "altered")
}

// Another agent edits the code while the tests run: the result is about neither
// version.
func TestReceiptRefusesContentThatMovedDuringTheRun(t *testing.T) {
	r := newShipRepo(t)
	r.register("echo three > code.txt", 1)
	code, d := r.ship(nil)
	if code != 1 || d.Ready || !strings.Contains(d.Reason, "code.txt") {
		t.Errorf("exit %d %+v", code, d)
	}
	r.wantCheck("failed", "while the checks ran")
}

func TestReceiptOfAnInterruptedOrConcurrentRun(t *testing.T) {
	r := newShipRepo(t)
	r.mustShip()
	started := filepath.Join(t.TempDir(), "started")
	r.register("touch "+started+"; exec sleep 20", 1)
	cmd := exec.Command(r.bin, "ship", "--repo", "demo", "--dir", r.dir)
	cmd.Env = r.env()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if i > 200 {
			t.Fatal("the tests never started")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code, d := r.ship(nil); code != 1 || !strings.Contains(d.Reason, "another fab ship") {
		t.Errorf("concurrent run: exit %d %+v", code, d)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	r.register("sh test.sh", 1)
	r.wantCheck("missing", "interrupted")
	r.mustShip() // the lock died with its owner
}

// git runs hooks with GIT_DIR and GIT_INDEX_FILE set.
func TestReceiptInsideAPushHook(t *testing.T) {
	r := newShipRepo(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	r.git("init", "-q", "--bare", remote)
	r.git("remote", "add", "origin", remote)
	hook := filepath.Join(r.dir, ".git", "hooks", "pre-push")
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' ship --check --commit HEAD --repo demo\n", r.bin)
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	push := func() (string, error) {
		cmd := exec.Command("git", "push", "-q", "origin", "main")
		cmd.Dir, cmd.Env = r.dir, r.env("GIT_INDEX_FILE="+filepath.Join(t.TempDir(), "elsewhere"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := push(); err == nil || !strings.Contains(out, "MISSING") {
		t.Errorf("untested code was pushed: %v %s", err, out)
	}
	r.mustShip()
	if out, err := push(); err != nil {
		t.Errorf("tested code was stopped: %v %s", err, out)
	}

	// Variables that point at another repository must not move the question there.
	other := newShipRepo(t)
	r.write("code.txt", "edited\n")
	env := []string{"GIT_DIR=" + filepath.Join(other.dir, ".git"), "GIT_WORK_TREE=" + other.dir}
	if code, d := r.ship(env, "--check"); code != 1 || d.State != "expired" {
		t.Errorf("with GIT_DIR of another repository: exit %d %+v", code, d)
	}
}

func TestReceiptIsPerWorkTree(t *testing.T) {
	r := newShipRepo(t)
	r.mustShip()
	other := *r
	other.dir = filepath.Join(t.TempDir(), "wt")
	r.git("worktree", "add", "-q", "-b", "side", other.dir)
	other.wantCheck("missing", "never run")
	other.write("code.txt", "side\n")
	other.mustShip()
	other.wantCheck("valid", "")
	r.wantCheck("valid", "")
}

// The tree of the parent only holds the commit of a submodule.
func TestReceiptIsNotIssuedOverADirtySubmodule(t *testing.T) {
	r := newShipRepo(t)
	lib := t.TempDir()
	r.gitIn(lib, "init", "-q")
	if err := os.WriteFile(filepath.Join(lib, "lib.txt"), []byte("lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.gitIn(lib, "add", "-A")
	r.gitIn(lib, "commit", "-qm", "lib")
	r.git("submodule", "--quiet", "add", lib, "lib")
	r.commit()
	r.mustShip()
	r.write("lib/lib.txt", "edited\n")
	r.wantCheck("expired", "nested repository lib")
	if _, d := r.ship(nil); d.Receipt != nil || !strings.Contains(d.Note, "nested repository lib") {
		t.Errorf("want no receipt, got %+v", d)
	}
	r.wantCheck("missing", "")

	r.gitIn(filepath.Join(r.dir, "lib"), "checkout", "-q", "lib.txt")
	r.mustShip()
	r.write("lib/untracked.txt", "new\n")
	r.wantCheck("expired", "nested repository lib")
}

func TestReceiptNeedsGit(t *testing.T) {
	r := newShipRepo(t)
	r.dir = t.TempDir()
	r.register("true", 1)
	code, d := r.ship(nil)
	if code != 0 || !d.Ready || d.Receipt != nil || !strings.Contains(d.Note, "not a git repository") {
		t.Errorf("exit %d %+v", code, d)
	}
	r.wantCheck("missing", "not a git repository")
}
