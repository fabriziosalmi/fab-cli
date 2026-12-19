package mcp

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/posture"
)

// When Serve returns the process exits: what the calls started must be down by
// then, not soon after.
func TestMCPStopsItsCallsBeforeItReturns(t *testing.T) {
	srv := testServer(t, ServerOptions{Posture: posture.Online})
	pidFile := filepath.Join(t.TempDir(), "pid")
	script := "#!/bin/sh\necho $$ > " + pidFile + ".tmp\nmv " + pidFile + ".tmp " + pidFile + "\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(srv.opts.BinDir, "git-infra"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	in, client := io.Pipe()
	defer func() { _ = client.Close() }()
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, in, io.Discard); close(done) }()
	if _, err := io.WriteString(client, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fab_gate","arguments":{"dir":"`+t.TempDir()+`"}}}`+"\n"); err != nil {
		t.Fatal(err)
	}

	// The gate may take a while to reach git-infra when the whole suite runs
	// with -race on a busy machine: 5 s was not always enough. What is
	// judged is below, after the process started, and it does not wait.
	pid := 0
	for deadline := time.Now().Add(30 * time.Second); pid == 0 && time.Now().Before(deadline); {
		if raw, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
		time.Sleep(25 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("the call started nothing")
	}
	stop()
	<-done
	if syscall.Kill(pid, 0) == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("Serve returned while a process it started was still running")
	}
}
