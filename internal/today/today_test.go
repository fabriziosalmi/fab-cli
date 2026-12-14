package today

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/output"
)

// bench is a directory of repositories, read with Options.Dir.
type bench struct {
	t   *testing.T
	dir string
}

func newBench(t *testing.T) *bench {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &bench{t: t, dir: dir}
}

var yesterday = time.Now().Add(-30 * time.Hour)

func (b *bench) gitAt(when time.Time, repo string, args ...string) {
	b.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", filepath.Join(b.dir, repo), "-c", "user.name=Ann", "-c", "user.email=ann@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	date := when.Format(time.RFC3339)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date, "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (b *bench) git(repo string, args ...string) { b.t.Helper(); b.gitAt(time.Now(), repo, args...) }

func (b *bench) write(repo, name, content string) {
	b.t.Helper()
	p := filepath.Join(b.dir, repo, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) commit(when time.Time, repo, name, content, msg string) {
	b.t.Helper()
	b.write(repo, name, content)
	b.gitAt(when, repo, "add", "-A")
	b.gitAt(when, repo, "commit", "-qm", msg)
}

// repo is a clone whose only commit, an old one, is pushed.
func (b *bench) repo(name string) {
	b.t.Helper()
	if err := os.MkdirAll(filepath.Join(b.dir, name), 0o755); err != nil {
		b.t.Fatal(err)
	}
	origin := filepath.Join(b.t.TempDir(), "origin.git")
	b.git(name, "init", "-q", "-b", "main")
	b.commit(yesterday, name, "a.txt", "one\n", "start")
	b.git(name, "init", "-q", "--bare", origin)
	b.git(name, "remote", "add", "origin", origin)
	b.git(name, "push", "-q", "-u", "origin", "main")
}

func (b *bench) build(change func(*Options)) *Report {
	b.t.Helper()
	opts := Options{Dir: b.dir, Window: 24 * time.Hour, Now: time.Now()}
	if change != nil {
		change(&opts)
	}
	rep, err := Build(context.Background(), opts)
	if err != nil {
		b.t.Fatal(err)
	}
	return rep
}

// want compares a list with lines like "repo branch: what".
func want(t *testing.T, list string, items []Item, lines ...string) {
	t.Helper()
	var got []string
	for _, it := range items {
		got = append(got, it.Repo+" "+it.Branch+": "+it.What)
	}
	if strings.Join(got, "\n") != strings.Join(lines, "\n") {
		t.Errorf("%s:\n  got  %q\n  want %q", list, got, lines)
	}
}

func quiet(t *testing.T, rep *Report) {
	t.Helper()
	want(t, "needs you", rep.NeedsYou)
	want(t, "blocked", rep.Blocked)
	want(t, "in progress", rep.InProgress)
	want(t, "left behind", rep.LeftBehind)
	if len(rep.Problems) > 0 {
		t.Errorf("problems: %q", rep.Problems)
	}
}

func TestNothingToSayAboutAPushedRepository(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	rep := b.build(nil)
	quiet(t, rep)
	want(t, "done", rep.Done)
	if rep.Repositories != 1 {
		t.Errorf("repositories = %d", rep.Repositories)
	}
}

func TestCommitsOnMain(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.commit(time.Now(), "app", "b.txt", "x\n", "feat: b")
	rep := b.build(nil)
	want(t, "needs you", rep.NeedsYou, "app main: 1 commit not pushed")
	want(t, "done", rep.Done, "app main: 1 commit: feat: b")

	b.git("app", "push", "-q")
	rep = b.build(nil)
	quiet(t, rep)
	want(t, "done", rep.Done, "app main: 1 commit: feat: b")
}

func TestOldCommitsNotPushedAreLeftBehind(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.commit(yesterday, "app", "b.txt", "x\n", "feat: b")
	rep := b.build(nil)
	want(t, "needs you", rep.NeedsYou)
	want(t, "left behind", rep.LeftBehind, "app main: 1 commit not pushed")
}

func TestUncommittedFilesGoByTheirDate(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.write("app", "a.txt", "two\n")
	b.write("app", "new file.txt", "x\n")
	rep := b.build(nil)
	want(t, "in progress", rep.InProgress, "app main: 2 files not committed")

	for _, f := range []string{"a.txt", "new file.txt"} {
		if err := os.Chtimes(filepath.Join(b.dir, "app", f), yesterday, yesterday); err != nil {
			t.Fatal(err)
		}
	}
	rep = b.build(nil)
	want(t, "in progress", rep.InProgress)
	want(t, "left behind", rep.LeftBehind, "app main: 2 files not committed")
}

func TestABranchIsUnderWayUntilItsWorkIsInMain(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "switch", "-qc", "feat/x")
	b.commit(time.Now(), "app", "b.txt", "1\n", "b1")
	b.commit(time.Now(), "app", "b.txt", "2\n", "b2")
	rep := b.build(nil)
	want(t, "in progress", rep.InProgress, "app feat/x: 2 commits not in main, branch never pushed")

	b.git("app", "push", "-q", "-u", "origin", "feat/x")
	b.commit(time.Now(), "app", "b.txt", "3\n", "b3")
	rep = b.build(nil)
	want(t, "in progress", rep.InProgress, "app feat/x: 3 commits not in main, 1 not pushed")

	b.git("app", "switch", "-q", "main")
	b.git("app", "merge", "-q", "--squash", "feat/x")
	b.git("app", "commit", "-qm", "feat: x")
	b.git("app", "push", "-q")
	quiet(t, b.build(nil))
}

func TestARebasedBranchIsNotUnderWayWhenMainMovedOn(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "switch", "-qc", "fix/y")
	b.commit(time.Now(), "app", "b.txt", "1\n", "b1")
	b.git("app", "switch", "-q", "main")
	b.commit(time.Now(), "app", "c.txt", "c\n", "other")
	b.git("app", "cherry-pick", "fix/y")
	b.commit(time.Now(), "app", "b.txt", "changed later\n", "b again") // the trial merge now conflicts
	b.git("app", "push", "-q")
	quiet(t, b.build(nil))
}

func TestABranchDeletedOnTheRemoteIsClosed(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "switch", "-qc", "feat/x")
	b.commit(time.Now(), "app", "b.txt", "1\n", "b1")
	b.git("app", "push", "-q", "-u", "origin", "feat/x")
	b.git("app", "switch", "-q", "main")
	b.git("app", "push", "-q", "origin", ":feat/x")
	quiet(t, b.build(nil))
}

func TestOldBranchesOnlyWithAll(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "switch", "-qc", "old")
	b.commit(yesterday, "app", "b.txt", "1\n", "b1")
	b.git("app", "switch", "-q", "main")
	rep := b.build(nil)
	quiet(t, rep)
	if rep.OldBranchesRead {
		t.Error("the report must say that it skipped the old branches")
	}
	rep = b.build(func(o *Options) { o.All = true })
	want(t, "left behind", rep.LeftBehind, "app old: 1 commit not in main, branch never pushed")
}

func TestAMergeLeftHalfWayIsBlocked(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "switch", "-qc", "feat/x")
	b.commit(time.Now(), "app", "a.txt", "mine\n", "mine")
	b.git("app", "switch", "-q", "main")
	b.commit(time.Now(), "app", "a.txt", "theirs\n", "theirs")
	_ = exec.Command("git", "-C", filepath.Join(b.dir, "app"), "-c", "user.name=a", "-c", "user.email=a@example.com", "merge", "-q", "feat/x").Run()
	rep := b.build(nil)
	want(t, "blocked", rep.Blocked, "app main: merge not finished, 1 file in conflict")
}

func TestLinkedWorktrees(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	linked := filepath.Join(t.TempDir(), "agent")
	b.git("app", "worktree", "add", "-q", "-b", "agent/1", linked)
	if err := os.WriteFile(filepath.Join(linked, "n.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeReceipt(t, filepath.Join(b.dir, "app", ".git", "worktrees", "agent", "fab"), false)
	rep := b.build(nil)
	want(t, "in progress", rep.InProgress, "app agent/1: 1 file not committed")
	want(t, "blocked", rep.Blocked, "app agent/1: fab ship did not pass: tests failed")

	// Deleted by hand, or only emptied: git still lists it.
	if err := os.Remove(filepath.Join(linked, ".git")); err != nil {
		t.Fatal(err)
	}
	quiet(t, b.build(nil))
}

func writeReceipt(t *testing.T, dir string, ready bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"schema":"fab-receipt-v1","ready":%t,"reason":"tests failed","started_at":%q}`, ready, time.Now().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "ship.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAPassedReceiptIsNotNews(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	writeReceipt(t, filepath.Join(b.dir, "app", ".git", "fab"), true)
	quiet(t, b.build(nil))
}

func TestARepositoryWithoutCommits(t *testing.T) {
	b := newBench(t)
	b.write("empty", "a.txt", "x")
	b.git("empty", "init", "-q", "-b", "main")
	rep := b.build(nil)
	want(t, "in progress", rep.InProgress, "empty : 1 file not committed")
	if len(rep.Problems) > 0 {
		t.Errorf("problems: %q", rep.Problems)
	}
}

func TestWhatCannotBeReadIsSaid(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.repo("broken")
	if err := os.WriteFile(filepath.Join(b.dir, "broken", ".git", "HEAD"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep := b.build(nil)
	if len(rep.Problems) != 1 || !strings.HasPrefix(rep.Problems[0], "broken: ") {
		t.Errorf("problems = %q, want one about broken", rep.Problems)
	}
}

// The trial merges and the status must leave no trace: an agent may be at work.
func TestReadsOnly(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "switch", "-qc", "feat/x")
	b.commit(time.Now(), "app", "b.txt", "1\n", "b1")
	b.git("app", "switch", "-q", "main")
	b.commit(time.Now(), "app", "c.txt", "1\n", "c1")
	b.git("app", "push", "-q") // both sides moved: the trial merge makes a tree that nobody has
	b.write("app", "a.txt", "dirty\n")
	// Same content, new date: a plain git status would write the index again.
	if err := os.Chtimes(filepath.Join(b.dir, "app", "c.txt"), yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	before := fingerprint(t, b.dir)
	rep := b.build(func(o *Options) { o.All = true })
	if len(rep.InProgress) != 2 {
		t.Fatalf("in progress = %+v", rep.InProgress)
	}
	if after := fingerprint(t, b.dir); after != before {
		t.Errorf("the repository changed:\n%s\n---\n%s", before, after)
	}
}

func fingerprint(t *testing.T, root string) string {
	t.Helper()
	var sb strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		fmt.Fprintf(&sb, "%s %x\n", strings.TrimPrefix(p, root), sha256.Sum256(raw))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sb.String()
}

func TestSplitRemoteDropsCredentials(t *testing.T) {
	for raw, want := range map[string]string{
		"https://github.com/ann/app.git":             "github.com ann/app",
		"https://oauth2:s3cret@GitLab.example/g/app": "gitlab.example g/app",
		"git@github.com:ann/app.git":                 "github.com ann/app",
		"ssh://git@gitlab.example:2222/g/s/app.git":  "gitlab.example g/s/app",
		"/srv/git/app.git":                           " srv/git/app",
		"../app":                                     " ../app",
	} {
		if host, project := splitRemote(raw); host != "" && host+" "+project != want || host == "" && want[0] != ' ' {
			t.Errorf("splitRemote(%q) = %q %q, want %q", raw, host, project, want)
		}
	}
}

func TestIsBot(t *testing.T) {
	for name, want := range map[string]bool{
		"dependabot[bot]": true, "app/renovate": true, "project_12_bot_ab12": true, "group_3_bot": true,
		"ann": false, "robot": false, "project_manager": false,
	} {
		if isBot(name) != want {
			t.Errorf("isBot(%q) = %v", name, !want)
		}
	}
}

func TestClean(t *testing.T) {
	// Written as numbers: an escape, a right-to-left override, a zero width space.
	in := "a" + string(rune(0x1b)) + "[31mb" + string(rune(0x202e)) + "c" + string(rune(0x200b)) + "\nd"
	if got := output.Clean(in); got != "a[31mbc d" {
		t.Errorf("clean = %q", got)
	}
}

func TestCommitsOnAMainWithoutUpstream(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "branch", "--unset-upstream", "main")
	quiet(t, b.build(nil)) // everything is on the remote, whoever the branch follows
	b.commit(time.Now(), "app", "b.txt", "x\n", "feat: b")
	want(t, "needs you", b.build(nil).NeedsYou, "app main: 1 commit not pushed, and the branch has no remote copy to follow")
}

// git switch --track main makes a branch that follows the local main.
func TestABranchThatFollowsALocalOneIsNotClosed(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "switch", "-q", "--track", "-c", "feat/x", "main")
	b.commit(time.Now(), "app", "b.txt", "1\n", "b1")
	want(t, "in progress", b.build(nil).InProgress, "app feat/x: 1 commit not in main, branch never pushed")
}

func TestAGitDirectoryKeptElsewhere(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	if err := os.MkdirAll(filepath.Join(b.dir, "split"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.git("split", "init", "-q", "-b", "main", "--separate-git-dir", filepath.Join(t.TempDir(), "g"))
	b.commit(yesterday, "split", "a.txt", "1\n", "a")
	b.git("split", "switch", "-qc", "feat/x")
	b.commit(time.Now(), "split", "b.txt", "1\n", "b")
	b.write("split", "c.txt", "x")
	// The same, for a bare repository with a work tree next to it.
	b.git("app", "clone", "-q", "--bare", filepath.Join(b.dir, "app"), filepath.Join(b.dir, "bare"))
	b.git("bare", "worktree", "add", "-q", "-b", "agent/1", filepath.Join(b.dir, "tree"))
	b.write("tree", "n.txt", "x")
	// A submodule belongs to the repository around it.
	b.git("app", "-c", "protocol.file.allow=always", "submodule", "add", "-q", filepath.Join(b.dir, "split"), "sub")
	b.git("app", "commit", "-qm", "sub")
	b.git("app", "push", "-q")

	rep := b.build(nil)
	if len(rep.Problems) > 0 || rep.Repositories != 3 {
		t.Errorf("%d repositories, problems %q", rep.Repositories, rep.Problems)
	}
	got := map[string]bool{}
	for _, it := range rep.InProgress {
		got[it.Repo+" "+it.Branch+": "+it.What] = true
	}
	for _, line := range []string{"split feat/x: 1 commit not in main", "split feat/x: 1 file not committed", "bare agent/1: 1 file not committed"} {
		if !got[line] {
			t.Errorf("%q is missing from %v", line, got)
		}
	}
}

func TestADirectoryThatCannotBeListedIsSaid(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	closed := filepath.Join(b.dir, "closed")
	if err := os.Mkdir(closed, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(closed); err == nil {
		t.Skip("this user can read everything")
	}
	if rep := b.build(nil); len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "closed") {
		t.Errorf("problems = %q", rep.Problems)
	}
}

func TestWithoutARemoteThereIsNothingToPush(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	b.git("app", "remote", "remove", "origin")
	b.commit(yesterday, "app", "b.txt", "x\n", "feat: b")
	quiet(t, b.build(nil))
}

// The remote of these repositories is a directory, and there is no forge to name.
func TestADirectoryIsNotAForge(t *testing.T) {
	b := newBench(t)
	b.repo("app")
	if rep := b.build(func(o *Options) { o.Online = true }); len(rep.PullRequestsNotAsked) != 0 || len(rep.Problems) != 0 {
		t.Errorf("not asked %q, problems %q", rep.PullRequestsNotAsked, rep.Problems)
	}
	b.git("app", "remote", "set-url", "origin", "https://forge.example/ann/app.git")
	if rep := b.build(func(o *Options) { o.Online = true }); len(rep.PullRequestsNotAsked) != 1 || !strings.HasPrefix(rep.PullRequestsNotAsked[0], "forge.example: ") {
		t.Errorf("a forge that fab does not know is not named: %q", rep.PullRequestsNotAsked)
	}
}
