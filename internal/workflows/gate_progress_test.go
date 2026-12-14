package workflows

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const fakeGitInfra = "#!/bin/sh\necho '{\"name\":\"demo\",\"status\":1}'\n"

func TestGateRefusesTheWholeHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "users", "me")
	repo := filepath.Join(home, "code", "app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	binDir := t.TempDir()
	ran := filepath.Join(t.TempDir(), "ran")
	writeFakeBin(t, binDir, "git-infra", "#!/bin/sh\ntouch "+ran+"\n")
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{home, filepath.Dir(home), "/", link} {
		if _, err := RunGate(context.Background(), GateOptions{Dir: dir, BinDir: binDir}); err == nil || !strings.Contains(err.Error(), "holds your whole home") {
			t.Errorf("%s: err = %v", dir, err)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("something ran before the refusal")
	}
	if _, err := RunGate(context.Background(), GateOptions{Dir: repo, BinDir: binDir}); err != nil {
		t.Errorf("a folder inside the home: %v", err)
	}
	// Some keep their home in git.
	if err := os.Mkdir(filepath.Join(home, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := tooWide(home); err != nil {
		t.Errorf("a home that is a repository: %v", err)
	}
}

func TestGateThatIsStoppedGivesNoVerdict(t *testing.T) {
	binDir := t.TempDir()
	writeFakeBin(t, binDir, "git-infra", fakeGitInfra)
	writeFakeBin(t, binDir, "def0", "#!/bin/sh\nexec sleep 20\n")
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	opts := GateOptions{Repo: "demo", Dir: t.TempDir(), BinDir: binDir, Online: true}
	opts.OnProgress = func(running []string, _, _ int) {
		if slices.Contains(running, "def0") {
			time.AfterFunc(100*time.Millisecond, stop)
		}
	}
	start := time.Now()
	rep, err := RunGate(ctx, opts)
	if !errors.Is(err, ErrStopped) || rep != nil {
		t.Fatalf("report %+v, err %v", rep, err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the check went on for %s after the stop", took)
	}

	// Out of time is not the same: the gate did not pass, and says so.
	late, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	opts.OnProgress = nil
	if rep, err := RunGate(late, opts); err != nil || rep.Passed {
		t.Fatalf("out of time: report %+v, err %v", rep, err)
	}
}

func TestGateTellsWhatIsRunning(t *testing.T) {
	binDir := t.TempDir()
	writeFakeBin(t, binDir, "git-infra", fakeGitInfra)
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	var seen []string
	last, all := -1, 0
	_, err := RunGate(context.Background(), GateOptions{Repo: "demo", Dir: t.TempDir(), BinDir: binDir, ConfigDir: t.TempDir(),
		OnProgress: func(running []string, done, total int) {
			seen = append(seen, running...)
			if done < last {
				t.Errorf("done went back from %d to %d", last, done)
			}
			last, all = done, total
			if done == total && len(running) != 0 {
				t.Errorf("all done, but %v still running", running)
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	if last != all || all != len(defaultGateTools)+1 {
		t.Errorf("ended at %d of %d", last, all)
	}
	for _, name := range append([]string{"git-infra"}, defaultGateTools[0].name) {
		if !slices.Contains(seen, name) {
			t.Errorf("%s was never said to be running: %v", name, seen)
		}
	}
}
