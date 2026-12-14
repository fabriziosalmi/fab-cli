//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// guardRepo is a shipRepo called demo, with a remote to push to. git-infra knows
// it by that name only.
type guardRepo struct {
	*shipRepo
	remote string
}

func newGuardRepo(t *testing.T) *guardRepo {
	r := &guardRepo{newShipRepo(t), filepath.Join(t.TempDir(), "remote.git")}
	named := filepath.Join(t.TempDir(), "demo")
	if err := os.Rename(r.dir, named); err != nil {
		t.Fatal(err)
	}
	r.dir = named
	r.writeExecutable("git-infra", `#!/bin/sh
case "$2" in
demo) echo '{"name":"demo","status":1,"targets":[{"env":"local","test":"sh test.sh"}]}' ;;
*) echo '{"name":"'"$2"'","status":0}' ;;
esac
`)
	r.writeExecutable("fab", fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\"\n", r.bin))
	r.gitIn(t.TempDir(), "init", "-q", "--bare", r.remote)
	r.git("remote", "add", "origin", r.remote)
	return r
}

func (r *guardRepo) guard(action string, code int, want string) {
	r.t.Helper()
	got, stdout, stderr := r.runIn(r.dir, "guard", action)
	if got != code || !strings.Contains(stdout+stderr, want) {
		r.t.Errorf("guard %s: exit %d, want %d and %q\n%s%s", action, got, code, want, stdout, stderr)
	}
}

// push tries to push from dir. With want empty it has to pass; otherwise it has
// to stop, say want, and leave the remote as it was.
func (r *guardRepo) push(dir, want string, args ...string) {
	r.t.Helper()
	refs := func() string { return r.gitIn(dir, "ls-remote", r.remote) }
	before := refs()
	cmd := exec.Command("git", append([]string{"push", "origin"}, args...)...)
	cmd.Dir, cmd.Env = dir, r.env()
	out, err := cmd.CombinedOutput()
	switch {
	case want == "" && err != nil:
		r.t.Errorf("push %v was stopped:\n%s", args, out)
	case want != "" && (err == nil || !strings.Contains(string(out), want) || refs() != before):
		r.t.Errorf("push %v: %v, want it stopped with %q, remote changed: %v\n%s", args, err, want, refs() != before, out)
	}
}

func (r *guardRepo) shipIn(dir string, code int) {
	r.t.Helper()
	if got, stdout, stderr := r.runIn(dir, "ship"); got != code {
		r.t.Fatalf("ship in %s: exit %d, want %d\n%s%s", dir, got, code, stdout, stderr)
	}
}

func TestGuardLetsOnlyTestedCodeOut(t *testing.T) {
	r := newGuardRepo(t)
	r.guard("status", 1, "OFF")
	r.guard("on", 0, "ON")
	r.guard("on", 0, "ON") // twice is fine
	r.guard("status", 0, "sh test.sh")

	r.push(r.dir, "never run", "main")
	r.shipIn(r.dir, 0)
	r.push(r.dir, "", "main")

	r.write("code.txt", "two\n")
	r.commit()
	r.push(r.dir, "1 file changed (code.txt)", "main")
	r.git("tag", "-a", "-m", "x", "v1")
	r.push(r.dir, "refs/tags/v1", "v1")
	r.git("branch", "tested", "HEAD~1")
	r.push(r.dir, "refs/heads/main", "tested", "main") // one good ref does not carry the other
	r.push(r.dir, "", "tested")
	r.push(r.dir, "", "--delete", "tested") // nothing to test

	// What counts is the commit that goes out, not the files on disk.
	r.shipIn(r.dir, 0)
	r.write("code.txt", "three, not committed\n")
	r.push(r.dir, "", "main", "v1")

	r.write("test.sh", "exit 1\n")
	r.commit()
	r.shipIn(r.dir, 1)
	r.push(r.dir, "did not pass", "main")

	r.guard("off", 0, "OFF")
	r.guard("off", 0, "OFF")
	r.push(r.dir, "", "main")
}

// A linked work tree has another directory name, and the same tests.
func TestGuardCoversTheWorkTrees(t *testing.T) {
	r := newGuardRepo(t)
	wt := filepath.Join(t.TempDir(), "demo-fix")
	r.git("worktree", "add", "-q", "-b", "fix", wt)
	r.guard("on", 0, "all the work trees")
	if err := os.WriteFile(filepath.Join(wt, "code.txt"), []byte("fix\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.gitIn(wt, "commit", "-qam", "fix")
	r.push(wt, "never run", "fix")
	r.shipIn(wt, 0)
	r.push(r.dir, "", "fix")                // tested there, pushed from here
	r.push(r.dir, "1 file changed", "main") // not what was tested there
	r.shipIn(r.dir, 0)                      // and now a receipt in both
	r.push(wt, "", "main")
	if code, stdout, _ := r.runIn(wt, "guard", "status"); code != 0 || !strings.Contains(stdout, "demo  ON") {
		t.Errorf("status in the work tree: exit %d %s", code, stdout)
	}
}

func TestGuardFailsClosed(t *testing.T) {
	r := newGuardRepo(t)
	r.guard("on", 0, "ON")
	r.shipIn(r.dir, 0)
	for _, input := range []string{"garbage\n", "refs/heads/main abc refs/heads/main def\n"} {
		if code, _, stderr := r.run(input, nil, "guard", "push", "origin", r.remote); code != 1 || !strings.Contains(stderr, "push stopped") {
			t.Errorf("%q: exit %d %s", input, code, stderr)
		}
	}
	r.writeExecutable("git-infra", "#!/bin/sh\nexit 1\n")
	r.push(r.dir, "expired", "main")
	r.writeExecutable("fab", "#!/bin/sh\nexit 127\n")
	r.push(r.dir, "remote.git", "main") // what git says about a push that its hook stopped
}

func TestGuardRefuses(t *testing.T) {
	t.Run("no registered tests", func(t *testing.T) {
		r := newGuardRepo(t)
		r.writeExecutable("git-infra", "#!/bin/sh\necho '{\"name\":\"demo\",\"status\":0}'\n")
		r.guard("on", 1, "git-infra ask demo")
		r.guard("status", 1, "OFF")
	})
	t.Run("a hook of somebody else", func(t *testing.T) {
		r := newGuardRepo(t)
		hook := filepath.Join(r.dir, ".git", "hooks", "pre-push")
		r.guard("on", 0, "ON")
		ours, err := os.ReadFile(hook)
		if err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{"theirs": "#!/bin/sh\nexit 0\n", "ours, edited": string(ours) + "echo more\n"} {
			if err := os.WriteFile(hook, []byte(content), 0o755); err != nil {
				t.Fatal(err)
			}
			r.guard("on", 1, "left as it is")
			r.guard("off", 1, "left as it is")
			r.guard("status", 1, "OTHER")
			if got, _ := os.ReadFile(hook); string(got) != content {
				t.Errorf("%s: the hook was changed: %s", name, got)
			}
		}
		// Git skips a hook that cannot run: it must not look like a guard.
		if err := os.WriteFile(hook, ours, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(hook, 0o644); err != nil {
			t.Fatal(err)
		}
		r.guard("status", 1, "OTHER")
	})
	t.Run("hooks kept outside", func(t *testing.T) {
		r := newGuardRepo(t)
		shared := t.TempDir()
		for _, path := range []string{shared, ".githooks"} {
			r.git("config", "core.hooksPath", path)
			r.guard("on", 1, "core.hooksPath")
		}
		if left, _ := os.ReadDir(shared); len(left) != 0 {
			t.Errorf("fab wrote in the shared hooks: %v", left)
		}
		r.git("config", "core.hooksPath", filepath.Join(r.dir, ".git", "hooks")) // its own, said aloud
		r.guard("on", 0, "ON")
	})
	t.Run("not a repository", func(t *testing.T) {
		r := newGuardRepo(t)
		if code, _, stderr := r.runIn(t.TempDir(), "guard", "on"); code != 1 || !strings.Contains(stderr, "not a git repository") {
			t.Errorf("exit %d %s", code, stderr)
		}
	})
}
