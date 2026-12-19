package guard

import (
	"reflect"
	"strings"
	"testing"
)

func TestFindPRCalls(t *testing.T) {
	heredocBody := "## Summary\nFixes #7, and it's done (really) \"quoted\" $HOME `x`\n\nAI disclosure: drafted with an AI assistant, reviewed by me."
	cases := []struct {
		name    string
		command string
		want    []PRCall // nil: no call
		blocked bool     // one call, that cannot be judged
	}{
		{name: "other command", command: "git status && go test ./..."},
		{name: "gh pr list", command: "gh pr list --state open"},
		{name: "help", command: "gh pr create --help"},
		{name: "echo of the words", command: `echo "gh pr create --repo a/b" > notes.txt`},
		{name: "plain body", command: `gh pr create --repo other/proj --title "t" --body "Fixes #7"`,
			want: []PRCall{{Dir: "/w", Repo: "other/proj", Body: "Fixes #7", HasBody: true}}},
		{name: "heredoc in a substitution, after cd", command: "cd /x && gh pr create --title \"t\" --body \"$(cat <<'EOF'\n" + heredocBody + "\nEOF\n)\"",
			want: []PRCall{{Dir: "/x", Body: heredocBody, HasBody: true}}},
		{name: "heredoc with <<- and tabs", command: "gh pr create -R o/r --body \"$(cat <<-'EOF'\n\tline one\n\tEOF\n)\"",
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "line one", HasBody: true}}},
		{name: "unquoted heredoc with no expansion", command: "gh pr create -R o/r -b \"$(cat <<EOF\nplain\nEOF\n)\"",
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "plain", HasBody: true}}},
		{name: "body of a top-level heredoc is not a command", command: "cat > /tmp/b.md <<'EOF'\ngh pr create --web\nEOF\ngh pr view 3"},
		{name: "relative cd", command: "cd sub && gh pr create -R o/r -F body.md",
			want: []PRCall{{Dir: "/w/sub", Repo: "o/r", BodyFile: "/w/sub/body.md"}}},
		{name: "body file in home", command: "gh pr create -R o/r --body-file=/h/b.md",
			want: []PRCall{{Dir: "/w", Repo: "o/r", BodyFile: "/h/b.md"}}},
		{name: "GH_REPO assignment", command: "GH_REPO=o/r gh pr create -b x",
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "short cluster", command: "gh pr create -dR o/r -bx",
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "-R before create", command: "gh pr -R o/r create -b x",
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "bash -lc", command: `bash -lc 'gh pr create -R o/r -b x'`,
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "eval", command: `eval gh pr create -R o/r -b x`,
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "group, redirections, pipe", command: `{ gh pr create -R o/r -b 'x' 2>&1; } | tee log`,
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "path of gh", command: `/opt/homebrew/bin/gh pr create -R o/r -b x`,
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "fill", command: "gh pr create -R o/r --fill", blocked: true},
		{name: "fill=false keeps the body", command: "gh pr create -R o/r --fill=false -b x",
			want: []PRCall{{Dir: "/w", Repo: "o/r", Body: "x", HasBody: true}}},
		{name: "web", command: "gh pr create -R o/r -w", blocked: true},
		{name: "editor", command: "gh pr create -R o/r -e -b x", blocked: true},
		{name: "template", command: "gh pr create -R o/r -T t.md -b x", blocked: true},
		{name: "no body", command: "gh pr create -R o/r -t title", blocked: true},
		{name: "body from a variable", command: `gh pr create -R o/r -b "$BODY"`, blocked: true},
		{name: "body from a command", command: `gh pr create -R o/r -b "$(git log -1)"`, blocked: true},
		{name: "heredoc that expands", command: "gh pr create -R o/r -b \"$(cat <<EOF\n$HOME\nEOF\n)\"", blocked: true},
		{name: "body from stdin", command: "gh pr create -R o/r -F - < b.md", blocked: true},
		{name: "repo from a variable", command: `gh pr create -R "$R" -b x`, blocked: true},
		{name: "unknown flag", command: "gh pr create -R o/r -b x --sneaky", blocked: true},
		{name: "relative body file, unknown dir", command: "cd \"$D\" && gh pr create -R o/r -F b.md", blocked: true},
		{name: "api POST to pulls", command: "gh api repos/o/r/pulls -f title=x -f head=a -f base=main", blocked: true},
		{name: "api with method and header", command: "gh api -H 'Accept: application/json' --method POST /repos/o/r/pulls", blocked: true},
		{name: "api GraphQL mutation", command: `gh api graphql -f query='mutation { createPullRequest(input: {}) { clientMutationId } }'`, blocked: true},
		{name: "api GraphQL query from a file", command: `gh api graphql -F query=@q.graphql`, blocked: true},
		{name: "api GET of pulls", command: "gh api repos/o/r/pulls --jq '.[].number'"},
		{name: "api POST elsewhere", command: "gh api repos/o/r/issues -f title=x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FindPRCalls(tc.command, "/w", "/h", nil)
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			if tc.blocked {
				if len(got) != 1 || len(got[0].Unjudgeable) == 0 {
					t.Fatalf("want one call that cannot be judged, got %+v", got)
				}
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestFindPRCallsUnreadable(t *testing.T) {
	// A command that cannot be read is an error when it may open a pull request...
	for _, c := range []string{`gh pr create -R o/r -b "unclosed`, "gh pr create -R o/r -b $(cat <<'EOF'\nx\nEOF\n", `bash -c "$X gh pr create"`} {
		if _, err := FindPRCalls(c, "/w", "/h", nil); err == nil {
			t.Errorf("%q: want an error", c)
		}
	}
	// ...and passes when it cannot.
	for _, c := range []string{`echo "unclosed`, `ls )`} {
		if got, err := FindPRCalls(c, "/w", "/h", nil); err != nil || got != nil {
			t.Errorf("%q: got %v, %v", c, got, err)
		}
	}
}

func TestFindPRCallsEnvRepo(t *testing.T) {
	got, err := FindPRCalls("gh pr create -b x", "/w", "/h", map[string]string{"GH_REPO": "o/r"})
	if err != nil || len(got) != 1 || got[0].Repo != "o/r" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestParseShellWords(t *testing.T) {
	cmds, err := parseShell(`a 'b c' "d\"e" f\ g $'h\ni' # comment` + "\nnext")
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, w := range cmds[0].words {
		texts = append(texts, w.text)
	}
	if want := []string{"a", "b c", `d"e`, "f g", "h\ni"}; !reflect.DeepEqual(texts, want) {
		t.Fatalf("got %q, want %q", texts, want)
	}
	if len(cmds) != 2 || cmds[1].words[0].text != "next" {
		t.Fatalf("got %d commands", len(cmds))
	}
}

func TestMayOpenPR(t *testing.T) {
	for text, want := range map[string]bool{
		"gh pr create -b x":                 true,
		"gh api repos/o/r/pulls -f title=x": true,
		"go test ./...":                     false,
		strings.Repeat("x", 100):            false,
	} {
		if MayOpenPR(text) != want {
			t.Errorf("MayOpenPR(%q) != %v", text, want)
		}
	}
}
