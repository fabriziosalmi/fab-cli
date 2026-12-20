package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeGH writes a gh that answers the calls of fab guard pr. $RECENT is the
// answer to the search of the recent pull requests.
const fakeGH = `#!/bin/sh
shift
case "$*" in
  user) echo '{"login":"fab"}' ;;
  "--paginate user/orgs?per_page=100") echo '[{"login":"fab-org"}]' ;;
  *search/issues*created:*) echo "$RECENT" ;;
  *search/issues*) echo '{"total_count":0,"items":[]}' ;;
  repos/other/proj/issues/7) echo '{"state":"open","created_at":"2026-01-01T00:00:00Z","user":{"login":"x"},"author_association":"NONE","pull_request":null}' ;;
  *) echo "unexpected: $*" >&2; exit 1 ;;
esac
`

func hookInput(t *testing.T, tool, command string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"tool_name": tool, "cwd": t.TempDir(), "hook_event_name": "PreToolUse",
		"tool_input": map[string]any{"command": command, "description": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func runGuardPR(t *testing.T, online bool, stdin string) (int, string) {
	t.Helper()
	args := []string{"guard", "pr"}
	if online {
		args = append([]string{"--online"}, args...)
	}
	var out, errOut bytes.Buffer
	code := Run(args, IO{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut})
	if out.Len() > 0 {
		t.Errorf("the hook writes nothing on stdout, got %q", out.String())
	}
	return code, errOut.String()
}

func setupFakeGH(t *testing.T, recent int) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeGH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAB_ONLINE", "")
	t.Setenv("GH_REPO", "")
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	var items []string
	for i := 0; i < recent; i++ {
		items = append(items, fmt.Sprintf(`{"html_url":"https://github.com/x/r%d/pull/1","repository_url":"https://api.github.com/repos/x/r%d","created_at":%q}`,
			i, i, time.Now().Add(-time.Duration(i+1)*time.Hour).UTC().Format(time.RFC3339)))
	}
	t.Setenv("RECENT", fmt.Sprintf(`{"total_count":%d,"items":[%s]}`, recent, strings.Join(items, ",")))
	return filepath.Join(state, "fab", "pr-guard.jsonl")
}

const goodCreate = "gh pr create --repo other/proj --title t --body \"$(cat <<'EOF'\nFixes #7\n\nAI disclosure: drafted with an AI assistant, reviewed by me.\nEOF\n)\""

func TestGuardPRLetsOtherCommandsThrough(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no gh: a call to it would fail
	for _, in := range []string{
		hookInput(t, "Bash", "go test ./..."),
		hookInput(t, "Bash", "gh pr list"),
		hookInput(t, "Read", "gh pr create --web"),
		"not json at all",
		// A CVE request for two advisories: POSTs that open no pull request.
		hookInput(t, "Bash", "gh secret delete T\nfor g in GHSA-a GHSA-b; do\n  gh api -X POST repos/o/r/security-advisories/$g/cve -i\n  gh api -X POST repos/o/r/security-advisories/$g/cve\ndone"),
	} {
		if code, msg := runGuardPR(t, true, in); code != 0 || msg != "" {
			t.Errorf("%s: exit %d, %q", in, code, msg)
		}
	}
}

func TestGuardPRStopsWhatItCannotJudge(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for in, want := range map[string]string{
		hookInput(t, "Bash", "gh api repos/other/proj/pulls -f title=x"):                         "gh api may open a pull request",
		hookInput(t, "Bash", `gh pr create -R o/r -b "unclosed`):                                 "cannot be read",
		`{"tool_name": "Bash", "tool_input": {"command": "gh pr create`:                          "cannot read the hook input",
		hookInput(t, "Bash", "gh pr create -R a/b -b x; gh pr create -R c/d -b y"):               "more than one pull request",
		hookInput(t, "Bash", "for r in a/b c/d; do gh pr create -R $r -b x; done"):               "more than one pull request",
		hookInput(t, "Bash", "gh api -X POST repos/o/r/$A/cve; gh api -X POST repos/o/r/$B/cve"): "write the path out",
	} {
		code, msg := runGuardPR(t, true, in)
		if code != 2 || !strings.Contains(msg, want) || !strings.HasPrefix(msg, "fab guard: pull request stopped") {
			t.Errorf("%s: exit %d, %q, want %q", in, code, msg, want)
		}
	}
}

// A body that fab cannot read stops a pull request to somebody else's
// repository, where the rules need it, and not one to your own.
func TestGuardPRBodyUnreadStopsOnlyOnOthersRepositories(t *testing.T) {
	setupFakeGH(t, 0)
	for in, want := range map[string]string{
		hookInput(t, "Bash", "gh pr create --repo other/proj --web"):             "--web writes a body",
		hookInput(t, "Bash", "url=$(gh pr create -R other/proj --web)"):          "--web writes a body",
		hookInput(t, "Bash", "gh pr create -R other/proj --fill"):                "no --body or --body-file",
		hookInput(t, "Bash", "gh pr create -R other/proj --template t.md"):       "--template gives a body",
		hookInput(t, "Bash", "gh pr create -R fab/tool --fill"):                  "",
		hookInput(t, "Bash", "gh pr create -R fab-org/tool --web"):               "",
		hookInput(t, "Bash", "gh pr create -R fab/tool --body-file - <b.md"):     "",
		hookInput(t, "Bash", "gh pr create -R fab/tool --title t --body \"$B\""): "",
	} {
		code, msg := runGuardPR(t, true, in)
		if want == "" {
			if code != 0 {
				t.Errorf("%s: exit %d, %q, want it to pass", in, code, msg)
			}
			continue
		}
		if code != 2 || !strings.Contains(msg, want) || !strings.Contains(msg, "to other/proj") {
			t.Errorf("%s: exit %d, %q, want %q", in, code, msg, want)
		}
	}
}

func TestGuardPRNeedsOnline(t *testing.T) {
	setupFakeGH(t, 0)
	code, msg := runGuardPR(t, false, hookInput(t, "Bash", goodCreate))
	if code != 2 || !strings.Contains(msg, "fab --online guard pr") {
		t.Fatalf("exit %d, %q", code, msg)
	}
}

func TestGuardPRPassesAndKeepsTheLedger(t *testing.T) {
	ledger := setupFakeGH(t, 2)
	code, msg := runGuardPR(t, true, hookInput(t, "Bash", goodCreate))
	if code != 0 {
		t.Fatalf("exit %d, %q", code, msg)
	}
	raw, err := os.ReadFile(ledger)
	if err != nil || !strings.Contains(string(raw), `"repo":"other/proj"`) {
		t.Fatalf("ledger %q, %v", raw, err)
	}
	// The search still says 2, but the ledger says 1 more in this repository
	// within the hour: R2 stops a second one at once.
	code, msg = runGuardPR(t, true, hookInput(t, "Bash", goodCreate))
	if code != 2 || !strings.Contains(msg, "R2 ") {
		t.Fatalf("second: exit %d, %q", code, msg)
	}
}

func TestGuardPRStopsOnRule(t *testing.T) {
	ledger := setupFakeGH(t, 3)
	code, msg := runGuardPR(t, true, hookInput(t, "Bash", goodCreate))
	if code != 2 || !strings.Contains(msg, "to other/proj:") || !strings.Contains(msg, "R1 at most 3") {
		t.Fatalf("exit %d, %q", code, msg)
	}
	if _, err := os.Stat(ledger); err == nil {
		t.Fatal("a stopped pull request went into the ledger")
	}
}

func TestGuardPROwnRepositoryPasses(t *testing.T) {
	ledger := setupFakeGH(t, 5)
	code, msg := runGuardPR(t, true, hookInput(t, "Bash", "gh pr create -R fab-org/tool -t t -b 'no rules'"))
	if code != 0 {
		t.Fatalf("exit %d, %q", code, msg)
	}
	if _, err := os.Stat(ledger); err == nil {
		t.Fatal("an own pull request went into the ledger")
	}
}
