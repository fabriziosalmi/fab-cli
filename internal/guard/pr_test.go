package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

const goodBody = "Fixes #7\n\nAI disclosure: drafted with an AI assistant, reviewed and tested by me."

type fakeForge struct {
	login    string
	orgs     []string
	remotes  map[string][]string
	repos    map[string]Repository
	recent   []FoundPR            // R1 search
	merged   map[string]int       // repo -> merged pull requests of the login
	open     map[string][]FoundPR // repo -> open pull requests of the login
	issues   map[string]Issue     // "o/r#7"
	comments map[string][]Comment
	err      error
	queries  []string
}

func (f *fakeForge) Login(context.Context) (string, error)  { return f.login, f.err }
func (f *fakeForge) Orgs(context.Context) ([]string, error) { return f.orgs, nil }
func (f *fakeForge) Remotes(_ context.Context, dir string) ([]string, error) {
	r, ok := f.remotes[dir]
	if !ok {
		return nil, errors.New("not a git repository")
	}
	return r, nil
}
func (f *fakeForge) Repo(_ context.Context, name string) (Repository, error) {
	return f.repos[name], nil
}
func (f *fakeForge) SearchPRs(_ context.Context, q string) (int, []FoundPR, error) {
	f.queries = append(f.queries, q)
	repo := ""
	for _, part := range strings.Fields(q) {
		if r, ok := strings.CutPrefix(part, "repo:"); ok {
			repo = r
		}
	}
	switch {
	case strings.Contains(q, "is:merged"):
		return f.merged[repo], nil, nil
	case strings.Contains(q, "is:open"):
		return len(f.open[repo]), f.open[repo], nil
	case strings.Contains(q, "created:>="):
		return len(f.recent), f.recent, nil
	}
	return 0, nil, fmt.Errorf("unexpected query %q", q)
}
func (f *fakeForge) Issue(_ context.Context, repo string, n int) (Issue, error) {
	i, ok := f.issues[fmt.Sprintf("%s#%d", repo, n)]
	if !ok {
		return Issue{}, errors.New("HTTP 404: Not Found")
	}
	return i, nil
}
func (f *fakeForge) Comments(_ context.Context, repo string, n int) ([]Comment, error) {
	return f.comments[fmt.Sprintf("%s#%d", repo, n)], nil
}

type memLedger struct{ entries []LedgerEntry }

func (l *memLedger) Since(t time.Time) ([]LedgerEntry, error) {
	var out []LedgerEntry
	for _, e := range l.entries {
		if !e.Time.Before(t) {
			out = append(out, e)
		}
	}
	return out, nil
}
func (l *memLedger) Add(e LedgerEntry) error { l.entries = append(l.entries, e); return nil }

// world is a state where a pull request to other/proj passes every rule.
func world() (*fakeForge, *memLedger) {
	return &fakeForge{
		login: "fab",
		orgs:  []string{"fab-org"},
		recent: []FoundPR{
			{URL: "u1", Repo: "x/one", Created: now.Add(-24 * time.Hour)},
			{URL: "u2", Repo: "x/two", Created: now.Add(-48 * time.Hour)},
			{URL: "u3", Repo: "fab/own", Created: now.Add(-time.Hour)},      // own: not counted
			{URL: "u4", Repo: "Fab-Org/tool", Created: now.Add(-time.Hour)}, // own org: not counted
		},
		merged:   map[string]int{},
		open:     map[string][]FoundPR{},
		issues:   map[string]Issue{"other/proj#7": {State: "open", Created: now.Add(-10 * 24 * time.Hour), Author: "someone", Association: "NONE"}},
		comments: map[string][]Comment{},
	}, &memLedger{}
}

func call(body string) PRCall {
	return PRCall{Dir: "/w", Repo: "other/proj", Body: body, HasBody: true}
}

// rules returns the rule names of the problems, "R1".."R4", or the whole text.
func rules(v Verdict) []string {
	var out []string
	for _, p := range v.Problems {
		if len(p) > 2 && p[0] == 'R' && p[2] == ' ' {
			out = append(out, p[:2])
		} else {
			out = append(out, p)
		}
	}
	return out
}

func expect(t *testing.T, v Verdict, want ...string) {
	t.Helper()
	got := rules(v)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("problems %q, want %q\n%s", got, want, strings.Join(v.Problems, "\n"))
	}
}

func TestJudgeAllRulesPass(t *testing.T) {
	f, l := world()
	v := Judge(context.Background(), call(goodBody), f, l, now)
	expect(t, v)
	if v.Own || v.Repo != "other/proj" {
		t.Fatalf("got %+v", v)
	}
}

// Each rule has a case that only that rule stops: switch a rule off and its
// test fails.

func TestR1RateFromSearch(t *testing.T) {
	f, l := world()
	f.recent = append(f.recent, FoundPR{URL: "u5", Repo: "x/three", Created: now.Add(-6 * 24 * time.Hour)})
	v := Judge(context.Background(), call(goodBody), f, l, now)
	expect(t, v, "R1")
	// three in the window: the oldest leaves it 6 days after now - 6 days... the
	// first of the three to go is the one of 6 days ago, one day from now.
	if !strings.Contains(v.Problems[0], now.Add(24*time.Hour).Local().Format("2006-01-02 15:04")) {
		t.Fatalf("no date of the next free slot: %s", v.Problems[0])
	}
}

func TestR1RateFromLedger(t *testing.T) {
	f, l := world()
	f.recent = nil // the search has not seen them yet
	for i := 1; i <= 3; i++ {
		l.entries = append(l.entries, LedgerEntry{Time: now.Add(-time.Duration(i) * time.Minute), Repo: fmt.Sprintf("x/r%d", i)})
	}
	expect(t, Judge(context.Background(), call(goodBody), f, l, now), "R1")
}

func TestR1OldOnesDoNotCount(t *testing.T) {
	f, l := world()
	l.entries = []LedgerEntry{{Time: now.Add(-8 * 24 * time.Hour), Repo: "x/a"}, {Time: now.Add(-9 * 24 * time.Hour), Repo: "x/b"}, {Time: now.Add(-10 * 24 * time.Hour), Repo: "x/c"}}
	f.recent = append(f.recent, FoundPR{Repo: "x/old", Created: now.Add(-8 * 24 * time.Hour)})
	expect(t, Judge(context.Background(), call(goodBody), f, l, now))
}

func TestR1QueryLeavesOutOwnRepositories(t *testing.T) {
	f, l := world()
	Judge(context.Background(), call(goodBody), f, l, now)
	q := f.queries[0]
	for _, want := range []string{"is:pr", "author:fab", "created:>=2026-12-12T12:00:00Z", "-user:fab", "-user:fab-org"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q lacks %q", q, want)
		}
	}
}

func TestR2OneOpenWithoutMerged(t *testing.T) {
	f, l := world()
	f.open["other/proj"] = []FoundPR{{URL: "https://github.com/other/proj/pull/3", Repo: "other/proj"}}
	v := Judge(context.Background(), call(goodBody), f, l, now)
	expect(t, v, "R2")
	if !strings.Contains(v.Problems[0], "pull/3") {
		t.Fatalf("the open one is not named: %s", v.Problems[0])
	}
}

func TestR2MergedBeforeAllowsMore(t *testing.T) {
	f, l := world()
	f.merged["other/proj"] = 1
	f.open["other/proj"] = []FoundPR{{URL: "a"}, {URL: "b"}}
	expect(t, Judge(context.Background(), call(goodBody), f, l, now))
}

func TestR2LedgerCoversTheSearchLag(t *testing.T) {
	f, l := world()
	l.entries = []LedgerEntry{{Time: now.Add(-2 * time.Minute), Repo: "Other/Proj"}}
	expect(t, Judge(context.Background(), call(goodBody), f, l, now), "R2")
}

func TestR3NoIssue(t *testing.T) {
	f, l := world()
	expect(t, Judge(context.Background(), call("A fix.\n\nAI disclosure: AI wrote the first draft."), f, l, now), "R3")
}

func TestR3YoungIssueWithoutMaintainer(t *testing.T) {
	f, l := world()
	f.issues["other/proj#7"] = Issue{State: "open", Created: now.Add(-2 * 24 * time.Hour), Author: "fab", Association: "NONE"}
	f.comments["other/proj#7"] = []Comment{{Author: "random", Association: "CONTRIBUTOR"}, {Author: "fab", Association: "COLLABORATOR"}}
	v := Judge(context.Background(), call(goodBody), f, l, now)
	expect(t, v, "R3")
	if !strings.Contains(v.Problems[0], "#7 is 2 days old") {
		t.Fatalf("got %s", v.Problems[0])
	}
}

func TestR3YoungIssueAnsweredByMaintainer(t *testing.T) {
	f, l := world()
	f.issues["other/proj#7"] = Issue{State: "open", Created: now.Add(-2 * time.Hour), Author: "fab", Association: "NONE"}
	f.comments["other/proj#7"] = []Comment{{Author: "lead", Association: "MEMBER"}}
	expect(t, Judge(context.Background(), call(goodBody), f, l, now))
}

func TestR3YoungIssueOpenedByMaintainer(t *testing.T) {
	f, l := world()
	f.issues["other/proj#7"] = Issue{State: "open", Created: now.Add(-2 * time.Hour), Author: "lead", Association: "OWNER"}
	expect(t, Judge(context.Background(), call(goodBody), f, l, now))
}

func TestR3ClosedIssueAndPullRequest(t *testing.T) {
	f, l := world()
	f.issues["other/proj#7"] = Issue{State: "closed", Created: now.Add(-30 * 24 * time.Hour)}
	f.issues["other/proj#8"] = Issue{IsPR: true, State: "open", Created: now.Add(-30 * 24 * time.Hour)}
	v := Judge(context.Background(), call("See #7 and #8.\nAI disclosure: yes, Claude drafted it."), f, l, now)
	expect(t, v, "R3")
	if !strings.Contains(v.Problems[0], "#7 is closed") || !strings.Contains(v.Problems[0], "#8 is a pull request") {
		t.Fatalf("got %s", v.Problems[0])
	}
}

func TestR3IssueOfAnotherRepositoryDoesNotCount(t *testing.T) {
	f, l := world()
	f.issues["x/y#7"] = Issue{State: "open", Created: now.Add(-30 * 24 * time.Hour)}
	expect(t, Judge(context.Background(), call("Fixes x/y#7\nAI disclosure: AI drafted it."), f, l, now), "R3")
}

func TestIssueRefs(t *testing.T) {
	body := "Fixes #7, see other/proj#9 and https://github.com/other/proj/issues/11 " +
		"and https://github.com/other/proj/issues/7. Not x/y#5, not &#39;, not https://github.com/x/y/issues/6, not #abc."
	got := IssueRefs(body, "Other/Proj")
	if fmt.Sprint(got) != "[11 7 9]" {
		t.Fatalf("got %v", got)
	}
}

// A link counts only when github.com is its own host: an issue address inside
// another address, or on another host, is not a reference to the issue.
func TestIssueRefsLinkHost(t *testing.T) {
	cases := map[string]string{
		"markdown link":  "See [the issue](https://github.com/other/proj/issues/12).",
		"angle brackets": "See <https://GitHub.com/other/proj/issues/12/>",
		"fragment":       "See https://github.com/other/proj/issues/12#issuecomment-1, thanks",
		"inside a query": "See https://evil.example/?u=https://github.com/other/proj/issues/12",
		"inside a path":  "See https://evil.example/https://github.com/other/proj/issues/12",
		"lookalike host": "See https://github.com.evil.example/other/proj/issues/12",
		"user and host":  "See https://github.com@evil.example/other/proj/issues/12",
		"user":           "See https://me@github.com/other/proj/issues/12",
		"port":           "See https://github.com:8443/other/proj/issues/12",
		"other host":     "See https://gitlab.com/other/proj/issues/12",
		"pull request":   "See https://github.com/other/proj/pull/12",
		"sign":           "See https://github.com/other/proj/issues/+12",
		"deeper path":    "See https://github.com/other/proj/issues/12/x",
	}
	want := map[string]string{"markdown link": "[12]", "angle brackets": "[12]", "fragment": "[12]"}
	for name, body := range cases {
		got := fmt.Sprint(IssueRefs(body, "other/proj"))
		w := want[name]
		if w == "" {
			w = "[]"
		}
		if got != w {
			t.Errorf("%s: got %s, want %s", name, got, w)
		}
	}
}

func TestR4Disclosure(t *testing.T) {
	cases := map[string]string{
		"missing":   "Fixes #7",
		"two lines": "Fixes #7\nAI disclosure: one.\nAI disclosure: two.",
		"empty":     "Fixes #7\nAI disclosure:",
		"footer":    "Fixes #7\nAI disclosure: drafted with AI.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f, l := world()
			expect(t, Judge(context.Background(), call(body), f, l, now), "R4")
		})
	}
	for _, body := range []string{
		"Fixes #7\n\n**AI disclosure:** drafted with Claude, reviewed by me.",
		"Fixes #7\n> ai disclosure: written by hand, AI only for the tests.",
	} {
		f, l := world()
		expect(t, Judge(context.Background(), call(body), f, l, now))
	}
}

func TestEveryRuleAtOnce(t *testing.T) {
	f, l := world()
	f.recent = append(f.recent, FoundPR{Repo: "x/three", Created: now.Add(-time.Hour)})
	f.open["other/proj"] = []FoundPR{{URL: "p"}}
	expect(t, Judge(context.Background(), call("Generated with Claude Code"), f, l, now), "R1", "R2", "R3", "R4", "R4")
}

func TestOwnRepositoriesPassWithoutRules(t *testing.T) {
	for _, repo := range []string{"fab/tool", "FAB-ORG/x", "github.com/fab/tool"} {
		f, l := world()
		f.recent = append(f.recent, FoundPR{Repo: "x/three", Created: now.Add(-time.Hour)}) // R1 would stop it
		c := PRCall{Dir: "/w", Repo: repo, Body: "no rules here", HasBody: true}
		v := Judge(context.Background(), c, f, l, now)
		expect(t, v)
		if !v.Own {
			t.Fatalf("%s: not own", repo)
		}
	}
}

func TestTargetFromRemotes(t *testing.T) {
	f, l := world()
	f.remotes = map[string][]string{
		"/own":      {"git@github.com:fab/tool.git", "https://gitlab.example/fab/tool.git"},
		"/upstream": {"git@github.com:fab/proj.git", "https://github.com/other/proj.git"},
		"/fork":     {"https://github.com/fab/proj"},
		"/gitlab":   {"git@gitlab.example:fab/tool.git"},
	}
	f.repos = map[string]Repository{"fab/tool": {FullName: "fab/tool"}, "fab/proj": {FullName: "fab/proj", Fork: true, Parent: "other/proj"}}
	body := "x"
	v := Judge(context.Background(), PRCall{Dir: "/own", Body: body, HasBody: true}, f, l, now)
	if !v.Own || len(v.Problems) > 0 {
		t.Fatalf("own repository: %+v", v)
	}
	for dir, want := range map[string]string{
		"/upstream": "remote of somebody else (other/proj)",
		"/fork":     "fork of other/proj",
		"/gitlab":   "no GitHub remote",
		"/none":     "cannot read the remotes",
		"":          "directory fab does not know",
	} {
		v := Judge(context.Background(), PRCall{Dir: dir, Body: body, HasBody: true}, f, l, now)
		if len(v.Problems) != 1 || !strings.Contains(v.Problems[0], want) || !strings.Contains(v.Problems[0], "--repo") {
			t.Errorf("%q: got %q, want %q", dir, v.Problems, want)
		}
	}
}

func TestBadRepoArgument(t *testing.T) {
	for _, repo := range []string{"ghe.example.com/o/r", "o", "o/r/x/y"} {
		f, l := world()
		v := Judge(context.Background(), PRCall{Repo: repo, Body: "x", HasBody: true}, f, l, now)
		if len(v.Problems) != 1 {
			t.Errorf("%s: got %q", repo, v.Problems)
		}
	}
}

func TestForgeErrorsStop(t *testing.T) {
	f, l := world()
	f.err = errors.New("network down")
	v := Judge(context.Background(), call(goodBody), f, l, now)
	if len(v.Problems) != 1 || !strings.Contains(v.Problems[0], "network down") {
		t.Fatalf("got %q", v.Problems)
	}
	f, l = world()
	delete(f.issues, "other/proj#7")
	expect(t, Judge(context.Background(), call(goodBody), f, l, now), "R3")
}

func TestUnjudgeableStops(t *testing.T) {
	f, l := world()
	v := Judge(context.Background(), PRCall{Unjudgeable: []string{"--web"}}, f, l, now)
	if len(v.Problems) != 1 || v.Problems[0] != "--web" || len(f.queries) > 0 {
		t.Fatalf("got %+v, queries %v", v, f.queries)
	}
}

func TestBodyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "b.md")
	if err := os.WriteFile(path, []byte(goodBody), 0o600); err != nil {
		t.Fatal(err)
	}
	f, l := world()
	expect(t, Judge(context.Background(), PRCall{Repo: "other/proj", BodyFile: path}, f, l, now))
	v := Judge(context.Background(), PRCall{Repo: "other/proj", BodyFile: filepath.Join(dir, "missing.md")}, f, l, now)
	if len(v.Problems) != 1 || !strings.Contains(v.Problems[0], "must exist before the command runs") {
		t.Fatalf("got %q", v.Problems)
	}
}

func TestFileLedger(t *testing.T) {
	l := FileLedger{Path: filepath.Join(t.TempDir(), "state", "pr-guard.jsonl")}
	if got, err := l.Since(now); err != nil || got != nil {
		t.Fatalf("missing file: %v, %v", got, err)
	}
	for _, e := range []LedgerEntry{{Time: now.Add(-8 * 24 * time.Hour), Repo: "o/old"}, {Time: now, Repo: "o/new"}} {
		if err := l.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.Since(now.Add(-NewPRsWindow))
	if err != nil || len(got) != 1 || got[0].Repo != "o/new" {
		t.Fatalf("got %v, %v", got, err)
	}
	if err := os.WriteFile(l.Path, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Since(now); err == nil {
		t.Fatal("a broken ledger must be an error, not an empty one")
	}
}
