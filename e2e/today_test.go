//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type todayData struct {
	Repositories int `json:"repositories"`
	Retired      int `json:"retired"`
	NeedsYou     []struct {
		Repo, What, Author string
		Number             int
		Mine               bool
	} `json:"needs_you"`
	Blocked    []struct{ Repo, What string } `json:"blocked"`
	LeftBehind []struct{ Repo, What string } `json:"left_behind"`
	InProgress []struct{ Repo, What string } `json:"in_progress"`
	Bots       []struct{ Repo string }       `json:"bots"`
	Asked      bool                          `json:"pull_requests_asked"`
	Problems   []string                      `json:"problems"`
}

type todayBench struct {
	*sandbox
	root string
}

// newTodayBench has four repositories: known and retired are in git-infra,
// beside is next to them, elsewhere is known and is not on this machine.
func newTodayBench(t *testing.T) *todayBench {
	b := &todayBench{sandbox: newSandbox(t), root: t.TempDir()}
	for name, url := range map[string]string{
		"known": "https://ann:t0ken@github.com/ann/Known.git", "beside": "git@gitlab.example:ann/beside.git", "retired": "https://github.com/ann/retired",
	} {
		dir := filepath.Join(b.root, name)
		for _, args := range [][]string{{"init", "-q", "-b", "main", dir}, {"-C", dir, "remote", "add", "origin", url}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b.writeExecutable("git-infra", fmt.Sprintf(`#!/bin/sh
case "$*" in
  "list --json") echo '[{"name":"known","path":"%[1]s/known"},{"name":"elsewhere"}]' ;;
  "list --json --decomm 1") echo '[{"name":"retired","path":"%[1]s/retired","decommissioned":{"at":"2026-12-14T11:33:39.983Z"}}]' ;;
  *) exit 9 ;;
esac
`, b.root))
	return b
}

func (b *todayBench) today(args ...string) (int, todayData, string) {
	b.t.Helper()
	code, stdout, stderr := b.run("", nil, append([]string{"--json"}, args...)...)
	var out struct {
		OK   bool      `json:"ok"`
		Data todayData `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		b.t.Fatalf("today: %v\n%s\n%s", err, stdout, stderr)
	}
	if out.OK != (code == 0) {
		b.t.Errorf("ok=%v with exit %d", out.OK, code)
	}
	return code, out.Data, stdout
}

func (b *todayBench) forges(gitHub, gitLab string) {
	b.writeExecutable("gh", "#!/bin/sh\n"+`case "$1" in api) echo '{"login":"ann"}';; search) cat <<'EOF'
`+gitHub+`
EOF
;; esac
`)
	b.writeExecutable("glab", "#!/bin/sh\n"+`[ "$2 $3" = "--hostname gitlab.example" ] || { echo "wrong host: $*" >&2; exit 9; }
case "$*" in *" user") echo '{"username":"ann"}';; *) cat <<'EOF'
`+gitLab+`
EOF
;; esac
`)
}

func TestTodayLooksAtKnownRepositoriesAndAtThoseBesideThem(t *testing.T) {
	b := newTodayBench(t)
	code, d, _ := b.today("today")
	if code != 0 || d.Repositories != 2 || d.Retired != 1 {
		t.Fatalf("exit %d, %+v", code, d)
	}
	if len(d.InProgress) != 2 {
		t.Errorf("in progress = %+v, want known and beside", d.InProgress)
	}
	for _, it := range d.InProgress {
		if it.Repo == "retired" {
			t.Error("a decommissioned repository was read")
		}
	}
}

func TestTodayOfflineStartsNoForgeCLI(t *testing.T) {
	b := newTodayBench(t)
	mark := filepath.Join(b.root, "called")
	for _, name := range []string{"gh", "glab"} {
		b.writeExecutable(name, "#!/bin/sh\ntouch '"+mark+"'\n")
	}
	code, stdout, _ := b.run("", nil, "today")
	if code != 0 || !strings.Contains(stdout, "Not checked: pull requests") {
		t.Errorf("exit %d, and the output must say what was not checked:\n%s", code, stdout)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a forge CLI was started in airgap")
	}
}

func TestTodayPullRequests(t *testing.T) {
	b := newTodayBench(t)
	now, old := time.Now().UTC().Format(time.RFC3339), time.Now().Add(-40*24*time.Hour).UTC().Format(time.RFC3339)
	pr := func(n int, author, title, updated string, draft bool) string {
		return fmt.Sprintf(`{"repository":{"nameWithOwner":"ann/known"},"number":%d,"title":"%s","author":{"login":"%s"},"isDraft":%t,"updatedAt":"%s","url":"u"}`, n, title, author, draft, updated)
	}
	mr := func(n int, title string, conflicts bool) string {
		return fmt.Sprintf(`{"iid":%d,"references":{"full":"ann/beside!%d"},"title":"%s","author":{"username":"ann"},"has_conflicts":%t,"updated_at":"%s"}`, n, n, title, conflicts, now)
	}
	b.forges("["+strings.Join([]string{
		pr(1, "bob", `red \u001b[31m title`, old, false), // somebody waits, however old
		pr(2, "dependabot[bot]", "bump", now, false),
		pr(3, "ann", "mine, forgotten", old, false),
		pr(4, "bob", "not ready", now, true),
	}, ",")+"]", "["+mr(5, "mine", false)+"]\n["+mr(6, "mine too", true)+"]") // two pages

	code, d, raw := b.today("--online", "today")
	if code != 0 || !d.Asked || len(d.Problems) != 0 {
		t.Fatalf("exit %d, %s", code, raw)
	}
	var got []string
	for _, it := range d.NeedsYou {
		got = append(got, fmt.Sprintf("%s#%d mine=%v %s", it.Repo, it.Number, it.Mine, it.What))
	}
	if want := "beside#5 mine=true mine|known#1 mine=false red [31m title"; strings.Join(got, "|") != want {
		t.Errorf("needs you = %q, want %q", strings.Join(got, "|"), want)
	}
	if len(d.Blocked) != 1 || d.Blocked[0].What != "has conflicts: mine too" {
		t.Errorf("blocked = %+v", d.Blocked)
	}
	if len(d.LeftBehind) != 1 || d.LeftBehind[0].What != "mine, forgotten" {
		t.Errorf("left behind = %+v", d.LeftBehind)
	}
	if len(d.Bots) != 1 {
		t.Errorf("bots = %+v", d.Bots)
	}
	if strings.Contains(raw, "t0ken") {
		t.Error("the token in the remote URL was printed")
	}
}

func TestTodayFailsWhenAForgeDoesNotAnswer(t *testing.T) {
	b := newTodayBench(t)
	b.forges("[]", "[]")
	b.writeExecutable("gh", "#!/bin/sh\necho 'not logged in' >&2\nexit 4\n")
	code, d, _ := b.today("--online", "today")
	if code != 1 || len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "github.com not read: gh: not logged in") {
		t.Errorf("exit %d, problems %q", code, d.Problems)
	}
	_, stdout, _ := b.run("", nil, "--online", "today")
	if !strings.Contains(stdout, "Not read: pull requests on github.com") {
		t.Errorf("the text must say it too:\n%s", stdout)
	}
}

// A report about no repository would read as a quiet day.
func TestTodayWithNothingToLookAt(t *testing.T) {
	b := newTodayBench(t)
	if code, stdout, _ := b.run("", nil, "today", "--dir", filepath.Join(b.root, "known")); code != 0 || !strings.Contains(stdout, "1 repository, last 24h") {
		t.Errorf("one repository: exit %d, %s", code, stdout)
	}
	if code, stdout, stderr := b.run("", nil, "today", "--dir", t.TempDir()); code != 1 || stdout != "" || !strings.Contains(stderr, "no repository to look at: there is none in ") {
		t.Errorf("an empty directory: exit %d, %q, %s", code, stdout, stderr)
	}
	for _, list := range []string{"[]", `[{"name":"elsewhere"}]`} {
		b.writeExecutable("git-infra", "#!/bin/sh\n[ $# = 2 ] && echo '"+list+"' || echo '[]'\n")
		if code, stdout, stderr := b.run("", nil, "today"); code != 1 || stdout != "" || !strings.Contains(stderr, "git-infra lists none") || !strings.Contains(stderr, "try: git-infra scan") {
			t.Errorf("git-infra lists %s: exit %d, %q, %s", list, code, stdout, stderr)
		}
	}
}

func TestTodayUsage(t *testing.T) {
	b := newTodayBench(t)
	for _, args := range [][]string{{"--since", "0d"}, {"--since", "d"}, {"--since", "3"}, {"--since"}, {"--nope"}, {"--dir", filepath.Join(b.root, "missing")}} {
		if code, stdout, _ := b.run("", nil, append([]string{"today"}, args...)...); code != 1 || stdout != "" {
			t.Errorf("today %v: exit %d, stdout %q", args, code, stdout)
		}
	}
	if err := os.Remove(filepath.Join(b.extraPath, "git-infra")); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := b.run("", nil, "today"); code != 1 || !strings.Contains(stderr, "fab today --dir") {
		t.Errorf("without git-infra: exit %d, %s", code, stderr)
	}
	if code, d, _ := b.today("today", "--dir", b.root); code != 0 || d.Repositories != 3 {
		t.Errorf("--dir: exit %d, %+v", code, d)
	}
}
