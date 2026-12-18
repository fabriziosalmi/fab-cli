package workflows

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/git"
	"github.com/fabriziosalmi/fab-cli/internal/gitinfra"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/proc"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
)

type GitInfraStatus struct {
	Name           string                  `json:"name"`
	Status         int                     `json:"status"`
	Decommissioned gitinfra.Decommissioned `json:"decommissioned"`
	Missing        []string                `json:"missing"`
	Path           string                  `json:"path"`
}

type GitInfraTarget struct {
	Env    string `json:"env"`
	Target string `json:"target"`
	Access string `json:"access"`
	Arch   string `json:"arch"`
	Tech   string `json:"tech"`
	Test   string `json:"test"`
}

type GitInfraTest struct {
	Name    string           `json:"name"`
	Status  int              `json:"status"`
	Answer  string           `json:"answer"`
	Targets []GitInfraTarget `json:"targets"`
	Missing []string         `json:"missing"`
}

type GateCheckResult struct {
	StableID   string `json:"stable_id"`
	Tool       string `json:"tool"`
	Status     string `json:"status"` // pass, fail, skipped, warn
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
	Detail     string `json:"detail,omitempty"`
	// NotRun is true when the check could not run. With --strict its status is
	// fail, and it still does not count as one that ran.
	NotRun bool `json:"not_run,omitempty"`
	// Findings lists what blocks, when the tool says it in a report.
	Findings []string `json:"findings,omitempty"`
	// Accept has, for each new finding listed, the entry of .fab/accepted.json
	// that would let it through once it is on the main branch, without its
	// reason and its end.
	Accept []Acceptance `json:"accept,omitempty"`
}

type GateReport struct {
	Repo           string            `json:"repo"`
	Dir            string            `json:"dir"`
	Base           string            `json:"base,omitempty"`      // findings already in this commit do not block
	BaseNote       string            `json:"base_note,omitempty"` // why there is no base
	GitInfraStatus int               `json:"git_infra_status"`
	Passed         bool              `json:"passed"`
	Partial        bool              `json:"partial"`
	Verdict        string            `json:"verdict"` // pass, partial, fail, not checked (nothing ran)
	Coverage       string            `json:"coverage"`
	Executed       int               `json:"executed"`
	Skipped        int               `json:"skipped"`
	Total          int               `json:"total"`
	Checks         []GateCheckResult `json:"checks"`
	// Accepted is there when the base or the work tree has .fab/accepted.json.
	Accepted *GateAccepted `json:"accepted,omitempty"`
}

type GateOptions struct {
	Repo      string
	Dir       string
	Strict    bool
	BinDir    string
	ConfigDir string
	Online    bool   // lift the airgap for the gate tools
	Base      string // compare with this revision instead of the main branch of origin
	All       bool   // old findings block too
	// OnProgress is told which checks are running and how many have ended. Its
	// calls never overlap. It may be nil.
	OnProgress func(running []string, done, total int)
}

// ErrStopped is what a run that was interrupted ends with: checks that were cut
// short judge nothing, so there is no report.
var ErrStopped = errors.New("stopped before the end: no verdict")

// tooWide refuses a directory that holds the whole home. The checks would walk
// every file of the user, for minutes, and then fail on their own limits.
func tooWide(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	if rel, err := filepath.Rel(realPath(dir), realPath(home)); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil
	}
	return fmt.Errorf("%s is not a repository and holds your whole home: go into a repository, or name one with --dir", dir)
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// gateProgress keeps the list of the checks that are running.
type gateProgress struct {
	mu      sync.Mutex
	tell    func(running []string, done, total int)
	running []string
	done    int
	total   int
}

func (p *gateProgress) started(name string) { p.change(func() { p.running = append(p.running, name) }) }

func (p *gateProgress) ended(name string) {
	p.change(func() {
		p.done++
		if i := slices.Index(p.running, name); i >= 0 {
			p.running = slices.Delete(p.running, i, i+1)
		}
	})
}

func (p *gateProgress) change(f func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f()
	if p.tell != nil {
		p.tell(slices.Clone(p.running), p.done, p.total)
	}
}

// place is a directory that a command judges.
type place struct {
	name string // of its repository, as git-infra knows it
	dir  string
	top  string // of its work tree, "" outside git
}

// locate finds the repository of dir. The name comes from the top of the work
// tree: a directory below it, or a link to it, has a name that nobody registered.
func locate(ctx context.Context, dir string) (place, error) {
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return place{}, err
		}
		dir = wd
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return place{}, err
	}
	top, err := git.Top(ctx, absDir)
	if err != nil {
		return place{}, err
	}
	if top == "" {
		return place{name: filepath.Base(realPath(absDir)), dir: absDir}, nil
	}
	p := place{name: filepath.Base(top), dir: absDir, top: top}
	// In a linked work tree .git is a file.
	if info, err := os.Lstat(filepath.Join(top, ".git")); err == nil && info.Mode().IsRegular() {
		if name := git.MainName(ctx, top); name != "" {
			p.name = name
		}
	}
	return p, nil
}

// errNotRegistered is an answer: git-infra does not know the repository. Any
// other error means that fab does not know what git-infra would say. It may be
// that the repository is retired, so it is never a pass.
var errNotRegistered = errors.New("not registered in git-infra")

var notRegistered = regexp.MustCompile(`(?m)^Repo not found\b`)

// gitInfraError says why git-infra gave no answer about repo, and what to do
// when the reason is that it was never told about it.
func gitInfraError(command, repo string, cmd *exec.Cmd, err error, said string) error {
	said = strings.TrimSpace(said)
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 && notRegistered.MatchString(said) {
		return fmt.Errorf("repo %q is %w (run 'git-infra scan')", repo, errNotRegistered)
	}
	if said == "" {
		said = err.Error()
	}
	return fmt.Errorf("git-infra %s %s: %s", command, repo, said)
}

func queryGitInfraStatus(ctx context.Context, binDir, repo string, online bool) (*GitInfraStatus, bool, error) {
	giBin, err := installer.LookBinary(binDir, "git-infra")
	if err != nil {
		return nil, false, nil
	}
	var out, errOut bytes.Buffer
	cmd := toolCommand(ctx, online, giBin, "status", repo, "--json")
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, true, gitInfraError("status", repo, cmd, err, errOut.String()+out.String())
	}
	var st GitInfraStatus
	if err := json.Unmarshal(out.Bytes(), &st); err != nil {
		return nil, true, fmt.Errorf("fab cannot read the answer of git-infra: %w", err)
	}
	return &st, true, nil
}

func queryGitInfraTest(ctx context.Context, binDir, repo string, online bool) (*GitInfraTest, error) {
	giBin, err := installer.LookBinary(binDir, "git-infra")
	if err != nil {
		return nil, fmt.Errorf("git-infra binary not found on PATH or in %s: it knows how each repository is tested (https://github.com/fabriziosalmi/git-infra)", binDir)
	}
	var out, errOut bytes.Buffer
	cmd := toolCommand(ctx, online, giBin, "test", repo, "--json")
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, gitInfraError("test", repo, cmd, err, errOut.String()+out.String())
	}
	var res GitInfraTest
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		return nil, fmt.Errorf("parse git-infra test json: %w", err)
	}
	return &res, nil
}

// toolCommand builds a checker invocation. Checkers run without outbound
// network unless the caller is online. Stopping one stops what it started.
func toolCommand(ctx context.Context, online bool, bin string, args ...string) *exec.Cmd {
	if !online {
		bin, args = netguard.Wrap(bin, args)
	}
	return proc.OwnGroup(exec.CommandContext(ctx, bin, args...))
}

type gateToolSpec struct {
	name   string
	binary string
	args   []string
	// judge reads the verdict out of a finished run. Without it exit 0 is a
	// pass and anything else a fail.
	judge func(exitCode int, out string) (status, detail string)
	// judgeRun is the same for a tool whose report is on stdout, apart from
	// what it says on stderr.
	judgeRun func(ctx context.Context, run toolRun) (status, detail string)
	// scratchEnv names the variable that tells the tool where to keep its
	// state. The run gets a new file there, removed at the end.
	scratchEnv string
}

// def0Args narrows def0 to the files git tracks when dir is the top of a work
// tree: the gate judges what the repository ships, and a local build output is
// not part of it. A def0 without the option keeps scanning everything, which is
// the stricter answer.
func def0Args(ctx context.Context, bin, dir string, online bool, args []string) []string {
	const opt = "--tracked-only"
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
		return args
	}
	help, err := toolCommand(ctx, online, bin, "scan", "--help").CombinedOutput()
	if err != nil || !bytes.Contains(help, []byte(opt)) {
		return args
	}
	return append(append([]string(nil), args...), opt)
}

// resolveGateTools returns the default checkers and those of the registry. A
// registry that cannot be read is an error: it may hold a check that blocks.
func resolveGateTools(configDir string) ([]gateToolSpec, error) {
	specs := make([]gateToolSpec, 0, len(defaultGateTools)+4)
	seen := make(map[string]bool, len(defaultGateTools)+4)
	for _, s := range defaultGateTools {
		specs = append(specs, s)
		seen[s.name] = true
	}
	reg, err := registry.Load(configDir)
	if err != nil {
		return nil, err
	}
	for _, t := range reg.Tools {
		if len(t.GateArgs) == 0 || seen[t.Name] {
			continue
		}
		specs = append(specs, gateToolSpec{name: t.Name, binary: t.Binary, args: t.GateArgs})
		seen[t.Name] = true
	}
	return specs, nil
}

// ComputeStableID returns a deterministic 16-hex SHA256 fingerprint for a gate check.
func ComputeStableID(repo, tool, status, detail string) string {
	sum := sha256.Sum256([]byte("fab-gate|" + repo + "|" + tool + "|" + status + "|" + detail))
	return hex.EncodeToString(sum[:8])
}

func finalizeGateReport(report *GateReport) {
	executed := 0
	skipped := 0
	for i := range report.Checks {
		c := &report.Checks[i]
		if c.StableID == "" {
			c.StableID = ComputeStableID(report.Repo, c.Tool, c.Status, c.Detail)
		}
		if c.NotRun {
			skipped++
		} else {
			executed++
		}
	}
	report.Total = len(report.Checks)
	report.Executed = executed
	report.Skipped = skipped
	report.Coverage = fmt.Sprintf("%d/%d", executed, report.Total)
	report.Partial = skipped > 0
	switch {
	case !report.Passed:
		report.Verdict = "fail"
	case executed == 0:
		report.Passed = false
		report.Verdict = "not checked"
	case report.Partial:
		report.Verdict = "partial"
	default:
		report.Verdict = "pass"
	}
}

// interrupted tells a run that somebody stopped from one that ran out of time,
// which is a failure of the gate.
func interrupted(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

// RunGate executes the fast deterministic quality & security gate.
func RunGate(ctx context.Context, opts GateOptions) (*GateReport, error) {
	at, err := locate(ctx, opts.Dir)
	if err != nil {
		return nil, err
	}
	// The repository is judged whole, wherever in it the command was called: a
	// verdict on a part of it would read as one on all of it.
	repo, dir := at.name, at.dir
	if at.top != "" {
		dir = at.top
	}
	if opts.Repo != "" {
		repo = opts.Repo
	}
	if opts.BinDir == "" {
		opts.BinDir = installer.DefaultBinDir()
	}

	if err := tooWide(dir); err != nil {
		return nil, err
	}
	gateTools, err := resolveGateTools(opts.ConfigDir)
	if err != nil {
		return nil, err
	}
	progress := &gateProgress{tell: opts.OnProgress, total: len(gateTools) + 1}

	report := &GateReport{
		Repo:           repo,
		Dir:            dir,
		GitInfraStatus: -1,
		Passed:         true,
	}

	// 1. Consult git-infra first.
	giStart := time.Now()
	progress.started("git-infra")
	giSt, giFound, giErr := queryGitInfraStatus(ctx, opts.BinDir, repo, opts.Online)
	progress.ended("git-infra")
	if interrupted(ctx) {
		return nil, ErrStopped
	}
	if !giFound {
		st := "skipped"
		if opts.Strict {
			st = "fail"
			report.Passed = false
		}
		report.Checks = append(report.Checks, GateCheckResult{
			Tool:       "git-infra",
			Status:     st,
			DurationMs: time.Since(giStart).Milliseconds(),
			Detail:     "git-infra not found on PATH",
			NotRun:     true,
		})
	} else if giErr != nil {
		st := "warn"
		if opts.Strict || !errors.Is(giErr, errNotRegistered) {
			st = "fail"
			report.Passed = false
		}
		report.Checks = append(report.Checks, GateCheckResult{
			Tool:       "git-infra",
			Status:     st,
			DurationMs: time.Since(giStart).Milliseconds(),
			Detail:     giErr.Error(),
		})
	} else {
		report.GitInfraStatus = giSt.Status
		switch {
		case bool(giSt.Decommissioned):
			report.Passed = false
			report.Checks = append(report.Checks, GateCheckResult{
				Tool:       "git-infra",
				Status:     "fail",
				ExitCode:   1,
				DurationMs: time.Since(giStart).Milliseconds(),
				Detail:     fmt.Sprintf("repo %q is decommissioned in git-infra; refusing gate", repo),
			})
			finalizeGateReport(report)
			return report, nil
		case giSt.Status == 0:
			report.Checks = append(report.Checks, GateCheckResult{
				Tool:       "git-infra",
				Status:     "warn",
				DurationMs: time.Since(giStart).Milliseconds(),
				Detail:     fmt.Sprintf("repo %q is at status 0 in git-infra (run 'git-infra ask %s')", repo, repo),
			})
		default:
			report.Checks = append(report.Checks, GateCheckResult{
				Tool:       "git-infra",
				Status:     "pass",
				DurationMs: time.Since(giStart).Milliseconds(),
				Detail:     fmt.Sprintf("status=%d", giSt.Status),
			})
		}
	}

	// 2. Execute registered fast deterministic gate tools (public defaults + registry gate_args) with bounded concurrency.
	var base *gateBase
	if opts.All {
		report.BaseNote = "every finding counts"
	} else if base, err = findBase(ctx, dir, opts.Base); err == nil {
		report.Base = base.commit
		defer base.remove()
	} else if opts.Base != "" {
		return nil, err
	} else {
		report.BaseNote = err.Error() + ": every finding counts"
	}
	if !opts.All {
		_, report.Accepted = loadAccepted(ctx, base, dir, acceptable(gateTools))
	}
	toolResults := make([]GateCheckResult, len(gateTools))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, spec := range gateTools {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, s gateToolSpec) {
			defer wg.Done()
			defer func() { <-sem }()
			progress.started(s.name)
			defer progress.ended(s.name)
			toolResults[idx] = runGateTool(ctx, opts.BinDir, dir, opts.Strict, opts.Online, s, base)
		}(i, spec)
	}
	wg.Wait()
	if interrupted(ctx) {
		return nil, ErrStopped
	}

	for _, res := range toolResults {
		if res.Status == "fail" {
			report.Passed = false
		}
		report.Checks = append(report.Checks, res)
	}
	if report.Accepted != nil {
		finishAccepted(base.acceptedOrNil(), report.Accepted)
		if report.Accepted.TreeError != "" {
			report.Passed = false
		}
	}

	finalizeGateReport(report)
	return report, nil
}

// runGateTool runs one checker in dir. base is nil when every finding counts.
func runGateTool(ctx context.Context, binDir, dir string, strict, online bool, spec gateToolSpec, base *gateBase) GateCheckResult {
	start := time.Now()
	binPath, err := installer.LookBinary(binDir, spec.binary)
	if err != nil {
		st := "skipped"
		if strict {
			st = "fail"
		}
		return GateCheckResult{
			Tool:       spec.name,
			Status:     st,
			DurationMs: time.Since(start).Milliseconds(),
			Detail:     fmt.Sprintf("binary %q not installed", spec.binary),
			NotRun:     true,
		}
	}

	// l0-git judges with the .l0git.json of the base: a branch does not turn
	// off the checks that judge it.
	var env []string
	var config, configNote string
	if spec.name == "l0-git" && base != nil {
		path, differs, err := base.l0gitConfig(ctx)
		if err != nil {
			return GateCheckResult{Tool: spec.name, Status: "fail", ExitCode: 1, Detail: err.Error(),
				DurationMs: time.Since(start).Milliseconds()}
		}
		env, config = []string{"LGIT_CONFIG=" + path}, path
		if differs {
			configNote = "the " + l0gitConfigFile + " of this tree counts once it is on the main branch"
		}
	}
	runIn := func(dir string) (toolRun, error) {
		args := spec.args
		if spec.name == "def0" {
			args = def0Args(ctx, binPath, dir, online, args)
		}
		cmd := toolCommand(ctx, online, binPath, args...)
		cmd.Dir = dir
		run, err := runForReport(cmd, spec.scratchEnv, env...)
		run.config, run.configNote = config, configNote
		return run, err
	}
	res := GateCheckResult{Tool: spec.name, Status: "pass"}
	run, err := runIn(dir)
	if err != nil {
		res.Status, res.ExitCode, res.Detail = "fail", 1, err.Error()
	} else {
		res.ExitCode = run.exitCode
		judgeRun(ctx, &res, spec, run, base, runIn)
	}
	if res.NotRun = res.Status == "skipped"; res.NotRun && strict {
		res.Status = "fail"
	}
	res.Detail = output.Clean(res.Detail)
	for i := range res.Findings {
		res.Findings[i] = output.Clean(res.Findings[i])
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

// judgeRun fills res from a finished run. A tool without a judge passes when it
// exits 0. When it does not, a SARIF report says what is new.
func judgeRun(ctx context.Context, res *GateCheckResult, spec gateToolSpec, run toolRun, base *gateBase, runIn func(string) (toolRun, error)) {
	switch {
	case ctx.Err() != nil: // whatever it printed, it was cut short
		res.Status, res.Detail = "fail", "stopped: not finished in time"
	case spec.judge != nil:
		res.Status, res.Detail = spec.judge(run.exitCode, run.stdout+"\n"+run.stderr)
	case spec.judgeRun != nil:
		res.Status, res.Detail = spec.judgeRun(ctx, run)
	case run.exitCode != 0:
		res.Status = "fail"
		if res.Detail = firstLine(run.stdout); res.Detail == "" {
			res.Detail = errorLine(run)
		}
		judgeFindings(ctx, res, run, base, runIn)
	default:
		found, toolErrors, report := readSARIF(run)
		if report && (len(toolErrors) > 0 || slices.ContainsFunc(found, func(f finding) bool { return f.level != "warning" })) {
			// The report says more than the exit code.
			res.Status = "fail"
			judgeFindings(ctx, res, run, base, runIn)
		} else if report {
			res.Detail = "no finding that blocks"
		} else if asksForSARIF(spec.args) {
			res.Status, res.Detail = "fail", "could not judge: it was asked for a SARIF report and did not give one"
		} else if res.Detail = firstLine(run.stdout); res.Detail == "" {
			res.Detail = firstLine(run.stderr)
		}
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func lastLines(s string, max int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) <= max {
		return strings.TrimSpace(s)
	}
	return strings.Join(lines[len(lines)-max:], "\n")
}
