package workflows

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/git"
)

// defaultGateTools are the checkers every gate knows. Each of them answers
// without network. A tool that cannot, such as a lookup of package names in
// their registries, does not belong here: offline it would verify nothing.
var defaultGateTools = []gateToolSpec{
	// l0-git is the project, lgit its command. It keeps its findings in a
	// database of the user: the gate gives it an empty one, so the verdict
	// depends on the repository and the user's own findings stay as they are.
	{name: "l0-git", binary: "lgit", args: []string{"check", "."}, scratchEnv: "LGIT_DB", judgeRun: judgeL0Git},
	// A directory is not a pattern: slopless reads none of its files and
	// reports them clean.
	{name: "slopless", binary: "slopless", args: []string{"--format", "json", "--no-cache", "--min-severity", "error", "**/*"}, judgeRun: judgeSlopless},
	{name: "def0", binary: "def0", args: []string{"scan", "--format", "sarif", "."}},
}

// toolRun is a finished checker run, for the judges that read a report.
type toolRun struct {
	dir            string
	exitCode       int
	stdout, stderr string
	// config is the configuration file the tool was told to read, and
	// configNote what the gate says about it.
	config, configNote string
}

// runForReport runs cmd with stdout and stderr in files of their own. A Node
// program that ends on an error drops what a pipe has not taken yet, and that is
// the line that says what went wrong. scratchEnv is described in gateToolSpec.
func runForReport(cmd *exec.Cmd, scratchEnv string, env ...string) (run toolRun, err error) {
	scratch, err := os.MkdirTemp("", "fab-gate-*")
	if err != nil {
		return run, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if scratchEnv != "" {
		env = append(env, scratchEnv+"="+filepath.Join(scratch, "state"))
	}
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	outPath, errPath := filepath.Join(scratch, "stdout"), filepath.Join(scratch, "stderr")
	stdout, err := os.Create(outPath)
	if err != nil {
		return run, err
	}
	defer func() { _ = stdout.Close() }()
	stderr, err := os.Create(errPath)
	if err != nil {
		return run, err
	}
	defer func() { _ = stderr.Close() }()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	run = toolRun{dir: cmd.Dir}
	runErr := cmd.Run()
	if runErr != nil {
		run.exitCode = 1
		if ee, ok := runErr.(*exec.ExitError); ok {
			run.exitCode = ee.ExitCode()
		}
	}

	out, err := os.ReadFile(outPath)
	if err != nil {
		return run, err
	}
	errOut, err := os.ReadFile(errPath)
	if err != nil {
		return run, err
	}
	run.stdout, run.stderr = string(out), string(errOut)
	if run.stdout == "" && run.stderr == "" && runErr != nil {
		run.stderr = runErr.Error()
	}
	return run, nil
}

// judgeL0Git reads the report: lgit exits 0 whatever it finds. Findings of
// severity error fail the gate, the others are counted. A report that cannot be
// read is a failure too, because this check is one that blocks.
func judgeL0Git(_ context.Context, run toolRun) (status, detail string) {
	var rep struct {
		GatesRun     []string `json:"gates_run"`
		GatesIgnored []string `json:"gates_ignored"`
		ConfigError  string   `json:"config_error"`
		ConfigFile   string   `json:"config_file"`
		Findings     []struct {
			GateID   string `json:"gate_id"`
			Severity string `json:"severity"`
			FilePath string `json:"file_path"`
		} `json:"findings"`
	}
	if err := json.Unmarshal([]byte(run.stdout), &rep); run.exitCode != 0 || err != nil {
		return "fail", "no readable report: " + errorLine(run)
	}
	if run.config != "" && rep.ConfigFile != run.config {
		return "fail", "could not judge with the " + l0gitConfigFile + " of the main branch: this lgit does not read LGIT_CONFIG (l0-git 0.4.3 or later does)"
	}
	defer func() {
		if run.configNote != "" {
			detail += "; " + run.configNote
		}
	}()
	if len(rep.GatesRun) == 0 {
		if len(rep.GatesIgnored) > 0 {
			return "skipped", "the repository configuration turns every check off"
		}
		return "fail", "no readable report: it does not say which checks ran"
	}
	count := map[string]int{}
	first := ""
	for _, f := range rep.Findings {
		count[f.Severity]++
		if f.Severity == "error" && first == "" {
			first = strings.TrimSpace(f.GateID + " " + f.FilePath)
		}
	}
	detail = fmt.Sprintf("%s, %s, %d info (%s)", counted(count["error"], "error"),
		counted(count["warning"], "warning"), count["info"], counted(len(rep.GatesRun), "check"))
	switch {
	case count["error"] > 0:
		return "fail", detail + ": " + first
	case rep.ConfigError != "":
		return "warn", detail + "; configuration ignored: " + firstLine(rep.ConfigError)
	}
	return "pass", detail
}

// sloplessRules matches a kind of file that at least one rule covers, in the
// line "Checked 12 files of 40 rules: .js 9 rules, .go nothing applies."
var sloplessRules = regexp.MustCompile(`\b[1-9][0-9]* rules?[,.]`)

// judgeSlopless never fails the gate: its findings are advice. It is also the
// one that says when nothing was read, since slopless itself exits 0 then.
func judgeSlopless(ctx context.Context, run toolRun) (status, detail string) {
	coverage := lineWith(run.stderr, "Checked ")
	if run.exitCode > 1 || (run.exitCode != 0 && coverage == "") {
		return "skipped", "could not check: " + errorLine(run)
	}
	if !sloplessRules.MatchString(coverage) {
		return "skipped", "no file here is covered by its rules"
	}
	var findings []struct {
		RuleID   string `json:"ruleId"`
		Severity string `json:"severity"`
		File     string `json:"file"`
		Line     int    `json:"line"`
	}
	if err := json.Unmarshal([]byte(run.stdout), &findings); err != nil {
		return "skipped", "could not check: no readable report"
	}
	tracked := trackedFiles(ctx, run.dir)
	errs, first := 0, ""
	for _, f := range findings {
		if f.Severity != "error" || (tracked != nil && !tracked[f.File]) {
			continue
		}
		if errs++; errs == 1 {
			first = fmt.Sprintf("%s %s:%d", f.RuleID, f.File, f.Line)
		}
	}
	if errs > 0 {
		return "warn", fmt.Sprintf("%s, advice only: %s", counted(errs, "error"), first)
	}
	files, _, _ := strings.Cut(strings.TrimPrefix(coverage, "Checked "), " of ")
	return "pass", "0 errors in " + files
}

// trackedFiles is the set of files that git tracks in dir, nil when dir is not
// in a work tree. The gate judges what the repository ships, not a local build.
func trackedFiles(ctx context.Context, dir string) map[string]bool {
	out, err := git.Run(ctx, dir, nil, nil, "ls-files", "-z")
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for f := range strings.SplitSeq(out, "\x00") {
		if f != "" {
			set[f] = true
		}
	}
	return set
}

var errorMessage = regexp.MustCompile(`(?mi)^(?:[a-z]*error): .*$`)

// errorLine is the line that says what went wrong. A crash of a Node program
// prints the source line first, and in a bundle that is the whole program.
func errorLine(run toolRun) string {
	line := errorMessage.FindString(run.stderr)
	if line == "" {
		line = firstLine(run.stderr)
	}
	if line == "" {
		line = fmt.Sprintf("exit %d", run.exitCode)
	}
	if r := []rune(line); len(r) > 160 {
		line = string(r[:160]) + "..."
	}
	return strings.TrimSpace(line)
}

func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// Counted is counted for the commands that print a gate report.
func Counted(n int, noun string) string { return counted(n, noun) }
