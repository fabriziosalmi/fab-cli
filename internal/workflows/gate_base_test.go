package workflows

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
)

// fakeDef0 reports every line that says BAD, as the real one does: exit 1 and a
// SARIF report. ERR makes it unable to judge, CRASH makes it die, NOTE is a
// finding that does not block.
const fakeDef0 = `#!/bin/sh
[ "$2" = --help ] && exit 0
[ "$*" = "scan --format sarif ." ] || { echo "error: unexpected arguments: $*" >&2; exit 2; }
grep -rqs CRASH --include='*.txt' . && { echo "panic: boom" >&2; exit 101; }
res=$(grep -rn 'BAD\|NOTE' --include='*.txt' . | sort -t: -k1,1 -k2,2n | awk -F: '{ l = /NOTE/ ? "note" : "warning"; gsub(/ /, "%20", $1)
 printf "%s{\"ruleId\":\"R1\",\"level\":\"%s\",\"message\":{\"text\":\"bad line\"},\"locations\":[{\"physicalLocation\":{\"artifactLocation\":{\"uri\":\"%s\"},\"region\":{\"startLine\":%s}}}]}", (NR>1?",":""), l, $1, $2 }')
err= code=0
[ -n "$res" ] && code=1
grep -rqs ERR --include='*.txt' . && { code=3; err='{"level":"error","message":{"text":"Unparseable: a.txt"}}'; }
echo "{\"version\":\"2.1.0\",\"runs\":[{\"invocations\":[{\"toolExecutionNotifications\":[$err]}],\"results\":[$res]}]}"
exit $code
`

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	args = append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// pushedRepo has one commit, which origin has as its main branch.
func pushedRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	writeFiles(t, dir, files)
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	return dir
}

func gateWith(t *testing.T, opts GateOptions, tool, script string) (*GateReport, GateCheckResult) {
	t.Helper()
	bin, tmp := t.TempDir(), t.TempDir()
	writeFakeBin(t, bin, tool, script)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("TMPDIR", tmp)
	opts.BinDir, opts.ConfigDir = bin, t.TempDir()
	rep, err := RunGate(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(tmp); len(left) > 0 {
		t.Fatalf("the gate left %s behind", left[0].Name())
	}
	for _, c := range rep.Checks {
		if c.Status != "skipped" && c.Tool != "git-infra" {
			return rep, c
		}
	}
	t.Fatalf("no check ran: %+v", rep.Checks)
	return nil, GateCheckResult{}
}

func TestGateBlocksOnlyWhatIsNew(t *testing.T) {
	const old = "one\nBAD old\ntwo\n"
	cases := []struct {
		name           string
		base, now      map[string]string
		commit         bool
		all            bool
		status, detail string
	}{
		{"an old finding does not block", map[string]string{"a.txt": old}, nil, true, false, "warn", "nothing new, 1 old finding"},
		{"it stays old when it moves", map[string]string{"a.txt": old}, map[string]string{"a.txt": "zero\nzero\n" + old}, true, false, "warn", "nothing new, 1 old finding"},
		{"a new one blocks", map[string]string{"a.txt": old}, map[string]string{"b.txt": "BAD new\n"}, true, false, "fail", "1 new finding, 1 old: R1 b.txt:1"},
		{"before it is committed too", map[string]string{"a.txt": old}, map[string]string{"b.txt": "BAD new\n"}, false, false, "fail", "1 new finding, 1 old: R1 b.txt:1"},
		{"fixing one does not pay for another", map[string]string{"a.txt": old}, map[string]string{"a.txt": "one\ntwo\nBAD other\n"}, true, false, "fail", "1 new finding, 0 old: R1 a.txt:3"},
		{"a copy of an old line is new", map[string]string{"a.txt": old}, map[string]string{"a.txt": old + "BAD old\n"}, true, false, "fail", "1 new finding, 1 old: R1 a.txt:4"},
		{"an edited line is new", map[string]string{"a.txt": old}, map[string]string{"a.txt": "one\nBAD old, edited\n"}, true, false, "fail", "1 new finding, 0 old"},
		{"--all counts the old ones", map[string]string{"a.txt": old}, nil, true, true, "fail", "1 finding: R1 a.txt:2"},
		{"a base that cannot be judged excuses nothing", map[string]string{"a.txt": old, "c.txt": "CRASH\n"}, map[string]string{"c.txt": "\n"}, true, false, "fail", "1 finding (not compared with the base: no report there: panic: boom): R1 a.txt:2"},
		{"not being able to judge blocks, old or not", map[string]string{"a.txt": "ERR\n"}, nil, true, false, "fail", "could not judge: Unparseable: a.txt"},
		{"a failure without a finding blocks", map[string]string{"a.txt": "NOTE\n"}, nil, true, false, "fail", "no finding that says why"},
		{"a tool that dies blocks", map[string]string{"a.txt": old}, map[string]string{"c.txt": "CRASH\n"}, true, false, "fail", "panic: boom"},
		{"a file that archives leave out is in the base", map[string]string{"a.txt": old, ".gitattributes": "a.txt export-ignore\n"}, nil, true, false, "warn", "nothing new, 1 old finding"},
		{"a name with a space is read", map[string]string{"a b.txt": old}, map[string]string{"a b.txt": "BAD other\n"}, true, false, "fail", "1 new finding, 0 old: R1 a b.txt:1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := pushedRepo(t, tc.base)
			base := gitIn(t, dir, "rev-parse", "HEAD")
			writeFiles(t, dir, tc.now)
			if tc.commit {
				gitIn(t, dir, "add", "-A")
				gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
			}
			before := gitIn(t, dir, "status", "--porcelain")
			rep, got := gateWith(t, GateOptions{Dir: dir, All: tc.all}, "def0", fakeDef0)
			if got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("got %s %q, want %s %q", got.Status, got.Detail, tc.status, tc.detail)
			}
			if rep.Passed != (tc.status != "fail") {
				t.Fatalf("passed=%v with a check that is %s", rep.Passed, got.Status)
			}
			if tc.all != (rep.Base == "") || (!tc.all && rep.Base != base) {
				t.Fatalf("base is %q, want %q", rep.Base, base)
			}
			if after := gitIn(t, dir, "status", "--porcelain"); after != before {
				t.Fatalf("the work tree changed from %q to %q", before, after)
			}
		})
	}
}

func TestGateListsWhatToFix(t *testing.T) {
	dir := pushedRepo(t, map[string]string{"a.txt": "BAD old\n"})
	writeFiles(t, dir, map[string]string{"b.txt": strings.Repeat("BAD new\n", 25)})
	_, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
	if !strings.HasPrefix(got.Detail, "25 new findings, 1 old") || len(got.Findings) != maxFindings || got.Findings[1] != "R1 b.txt:2: bad line" {
		t.Fatalf("got %q with %d findings: %v", got.Detail, len(got.Findings), got.Findings)
	}
}

func TestGateBase(t *testing.T) {
	ctx := context.Background()
	t.Run("only what was pushed is old", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "BAD\n"})
		gitIn(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
		rep, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
		if got.Status != "fail" || rep.Base != "" || !strings.Contains(rep.BaseNote, "no main branch of origin") {
			t.Fatalf("got %s, base %q, note %q", got.Status, rep.Base, rep.BaseNote)
		}
	})
	t.Run("it is where the branch started", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "BAD\n"})
		start := gitIn(t, dir, "rev-parse", "HEAD")
		gitIn(t, dir, "switch", "-q", "-c", "work")
		gitIn(t, dir, "switch", "-q", "main")
		writeFiles(t, dir, map[string]string{"a.txt": "fixed\n"})
		gitIn(t, dir, "commit", "-qam", "fixed on main")
		gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		gitIn(t, dir, "switch", "-q", "work")
		if rep, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0); got.Status != "warn" || rep.Base != start {
			t.Fatalf("got %s %q with base %s, want %s", got.Status, got.Detail, rep.Base, start)
		}
	})
	t.Run("a directory below the top judges the whole repository", func(t *testing.T) {
		dir := pushedRepo(t, nil)
		sub := filepath.Join(dir, "sub")
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, sub, map[string]string{"clean.txt": "ok\n"})
		writeFiles(t, dir, map[string]string{"a.txt": "BAD\n"})
		gitIn(t, dir, "add", "-A")
		gitIn(t, dir, "commit", "-qm", "sub")
		rep, got := gateWith(t, GateOptions{Dir: sub}, "def0", fakeDef0)
		if got.Status != "fail" || !strings.Contains(got.Detail, "R1 a.txt:1") || rep.Dir != realPath(dir) {
			t.Fatalf("got %s %q for %s", got.Status, got.Detail, rep.Dir)
		}
		if _, got := gateWith(t, GateOptions{Dir: sub, Base: "HEAD"}, "def0", fakeDef0); got.Status != "warn" {
			t.Fatalf("got %s %q", got.Status, got.Detail)
		}
	})
	t.Run("a revision that is not there is an error", func(t *testing.T) {
		if _, err := RunGate(ctx, GateOptions{Dir: pushedRepo(t, nil), Base: "nope", BinDir: t.TempDir(), ConfigDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), `no commit "nope"`) {
			t.Fatalf("got %v", err)
		}
	})
}

// The real def0, where it is installed, says the same of a file that the tree
// already had: the fake above is only as good as what it copies.
func TestGateComparesTheRealDef0(t *testing.T) {
	bin := installer.DefaultBinDir()
	spec := gateSpec(t, "def0")
	if _, err := installer.LookBinary(bin, spec.binary); err != nil {
		t.Skip("def0 is not installed")
	}
	const server = `{"mcpServers":{"x":{"command":"x"}}}`
	dir := pushedRepo(t, map[string]string{".mcp.json": server})
	for _, want := range []struct{ status, detail string }{{"warn", "nothing new, "}, {"fail", "1 new finding, "}} {
		base, err := findBase(context.Background(), dir, "")
		if err != nil {
			t.Fatal(err)
		}
		got := runGateTool(context.Background(), bin, dir, false, false, spec, base)
		base.remove()
		if got.Status != want.status || !strings.HasPrefix(got.Detail, want.detail) {
			t.Fatalf("got %s %q, want %s %q", got.Status, got.Detail, want.status, want.detail)
		}
		if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err == nil {
			writeFiles(t, filepath.Join(dir, "sub"), map[string]string{".mcp.json": server})
			gitIn(t, dir, "add", "-A")
		}
	}
}

func TestGateNeverExcusesASecret(t *testing.T) {
	dir := pushedRepo(t, map[string]string{"report": `{"gates_run":["a"],"findings":[{"gate_id":"secrets_scan","severity":"error","file_path":"key.pem:1"}]}`})
	if rep, got := gateWith(t, GateOptions{Dir: dir}, "lgit", fakeLgit); got.Status != "fail" || rep.Passed || rep.Base == "" {
		t.Fatalf("an old secret must block: %s %q passed=%v base=%q", got.Status, got.Detail, rep.Passed, rep.Base)
	}
}

// A tool that was asked for a report has not said anything until it gives one.
func TestAToolAskedForAReportHasToGiveIt(t *testing.T) {
	clean := `{"version":"2.1.0","runs":[{"results":[]}]}`
	for out, want := range map[string]string{"": "fail", "scanning...\n" + clean: "fail", `{"ok":true}`: "fail", clean: "pass"} {
		res := GateCheckResult{Status: "pass"}
		judgeRun(context.Background(), &res, gateToolSpec{name: "x", args: []string{"scan", "--format", "sarif"}}, toolRun{stdout: out, dir: t.TempDir()}, nil, nil)
		if res.Status != want {
			t.Errorf("%q: %s %q, want %s", out, res.Status, res.Detail, want)
		}
	}
}

// The same word in the name of a file, or a count called "runs", is no report.
func TestAToolThatIsNotAboutSARIFIsJudgedByItsExitCode(t *testing.T) {
	for _, c := range []struct {
		out  string
		args []string
		want string
	}{
		{"All checks passed!", []string{"--sarif-output", "out.sarif", "."}, "pass"},
		{"All checks passed!", []string{"--exclude", "*.sarif"}, "pass"},
		{`{"runs":12,"failures":0}`, []string{"check"}, "pass"},
		{`{"runs":12,"version":"2.1.0"}`, []string{"check"}, "fail"},
		{`{"runs":null}`, []string{"check"}, "fail"},
		{"All checks passed!", []string{"--format=SARIF"}, "fail"},
		{"All checks passed!", []string{"--sarif"}, "fail"},
	} {
		res := GateCheckResult{Status: "pass"}
		judgeRun(context.Background(), &res, gateToolSpec{name: "x", args: c.args}, toolRun{stdout: c.out, dir: t.TempDir()}, nil, nil)
		if res.Status != c.want {
			t.Errorf("%q %q: %s %q, want %s", c.args, c.out, res.Status, res.Detail, c.want)
		}
	}
}

// A tool that exits 0 is believed only as far as its report agrees.
func TestAReportThatDoesNotSayOkIsNotAPass(t *testing.T) {
	sarif := func(tool, result string) string {
		return `{"version":"2.1.0","runs":[{"tool":` + tool + `,"results":[` + result + `]}]}`
	}
	const (
		plain   = `{"driver":{"name":"x"}}`
		strict  = `{"driver":{"rules":[{"id":"A"},{"id":"R","defaultConfiguration":{"level":"error"}}]}}`
		plugged = `{"driver":{"rules":[{"id":"A"}]},"extensions":[{"rules":[{"id":"R","defaultConfiguration":{"level":"error"}}]}]}`
		quiet   = `{"driver":{"rules":[{"id":"R","defaultConfiguration":{"level":"note"}}]}}`
	)
	bom := string(rune(0xFEFF))
	for _, tc := range []struct{ name, out, status, detail string }{
		{"no finding", sarif(plain, ""), "pass", "no finding that blocks"},
		{"the rule says error", sarif(strict, `{"ruleId":"R"}`), "fail", "1 finding: R"},
		{"by index", sarif(strict, `{"ruleIndex":1}`), "fail", "1 finding"},
		{"by reference in a plugin", sarif(plugged, `{"rule":{"index":0,"toolComponent":{"index":0}}}`), "fail", "1 finding"},
		{"by id in a plugin", sarif(plugged, `{"ruleId":"R"}`), "fail", "1 finding: R"},
		{"by the start of the id", sarif(strict, `{"ruleId":"R/sub/1"}`), "fail", "1 finding: R/sub/1"},
		{"the result has the last word", sarif(strict, `{"ruleId":"R","level":"note"}`), "pass", "no finding that blocks"},
		{"the rule says note", sarif(quiet, `{"ruleId":"R"}`), "pass", "no finding that blocks"},
		{"a result that passed", sarif(strict, `{"ruleId":"R","kind":"pass"}`), "pass", "no finding that blocks"},
		{"a level nobody knows", sarif(plain, `{"ruleId":"R","level":"critical"}`), "fail", "1 finding: R"},
		{"with a byte order mark", bom + sarif(strict, `{"ruleId":"R"}`), "fail", "1 finding: R"},
		{"with a line after it", sarif(strict, `{"ruleId":"R"}`) + "\nDone.", "fail", "1 finding: R"},
		{"cut short", sarif(strict, `{"ruleId":"R"}`)[:60], "fail", "could not judge: its report is not whole"},
		{"cut at the first byte", "{", "fail", "could not judge: its report is not whole"},
		{"another shape", `{"version":"2.1.0","runs":[{"results":"none"}]}`, "fail", "could not judge: fab cannot read its report"},
		{"no run", `{"version":"2.1.0","runs":[]}`, "fail", "could not judge: its report has no run in it"},
		{"a version that is a number", `{"version":2.1,"runs":[{"results":[{"level":"error"}]}]}`, "fail", "could not judge: fab cannot read its report"},
		{"no version", `{"runs":[{"results":[{"level":"error"}]}]}`, "fail", "could not judge: fab cannot read its report: SARIF version"},
		{"null for the runs", `{"version":"2.1.0","runs":null}`, "fail", "could not judge: its report has no run in it"},
		{"a schema and no runs", `{"$schema":"https://json.schemastore.org/sarif-2.1.0.json","version":"2.1.0"}`, "fail", "could not judge: its report has no run in it"},
		{"the version of the tool", `{"version":"2.1.0","ok":true}`, "pass", `{"version":"2.1.0"`},
		{"null for a run", `{"version":"2.1.0","runs":[null]}`, "fail", "could not judge: its report has a run without results"},
		{"null for the results", `{"version":"2.1.0","runs":[{"results":null}]}`, "fail", "could not judge: its report has a run without results"},
		{"another JSON", `{"version":2,"ok":true}`, "pass", `{"version":2`},
		{"text that opens with a bracket", "[info] all good", "pass", "[info] all good"},
		{"text in braces", "{checked} 3 files", "pass", "{checked} 3 files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := GateCheckResult{Status: "pass"}
			again := func(string) (toolRun, error) { return toolRun{}, nil }
			judgeRun(context.Background(), &res, gateToolSpec{name: "x"}, toolRun{stdout: tc.out, dir: t.TempDir()}, nil, again)
			if res.Status != tc.status || !strings.HasPrefix(res.Detail, tc.detail) {
				t.Fatalf("got %s %q, want %s %q", res.Status, res.Detail, tc.status, tc.detail)
			}
		})
	}
}

// fakeLinkTool reports every symbolic link of the tree as a finding without a
// line, as def0 does with D0-IDE-008 and D0-AI-003.
const fakeLinkTool = `#!/bin/sh
[ "$2" = --help ] && exit 0
res=$(find . -type l | sort | awk '{ sub(/^\.\//, ""); printf "%s{\"ruleId\":\"L1\",\"level\":\"warning\",\"message\":{\"text\":\"a link\"},\"locations\":[{\"physicalLocation\":{\"artifactLocation\":{\"uri\":\"%s\"}}}]}", (NR>1?",":""), $0 }')
code=0
[ -n "$res" ] && code=1
echo "{\"version\":\"2.1.0\",\"runs\":[{\"results\":[$res]}]}"
exit $code
`

func linkIn(t *testing.T, dir, name, target string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestGateJudgesALinkByWhereItPoints(t *testing.T) {
	cases := []struct {
		name           string
		files          map[string]string
		link, target   string
		now            map[string]string
		retarget       string
		status, detail string
	}{
		{"a link to a directory stays old", map[string]string{"AGENTS.md": "one\n"}, ".claude", ".agents", map[string]string{"b.txt": "new\n"}, "", "warn", "nothing new, 1 old finding"},
		{"a link to a file stays old when the file changes", map[string]string{"AGENTS.md": "one\n"}, "CLAUDE.md", "AGENTS.md", map[string]string{"AGENTS.md": "two\n"}, "", "warn", "nothing new, 1 old finding"},
		{"a link that points elsewhere is new", map[string]string{"AGENTS.md": "one\n", "OTHER.md": "other\n"}, "CLAUDE.md", "AGENTS.md", nil, "OTHER.md", "fail", "1 new finding, 0 old: L1 CLAUDE.md"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gitIn(t, dir, "init", "-q", "-b", "main")
			if err := os.Mkdir(filepath.Join(dir, ".agents"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFiles(t, filepath.Join(dir, ".agents"), map[string]string{"x.md": "x\n"})
			writeFiles(t, dir, tc.files)
			linkIn(t, dir, tc.link, tc.target)
			gitIn(t, dir, "add", "-A")
			gitIn(t, dir, "commit", "-q", "-m", "base")
			gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			writeFiles(t, dir, tc.now)
			if tc.retarget != "" {
				linkIn(t, dir, tc.link, tc.retarget)
			}
			gitIn(t, dir, "add", "-A")
			gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
			_, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeLinkTool)
			if got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("got %s %q, want %s %q", got.Status, got.Detail, tc.status, tc.detail)
			}
		})
	}
}
