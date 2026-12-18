package workflows

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/fabriziosalmi/fab-cli/internal/git"
)

// maxFindings caps the findings listed for one check. The detail has the count.
const maxFindings = 20

// gateBase is the commit a gate compares with: what it already held does not
// block. It is written to a scratch directory when a check first asks for it.
type gateBase struct {
	commit string
	dir    string // the top of the work tree
	// accepted are the acceptances of the base in force, nil without any.
	accepted *acceptSet

	// The .l0git.json of the base, written for lgit by l0gitConfig.
	l0gitOnce    sync.Once
	l0gitDir     string
	l0gitPath    string
	l0gitDiffers bool
	l0gitErr     error

	once    sync.Once
	scratch string
	err     error
}

// findBase returns where the work on dir started: the merge base of HEAD with
// rev, or with the main branch as origin last had it. Only what was pushed there
// is accepted as old, so a repository that never pushed has no base.
func findBase(ctx context.Context, dir, rev string) (*gateBase, error) {
	revs := []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"}
	if rev != "" {
		revs = []string{rev}
	}
	if _, err := git.Run(ctx, dir, nil, nil, "rev-parse", "--show-toplevel"); err != nil {
		return nil, err
	}
	for _, r := range revs {
		commit, err := git.Run(ctx, dir, nil, nil, "rev-parse", "-q", "--verify", "--end-of-options", r+"^{commit}")
		if err != nil {
			continue
		}
		base, err := git.Run(ctx, dir, nil, nil, "merge-base", "HEAD", strings.TrimSpace(commit))
		if err != nil {
			return nil, fmt.Errorf("no common commit with %s", strings.TrimPrefix(r, "refs/remotes/"))
		}
		return &gateBase{commit: strings.TrimSpace(base), dir: dir}, nil
	}
	if rev != "" {
		return nil, fmt.Errorf("no commit %q", rev)
	}
	return nil, errors.New("no main branch of origin here")
}

// checkout returns the directory with the files of the base. It goes through an
// index of its own: neither the repository nor its work tree is touched.
func (b *gateBase) checkout(ctx context.Context) (string, error) {
	b.once.Do(func() {
		if b.scratch, b.err = os.MkdirTemp("", "fab-gate-base-*"); b.err != nil {
			return
		}
		env := []string{"GIT_INDEX_FILE=" + filepath.Join(b.scratch, "index"), "GIT_LFS_SKIP_SMUDGE=1"}
		if _, b.err = git.Run(ctx, b.dir, env, nil, "read-tree", b.commit); b.err != nil {
			return
		}
		_, b.err = git.Run(ctx, b.dir, env, nil, "checkout-index", "-a", "--prefix="+filepath.Join(b.scratch, "tree")+"/")
	})
	if b.err != nil {
		return "", b.err
	}
	return filepath.Join(b.scratch, "tree"), nil
}

func (b *gateBase) remove() {
	if b != nil && b.l0gitDir != "" {
		_ = os.RemoveAll(b.l0gitDir)
	}
	if b != nil && b.scratch != "" {
		_ = os.RemoveAll(b.scratch)
	}
}

// finding is one result of a SARIF report that blocks: level error or warning.
type finding struct {
	rule, file, message string
	level               string
	line                int
	text                string // the line itself, as the file has it
	unread              bool   // fab could not read what the finding is about
}

func (f finding) String() string {
	where := f.file
	if f.line > 0 {
		where = fmt.Sprintf("%s:%d", f.file, f.line)
	}
	return strings.TrimSpace(f.rule + " " + where)
}

// identity is what stays the same when the lines above a finding change. A
// finding on a line that was edited is a new one. Without a line the finding is
// about the whole file, and then text stands for its content.
func (f finding) identity() string {
	if f.line > 0 {
		return f.rule + "\x00" + f.file + "\x00" + f.text
	}
	return f.rule + "\x00" + f.file + "\x00" + f.text + "\x00" + f.message
}

type sarifNotification struct {
	Level   string `json:"level"`
	Message struct {
		Text string `json:"text"`
	} `json:"message"`
}

type sarifRule struct {
	ID            string `json:"id"`
	Configuration struct {
		Level string `json:"level"`
	} `json:"defaultConfiguration"`
}

type sarifComponent struct {
	Rules []sarifRule `json:"rules"`
}

type sarifTool struct {
	Driver     sarifComponent   `json:"driver"`
	Extensions []sarifComponent `json:"extensions"`
}

// sarifRuleRef is how a result names its rule: the id alone, the index alone, or
// both. Without a component the index is one of the driver.
type sarifRuleRef struct {
	ID        string `json:"id"`
	Index     *int   `json:"index"`
	Component struct {
		Index *int `json:"index"`
	} `json:"toolComponent"`
}

// level is the one that a rule gives to a result that has none: "warning" unless
// the rule says otherwise (SARIF 2.1.0, 3.27.10). Of two rules with one id the
// more severe counts.
func (t sarifTool) level(ref sarifRuleRef) string {
	if ref.ID == "" {
		rules := t.Driver.Rules
		if c := ref.Component.Index; c != nil && *c >= 0 && *c < len(t.Extensions) {
			rules = t.Extensions[*c].Rules
		}
		if i := ref.Index; i != nil && *i >= 0 && *i < len(rules) && rules[*i].Configuration.Level != "" {
			return rules[*i].Configuration.Level
		}
		return "warning"
	}
	// The id of a result may go on after the one of its rule: CA1000/1.
	for id := ref.ID; ; {
		level, known := "", false
		for _, c := range append([]sarifComponent{t.Driver}, t.Extensions...) {
			for _, r := range c.Rules {
				if r.ID != id {
					continue
				}
				l := r.Configuration.Level
				if l == "" {
					l = "warning"
				}
				if known = true; slices.Index(sarifLevels, l) >= slices.Index(sarifLevels, level) {
					level = l
				}
			}
		}
		if known {
			return level
		}
		cut := strings.LastIndexByte(id, '/')
		if cut < 0 {
			return "warning"
		}
		id = id[:cut]
	}
}

var sarifLevels = []string{"none", "note", "warning", "error"}

type sarifReport struct {
	Version string `json:"version"`
	Runs    []struct {
		Tool        sarifTool `json:"tool"`
		Invocations []struct {
			Successful    *bool               `json:"executionSuccessful"`
			Notifications []sarifNotification `json:"toolExecutionNotifications"`
			Configuration []sarifNotification `json:"toolConfigurationNotifications"`
		} `json:"invocations"`
		Results []struct {
			RuleID    string       `json:"ruleId"`
			RuleIndex *int         `json:"ruleIndex"`
			Rule      sarifRuleRef `json:"rule"`
			Kind      string       `json:"kind"`
			Level     string       `json:"level"`
			Message   struct {
				Text string `json:"text"`
			} `json:"message"`
			Locations []struct {
				Physical struct {
					Artifact struct {
						URI string `json:"uri"`
					} `json:"artifactLocation"`
					Region struct {
						StartLine int `json:"startLine"`
					} `json:"region"`
				} `json:"physicalLocation"`
			} `json:"locations"`
		} `json:"results"`
	} `json:"runs"`
}

// jsonReport returns the JSON value that stdout starts with, without the byte
// order mark that some tools write first. An output that opens as a JSON object
// and does not hold a whole one is an error: it is a report that was cut short.
func jsonReport(stdout string) (json.RawMessage, error) {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(stdout), string(rune(0xFEFF))))
	inner, object := strings.CutPrefix(s, "{")
	if inner = strings.TrimSpace(inner); !object || inner != "" && inner[0] != '"' && inner[0] != '}' {
		return nil, nil
	}
	var raw json.RawMessage
	if err := json.NewDecoder(strings.NewReader(s)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("its report is not whole: %w", err)
	}
	return raw, nil
}

// asksForSARIF says whether the arguments ask for a report on stdout: "--format
// sarif", "--format=sarif", "--sarif". The name of a file is something else.
func asksForSARIF(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		a = strings.ToLower(a)
		return a == "sarif" || a == "--sarif" || strings.HasSuffix(a, "=sarif")
	})
}

// readSARIF returns the blocking findings of a run and the errors that kept the
// tool from judging. ok is false when stdout is not a SARIF report.
func readSARIF(run toolRun) (found []finding, toolErrors []string, ok bool) {
	raw, err := jsonReport(run.stdout)
	if err != nil {
		return nil, []string{err.Error()}, true
	}
	// A list of runs or the schema make it a report, and then it has to be one that
	// fab can read. {"runs": 12} is the count of another tool.
	var head map[string]json.RawMessage
	if raw == nil || json.Unmarshal(raw, &head) != nil {
		return nil, nil, false
	}
	runs := string(head["runs"])
	isList := strings.HasPrefix(runs, "[") || runs == "null"
	if !isList && (runs == "" || head["version"] == nil) && !bytes.Contains(head["$schema"], []byte("sarif")) {
		return nil, nil, false
	}
	var rep sarifReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, []string{"fab cannot read its report: " + err.Error()}, true
	}
	if !strings.HasPrefix(rep.Version, "2.") {
		return nil, []string{fmt.Sprintf("fab cannot read its report: SARIF version %q", rep.Version)}, true
	}
	if len(rep.Runs) == 0 {
		return nil, []string{"its report has no run in it"}, true
	}
	files := map[string]*string{}
	for _, r := range rep.Runs {
		if r.Results == nil { // not "none found": SARIF says that the tool did not look
			toolErrors = append(toolErrors, "its report has a run without results")
		}
		for _, inv := range r.Invocations {
			before := len(toolErrors)
			for _, n := range append(inv.Notifications, inv.Configuration...) {
				if n.Level == "error" {
					toolErrors = append(toolErrors, n.Message.Text)
				}
			}
			if inv.Successful != nil && !*inv.Successful && len(toolErrors) == before {
				toolErrors = append(toolErrors, "its report says that the run did not succeed")
			}
		}
		for _, res := range r.Results {
			ref := res.Rule
			if ref.ID == "" {
				ref.ID = res.RuleID
			}
			if ref.Index == nil {
				ref.Index = res.RuleIndex
			}
			level := res.Level
			switch {
			case level != "":
			case res.Kind != "" && res.Kind != "fail":
				level = "none"
			default:
				level = r.Tool.level(ref)
			}
			if level == "none" || level == "note" {
				continue
			}
			f := finding{rule: ref.ID, message: res.Message.Text, level: level}
			if len(res.Locations) > 0 {
				f.file = res.Locations[0].Physical.Artifact.URI
				if name, err := url.PathUnescape(f.file); err == nil {
					f.file = name
				}
				f.file = strings.TrimPrefix(f.file, "./")
				f.line = res.Locations[0].Physical.Region.StartLine
				f.text, f.unread = textOf(run.dir, f.file, f.line, files)
			}
			found = append(found, f)
		}
	}
	return found, toolErrors, true
}

// textOf returns what a finding is about: a line of a file in dir without the
// space around it, or the digest of the file when the finding has no line. unread
// is true when it is not there to read. A finding that names no file, or the
// directory itself, is about the repository.
//
// Without a line, a symbolic link is about where it points, not about what is
// there: the target may be a directory, which has no content to read, and a file
// that it points to is judged under its own name.
func textOf(dir, name string, line int, files map[string]*string) (text string, unread bool) {
	if name == "" || name == "." {
		return "", line > 0
	}
	if line < 0 || !filepath.IsLocal(name) {
		return "", true
	}
	if line == 0 {
		path := filepath.Join(dir, name)
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return "", true
			}
			return "-> " + target, false
		}
	}
	content, seen := files[name]
	if !seen {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			s := string(raw)
			content = &s
		}
		files[name] = content
	}
	if content == nil {
		return "", true
	}
	if line == 0 {
		sum := sha256.Sum256([]byte(*content))
		return hex.EncodeToString(sum[:]), false
	}
	lines := strings.Split(*content, "\n")
	if line > len(lines) {
		return "", true
	}
	return strings.TrimSpace(lines[line-1]), false
}

// newFindings returns the findings that old does not have. Two equal lines with
// the same finding are two findings. One that fab cannot compare is new.
func newFindings(now, old []finding) []finding {
	had := map[string]int{}
	for _, f := range old {
		had[f.identity()]++
	}
	var fresh []finding
	for _, f := range now {
		if !f.unread {
			had[f.identity()]--
		}
		if f.unread || had[f.identity()] < 0 {
			fresh = append(fresh, f)
		}
	}
	return fresh
}

// judgeFindings turns the report of a tool that failed into a verdict on what is
// new. Whatever it cannot compare counts as new. again runs the tool on another
// directory.
func judgeFindings(ctx context.Context, res *GateCheckResult, run toolRun, base *gateBase, again func(dir string) (toolRun, error)) {
	found, toolErrors, ok := readSARIF(run)
	if !ok {
		return
	}
	switch {
	case len(toolErrors) > 0:
		res.Detail = "could not judge: " + toolErrors[0]
		return
	case len(found) == 0:
		res.Detail = fmt.Sprintf("exit %d, and its report has no finding that says why", run.exitCode)
		return
	}
	// Acceptances count only where the base was compared: a base that cannot be
	// judged excuses nothing.
	fresh, note, accepted, compared := found, "", 0, false
	var ended map[int]string
	if base != nil {
		if before, err := findingsOfBase(ctx, base, again); err != nil {
			note = " (not compared with the base: " + err.Error() + ")"
		} else {
			compared = true
			fresh, accepted, ended = base.accepted.take(res.Tool, newFindings(found, before))
		}
	}
	old, tail := len(found)-len(fresh)-accepted, ""
	if accepted > 0 {
		tail = fmt.Sprintf(", %d accepted", accepted)
	}
	if len(fresh) == 0 {
		res.Status, res.Detail = "warn", "nothing new, "+counted(old, "old finding")+tail
		return
	}
	for i, f := range fresh[:min(maxFindings, len(fresh))] {
		line := f.String() + ": " + f.message
		if until, ok := ended[i]; ok {
			line += " (its acceptance ended on " + until + ")"
		}
		res.Findings = append(res.Findings, line)
		if compared && !f.unread {
			res.Accept = append(res.Accept, acceptanceFor(res.Tool, f))
		}
	}
	switch {
	case !compared:
		res.Detail = counted(len(fresh), "finding") + note
	default:
		res.Detail = fmt.Sprintf("%s, %d old%s", counted(len(fresh), "new finding"), old, tail)
	}
	res.Detail += ": " + fresh[0].String()
}

func findingsOfBase(ctx context.Context, base *gateBase, again func(dir string) (toolRun, error)) ([]finding, error) {
	dir, err := base.checkout(ctx)
	if err != nil {
		return nil, err
	}
	run, err := again(dir)
	if err != nil {
		return nil, err
	}
	found, toolErrors, ok := readSARIF(run)
	if !ok {
		return nil, errors.New("no report there: " + errorLine(run))
	}
	if len(toolErrors) > 0 {
		return nil, errors.New("could not judge it: " + toolErrors[0])
	}
	return found, nil
}
