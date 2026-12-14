package workflows

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const knownGitInfra = `#!/bin/sh
case "$2" in
old) echo '{"name":"old","status":0,"decommissioned":{"at":"2026-01-01T00:00:00Z"},"targets":[]}' ;;
demo) echo '{"name":"demo","status":1,"targets":[{"env":"local","test":"exit 1"}]}' ;;
easy) echo '{"name":"easy","status":1,"targets":[{"env":"local","test":"pwd > \"$OUT\""}]}' ;;
*) echo 'Repo not found.' >&2; exit 1 ;;
esac
`

// repoNamed is a git repository in a directory called name, with src below it.
func repoNamed(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(realPath(t.TempDir()), name)
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	writeFiles(t, dir, map[string]string{"src/a.txt": "a\n"})
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-qm", "a")
	return dir
}

func onlyGitInfra(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	writeFakeBin(t, bin, "git-infra", knownGitInfra)
	t.Setenv("PATH", "/usr/bin:/bin")
	return bin
}

func TestARetiredRepositoryIsRefusedFromAnywhereInIt(t *testing.T) {
	bin, dir := onlyGitInfra(t), repoNamed(t, "old")
	link := filepath.Join(t.TempDir(), "another-name")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(t.TempDir(), "old-fix")
	gitIn(t, dir, "worktree", "add", "-q", "-b", "fix", tree)
	for _, d := range []string{dir, filepath.Join(dir, "src"), link, filepath.Join(link, "src"), tree, filepath.Join(tree, "src")} {
		rep, err := RunGate(context.Background(), GateOptions{Dir: d, BinDir: bin, ConfigDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Passed || rep.Repo != "old" {
			t.Errorf("gate in %s: repo %q passed=%v", d, rep.Repo, rep.Passed)
		}
		if name, _, reason, err := RegisteredTests(context.Background(), d, false); err != nil || name != "old" {
			t.Errorf("registered tests in %s: %q %q %v", d, name, reason, err)
		}
	}
}

func TestARepositoryThatGitRefusesIsAnError(t *testing.T) {
	bin, dir := onlyGitInfra(t), repoNamed(t, "old")
	if err := os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep, err := RunGate(context.Background(), GateOptions{Dir: filepath.Join(dir, "src"), BinDir: bin, ConfigDir: t.TempDir()}); err == nil {
		t.Fatalf("want an error, got %+v", rep)
	}
}

func TestGateFailsWhenGitInfraCannotAnswer(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", "/usr/bin:/bin")
	for name, script := range map[string]string{
		"its database is locked":       `echo 'database is locked' >&2; exit 1`,
		"it dies in silence":           `exit 1`,
		"what it needs is not there":   `echo 'env: node: not found' >&2; exit 127`,
		"the answer comes with 'lost'": `echo 'Repo not found.' >&2; exit 70`,
	} {
		writeFakeBin(t, bin, "git-infra", "#!/bin/sh\n"+script+"\n")
		writeFakeBin(t, bin, "def0", "#!/bin/sh\necho fine\n")
		rep, err := RunGate(context.Background(), GateOptions{Repo: "x", Dir: t.TempDir(), BinDir: bin, ConfigDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Passed || rep.Checks[0].Status != "fail" || rep.Repo != "x" {
			t.Errorf("%s: repo %q passed=%v %+v", name, rep.Repo, rep.Passed, rep.Checks[0])
		}
		if name == "it dies in silence" && !strings.Contains(rep.Checks[0].Detail, "exit status 1") {
			t.Errorf("%s, and nobody says so: %q", name, rep.Checks[0].Detail)
		}
	}
}

func TestGateStopsOnARegistryItCannotRead(t *testing.T) {
	cfg := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg, "registry.json"), []byte(`{"tools":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	if rep, err := RunGate(context.Background(), GateOptions{Dir: t.TempDir(), BinDir: t.TempDir(), ConfigDir: cfg}); err == nil {
		t.Fatalf("want an error, got %+v", rep)
	}
}

func sarif(invocation, results string) string {
	return "#!/bin/sh\ncat <<'X'\n" + `{"version":"2.1.0","runs":[{"invocations":[` + invocation + `],"results":[` + results + `]}]}` + "\nX\n"
}

func TestAReportCountsMoreThanExitZero(t *testing.T) {
	const at = `,"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.txt"},"region":{"startLine":1}}}]}`
	for name, c := range map[string]struct{ script, status, detail string }{
		"it could not judge":                  {sarif(`{"toolExecutionNotifications":[{"level":"error","message":{"text":"boom"}}]}`, ""), "fail", "could not judge: boom"},
		"its configuration is wrong":          {sarif(`{"toolConfigurationNotifications":[{"level":"error","message":{"text":"bad rule"}}]}`, ""), "fail", "could not judge: bad rule"},
		"the run did not succeed":             {sarif(`{"executionSuccessful":false}`, ""), "fail", "did not succeed"},
		"an error among the results":          {sarif(`{"executionSuccessful":true}`, `{"ruleId":"R1","level":"error"`+at), "fail", "R1 a.txt:1"},
		"a warning, which the tool let pass":  {sarif(`{"executionSuccessful":true}`, `{"ruleId":"R1","level":"warning"`+at), "pass", "no finding that blocks"},
		"a note about the run":                {sarif(`{"toolExecutionNotifications":[{"level":"note","message":{"text":"hi"}}]}`, ""), "pass", "no finding that blocks"},
		"nothing at all in the report of it ": {sarif("", ""), "pass", "no finding that blocks"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"a.txt": "a\n"})
			rep, got := gateWith(t, GateOptions{Dir: dir}, "def0", c.script)
			if got.Status != c.status || !strings.Contains(got.Detail, c.detail) || rep.Passed != (c.status != "fail") {
				t.Fatalf("got %s %q passed=%v, want %s %q", got.Status, got.Detail, rep.Passed, c.status, c.detail)
			}
		})
	}
}

// A finding is old only when fab can read that what it is about is the same.
func TestAFindingWithoutAReadableLineIsNotOld(t *testing.T) {
	report := func(location string) string {
		return sarif("", `{"ruleId":"R1","level":"error","message":{"text":"bad"}`+location+`}`) + "exit 1\n"
	}
	at := func(uri, region string) string {
		return report(`,"locations":[{"physicalLocation":{"artifactLocation":{"uri":"` + uri + `"}` + region + `}}]`)
	}
	for name, c := range map[string]struct {
		script string
		edit   bool
		status string
	}{
		"the whole file, edited":               {at("a.txt", ""), true, "fail"},
		"the whole file, as it was":            {at("a.txt", ""), false, "warn"},
		"a path that is not from here":         {at("src/elsewhere.txt", `,"region":{"startLine":1}`), false, "fail"},
		"the same, without a line":             {at("src/elsewhere.txt", ""), false, "fail"},
		"a line that the file does not have":   {at("a.txt", `,"region":{"startLine":99}`), false, "fail"},
		"an absolute path":                     {at("file:///a.txt", `,"region":{"startLine":1}`), false, "fail"},
		"the repository, which has no content": {report(""), true, "warn"},
		"the repository, named by its path":    {at(".", ""), true, "warn"},
		"the repository, with an empty path":   {at("", ""), true, "warn"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := pushedRepo(t, map[string]string{"a.txt": "eval(x)\n"})
			if c.edit {
				writeFiles(t, dir, map[string]string{"a.txt": "eval(network)\n"})
			}
			if _, got := gateWith(t, GateOptions{Dir: dir}, "def0", c.script); got.Status != c.status {
				t.Fatalf("got %s %q, want %s", got.Status, got.Detail, c.status)
			}
		})
	}
}

func ship(t *testing.T, bin, repo, dir string) *ShipReport {
	t.Helper()
	rep, err := RunShip(context.Background(), ShipOptions{Repo: repo, Dir: dir, BinDir: bin, ConfigDir: t.TempDir(), Detached: true})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestTheTestsOfAnotherRepositoryVouchForNothing(t *testing.T) {
	bin, dir := onlyGitInfra(t), repoNamed(t, "demo")
	t.Setenv("OUT", filepath.Join(t.TempDir(), "out"))
	check := func(repo, commit string) *CheckReport {
		t.Helper()
		rep, err := CheckReceipt(context.Background(), CheckOptions{Repo: repo, Dir: dir, Commit: commit, BinDir: bin})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	if rep := ship(t, bin, "", dir); rep.Ready {
		t.Fatalf("the tests of demo fail: %+v", rep)
	}
	rep := ship(t, bin, "easy", dir)
	if !rep.Ready || !strings.Contains(rep.ReceiptNote, `"easy"`) {
		t.Fatalf("got ready=%v note=%q reason=%q", rep.Ready, rep.ReceiptNote, rep.Reason)
	}
	for _, commit := range []string{"", "HEAD"} {
		if got := check("", commit); got.Valid || got.State != ReceiptMissing {
			t.Errorf("commit %q: %+v", commit, got)
		}
	}
	if got := check("easy", ""); !got.Valid {
		t.Errorf("asked for it by name: %+v", got)
	}
}

// The registered command is written for the top of the repository. Below it the
// same words can mean other tests.
func TestShipRunsAtTheTop(t *testing.T) {
	bin, dir := onlyGitInfra(t), repoNamed(t, "easy")
	out := filepath.Join(t.TempDir(), "out")
	t.Setenv("OUT", out)
	if rep := ship(t, bin, "", filepath.Join(dir, "src")); !rep.Ready || rep.Dir != dir || rep.ReceiptNote != "" {
		t.Fatalf("got %+v", rep)
	}
	if raw, err := os.ReadFile(out); err != nil || strings.TrimSpace(string(raw)) != dir {
		t.Fatalf("the tests ran in %q (%v), want %q", raw, err, dir)
	}
	for _, d := range []string{dir, filepath.Join(dir, "src")} {
		if got, err := CheckReceipt(context.Background(), CheckOptions{Dir: d, BinDir: bin}); err != nil || !got.Valid {
			t.Errorf("the receipt, asked from %s: %+v %v", d, got, err)
		}
	}
}

func TestTextOfReadsOnlyWhatIsInTheRepository(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"../outside.txt": "secret\n", "a.txt": " one\ntwo\n"})
	for _, c := range []struct {
		name   string
		line   int
		text   string
		unread bool
	}{
		{"a.txt", 1, "one", false}, {"a.txt", 2, "two", false}, {"a.txt", 9, "", true}, {"a.txt", -1, "", true},
		{"../outside.txt", 1, "", true}, {"/etc/hosts", 1, "", true}, {"", 0, "", false}, {"", 3, "", true},
	} {
		if text, unread := textOf(dir, c.name, c.line, map[string]*string{}); text != c.text || unread != c.unread {
			t.Errorf("%s:%d: got %q unread=%v", c.name, c.line, text, unread)
		}
	}
}

// What the tool says about a line can change without the line.
func TestTheMessageIsNotPartOfAFindingOnALine(t *testing.T) {
	dir := pushedRepo(t, map[string]string{"a.txt": "eval(x)\n"})
	writeFiles(t, dir, map[string]string{"b.txt": "new\n"})
	script := `#!/bin/sh
n=$(ls | wc -l | tr -d ' ')
echo '{"version":"2.1.0","runs":[{"results":[{"ruleId":"R1","level":"error","message":{"text":"seen in '$n' files"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.txt"},"region":{"startLine":1}}}]}]}]}'
exit 1
`
	if _, got := gateWith(t, GateOptions{Dir: dir}, "def0", script); got.Status != "warn" {
		t.Fatalf("got %s %q", got.Status, got.Detail)
	}
}

func TestABaseThatTheToolCouldNotJudgeExcusesNothing(t *testing.T) {
	dir := pushedRepo(t, map[string]string{"a.txt": "eval(x)\n"})
	writeFiles(t, dir, map[string]string{"b.txt": "new\n"})
	script := `#!/bin/sh
[ -e b.txt ] && said= || said='{"toolExecutionNotifications":[{"level":"error","message":{"text":"half of it"}}]}'
echo '{"version":"2.1.0","runs":[{"invocations":['$said'],"results":[{"ruleId":"R1","level":"error","message":{"text":"bad"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"a.txt"},"region":{"startLine":1}}}]}]}]}'
exit 1
`
	if _, got := gateWith(t, GateOptions{Dir: dir}, "def0", script); got.Status != "fail" {
		t.Fatalf("got %s %q", got.Status, got.Detail)
	}
}

func TestOutsideGitTheNameIsTheOneOfTheDirectory(t *testing.T) {
	bin := onlyGitInfra(t)
	dir := filepath.Join(t.TempDir(), "old")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rep, err := RunGate(context.Background(), GateOptions{Dir: dir, BinDir: bin, ConfigDir: t.TempDir()})
	if err != nil || rep.Repo != "old" || rep.Passed {
		t.Fatalf("got %+v, %v", rep, err)
	}
}

func TestACheckOfTheRegistryRuns(t *testing.T) {
	bin, cfg := t.TempDir(), t.TempDir()
	t.Setenv("PATH", "/usr/bin:/bin")
	writeFakeBin(t, bin, "mycheck", "#!/bin/sh\necho \"bad $1\"\nexit 3\n")
	if err := os.WriteFile(filepath.Join(cfg, "registry.json"), []byte(`{"schema":"fab-registry-v1","tools":[{"name":"mycheck","binary":"mycheck","layer":"gate","visibility":"private","network":"offline","install":{"method":"path"},"gate_args":["now"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := RunGate(context.Background(), GateOptions{Dir: t.TempDir(), BinDir: bin, ConfigDir: cfg})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep.Checks {
		if c.Tool == "mycheck" {
			if c.Status != "fail" || rep.Passed {
				t.Errorf("got %+v passed=%v", c, rep.Passed)
			}
			return
		}
	}
	t.Errorf("it did not run: %+v", rep.Checks)
}
