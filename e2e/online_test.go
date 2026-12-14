//go:build e2e

package e2e

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// onTerminal runs fab in a pseudo terminal and types answer.
func (s *sandbox) onTerminal(answer string, args ...string) string {
	s.t.Helper()
	script, err := exec.LookPath("script")
	if err != nil {
		s.t.Skip("script is not installed")
	}
	cmd := exec.Command(script, append([]string{"-q", "/dev/null", s.bin}, args...)...)
	if runtime.GOOS == "linux" {
		cmd = exec.Command(script, "-qec", s.bin+" "+strings.Join(args, " "), "/dev/null")
	}
	cmd.Env = s.env()
	in, err := cmd.StdinPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	// The end of the input reaches the terminal as ^D: it comes after the answer
	// only if the input stays open until fab has asked.
	var all []byte
	buf, typed := make([]byte, 4096), false
	for {
		n, err := out.Read(buf)
		all = append(all, buf[:n]...)
		if !typed && strings.Contains(string(all), "[y/N]") {
			typed = true
			if _, err := in.Write([]byte(answer)); err != nil {
				s.t.Error(err)
			}
		}
		if err != nil {
			break
		}
	}
	_ = in.Close()
	_ = cmd.Wait()
	return string(all)
}

func TestOnlyAPersonIsAskedToGoOnline(t *testing.T) {
	s := newSandbox(t)
	s.writeExecutable("dig", "#!/bin/sh\necho DIG RAN\n")
	const question, ran = "Go online for this run? [y/N]", "DIG RAN"

	if out := s.onTerminal("y\n", "dns", "example.com"); !strings.Contains(out, question) || !strings.Contains(out, ran) {
		t.Errorf("a yes must run the command: %s", out)
	}
	if out := s.onTerminal("\n", "dns", "example.com"); !strings.Contains(out, question) || strings.Contains(out, ran) {
		t.Errorf("Enter is a no: %s", out)
	}
	for _, args := range [][]string{{"--airgap-strict", "dns", "example.com"}, {"--json", "dns", "example.com"}, {"dns", "example.com", "--print"}} {
		if out := s.onTerminal("y\n", args...); strings.Contains(out, question) || strings.Contains(out, ran) {
			t.Errorf("%v must not ask, nor run: %s", args, out)
		}
	}
	if _, stdout, stderr := s.run("y\n", nil, "dns", "example.com"); strings.Contains(stdout+stderr, question) || strings.Contains(stdout, ran) {
		t.Errorf("without a terminal nobody is asked: %s%s", stdout, stderr)
	}
}
