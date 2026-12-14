//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// mcpClient talks to a running fab mcp the way an agent does.
type mcpClient struct {
	t     *testing.T
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan string
}

func (s *sandbox) mcp(args ...string) *mcpClient {
	s.t.Helper()
	c := &mcpClient{t: s.t, cmd: exec.Command(s.bin, append([]string{"mcp"}, args...)...), lines: make(chan string, 16)}
	c.cmd.Env, c.cmd.Dir = s.env(), "/"
	var err error
	if c.stdin, err = c.cmd.StdinPipe(); err != nil {
		s.t.Fatal(err)
	}
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = c.stdin.Close(); _ = c.cmd.Process.Kill(); _ = c.cmd.Wait() })
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 8<<20)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
	}()
	return c
}

func (c *mcpClient) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.stdin, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *mcpClient) ship(id int, dir, more string) {
	c.t.Helper()
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"fab_ship","arguments":{"repo":"demo","dir":%q%s}}}`, id, dir, more))
}

// next returns the id and the line of the next answer, or 0 when none comes.
func (c *mcpClient) next(wait time.Duration) (int, string) {
	c.t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			return 0, "closed"
		}
		var r struct {
			ID int `json:"id"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			c.t.Fatalf("not JSON-RPC: %s", line)
		}
		return r.ID, line
	case <-time.After(wait):
		return 0, ""
	}
}

// slowTests makes the registered tests start a child that outlives the shell,
// and returns a function that waits for the pid of that child.
func (r *shipRepo) slowTests() func() int {
	pidFile := filepath.Join(r.t.TempDir(), "pid")
	r.write("test.sh", "sleep 60 & echo $! > "+pidFile+".tmp; mv "+pidFile+".tmp "+pidFile+"; wait\n")
	r.commit()
	return func() int {
		r.t.Helper()
		for i := 0; i < 100; i++ {
			if raw, err := os.ReadFile(pidFile); err == nil {
				pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
				r.t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
				return pid
			}
			time.Sleep(50 * time.Millisecond)
		}
		r.t.Fatal("the registered tests did not start")
		return 0
	}
}

func gone(pid int) bool {
	for i := 0; i < 60; i++ {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func TestMCPAnswersWhileTheTestsRunAndStopsThemWhenCancelled(t *testing.T) {
	r := newShipRepo(t)
	started := r.slowTests()
	c := r.mcp("--profile", "gate")
	c.ship(1, r.dir, `,"dry_run":false`)
	pid := started()

	c.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if id, line := c.next(2 * time.Second); id != 2 {
		t.Fatalf("ping must be answered while the tests run, got %q", line)
	}
	c.ship(3, r.dir, `,"check":true`)
	if id, line := c.next(5 * time.Second); id != 3 || !strings.Contains(line, `"isError":true`) {
		t.Errorf("a receipt must not be valid while its run goes on, got %q", line)
	}

	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	if !gone(pid) {
		t.Error("the tests go on after the client cancelled them")
	}
	c.send(`{"jsonrpc":"2.0","id":4,"method":"ping"}`)
	if id, line := c.next(2 * time.Second); id != 4 {
		t.Errorf("a cancelled call gets no answer and the server goes on, got %q", line)
	}
	if code, d := r.ship(nil, "--check"); code == 0 {
		t.Errorf("a cancelled run left a valid receipt: %+v", d)
	}
}

func TestMCPStopsTheTestsWhenItIsStopped(t *testing.T) {
	r := newShipRepo(t)
	started := r.slowTests()
	c := r.mcp()
	c.ship(1, r.dir, `,"dry_run":false`)
	pid := started()
	_ = c.cmd.Process.Signal(syscall.SIGTERM)
	if !gone(pid) {
		t.Error("the tests outlive the server that started them")
	}
}

// An agent that closes its side still gets the answer it asked for.
func TestMCPReceiptRoundTrip(t *testing.T) {
	r := newShipRepo(t)
	c := r.mcp("--profile", "gate")
	c.ship(1, r.dir, `,"check":true`)
	if _, line := c.next(5 * time.Second); !strings.Contains(line, `\"state\": \"missing\"`) || !strings.Contains(line, `"isError":true`) {
		t.Fatalf("no run yet: want missing, got %s", line)
	}
	c.ship(2, r.dir, `,"dry_run":false`)
	if _, line := c.next(10 * time.Second); !strings.Contains(line, `\"ready\": true`) || !strings.Contains(line, `"isError":false`) {
		t.Fatalf("want ready, got %s", line)
	}
	c.ship(3, r.dir, `,"check":true`)
	if _, line := c.next(5 * time.Second); !strings.Contains(line, `\"state\": \"valid\"`) || !strings.Contains(line, `"isError":false`) {
		t.Fatalf("want valid, got %s", line)
	}
	r.write("code.txt", "two\n")
	c.ship(4, r.dir, `,"check":true`)
	_ = c.stdin.Close()
	if _, line := c.next(5 * time.Second); !strings.Contains(line, `\"state\": \"expired\"`) || !strings.Contains(line, `"isError":true`) {
		t.Fatalf("want expired, got %s", line)
	}
}
