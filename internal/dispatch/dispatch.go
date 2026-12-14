package dispatch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/fabriziosalmi/fab-cli/internal/names"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
)

// FindPlugin searches PATH for an executable named fab-<name>. A name with a
// slash, such as 10.0.0.0/24 or tcp/ip, would be a path from the current
// directory, and whatever is there must not run.
func FindPlugin(name string) (string, bool) {
	if names.Check("plugin", name) != nil {
		return "", false
	}
	p, err := exec.LookPath("fab-" + name)
	if err != nil {
		return "", false
	}
	return p, true
}

func isTTY(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// ExecOptions configures process isolation and environment hygiene for dispatched sub-tools.
type ExecOptions struct {
	ExtraEnv     []string
	ScrubEnv     bool   // keep only minimal safe base env + ExtraEnv (zero leaked tokens)
	DenyNetwork  bool   // airgap posture: no outbound traffic except loopback and unix sockets
	AirgapStrict bool   // blackhole proxy env vars; with Jail, deny loopback too
	Jail         bool   // wrap execution in macOS Seatbelt (sandbox-exec) filesystem/network jail
	JailWorkDir  string // writable workspace for --jail (defaults to cwd)
}

var safeBaseEnvKeys = []string{"PATH", "HOME", "TERM", "LANG", "LC_ALL", "USER", "LOGNAME", "TMPDIR", "SHELL"}

// SafeBaseEnv returns the minimal environment a child needs, without any
// credential the caller may have exported.
func SafeBaseEnv() []string {
	var env []string
	for _, k := range safeBaseEnvKeys {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Isolation is the prepared form of ExecOptions. Every process of one
// invocation, pipeline stages included, must be built through Command so that
// no stage can run outside the limits the user asked for.
type Isolation struct {
	opts ExecOptions
	jail *jailContext
}

// Prepare validates opts and sets up the jail when one is requested. Callers
// must Close the result after the last process has exited.
func Prepare(opts ExecOptions) (*Isolation, error) {
	iso := &Isolation{opts: opts}
	if opts.Jail {
		jail, err := prepareSeatbeltJail(opts.JailWorkDir, opts.AirgapStrict, opts.DenyNetwork)
		if err != nil {
			return nil, err
		}
		iso.jail = jail
	}
	return iso, nil
}

// Close removes the temporary files of the jail.
func (iso *Isolation) Close() { iso.jail.cleanup() }

// Command returns the command line and environment that run bin under the
// prepared limits. A nil environment means "inherit".
func (iso *Isolation) Command(bin string, args []string) (string, []string, []string) {
	switch {
	case iso.jail != nil:
		// Seatbelt profiles do not nest: the jail profile carries the network rules itself.
		args = append([]string{"-f", iso.jail.profilePath, bin}, args...)
		bin = iso.jail.sandboxExec
	case iso.opts.DenyNetwork:
		bin, args = netguard.Wrap(bin, args)
	}
	return bin, args, iso.env()
}

func (iso *Isolation) env() []string {
	o := iso.opts
	if !o.ScrubEnv && !o.AirgapStrict && len(o.ExtraEnv) == 0 && iso.jail == nil {
		return nil
	}
	var env []string
	if o.ScrubEnv {
		env = SafeBaseEnv()
	} else {
		env = os.Environ()
	}
	env = append(env, o.ExtraEnv...)
	if iso.jail != nil {
		env = append(env, "TMPDIR="+iso.jail.jailTmp)
	}
	if o.AirgapStrict {
		env = append(env,
			"HTTP_PROXY=http://127.0.0.1:0",
			"HTTPS_PROXY=http://127.0.0.1:0",
			"ALL_PROXY=http://127.0.0.1:0",
			"all_proxy=http://127.0.0.1:0",
			"http_proxy=http://127.0.0.1:0",
			"https_proxy=http://127.0.0.1:0",
			"NO_PROXY=",
			"no_proxy=",
		)
	}
	return env
}

// Exec runs an external binary with transparent stdio, signal forwarding,
// and exact exit-code preservation.
func Exec(binaryPath string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return ExecWithOptions(binaryPath, args, ExecOptions{}, stdin, stdout, stderr)
}

// ExecWithEnv runs an external binary with optional extra environment variables
// appended to os.Environ().
func ExecWithEnv(binaryPath string, args []string, extraEnv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return ExecWithOptions(binaryPath, args, ExecOptions{ExtraEnv: extraEnv}, stdin, stdout, stderr)
}

// ExecWithOptions runs an external binary under the isolation described by opts.
func ExecWithOptions(binaryPath string, args []string, opts ExecOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	iso, err := Prepare(opts)
	if err != nil {
		return 1, err
	}
	defer iso.Close()

	execBin, execArgs, env := iso.Command(binaryPath, args)
	cmd := exec.Command(execBin, execArgs...)
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	// When not attached to an interactive TTY, place the child in its own
	// process group so forwarded SIGINT/SIGTERM reaches wrapper scripts and
	// their subprocesses without leaving orphans. Keep foreground process
	// group intact for interactive TUIs (e.g., proxxx).
	isolatedPgrp := !isTTY(stdin)
	if isolatedPgrp {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}

	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGWINCH)
	defer signal.Stop(sigCh)

	if err := cmd.Start(); err != nil {
		return 1, fmt.Errorf("start %s: %w", binaryPath, err)
	}

	doneCh := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-sigCh:
				if cmd.Process == nil {
					continue
				}
				if s, ok := sig.(syscall.Signal); ok && isolatedPgrp {
					_ = syscall.Kill(-cmd.Process.Pid, s)
				} else {
					_ = cmd.Process.Signal(sig)
				}
			case <-doneCh:
				return
			}
		}
	}()

	err = cmd.Wait()
	close(doneCh)

	if err == nil {
		return 0, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			if status.Signaled() {
				return 128 + int(status.Signal()), nil
			}
			return status.ExitStatus(), nil
		}
		return exitErr.ExitCode(), nil
	}

	return 1, err
}
