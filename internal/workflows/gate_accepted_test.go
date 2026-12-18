package workflows

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// accepted is a .fab/accepted.json with the given entries.
func accepted(t *testing.T, entries ...Acceptance) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "accepted": entries})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// the finding that fakeDef0 reports on "BAD new" in b.txt.
var acceptBNew = Acceptance{Tool: "def0", Rule: "R1", File: "b.txt", Text: "BAD new", Reason: "a test fixture", Until: "2027-01-31"}

func withAccepted(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".fab"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{AcceptedFile: body})
}

func pinToday(t *testing.T) {
	t.Helper()
	was := gateToday
	gateToday = func() time.Time { return time.Date(2026, 12, 18, 15, 0, 0, 0, time.Local) }
	t.Cleanup(func() { gateToday = was })
}

func commitAll(t *testing.T, dir string) {
	t.Helper()
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "work")
}

func TestGateAcceptsOnlyWhatTheBaseAccepts(t *testing.T) {
	pinToday(t)
	ended := acceptBNew
	ended.Until = "2026-12-17"
	other := acceptBNew
	other.File = "c.txt"
	cases := []struct {
		name           string
		onBase, inTree string // contents of .fab/accepted.json, "" for none
		now            string // b.txt in the work
		all            bool
		status, detail string
	}{
		{"an acceptance on the base lets the finding through", accepted(t, acceptBNew), "", "BAD new\n", false, "warn", "nothing new, 0 old findings, 1 accepted"},
		{"one only in the work tree lets nothing through", "", accepted(t, acceptBNew), "BAD new\n", false, "fail", "1 new finding, 0 old: R1 b.txt:1"},
		{"an edited line is no longer accepted", accepted(t, acceptBNew), "", "BAD new, edited\n", false, "fail", "1 new finding, 0 old"},
		{"an acceptance that ended blocks", accepted(t, ended), "", "BAD new\n", false, "fail", "1 new finding, 0 old"},
		{"--all counts the accepted ones", accepted(t, acceptBNew), "", "BAD new\n", true, "fail", "1 finding: R1 b.txt:1"},
		{"an acceptance of another file accepts nothing here", accepted(t, other), "", "BAD new\n", false, "fail", "1 new finding, 0 old"},
		{"a base file that cannot be read accepts nothing", `{"version": 1, "accepted": [`, "", "BAD new\n", false, "fail", "1 new finding, 0 old"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := pushedRepo(t, map[string]string{"a.txt": "fine\n"})
			if tc.onBase != "" {
				withAccepted(t, dir, tc.onBase)
				commitAll(t, dir)
				gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			}
			writeFiles(t, dir, map[string]string{"b.txt": tc.now})
			if tc.inTree != "" {
				withAccepted(t, dir, tc.inTree)
			}
			commitAll(t, dir)
			rep, got := gateWith(t, GateOptions{Dir: dir, All: tc.all}, "def0", fakeDef0)
			if got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("got %s %q, want %s %q", got.Status, got.Detail, tc.status, tc.detail)
			}
			if rep.Passed != (tc.status != "fail") {
				t.Fatalf("passed=%v with a check that is %s", rep.Passed, got.Status)
			}
			if tc.all && rep.Accepted != nil {
				t.Fatalf("--all reported acceptances: %+v", rep.Accepted)
			}
		})
	}
}

func TestGateSaysWhatTheAcceptancesDid(t *testing.T) {
	pinToday(t)
	ended := acceptBNew
	ended.Until = "2026-12-17"
	unused := acceptBNew
	unused.File = "c.txt"

	t.Run("used, ended and unused are named", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n"})
		withAccepted(t, dir, accepted(t, ended, unused))
		commitAll(t, dir)
		gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		writeFiles(t, dir, map[string]string{"b.txt": "BAD new\n"})
		rep, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
		a := rep.Accepted
		if a == nil || !a.OnBase || a.Counted != 1 || a.Used != 0 || len(a.Expired) != 1 || len(a.Unused) != 1 || a.Unused[0] != "def0 R1 c.txt" {
			t.Fatalf("accepted: %+v", a)
		}
		if len(got.Findings) != 1 || !strings.Contains(got.Findings[0], "its acceptance ended on 2026-12-17") {
			t.Fatalf("findings: %v", got.Findings)
		}
	})

	t.Run("a new finding comes with the entry that would accept it", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n"})
		writeFiles(t, dir, map[string]string{"b.txt": "BAD new\n"})
		withAccepted(t, dir, accepted(t, acceptBNew))
		rep, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
		want := Acceptance{Tool: "def0", Rule: "R1", File: "b.txt", Text: "BAD new"}
		if len(got.Accept) != 1 || got.Accept[0] != want {
			t.Fatalf("accept: %+v", got.Accept)
		}
		if a := rep.Accepted; a == nil || a.OnBase || a.Counted != 0 || len(a.BranchOnly) != 1 || a.TreeError != "" {
			t.Fatalf("accepted: %+v", a)
		}
	})

	t.Run("without the file the report has none", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n"})
		rep, _ := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
		if rep.Accepted != nil {
			t.Fatalf("accepted: %+v", rep.Accepted)
		}
	})
}

func TestGateFailsOnAnAcceptedFileThatIsNotValid(t *testing.T) {
	pinToday(t)
	mod := func(f func(*Acceptance)) Acceptance {
		a := acceptBNew
		f(&a)
		return a
	}
	cases := []struct {
		name, body, err string
	}{
		{"l0-git finds secrets and is never accepted here", accepted(t, mod(func(a *Acceptance) { a.Tool = "l0-git" })), `the findings of "l0-git" cannot be accepted`},
		{"slopless only advises", accepted(t, mod(func(a *Acceptance) { a.Tool = "slopless" })), `the findings of "slopless" cannot be accepted`},
		{"a tool that the gate does not run", accepted(t, mod(func(a *Acceptance) { a.Tool = "nope" })), "cannot be accepted"},
		{"no reason", accepted(t, mod(func(a *Acceptance) { a.Reason = "  " })), "gives no reason"},
		{"no end", accepted(t, mod(func(a *Acceptance) { a.Until = "" })), "is not a day"},
		{"an end too far ahead", accepted(t, mod(func(a *Acceptance) { a.Until = "2027-03-19" })), "more than 90 days ahead"},
		{"no rule", accepted(t, mod(func(a *Acceptance) { a.Rule = "" })), "names no rule"},
		{"a file outside the repository", accepted(t, mod(func(a *Acceptance) { a.File = "../x" })), "is not a file of the repository"},
		{"a field fab does not know", `{"version": 1, "accepted": [], "everything": true}`, "unknown field"},
		{"another version", `{"version": 2, "accepted": []}`, "fab knows version 1"},
		{"not JSON", `accept all`, "not valid JSON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := pushedRepo(t, map[string]string{"a.txt": "fine\n"})
			withAccepted(t, dir, tc.body)
			rep, _ := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
			if rep.Passed || rep.Verdict != "fail" || rep.Accepted == nil || !strings.Contains(rep.Accepted.TreeError, tc.err) {
				t.Fatalf("passed=%v verdict=%s accepted=%+v, want an error with %q", rep.Passed, rep.Verdict, rep.Accepted, tc.err)
			}
		})
	}

	t.Run("90 days ahead is the most", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n"})
		withAccepted(t, dir, accepted(t, mod(func(a *Acceptance) { a.Until = "2027-03-18" })))
		rep, _ := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
		if !rep.Passed || rep.Accepted.TreeError != "" {
			t.Fatalf("passed=%v accepted=%+v", rep.Passed, rep.Accepted)
		}
	})

	t.Run("a link in place of the file", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n", "elsewhere.json": accepted(t, acceptBNew)})
		if err := os.MkdirAll(filepath.Join(dir, ".fab"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../elsewhere.json", filepath.Join(dir, AcceptedFile)); err != nil {
			t.Fatal(err)
		}
		rep, _ := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
		if rep.Passed || !strings.Contains(rep.Accepted.TreeError, "not a regular file") {
			t.Fatalf("passed=%v accepted=%+v", rep.Passed, rep.Accepted)
		}
	})

	t.Run("a link on the base accepts nothing", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n", "elsewhere.json": accepted(t, acceptBNew)})
		if err := os.MkdirAll(filepath.Join(dir, ".fab"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../elsewhere.json", filepath.Join(dir, AcceptedFile)); err != nil {
			t.Fatal(err)
		}
		commitAll(t, dir)
		gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		if err := os.Remove(filepath.Join(dir, AcceptedFile)); err != nil {
			t.Fatal(err)
		}
		writeFiles(t, dir, map[string]string{"b.txt": "BAD new\n"})
		rep, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
		if got.Status != "fail" || rep.Accepted == nil || !strings.Contains(rep.Accepted.Error, "not a regular file") {
			t.Fatalf("got %s %q, accepted=%+v", got.Status, got.Detail, rep.Accepted)
		}
	})
}

func TestGateAcceptsNothingWhereTheBaseCannotBeJudged(t *testing.T) {
	pinToday(t)
	dir := pushedRepo(t, map[string]string{"c.txt": "CRASH\n"})
	withAccepted(t, dir, accepted(t, acceptBNew))
	commitAll(t, dir)
	gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	writeFiles(t, dir, map[string]string{"c.txt": "\n", "b.txt": "BAD new\n"})
	_, got := gateWith(t, GateOptions{Dir: dir}, "def0", fakeDef0)
	if got.Status != "fail" || !strings.Contains(got.Detail, "not compared with the base") || len(got.Accept) != 0 {
		t.Fatalf("got %s %q, accept %+v", got.Status, got.Detail, got.Accept)
	}
}
