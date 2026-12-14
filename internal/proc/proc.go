// Package proc stops child processes together with what they started.
package proc

import (
	"os/exec"
	"syscall"
	"time"
)

// waitDelay is how long Wait still reads the output of a child that was stopped.
// A grandchild that keeps the pipe open would otherwise hold it for ever.
const waitDelay = 2 * time.Second

// OwnGroup puts cmd in a process group of its own, so that cancelling its
// context stops everything in it. The child cannot read from the terminal: use
// it for programs that ask nothing.
func OwnGroup(cmd *exec.Cmd) *exec.Cmd {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = waitDelay
	return cmd
}
