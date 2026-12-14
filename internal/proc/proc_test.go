package proc

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCancelStopsTheGrandchildren(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := OwnGroup(exec.CommandContext(ctx, "/bin/sh", "-c", `sleep 60 & echo $! > "$0.tmp"; mv "$0.tmp" "$0"; wait`, pidFile))
	var out bytes.Buffer // a pipe, which the grandchild holds open
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for i := 0; pid == 0; i++ {
		if i > 200 {
			t.Fatal("the child never started")
		}
		time.Sleep(20 * time.Millisecond)
		raw, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
	}
	start := time.Now()
	cancel()
	_ = cmd.Wait()
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("Wait took %s", took)
	}
	for i := 0; syscall.Kill(pid, 0) == nil; i++ {
		if i > 100 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("the grandchild is still running")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWaitDoesNotHangOnWhatAChildLeavesRunning(t *testing.T) {
	cmd := OwnGroup(exec.CommandContext(t.Context(), "/bin/sh", "-c", "echo done; sleep 20 &"))
	var out bytes.Buffer
	cmd.Stdout = &out
	start := time.Now()
	_ = cmd.Run()
	if took := time.Since(start); took > 10*time.Second || out.String() != "done\n" {
		t.Errorf("Run took %s and read %q", took, out.String())
	}
}
