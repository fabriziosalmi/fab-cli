package recipes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"

	"github.com/fabriziosalmi/fab-cli/internal/dispatch"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
)

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (sw *syncWriter) Write(p []byte) (int, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	return sw.w.Write(p)
}

const maxPipelineStages = 8

// ExecStages executes a resolved recipe's argv stages without invoking /bin/sh.
// Single-stage recipes delegate to dispatch.ExecWithOptions (supporting TTY,
// --sandbox, --airgap-strict, and --jail). Multi-stage pipelines wire stages
// directly via Go os.Pipe().
func ExecStages(ctx context.Context, binDir string, stages [][]string, stdinOverride *string, opts dispatch.ExecOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(stages) == 0 {
		return 1, errors.New("recipe has no executable stages")
	}
	if len(stages) > maxPipelineStages {
		return 1, fmt.Errorf("recipe pipeline exceeds max stages (%d)", maxPipelineStages)
	}
	if stdinOverride != nil {
		stdin = strings.NewReader(*stdinOverride)
	}

	if len(stages) == 1 {
		binPath, err := installer.LookBinary(binDir, stages[0][0])
		if err != nil {
			return 1, fmt.Errorf("binary %q not found on PATH or in %s", stages[0][0], binDir)
		}
		return dispatch.ExecWithOptions(binPath, stages[0][1:], opts, stdin, stdout, stderr)
	}

	iso, err := dispatch.Prepare(opts)
	if err != nil {
		return 1, err
	}
	defer iso.Close()

	sharedStderr := stderr
	if _, isFile := stderr.(*os.File); !isFile && stderr != nil {
		sharedStderr = &syncWriter{w: stderr}
	}

	// A failed start must take down the stages that are already running.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmds := make([]*exec.Cmd, len(stages))
	for i, stage := range stages {
		binPath, err := installer.LookBinary(binDir, stage[0])
		if err != nil {
			return 1, fmt.Errorf("stage %d: pipeline binary %q not found", i+1, stage[0])
		}
		bin, args, env := iso.Command(binPath, stage[1:])
		// speedup-ignore: SPD-IO-001 nothing starts here; the stages run concurrently and their number is capped
		cmds[i] = exec.CommandContext(ctx, bin, args...)
		cmds[i].Env = env
		cmds[i].Stderr = sharedStderr
	}

	cmds[0].Stdin = stdin
	cmds[len(cmds)-1].Stdout = stdout

	pipes := make([]*os.File, 0, (len(cmds)-1)*2)
	for i := 0; i < len(cmds)-1; i++ {
		r, w, err := os.Pipe()
		if err != nil {
			for _, f := range pipes {
				_ = f.Close()
			}
			return 1, fmt.Errorf("create pipeline pipe: %w", err)
		}
		cmds[i].Stdout = w
		cmds[i+1].Stdin = r
		pipes = append(pipes, r, w)
	}

	for i, cmd := range cmds {
		if err := cmd.Start(); err != nil {
			for _, f := range pipes {
				_ = f.Close()
			}
			cancel()
			for _, started := range cmds[:i] {
				_ = started.Wait()
			}
			return 1, fmt.Errorf("start stage %d (%s): %w", i+1, stages[i][0], err)
		}
	}
	// Close parent copies of pipe fds so EOF propagates cleanly across stages.
	for _, f := range pipes {
		_ = f.Close()
	}

	exitCode := 0
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				ws, _ := ee.Sys().(syscall.WaitStatus)
				switch {
				case ws.Signaled() && ws.Signal() == syscall.SIGPIPE && i < len(cmds)-1:
					// A later stage (head, for example) read enough and closed the pipe.
				case ws.Signaled():
					exitCode = 128 + int(ws.Signal())
				default:
					exitCode = ee.ExitCode()
				}
			} else {
				return 1, err
			}
		}
	}
	return exitCode, nil
}
