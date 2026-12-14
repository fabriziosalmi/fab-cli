package today

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A retired repository is counted, and does not come back as a neighbour that
// git-infra does not know. The fake answers as git-infra does: the plain list
// leaves the retired ones out.
func TestRetiredRepositoriesAreNotLookedAt(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	for _, name := range []string{"app", "new", "old"} {
		if out, err := exec.Command("git", "init", "-q", filepath.Join(root, name)).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "list --json") echo '[{"name":"app","path":"%[1]s/app"}]' ;;
  "list --json --decomm 1") echo '[{"name":"old","path":"%[1]s/old","decommissioned":{"at":"2026-12-14T11:33:39.983Z"}}]' ;;
  *) exit 2 ;;
esac
`, root)
	if err := os.WriteFile(filepath.Join(bin, "git-infra"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	repos, retired, problems, err := discover(context.Background(), bin, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0].name != "app" || repos[1].name != "new" || retired != 1 || len(problems) != 0 {
		t.Fatalf("got %v, retired %d, problems %q", repos, retired, problems)
	}
}

func TestAListedRepositoryThatIsGoneIsSaid(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	if out, err := exec.Command("git", "init", "-q", filepath.Join(root, "app")).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in
  "list --json") echo '[{"name":"app","path":"%[1]s/app"},{"name":"gone","path":"%[1]s/gone"},{"name":"nowhere","path":""}]' ;;
  *) echo '[]' ;;
esac
`, root)
	if err := os.WriteFile(filepath.Join(bin, "git-infra"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	repos, _, problems, err := discover(context.Background(), bin, "")
	if err != nil || len(repos) != 1 || len(problems) != 1 || !strings.HasPrefix(problems[0], "gone: ") {
		t.Fatalf("got %v, problems %q, %v", repos, problems, err)
	}
}

func TestWhatTheForgesWereNotAskedIsSaid(t *testing.T) {
	bin := t.TempDir()
	gh := `#!/bin/sh
case "$1" in api) echo '{"login":"Ann"}' ;; *) echo '[]' ;; esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	_, notAsked, problems := pullRequests(context.Background(), map[string][]string{
		"github.com": {"ann/app", "org/one", "org/two"}, "bitbucket.org": {"ann/x"},
	})
	if len(problems) != 0 || strings.Join(notAsked, "|") != "bitbucket.org: fab asks GitHub and GitLab only|github.com: 2 repositories of other owners" {
		t.Errorf("not asked %q, problems %q", notAsked, problems)
	}
	_, notAsked, _ = pullRequests(context.Background(), map[string][]string{"github.com": {"ann/app"}})
	if len(notAsked) != 0 {
		t.Errorf("everything was asked: %q", notAsked)
	}
}

func TestASelfHostedGitLabIsAskedAboutEverything(t *testing.T) {
	bin := t.TempDir()
	glab := `#!/bin/sh
case "$*" in *merge_requests*) echo '[]' ;; *) echo '{"username":"ann"}' ;; esac
`
	if err := os.WriteFile(filepath.Join(bin, "glab"), []byte(glab), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	_, notAsked, problems := pullRequests(context.Background(), map[string][]string{
		"gitlab.example.org": {"org/one"}, "gitlab.com": {"ann/app", "org/two"},
	})
	if len(problems) != 0 || strings.Join(notAsked, "|") != "gitlab.com: 1 repository of other owners" {
		t.Errorf("not asked %q, problems %q", notAsked, problems)
	}
}

// A directory that git-infra lists is looked at, or the report says why not.
func TestWhatIsListedAndCannotBeLookedAtIsSaid(t *testing.T) {
	root, far, bin := t.TempDir(), t.TempDir(), t.TempDir()
	script := fmt.Sprintf(`set -e
git() { command git -c user.name=t -c user.email=t@example.com -c protocol.file.allow=always "$@"; }
cd %[1]s; git init -q app; git -C app commit -q --allow-empty -m 1; git -C app worktree add -q ../app-fix
git init -q %[2]s/owner; git -C %[2]s/owner commit -q --allow-empty -m 1; git -C %[2]s/owner worktree add -q %[1]s/orphan
git init -q lib; git -C lib commit -q --allow-empty -m 1; git -C app submodule --quiet add %[1]s/lib vendor
mkdir plain; mkdir -p empty/.git; mkdir dangling; echo "gitdir: %[1]s/nowhere" > dangling/.git
mkdir -p neighbour/.git; git init -q --bare bare; git -C %[2]s/owner worktree add -q %[1]s/stray; git -C lib worktree add -q ../lib-fix
mkdir unborn; git init -q unborn; rm unborn/.git/HEAD; ln -s refs/heads/none unborn/.git/HEAD
git init -q --separate-git-dir=%[2]s/apart.git apart; git -C apart commit -q --allow-empty -m 1; git -C apart worktree add -q ../apart-fix`, root, far)
	if out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	var list []string
	for _, p := range []string{"app", "app-fix", "app/vendor", "orphan", "plain", "empty", "dangling", "bare"} {
		list = append(list, fmt.Sprintf(`{"name":%q,"path":%q}`, p, filepath.Join(root, p)))
	}
	fake := "#!/bin/sh\n[ \"$*\" = 'list --json' ] && echo '[" + strings.Join(list, ",") + "]' || echo '[]'\n"
	if err := os.WriteFile(filepath.Join(bin, "git-infra"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	repos, _, problems, err := discover(context.Background(), bin, "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range repos {
		names = append(names, r.name)
	}
	if got := strings.Join(names, " "); got != "apart app lib unborn" {
		t.Errorf("looked at %q", got)
	}
	want := []string{"bare: git-infra lists it, and it is a bare repository", "dangling: its .git is not", "empty: its .git is not", "neighbour: its .git is not", "orphan: a work tree, and its repository", "plain: git-infra lists it, and it is not", "stray: a work tree, and its repository"}
	if len(problems) != len(want) {
		t.Fatalf("got %d problems: %q", len(problems), problems)
	}
	for i, w := range want {
		if !strings.HasPrefix(problems[i], w) {
			t.Errorf("problem %d is %q, want %q", i, problems[i], w)
		}
	}

	_, _, problems, err = discover(context.Background(), bin, root)
	if err != nil || len(problems) != 5 || !strings.HasPrefix(problems[3], "orphan: ") || !strings.HasPrefix(problems[4], "stray: ") {
		t.Errorf("with a directory: %q, %v", problems, err)
	}
	_, _, problems, err = discover(context.Background(), bin, filepath.Join(root, "stray"))
	if err != nil || len(problems) != 1 || !strings.HasPrefix(problems[0], "stray: ") {
		t.Errorf("a work tree as the directory: %q, %v", problems, err)
	}
}
