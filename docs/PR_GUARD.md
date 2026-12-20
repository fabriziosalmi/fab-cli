# Pull requests to other people's repositories

`fab guard pr` stops an agent that opens a pull request on a repository that is not yours or of one of your organizations, unless the request follows the rules below. It runs as a `PreToolUse` hook of Claude Code on the `Bash` tool: Claude Code writes the tool call on its stdin, and an exit code `2` stops the call and gives the reason, written on stderr, to the agent.

The rules were approved on 2026-12-19. The numbers are constants in `internal/guard/pr.go`; change them there and here together.

## Whose repository

A repository is yours when its owner is the account that `gh` is logged in with (`gh api user`), or one of the organizations of that account (`gh api user/orgs`), as GitHub says at the time of the check. A pull request to such a repository passes without any rule.

The target is the `--repo` (`-R`) of the command, or `GH_REPO`. Without them, the target comes from the remotes of the directory the command runs in, and fab accepts it only when every GitHub remote is yours and none is a fork of somebody else's repository: in a fork, `gh` may open the pull request upstream. In every other case it asks for `--repo OWNER/REPO`. Only `github.com` is judged; any other host is stopped.

## The rules

| Rule | What it asks | Where fab reads it |
|---|---|---|
| R1 | At most **3** new pull requests to other people's repositories in the last **7 days**, closed ones included | The search of GitHub (`is:pr author:LOGIN created:>=...`), without your own repositories. The ledger counts too, see below |
| R2 | In a repository where none of your pull requests is merged yet, at most **1** open at a time | The search: merged ones in that repository, then open ones |
| R3 | The body names an issue of the target repository (`#N`, `OWNER/REPO#N`, or its URL) that is **open** and either at least **7 days** old, or opened or answered by a maintainer | The issue and its comments. A maintainer is an author with association `OWNER`, `MEMBER` or `COLLABORATOR`, other than you. One such issue is enough. An issue of another repository, a pull request, or a closed issue does not count |
| R4 | The body has exactly one line `AI disclosure: ...`, with the text on the same line, and no `Generated with Claude Code` footer in any form | The body |

Every rule is checked, and every broken one is reported at once, with what to do: for R1, the date after which the next one may go.

A body that passes R4 can look like this:

```
Fixes #123

Short description of the change and how it was tested.

AI disclosure: drafted with an AI assistant, reviewed and tested by me.
```

## The ledger

The search of GitHub can take a while to show a new pull request, and several pull requests opened in the same minute would each see the old count. So fab writes one line to `$XDG_STATE_HOME/fab/pr-guard.jsonl` (default `~/.local/state/fab/pr-guard.jsonl`) for each pull request to somebody else's repository that it lets through. R1 counts the larger of the two, search and ledger, over the 7 days; R2 counts as open what the ledger has for the repository in the last hour. A line is written when the hook says yes, before `gh` runs: a pull request that `gh` then fails to open still counts, which errs on the side of fewer. A ledger that cannot be read stops the request.

## What fab cannot read is stopped

A `gh pr create` passes only when fab can read its target, and, on somebody else's repository, its body. On somebody else's repository it is stopped, with the reason, when:

- the body comes from `--web`, `--editor`, `--fill`, `--fill-first`, `--fill-verbose`, `--template`, `--recover`, standard input (`--body-file -`), a variable, or a command substitution other than `"$(cat <<'EOF' ... EOF)"`;
- `--body-file` names a file that does not exist yet: write it in a command before.

On any repository, your own included, it is stopped when:

- `--repo` or `GH_REPO` comes from an expansion, or the command runs in a directory set by one;
- a flag is not one of those of `gh pr create` 2.105;
- one command opens more than one pull request;
- it runs in a loop whose turns fab cannot count: a `while` or `until`, or a `for` whose list is not written out as plain words, or whose variable changes in the body. A `for NAME in WORD...` is read turn by turn, with `$NAME` set to each word;
- the command cannot be read (an unclosed quote), and it may open a pull request;
- GitHub cannot be asked: `gh` is missing, logged out, offline, rate limited. The hook gives up after 45 seconds.

`gh api` calls that create a pull request, a `POST` to `.../pulls` or the GraphQL mutation `createPullRequest`, are always stopped, on any repository: use `gh pr create`. So is a `POST` whose path fab cannot read, because a variable in it could lead to `.../pulls`: write the path out, or use a `for` loop over written words.

The commands inside a command substitution, `$(...)` or backquotes, are judged like the others: `url=$(gh pr create ...)` is a pull request. A substitution that fab cannot read, in an unquoted here-document or in `${X:-...}`, stops the command when it may open a pull request.

Every other command passes at once, without the network. On this Mac a command that is not a `gh` call costs about 5 ms, the time `fab` takes to start (median of 200 runs on 2026-12-20, the slowest 5% under 7 ms).

## Install

The hook needs the network, so it runs with `--online`. In `~/.claude/settings.json`:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          { "type": "command", "command": "fab --online guard pr", "timeout": 60 }
        ]
      }
    ]
  }
}
```

The timeout is longer than the 45 seconds fab gives GitHub, so the answer is fab's, not a timeout's. If `fab` itself fails to run, Claude Code lets the command through unless the hook has `"onFailure": "block"`, which in turn blocks every Bash command while `fab` is broken.

## What it does not cover

It stops who forgets, not who wants to pass:

- other agents and tools that do not run Claude Code hooks (Codex, Gemini, a terminal);
- MCP tools that open pull requests, and the web interface of GitHub;
- a `gh` alias, a script file that runs `gh pr create`, or `gh` started by another program;
- commits: their trailers are not read, only the body of the pull request.
