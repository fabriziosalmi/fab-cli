package receipt

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Git trusts the size and the times of a file, unless it changed in the same
// second as the index: then it reads it. The private copy of the index must keep
// that doubt, or a receipt stays valid on code that nobody tested.
func TestSnapshotSeesAChangeInTheSecondOfTheIndex(t *testing.T) {
	for _, c := range []struct{ name, hide string }{
		{"plain", ""},
		{"assume-unchanged", "--assume-unchanged"},
		{"skip-worktree", "--skip-worktree"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			run := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			second := time.Now().Add(-time.Hour).Truncate(time.Second)
			stamp := func(name string) {
				t.Helper()
				if err := os.Chtimes(filepath.Join(dir, name), second, second); err != nil {
					t.Fatal(err)
				}
			}
			write := func(text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "code.txt"), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				stamp("code.txt")
			}
			snapshot := func() string {
				t.Helper()
				s, err := Open(context.Background(), dir)
				if err != nil {
					t.Fatal(err)
				}
				snap, err := s.Snapshot(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return snap.Tree
			}

			run("init", "-q")
			run("config", "core.trustctime", "false") // a test cannot set the ctime
			write("one\n")
			run("add", "-A")
			if c.hide != "" {
				run("update-index", c.hide, "code.txt")
			}
			stamp(".git/index")
			tested := snapshot()

			write("two\n") // same size, same second
			if snapshot() == tested {
				t.Error("the change is not in the snapshot")
			}
			write("one\n")
			if snapshot() != tested {
				t.Error("the same content has another tree")
			}
		})
	}
}

func snapshotRepo(t *testing.T) (dir string, sh func(script string), snap func() (Snapshot, error)) {
	t.Helper()
	dir = t.TempDir()
	sh = func(script string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-ec", script)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
	}
	snap = func() (Snapshot, error) {
		t.Helper()
		s, err := Open(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		return s.Snapshot(context.Background())
	}
	return dir, sh, snap
}

// With "ignore = all" a recent git (2.56) leaves the submodule out of "add", and
// the tree would hold another version of it than the one that was tested. An
// older one (2.47) adds it, and then the tree is right.
func TestSnapshotNeverHoldsAnotherVersionOfASubmodule(t *testing.T) {
	lib, shLib, _ := snapshotRepo(t)
	shLib("git init -q; echo 1 > lib.txt; git add -A; git commit -qm 1")
	dir, sh, snap := snapshotRepo(t)
	sh("git init -q; git -c protocol.file.allow=always submodule --quiet add '" + lib + "' lib; git config -f .gitmodules submodule.lib.ignore all; git add -A; git commit -qm base")
	if _, err := snap(); err != nil {
		t.Fatalf("nothing moved: %v", err)
	}
	sh("cd lib; echo 2 > lib.txt; git commit -qam 2")
	got, err := snap()
	if err != nil {
		return
	}
	sh("git update-index --cacheinfo 160000,$(git -C lib rev-parse HEAD),lib")
	tested, err := exec.Command("git", "-C", dir, "write-tree").Output()
	if err != nil {
		t.Fatal(err)
	}
	if got.Tree != strings.TrimSpace(string(tested)) {
		t.Fatalf("the snapshot is %s, and %s was tested", got.Tree, tested)
	}
}

// A receipt stands for a whole tree, so the files of the tree must be there.
func TestSnapshotRefusesATreeThatIsNotAllOnDisk(t *testing.T) {
	inner, shInner, _ := snapshotRepo(t)
	shInner("git init -q; echo 1 > i.txt; git add -A; git commit -qm 1")
	lib, shLib, _ := snapshotRepo(t)
	shLib("git init -q; echo 1 > lib.txt; git -c protocol.file.allow=always submodule --quiet add '" + inner + "' inner; git add -A; git commit -qm 1")
	origin, shOrigin, _ := snapshotRepo(t)
	shOrigin("git init -q; mkdir a b; echo 1 > a/a.txt; echo 1 > b/b.txt; git -c protocol.file.allow=always submodule --quiet add '" + lib + "' lib; git add -A; git commit -qm 1")
	const update = "git -c protocol.file.allow=always submodule --quiet update --init "
	for _, c := range []struct{ name, script, want string }{
		{"all there", update + "--recursive", ""},
		{"a submodule never fetched", "true", "the submodule lib is not on disk"},
		{"one in a submodule", update, "the submodule lib/inner is not on disk"},
		{"a sparse checkout", update + "--recursive; git sparse-checkout set a", "b/b.txt is not on disk"},
		{"a sparse submodule", update + "--recursive; git -C lib sparse-checkout set --no-cone /inner", "lib/.gitmodules is not on disk"},
		{"an edit that a submodule hides", update + "--recursive; git -C lib update-index --assume-unchanged lib.txt; echo 2 > lib/lib.txt", "not to look at lib/lib.txt"},
		{"a new file that a submodule hides", update + "--recursive; git -C lib config status.showUntrackedFiles no; echo 2 > lib/new.txt", "the nested repository lib has uncommitted changes"},
		{"an edit two levels down", update + "--recursive; git -C lib config submodule.inner.ignore all; echo 2 > lib/inner/i.txt", "the nested repository lib/inner has uncommitted changes"},
		{"another commit two levels down", update + "--recursive; git -C lib config submodule.inner.ignore all; git -C lib/inner -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m 2", "the nested repository lib has uncommitted changes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, sh, snap := snapshotRepo(t)
			sh("git clone -q '" + origin + "' .; " + c.script)
			got, err := snap()
			if c.want == "" {
				if err != nil || got.Dirty {
					t.Fatalf("got %+v, %v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %+v, %v, want %q", got, err, c.want)
			}
		})
	}
}

// Git splits the list of object directories at every colon.
func TestSnapshotWorksInAPathWithAColon(t *testing.T) {
	for _, name := range []string{"a:b", `a:"b`, `a:\b`} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Skip(err)
		}
		script := exec.Command("/bin/sh", "-ec", "git init -q; echo 1 > a.txt; git add -A; git -c user.name=t -c user.email=t@example.com commit -qm 1; echo 2 > a.txt")
		script.Dir = dir
		if out, err := script.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		s, err := Open(context.Background(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if snap, err := s.Snapshot(context.Background()); err != nil || !snap.Dirty {
			t.Errorf("%s: got %+v, %v", name, snap, err)
		}
	}
}

// A receipt of another schema may mean something else by the same words.
func TestAReceiptOfAnotherSchemaIsNotRead(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		schema string
		ok     bool
	}{{schema, true}, {"fab-receipt-v2", false}, {"", false}} {
		if err := os.WriteFile(filepath.Join(dir, "ship.json"), []byte(`{"schema":"`+c.schema+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(dir); (err == nil) != c.ok {
			t.Errorf("schema %q: %v", c.schema, err)
		}
	}
}

// A repository can tell git to look at less than the whole state of a file.
func TestSnapshotSeesAnEditThatTheSettingsHide(t *testing.T) {
	dir, sh, snap := snapshotRepo(t)
	sh("git init -q; git config core.checkStat minimal; git config core.trustctime false; echo one > code.txt; touch -t 202001010000 code.txt; git add -A; git commit -qm base")
	before, err := snap()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // git keeps the ctime in seconds
	sh("echo two > code.txt; touch -t 202001010000 code.txt")
	after, err := snap()
	if err != nil {
		t.Fatal(err)
	}
	if before.Tree == after.Tree {
		t.Fatalf("the edit of %s/code.txt is not in the snapshot", dir)
	}
}
