package workflows

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/receipt"
	"github.com/fabriziosalmi/fab-cli/internal/version"
)

// ShipTimeout bounds one ship run: the registered tests plus the gate.
const ShipTimeout = 30 * time.Minute

type ShipOptions struct {
	Repo      string
	Dir       string
	Env       string
	DryRun    bool
	Strict    bool
	BinDir    string
	ConfigDir string
	Online    bool      // lift the airgap for the gate tools
	Progress  io.Writer // told what is about to run; may be nil
	Detached  bool      // nobody can answer a prompt: stopping the run stops all it started
}

// Ship verdicts. Only VerdictGreen and VerdictPartial mean the tests ran and passed.
const (
	VerdictGreen   = "green"
	VerdictPartial = "partial" // tests passed, but some gate checks did not run
	VerdictDryRun  = "dry-run" // preflight only: nothing was executed
	VerdictBlocked = "blocked"
)

type ShipReport struct {
	Repo        string      `json:"repo"`
	Dir         string      `json:"dir"`
	Env         string      `json:"env"`
	TestCommand string      `json:"test_command"`
	DryRun      bool        `json:"dry_run"`
	Verdict     string      `json:"verdict"`
	PreflightOK bool        `json:"preflight_ok"` // git-infra knows the repo and how to test it
	TestPassed  bool        `json:"test_passed"`
	TestOutput  string      `json:"test_output,omitempty"`
	Gate        *GateReport `json:"gate,omitempty"`
	Ready       bool        `json:"ready"`
	Reason      string      `json:"reason,omitempty"`

	Receipt     *receipt.Receipt `json:"receipt,omitempty"`
	ReceiptPath string           `json:"receipt_path,omitempty"`
	ReceiptNote string           `json:"receipt_note,omitempty"` // why there is no receipt
}

// shipTarget asks git-infra how repo is tested. A non-empty reason means that it
// must not ship.
func shipTarget(ctx context.Context, binDir, repo, env string, online bool) (target GitInfraTarget, reason string) {
	giTest, err := queryGitInfraTest(ctx, binDir, repo, online)
	if err != nil {
		return target, err.Error()
	}
	if giTest.Status != 1 || len(giTest.Targets) == 0 {
		// "git-infra test" says that a repository is retired only in words.
		if st, _, err := queryGitInfraStatus(ctx, binDir, repo, online); err == nil && bool(st.Decommissioned) {
			return target, fmt.Sprintf("repo %q is decommissioned in git-infra; release blocked", repo)
		}
		return target, fmt.Sprintf("repo %q is at git-infra status %d (not ready); run 'git-infra ask %s' before shipping", repo, giTest.Status, repo)
	}
	target = giTest.Targets[0]
	if env != "" {
		found := false
		for _, t := range giTest.Targets {
			if t.Env == env {
				target, found = t, true
				break
			}
		}
		if !found {
			return target, fmt.Sprintf("environment %q not found for repo %q in git-infra", env, repo)
		}
	}
	target.Test = strings.TrimSpace(target.Test)
	if target.Test == "" {
		return target, fmt.Sprintf("environment %q for repo %q has no test command in git-infra", target.Env, repo)
	}
	return target, ""
}

// RegisteredTests returns the repository of dir and the test command that fab
// ship would run there. The reason says why there is none.
func RegisteredTests(ctx context.Context, dir string, online bool) (repo, command, reason string, err error) {
	at, err := locate(ctx, dir)
	if err != nil {
		return "", "", "", err
	}
	target, reason := shipTarget(ctx, installer.DefaultBinDir(), at.name, "", online)
	return at.name, target.Test, reason, nil
}

// RunShip enforces the git-infra pre-release guardrail: refuses status != 1 or
// decommissioned repos, runs the registered real test command and fab gate, and
// leaves a receipt of what ran on which content. The receipt is about the whole
// work tree, so the checks run at its top wherever the caller is.
func RunShip(ctx context.Context, opts ShipOptions) (*ShipReport, error) {
	at, err := locate(ctx, opts.Dir)
	if err != nil {
		return nil, err
	}
	repo, dir := at.name, at.dir
	if opts.Repo != "" {
		repo = opts.Repo
	}
	if at.top != "" {
		dir = at.top
	}
	if opts.BinDir == "" {
		opts.BinDir = installer.DefaultBinDir()
	}

	rep := &ShipReport{Repo: repo, Dir: dir, DryRun: opts.DryRun, Verdict: VerdictBlocked}
	target, reason := shipTarget(ctx, opts.BinDir, repo, opts.Env, opts.Online)
	rep.Env, rep.TestCommand, rep.Reason = target.Env, target.Test, reason
	if reason != "" {
		return rep, nil
	}

	rep.PreflightOK = true
	if opts.DryRun {
		rep.Verdict = VerdictDryRun
		rep.Reason = "preflight only: the test command and the gate were not run"
		return rep, nil
	}

	store, before, release, err := beginReceipt(ctx, dir, rep)
	if err != nil {
		rep.Reason = err.Error()
		return rep, nil
	}
	defer release()

	logPath := ""
	if store != nil {
		logPath = store.LogPath()
	}
	start := time.Now()
	exitCode := runShip(ctx, opts, rep, logPath)

	if store == nil {
		return rep, nil
	}
	if rep.Ready {
		// The result belongs to the content that was there when the run started.
		if reason := changedSince(ctx, store, before.Tree); reason != "" {
			rep.Ready, rep.Verdict = false, VerdictBlocked
			rep.Reason = reason + " while the checks ran: the result is about no precise content (files that the tests write belong in .gitignore)"
		}
	}
	r := receipt.Receipt{
		Repo: repo, Commit: before.Commit, Tree: before.Tree, Dirty: before.Dirty,
		Env: rep.Env, Command: rep.TestCommand, ExitCode: exitCode,
		StartedAt: start.UTC().Truncate(time.Second), DurationMs: time.Since(start).Milliseconds(),
		Verdict: rep.Verdict, Ready: rep.Ready, Reason: rep.Reason,
		Fab: version.Version + " (" + version.Commit + ")", Platform: runtime.GOOS + "/" + runtime.GOARCH,
	}
	if rep.Gate != nil {
		r.GateBase = rep.Gate.Base
		for _, c := range rep.Gate.Checks {
			r.Gate = append(r.Gate, receipt.Check{Tool: c.Tool, Status: c.Status, Detail: c.Detail})
		}
	}
	if rep.Receipt, err = store.Save(r); err != nil {
		rep.ReceiptNote = "no receipt: " + err.Error()
		return rep, nil
	}
	rep.ReceiptPath = store.Path()
	if rep.Ready && repo != at.name {
		rep.ReceiptNote = fmt.Sprintf("these are the tests of %q, and this is %q: the receipt counts only with --repo %s, and not for 'fab guard'", repo, at.name, repo)
	}
	return rep, nil
}

// beginReceipt prepares the receipt of dir. Outside git, or when git cannot
// describe the content, the store is nil and the report says why: the checks
// still run, but nothing can vouch for them later.
func beginReceipt(ctx context.Context, dir string, rep *ShipReport) (*receipt.Store, receipt.Snapshot, func(), error) {
	none := func() {}
	store, err := receipt.Open(ctx, dir)
	if err != nil {
		rep.ReceiptNote = "no receipt: " + err.Error()
		return nil, receipt.Snapshot{}, none, nil
	}
	release, err := store.Begin()
	if err != nil {
		return nil, receipt.Snapshot{}, none, err
	}
	snap, err := store.Snapshot(ctx)
	if err != nil {
		rep.ReceiptNote = "no receipt: " + err.Error()
		return nil, receipt.Snapshot{}, release, nil
	}
	return store, snap, release, nil
}

// runShip runs the tests and the gate, fills rep and returns the exit code of
// the tests.
func runShip(ctx context.Context, opts ShipOptions, rep *ShipReport, logPath string) int {
	if opts.Progress != nil {
		where := ""
		if logPath != "" {
			where = " (output in " + logPath + ")"
		}
		fmt.Fprintf(opts.Progress, "fab ship: running %s%s\n", rep.TestCommand, where)
	}
	exitCode, output, err := runTests(ctx, rep.TestCommand, rep.Dir, logPath, opts.Detached)
	if err != nil {
		rep.TestOutput = lastLines(output, 15)
		rep.Reason = fmt.Sprintf("registered test command failed (%s): %v", rep.TestCommand, err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			rep.Reason = fmt.Sprintf("registered test command stopped: not finished after %s (%s)", ShipTimeout, rep.TestCommand)
		}
		return exitCode
	}
	rep.TestPassed = true
	rep.TestOutput = lastLines(output, 5)

	if opts.Progress != nil {
		fmt.Fprintln(opts.Progress, "fab ship: tests passed, running the gate")
	}
	gateRep, err := RunGate(ctx, GateOptions{
		Repo:      rep.Repo,
		Dir:       rep.Dir,
		Strict:    opts.Strict,
		BinDir:    opts.BinDir,
		ConfigDir: opts.ConfigDir,
		Online:    opts.Online,
	})
	if err != nil {
		rep.Reason = err.Error()
		return exitCode
	}
	rep.Gate = gateRep
	rep.Ready = gateRep.Passed
	switch {
	case !rep.Ready:
		rep.Reason = "fab gate failed"
	case gateRep.Partial:
		rep.Verdict = VerdictPartial
		rep.Reason = fmt.Sprintf("tests passed, but only %s gate checks ran", gateRep.Coverage)
	default:
		rep.Verdict = VerdictGreen
	}
	return exitCode
}

// runTests executes the registered real test command. It is the owner's own
// command and may target a remote test host, so it runs outside the network
// guard. The output goes to a file, the log of the receipt when there is one.
func runTests(ctx context.Context, command, dir, logPath string, detached bool) (exitCode int, output string, err error) {
	var log *os.File
	if logPath != "" {
		log, err = os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	} else if log, err = os.CreateTemp("", "fab-ship-*.log"); err == nil {
		defer func() { _ = os.Remove(log.Name()) }()
	}
	if err != nil {
		return -1, "", err
	}
	defer func() { _ = log.Close() }()

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = log, log
	// Without a terminal (agents, CI) nobody else stops what the shell started.
	// With one, a group of its own could not ask for a password.
	if !detached {
		tty, err := os.Open("/dev/tty")
		if detached = err != nil; !detached {
			_ = tty.Close()
		}
	}
	if detached {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	runErr := cmd.Run()
	exitCode = -1
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}
	return exitCode, tail(log, 64<<10), runErr
}

// tail returns the last max bytes of f.
func tail(f *os.File, max int64) string {
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	raw, err := io.ReadAll(io.NewSectionReader(f, st.Size()-min(max, st.Size()), max))
	if err != nil {
		return ""
	}
	return string(bytes.ToValidUTF8(raw, []byte("?")))
}

// changedSince names what differs between tree and the work tree now.
func changedSince(ctx context.Context, store *receipt.Store, tree string) string {
	now, err := store.Snapshot(ctx)
	if err != nil {
		return "the content could not be read again (" + err.Error() + ")"
	}
	return describeChange(ctx, store, tree, now.Tree)
}

func describeChange(ctx context.Context, store *receipt.Store, from, to string) string {
	if from == to {
		return ""
	}
	files, err := store.Changed(ctx, from, to)
	if err != nil || len(files) == 0 {
		return "the content changed"
	}
	const show = 3
	names := strings.Join(files[:min(show, len(files))], ", ")
	if len(files) > show {
		names += ", ..."
	}
	if len(files) == 1 {
		return "1 file changed (" + names + ")"
	}
	return fmt.Sprintf("%d files changed (%s)", len(files), names)
}

// States of a receipt. Only ReceiptValid lets a release through.
const (
	ReceiptValid   = "valid"
	ReceiptExpired = "expired" // it was good, for other content or another command
	ReceiptFailed  = "failed"  // the last run did not pass
	ReceiptMissing = "missing"
)

type CheckOptions struct {
	Repo   string // the receipt must be for this repo; by default, the one of Dir
	Dir    string
	Commit string // judge this commit instead of the work tree
	Strict bool   // a partial gate is not enough
	BinDir string
	Online bool
}

type CheckReport struct {
	State   string           `json:"state"`
	Valid   bool             `json:"valid"`
	Reason  string           `json:"reason,omitempty"`
	Receipt *receipt.Receipt `json:"receipt,omitempty"`
}

// CheckReceipt tells whether the last ship run still vouches for the content. It
// runs no test. Whatever it cannot confirm makes the receipt not valid.
func CheckReceipt(ctx context.Context, opts CheckOptions) (*CheckReport, error) {
	at, err := locate(ctx, opts.Dir)
	if err != nil {
		return nil, err
	}
	if opts.Repo == "" {
		opts.Repo = at.name
	}
	if opts.BinDir == "" {
		opts.BinDir = installer.DefaultBinDir()
	}
	store, err := receipt.Open(ctx, at.dir)
	if err != nil {
		return &CheckReport{State: ReceiptMissing, Reason: err.Error()}, nil
	}
	rep := checkStore(ctx, store, opts)
	if rep.Valid || opts.Commit == "" {
		return rep, nil
	}
	// A commit is the same in every work tree, and so are the tests on it.
	for _, other := range store.Others() {
		if o := checkStore(ctx, other, opts); o.Valid || rep.Receipt == nil {
			if rep = o; rep.Valid {
				break
			}
		}
	}
	return rep, nil
}

func checkStore(ctx context.Context, store *receipt.Store, opts CheckOptions) *CheckReport {
	r, err := store.Load()
	if errors.Is(err, fs.ErrNotExist) {
		return &CheckReport{State: ReceiptMissing, Reason: "the tests were never run here through fab ship, or the last run was interrupted"}
	}
	if err != nil {
		return &CheckReport{State: ReceiptFailed, Reason: err.Error()}
	}
	state, reason := judgeReceipt(ctx, store, r, opts)
	return &CheckReport{State: state, Valid: state == ReceiptValid, Reason: reason, Receipt: r}
}

func judgeReceipt(ctx context.Context, store *receipt.Store, r *receipt.Receipt, opts CheckOptions) (state, reason string) {
	if opts.Repo != r.Repo { // the tests of another repo say nothing about this code
		return ReceiptMissing, fmt.Sprintf("the receipt is for repo %q, not %q", r.Repo, opts.Repo)
	}
	if !r.Ready || r.ExitCode != 0 {
		return ReceiptFailed, "the last run did not pass: " + r.Reason
	}
	if err := store.CheckLog(r); err != nil {
		return ReceiptFailed, err.Error()
	}
	if opts.Strict && r.Verdict != VerdictGreen {
		return ReceiptFailed, "--strict wants every gate check, and the last run was " + r.Verdict
	}

	if opts.Commit != "" {
		tree, err := store.TreeOf(ctx, opts.Commit)
		if err != nil {
			return ReceiptExpired, err.Error()
		}
		if change := describeChange(ctx, store, r.Tree, tree); change != "" {
			return ReceiptExpired, "commit " + opts.Commit + " is not what was tested: " + change
		}
	} else if change := changedSince(ctx, store, r.Tree); change != "" {
		return ReceiptExpired, change + " since the tests ran"
	}

	target, reason := shipTarget(ctx, opts.BinDir, r.Repo, r.Env, opts.Online)
	if reason != "" {
		return ReceiptExpired, reason
	}
	if target.Test != r.Command {
		return ReceiptExpired, fmt.Sprintf("the registered test command is now %q", target.Test)
	}
	return ReceiptValid, ""
}
