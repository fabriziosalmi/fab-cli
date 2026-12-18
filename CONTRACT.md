# fab CLI Contract

This document defines the behavioral contracts of `fab`. Automated tests hold most of its rules in place; where a rule and the code disagree, it is a bug.

## 1. Exit Codes

| Code | Meaning |
|------|---------|
| `0` | Success. |
| `1` | Caller error (unknown command/flag, invalid config/registry), environment error (missing binary, blocked by Airgap posture), or native command failure. |
| `130` | A native command waiting on input (`fab mcp`, `fab explain`), or `fab gate` while its checks run, was stopped by `SIGINT` or `SIGTERM`. |
| `N` (pass-through) | When `fab` dispatches to a registered sub-tool or `fab-*` plugin, `fab` exits with the exact exit code returned by the child process. If terminated by a signal `S`, `fab` returns `128 + S`. |

## 2. Global Flags

Global flags apply to `fab` itself and MUST appear before the subcommand or tool name. Everything after a dispatched tool name is forwarded verbatim to the sub-tool without parsing.

| Flag | Default | Description |
|------|---------|-------------|
| `--json` | `false` | Emit structured JSON output for native `fab` commands. |
| `--online` | `false` | Opt in to network access for this single invocation (overrides default `airgap`). |
| `--config <dir>` | `$XDG_CONFIG_HOME/fab` or `~/.config/fab` | Override user configuration directory (where local private registry lives). |
| `--sandbox`, `--jail`, `--airgap-strict` | `false` | Limits on the tool, the plugin, the recipe or the chat tools that `fab` starts. On a native command other than `cmd` they are `ERR_USAGE`: a limit that is asked for and not applied is worse than an error. `--airgap-strict` sets proxy variables that lead nowhere: it stops a tool that reads them, and the chat tools stay offline with it, also with `--online`. |
| `--version`, `-v` | - | Print `fab` version metadata and exit `0`. |
| `--help`, `-h` | - | Print usage and exit `0`. |

## 3. JSON Envelope Schema (`--json`)

Every native `fab` command invoked with `--json` writes a single JSON object to `stdout` and nothing else on `stdout`. Human diagnostics never pollute `stdout` in `--json` mode.

- Help and the completion script are in `data.text`. `fab --json` alone is `fab --json status`.
- `fab --json cmd <id> --exec` runs the command and then answers with `mode: "exec"`, `exit_code`, `stdout` and `stderr`. Each stream is kept up to 8 MiB, and `truncated` says when there was more. `fab` exits with the code of the command.
- A registered tool or a plugin writes its own output: `--json` before its name does not change it.

```json
{
  "schema": "fab-cli-v1",
  "command": "status",
  "ok": true,
  "posture": "airgap",
  "data": {},
  "error": null
}
```

Fields:
- `schema` (string, required): always `"fab-cli-v1"`.
- `command` (string, required): canonical native command name.
- `ok` (bool, required): `true` on exit `0`, `false` on non-zero exit.
- `posture` (string, required): active network posture (`"airgap"`, `"airlock"`, or `"online"`).
- `data` (object, optional): command-specific structured payload.
- `error` (object or null): when `ok` is `false`, contains `{"code": "<MACHINE_CODE>", "message": "<human explanation>", "hint": "<what to type next>"}`. `hint` is omitted when there is nothing useful to suggest. Without `--json` it is the `try:` line on `stderr`.

Error codes:
- `ERR_USAGE`: invalid arguments or unknown command.
- `ERR_AIRGAP_BLOCKED`: operation requires network while posture is `airgap`.
- `ERR_TOOL_MISSING`: registered tool executable not found on `PATH` or managed bin directory.
- `ERR_REGISTRY_INVALID`: malformed local registry or duplicate alias collision.
- `ERR_RUNTIME`: unexpected execution failure.
- `ERR_VERDICT`: the command did its work and the result is negative (a gate that fails, nothing found, a receipt that is not valid). The reason is in `data`.

A word that a command does not take is `ERR_USAGE`, never ignored.

What `fab` did not write itself (articles, definitions, repository documents, recipes, data packs, findings, the answers of the chat tools, release tags) loses its control and invisible characters when it is loaded, after its digest is checked. The output of a tool or of a recipe that runs is passed on as it is.

## 4. Network Posture Contract

`fab` enforces a three-state network posture:

1. **`airgap` (default)**: `fab` itself makes 0 network requests, and the processes it starts cannot open outbound connections where the platform allows it (see below). Any native command or registry entry marked `"network": "required"` is blocked with exit code `1` and error code `ERR_AIRGAP_BLOCKED` unless `--online` or `FAB_ONLINE=1` is set.
2. **`airlock`**: 1-shot controlled sync (`fab airlock`), records SHA256 digests, reports diffs, and immediately returns to `airgap`. The digests detect later changes on disk: altered or unlisted files are refused at load. They do not prove who published the content. A remote sync is unsigned (TLS only) and therefore never installs executable code (`tools.js`).
3. **`online`**: explicit opt-in via `--online` flag or `FAB_ONLINE=1` environment variable.

Per-tool network declaration in the registry:
- `"offline"`: runs in `airgap` posture.
- `"optional"`: runs in `airgap` posture, without network. If it fails, `fab` prints the `--online` form to use. `fab-*` plugins are treated as `"optional"`.
- `"required"`: blocked by `fab` in `airgap` posture unless `--online` or `FAB_ONLINE=1` is passed.

### Asking to go online

When a registry tool marked `"required"`, a shortcut such as `fab dns <host>` or a live connector needs the network, `fab` asks `Go online for this run? [y/N]` and says which hosts get what, or which command runs. It asks only a person: stdin and stderr must be a terminal, without `--json`, `--print`, `--dry-run`, `--copy` or `--airgap-strict`. Only a yes counts, for that one run. Everybody else gets the refusal above. `install`, `upgrade`, `airlock` and `eu-check` never ask.

### Who enforces the airgap

`fab posture --json` reports it in `data.enforcement.level`:

| Level | Meaning |
|-------|---------|
| `kernel` | macOS: every child runs under a Seatbelt profile that denies outbound IPv4/IPv6 and DNS. Loopback and unix sockets stay open. |
| `inherited` | `fab` already runs inside a sandbox without outbound network. |
| `declared` | Linux and any system without a usable `sandbox-exec`: nothing enforces it. `fab` warns on `stderr` before running a tool that may use the network. |

A child cannot have macOS start something for it either: the profile denies LaunchServices (`open`) and new `launchd` jobs, which would run outside it. The profile of `--jail` has the same two rules.

Every `git` that `fab` starts runs without network in any posture, without hooks, without `fsmonitor` and without replaced objects, and ignores the settings of the repository that let an edit go unseen.

Outside the limit, by design:
- The test command that `fab ship` runs. It is the owner's own command and may target a remote host.
- Local daemons reached through loopback or a unix socket (Docker, a local proxy): they have their own network access.
- `/bin/ps` and `/usr/bin/top`, which macOS refuses to start in a sandbox because they are setuid, and `/usr/bin/log`, which refuses to run in one.
- `launchctl list`, with exactly this argument and only when `fab` starts it itself: `launchctl` does not work in a sandbox, and as a general exception it would let a tool start a job outside the airgap.
- A tool that creates its own Seatbelt sandbox fails in `airgap`, because profiles do not nest. Run it with `--online`.

## 5. Two-Tier Registry Schema

`fab` merges two registry layers at startup:

1. **Core public registry** (embedded in the `fab` binary): public, stable tools.
2. **Local user registry** (`<config_dir>/registry.json`, optional, never committed to the public repo): private, unpublished, or local-editable tools (e.g., `git-infra`).

Rules:
- A local entry with the same `name` as a core entry overrides it (useful for pointing a public tool to a local editable checkout).
- `install.method` is `binary` (a release of `repo`), `uv` (`package` from PyPI, `repo`, or a local `path`) or `path`: `fab` does not install it and says where it comes from.
- Duplicate aliases across different tools are rejected with `ERR_REGISTRY_INVALID`.
- Native `fab` command names (`list`, `status`, `doctor`, `version`, `help`, `posture`, `airlock`, `gate`, `ship`, `guard`, `today`, `gaps`, `explain`, `verify`, `eu-check`, `repo`, `define`, `find`, `register`, `completion`, `mcp`, `ask`, `code`, `cmd`, `porta`, `ctx`, `install`, `upgrade`) are reserved and cannot be hijacked by registry aliases.
- A name (of a tool, an alias, a recipe, a domain, a parameter, a data pack, a plugin, a profile) starts with a letter or a digit and has at most 64 letters, digits, dots, dashes and underscores. A registry or a pack with another one is refused: these names end up in the completion script, which a shell runs.

### Tool Entry Schema

```json
{
  "schema": "fab-registry-v1",
  "tools": [
    {
      "name": "proxxx",
      "aliases": ["pve"],
      "binary": "proxxx",
      "layer": "infra",
      "visibility": "public",
      "description": "Rust TUI and CLI cockpit for Proxmox VE and PBS",
      "install": {
        "method": "binary",
        "forge": "github",
        "repo": "fabriziosalmi/proxxx"
      },
      "network": "optional",
      "capabilities": {
        "tty": true,
        "json": true,
        "sarif": false,
        "mcp": false
      },
      "doctor_args": ["--version"],
      "env_prefix": "PROXXX_"
    }
  ]
}
```

## 6. Pass-Through and `fab-*` Plugin Discovery

Resolution order for `fab <target> [args...]`:

1. **Native command**: exact match against built-in `fab` commands.
2. **Registry match**: match against `name` or any entry in `aliases` (merged core + local registry).
3. **PATH plugin discovery**: search `PATH` for an executable named `fab-<target>`.
4. **Value**: a port, a CIDR or a five-field cron expression as the only argument. An invalid cron expression is `ERR_USAGE`. Months and days of the week can be names (`JAN`, `MON`).
5. **Recipe domain or alias** (`net`, `sys`, `app`, `sec`, `pve`, `dns`, `disk`, ...), **data pack**, **chat tool**.
6. **Mistyped command**: a single word, a command followed by a flag, or a command followed by a registered tool, close to a known name: exit `1` with `ERR_USAGE` and the corrected line in `hint`. A script never receives an article in place of a command.
7. **Question**: everything else is searched offline (see section 9).

When executing a matched tool or `fab-*` plugin:
- Binary lookup checks `$XDG_DATA_HOME/fab/bin` (default `~/.local/share/fab/bin`) first, then `PATH`.
- `stdin`, `stdout`, and `stderr` are attached directly to the parent terminal/pipes.
- `SIGINT`, `SIGTERM`, and `SIGWINCH` are forwarded to the child process.
- The child exit code is returned verbatim by `fab`.

## 7. Installation and Lockfile Contract (`install` / `upgrade`)

- Both `fab install` and `fab upgrade` are blocked in `airgap` posture (`ERR_AIRGAP_BLOCKED`) unless `--online` or `FAB_ONLINE=1` is set.
- Every download is over `https`, redirects included. Plain HTTP is accepted only from this machine. The same holds for `fab airlock --url`.
- `--pubkey` is checked before anything is downloaded and in a dry run too: a key that cannot be read, or a release without a signature, is an error. `--sha256` wants 64 hexadecimal characters.
- Static binary installs (`method: "binary"`) require a verified SHA256 digest from release checksum assets or `--sha256`. Missing or mismatched digests fail closed and never write to the managed bin directory. A digest without a file name counts only in `<asset>.sha256`, and two that disagree are an error.
- `fab` opens `.tar.gz`, `.tgz` and `.zip`, and takes plain binaries. What comes out must begin as a program of this system (Mach-O, ELF or a script): anything else is an error and is not installed.
- An install with `uv` fails when `uv` did not leave the program of the tool.
- Python tool installs (`method: "uv"`) delegate to `uv tool install` (`--force` on upgrade). `uv` checks neither a digest nor a signature, so `--sha256` and `--pubkey` are errors there, and so is `--version` for a tool installed from a local directory.
- Successful installs record version, method, binary path, source URL, the SHA256 of the downloaded asset (`sha256`) and, for binaries, the SHA256 of the installed file (`bin_sha256`) in `<config_dir>/lock.json` (schema `fab-lock-v1`).
- `fab doctor` exits `1` when a tool does not start, when one of your registry is missing, and when one that `fab` installed is gone. A tool of the catalog that was never installed is listed as `missing` and is not a fault.
- `fab doctor --verify-lock` compares `bin_sha256` with the file on disk. A mismatch fails, and so does an entry without `bin_sha256` (installed by v1.1.0 or earlier): reinstall it with `fab --online upgrade <tool>`.

### Signatures (`fab verify`)

- The artifact, the key and the signature are regular files: a pipe, a device or a directory is an error. The limit is 1 GiB for the artifact and 64 KiB for the other two.
- `public_key_sha256` says which key was used. `public_key_hex` is there only when the key was typed on the command line: a key file may hold something else, and it is not repeated.

### Environment profiles (`fab ctx`)

- `ctx set` refuses a value that looks like a secret, by its name (`TOKEN`, `PASSWORD`, `AUTH`, ...) or by its shape (known prefixes, private keys, a URL with a password, long random strings), and does not repeat it. `--secret-ref` takes the place of a secret (`provider://path`) and refuses the secret. It is a filter on the form of the words, not a guarantee.
- A secret that is already in `contexts.json` is shown as `[hidden]`.
- Two commands at the same time both keep their change (`.contexts.lock`).
- Over MCP, `fab_ctx` gives the names of the profiles and of their variables, never the values.

### Jail (`--jail`, macOS)

- Writes are limited to the current directory and a private temporary directory, for every stage of a pipeline.
- Credential stores (`~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, `~/.docker`, `~/.config/{fab,gh,glab-cli,gcloud}`, `~/Library/Keychains`, `~/.netrc`, `~/.npmrc`, `~/.pypirc`, `~/.git-credentials`) are never readable.
- `~/Documents`, `~/Desktop` and `~/Downloads` are readable only for the part that is the current directory.
- `fab` refuses to start a jail from the home directory, from a parent of it, from inside a credential store, or from a directory that has one inside.

### Ship verdicts (`fab ship`)

| `verdict` | `ready` | Exit | Meaning |
|-----------|---------|------|---------|
| `green` | `true` | `0` | Registered tests passed, every gate check ran and none failed. |
| `partial` | `true` | `0` | Tests passed, but some gate checks did not run. |
| `dry-run` | `false` | `0` | Preflight only: nothing was executed. |
| `blocked` | `false` | `1` | Anything else; see `reason`. |

A run stops after 30 minutes.

The tests and the gate run at the top of the work tree, wherever the command is started. The name of the repository is the one of that directory, or of the main repository in a linked work tree.

### Ship receipt (`fab ship --check`)

Every run that executes the tests inside a git work tree leaves a receipt, `fab-receipt-v1`, in the git directory of that work tree (`.git/fab/ship.json`, mode `0600`), with the full test output beside it (`ship.log`). It records the commit, the git tree id of the tested content, the command, its exit code, the gate checks, the duration and the SHA256 of the log. A dry run neither writes nor removes it.

`fab ship --check` runs no test and exits `0` only for `valid`:

| `state` | Meaning |
|---------|---------|
| `valid` | The content is the one that was tested, the registered command is the same, and the repo may still ship. |
| `expired` | A tracked or new file differs, the registered command changed, or `git-infra` no longer confirms the repo. |
| `failed` | The last run did not pass, its log was altered, or `--strict` was asked and the gate was partial. |
| `missing` | No run here, an interrupted run, the tests of another repo, or not a git work tree. A receipt taken with `--repo NAME` counts only with the same `--repo`, and not for `fab guard`. |

- The receipt follows the content, not the commit: committing exactly what was tested keeps it valid. `--commit REV` judges a commit instead of the work tree, and then a receipt taken in any work tree of the repository counts.
- Files marked `assume-unchanged` or `skip-worktree` are read from disk all the same. A nested repository with uncommitted changes gets no receipt, and neither does one at another commit that its settings tell git to ignore.
- A work tree that lacks files of its own tree gets no receipt: a sparse checkout, or a submodule that was not fetched, at any depth. The message names the path and the command that brings it back.
- When the content changes while the checks run, the verdict is `blocked`.
- `fab` does not write to the index or to the object database of the repository.
- Not covered: files that git ignores, the versions of the tools installed on the machine, and the remote host when the registered command targets one.
- It is a record, not a signature: whoever can write to `.git` can forge it.

### Push guard (`fab guard`)

`fab guard on` writes a `pre-push` hook in the hooks directory of the repository, shared by all its work trees. For every branch and tag of a push, the hook wants a `valid` receipt for the commit that goes out, as `fab ship --check --commit` judges it. A receipt taken in any work tree of the repository counts.

| `state` | Meaning |
|---------|---------|
| `on` | The hook is there, exactly as `fab` writes it. |
| `off` | There is no `pre-push` hook. |
| `other` | There is one that `fab` did not write, that was changed, or that git skips because it is not executable. |

- `on` refuses a repository without a registered test command, and one whose `core.hooksPath` is outside its git directory.
- `on` and `off` never change a hook in state `other`. `status` exits `0` only for `on`.
- Whatever the hook cannot establish stops the push: `fab` or `git-infra` missing, an unreadable receipt, unexpected input.
- Deletions pass. Only the last commit of each ref is judged, not the ones before it.
- Not covered: `git push --no-verify`, pushes from other clones, and merges done on the forge.

In a linked work tree, `fab ship`, `fab gate` and `fab guard` use the name of the main repository, the one `git-infra` knows. A repository that git refuses to read is an error, not a directory without git.

### Questions without an answer (`fab gaps`)

`fab <question>` and `fab --json <question>` add a line to `gaps.jsonl` in the data directory of `fab` (mode `0600`) when nothing answers: exit code `1`, and no candidate picked at the terminal. The text says so.

- A line has the time, the question (at most 200 characters, without control characters) and who asked: `person` at a terminal, `script` otherwise. What looks like a password, a token or a key is replaced with `[hidden]`; this is a filter on the form of the words, not a guarantee.
- Nothing sends the file anywhere. It is not exposed over MCP, and the questions that agents ask over MCP are not noted.
- `fab gaps` groups the questions that share most of their words, and asks again the 20 it shows: `answered` is `true` when a newer recipe or article answers.
- `fab gaps add <question>` notes one that got a wrong answer. `fab gaps clear [number]` forgets one need or all of them.
- Above 512 KiB the older half is dropped. `FAB_NO_GAPS=1` stops the notes.

### State of the repositories (`fab today`)

`fab today` writes nothing in the repositories it reads: no fetch, no refresh of the index, no object. It looks at the repositories that `git-infra` lists and has not decommissioned, at the git repositories in the same directories, and at all their linked work trees; with `--dir`, only at what is in that directory, two levels deep.

| List | What goes there |
|------|-----------------|
| `needs_you` | Commits on the default branch that are not pushed; open pull requests of other people, however old; those of the owner with activity in the last 14 days |
| `blocked` | A merge, rebase, cherry-pick or revert left half way; a `fab ship` that did not pass; a GitLab merge request of the owner with conflicts |
| `in_progress` | Uncommitted files, branches whose work is not in the default branch, drafts |
| `done` | Commits that reached the default branch, without those of bots |
| `left_behind` | Unfinished work with no activity in the window of `--since` (default 24 hours) |
| `bots` | Open pull requests of bots |

- A branch counts as merged when its remote copy was deleted, when merging it would change nothing, or when the same changes are already there (rebase).
- `left_behind` covers the branches with no recent commit only with `--all`; `old_branches_read` says which.
- In airgap no forge is asked, `pull_requests_asked` is `false` and the text says so. Remote branches are as of the last fetch. CI results are never read.
- `pull_requests_not_asked` says which repositories no forge was asked about: those of other owners, and those on a server that is neither GitHub nor GitLab. It is not a failure, and the text says it too.
- A default branch that follows no remote branch is compared with everything the remotes have. A branch that follows a local one counts as not pushed.
- Whatever cannot be read is in `problems`, a repository that `git-infra` lists and is not there included, and the exit code is `1`: the lists may miss something.
- With no repository to look at there is no report: it is an error, and the exit code is `1`.
- Titles, branch names and commit subjects are printed without control and invisible formatting characters.
- It is not exposed over MCP: it names every repository of the machine.

### Gate verdicts (`fab gate`)

`pass`, `partial` (exit `0`, some checks did not run), `fail` and `not checked` (exit `1`, none ran). `coverage` counts the checks that ran. With `--strict` a check that cannot run is a failure: it does not count in `coverage`, and has `not_run: true`.

- A gate that is stopped has no verdict and prints no report: it says so and exits `130`. One that is out of time (2 minutes) fails.
- It refuses a directory that is not a repository and holds the whole home, before any check starts. A registry that cannot be read stops it too: it may hold a check that blocks.
- `git-infra` blocks when it says that the repository is decommissioned, and when `fab` cannot get or read its answer. A repository that it does not know is a warning.
- A check that is stopped takes with it everything it started.
- On a terminal, stderr shows which checks are running and for how long, on one line that disappears at the end. There is none with `--json`, or when stderr is not a terminal.

| Check | Command | Verdict |
|---|---|---|
| `l0-git` | `lgit check .` | Read from its report, because `lgit` exits `0` whatever it finds. A finding of severity `error` fails the gate; the others are counted. No readable report is a failure. It runs on an empty database: findings ignored in the user's own one still count. Those ignored in the `.l0git.json` of the main branch do not: `fab` hands that file to `lgit` (`LGIT_CONFIG`, `{}` when the base has none), so what a branch turns off counts once it is there, and the detail says when the copy of the work tree differs. An `lgit` that does not say it read that file (before l0-git 0.4.3) fails the check, and so does a base whose copy is not a regular file. Without a base, the copy of the work tree counts. |
| `slopless` | `slopless --min-severity error "**/*"` | Advice: errors in tracked files are a `warn`, never a `fail`. `skipped` when it crashes or when none of its rules covers a file here. |
| `def0` | `def0 scan --format sarif .` | Its exit code, then what is new. Tracked files only, when `def0` can. |
| registry `gate_args` | as registered | Its exit code, then what is new if it printed a SARIF report. With `sarif` as a value of its arguments (`--format sarif`, `--sarif`), a run without a report on stdout is a failure. |

Findings that were already there do not block. When a tool fails with a SARIF 2.1.0 report on stdout, `fab` runs it again on the base and compares:

- The base is the merge base of `HEAD` and the main branch as `origin` last had it (`origin/HEAD`, `origin/main`, `origin/master`). `--base REV` takes another revision, `--all` takes none. The report has it in `base`, or says in `base_note` why there is none, and then every finding counts.
- Results of level `error` and `warning` count, `note` does not. A finding is old when the base has the same rule, in the same file, on a line with the same text. On an edited line, or in a renamed file, it is new.
- Something new is a `fail`, listed in `findings` (20 at most). Only old findings are a `warn` with their number.
- These block, old or not: errors of `l0-git` (secrets, credentials in a URL, conflict markers), a tool that could not judge, a failure whose report does not say why, a report that is not SARIF.
- A finding without a line is about the whole file, and is old only while the file is the same. One whose file or line `fab` cannot read is new.
- A finding without a line on a symbolic link is about where the link points, as `readlink` gives it, not about what is there: it is old while the link points to the same place, even when that is a directory or a file whose content changed, and new when the link points elsewhere or a regular file takes its place.
- A tool that exits `0` is judged by its report all the same: a result of level `error`, or a run that says it did not succeed, counts as a failure of the tool.
- A base that cannot be read or judged excuses nothing.

A finding that should not block is accepted in `.fab/accepted.json`, and only the copy of that file on the base counts. What a branch adds to it counts once it has reached the main branch: a change cannot let itself through, and the acceptance goes through review on its own.

```json
{"version": 1, "accepted": [
  {"tool": "def0", "rule": "D0-IDE-008", "file": ".claude", "text": "-> .agents",
   "reason": "the agents share one folder", "until": "2027-03-01"}
]}
```

- An entry lets through one finding: the same tool, rule, file and `text`, the line as the gate reads it (a link target as `-> target`, the SHA256 of a file for a finding without a line). On an edited line it no longer counts. For each new finding the report gives its entry in `accept`, without `reason` and `until`.
- `reason` is required, and `until` is a day at most 90 days ahead. After that day the finding blocks again, and the gate says that its acceptance ended.
- Only the findings of checks judged by what is new can be accepted: `def0` and the registry tools with a SARIF report. Not those of `l0-git` (secrets, credentials, conflict markers), whose own ignores are in its `.l0git.json`, nor those of `slopless`, which only advises.
- They count only where the base was compared, and not with `--all`.
- A file in the work tree that is not valid, or is not a regular file, fails the gate, so that it does not reach the main branch like that. One on the base that cannot be read accepts nothing.
- The report has `accepted`: the acceptances of the base in force, the findings they let through, those that ended, those that let nothing through, and those only in the work tree. A check with accepted findings says how many in its detail, and so does the receipt of `fab ship`.

Pushed is accepted: a finding that reached the main branch without the gate is old from then on. In a pipeline on the main branch, use `--base` with the commit before the push. `fab ship` always compares with the main branch, and the receipt records the commit in `gate_base`.

The checks get no network unless `--online` is given (`fab posture` says what enforces it). `ai-dependency-guard` is not one of them: it looks package names up in their registries, so offline it has nothing to say.

### Over MCP

- `fab_ship` and `fab_gate` require `dir`, the absolute path of the repository: the server runs where its client started it.
- An argument that is unknown or of the wrong type is an error (`isError`), never ignored. So is one that does not go with the others: `commit` without `check`, `dry_run` or `env` with it.
- `fab_porta` and `fab_cmd` set `isError` when nothing matches.
- A profile (`--profile`) also holds for `fab_find` in `--progressive` mode.
- `fab_ship`, `fab_gate` and `fab_eu_check` run beside the other requests, and their answers may come out of order. Four run at the same time, the others wait. `notifications/cancelled` stops the run and everything it started, and gets no answer. `SIGINT` and `SIGTERM` do the same for every run.
- The client needs a tool timeout longer than the registered tests; `fab` stops a run after 30 minutes.
- The server finds `git-infra` and the gate tools on its own `PATH`. An application started from the Finder has a short one: set `PATH` in the client configuration.

## 8. Command Dictionary & Operational Graph (`fab cmd`)

The deterministic command dictionary and operational graph (`schema: "fab-recipes-v1"`) is specified in [docs/RECIPES_SPEC.md](docs/RECIPES_SPEC.md). Key contractual guarantees:
- Three-layer merge: embedded core -> Airlock packs (`~/.local/share/fab/knowledge/recipes/`, SHA256 verified) -> local user overrides (`~/.config/fab/recipes.json`, `*os.Root` confined). A pack adds recipes and cannot replace one of the core: `fab airlock --recipes` refuses it. `recipes.json` can.
- Typed parameter validation (`host`, `url`, `port`, `cidr`, `pid`, `iface`, `service`, `path`, `pattern`, `int`, `enum`) with shell-free `argv` / `os.Pipe` execution (zero `/bin/sh -c` interpolation).
- A value cannot turn into something else: one that begins with a dash where the tool would read an option, a path with a `name:` in front (unless the parameter is `remote`), and a `%` in the name of a file to write are errors. So is a word that the recipe has no parameter for.
- A shortcut (`fab disk`, `fab dns <host>`) runs at once only when its recipe is one that `fab` ships, only reads, and the posture allows its network. The recipe of a pack or of `recipes.json` is shown, and runs with `--exec`. A shortcut of `fab` cannot be taken by another recipe, and one of `recipes.json` comes before one of a pack.
- A number of a question that the command does not have is shown as `not in the command`, and is in `unused` with `--json`.
- Print-first by default; `--exec` is opt-in, respects `airgap`/`--online`/`--sandbox`/`--jail`, requires `--yes` for `risk: "mut"`, never writes over the file that a recipe declares in `creates`, and is never enabled over MCP (`fab_cmd` is strictly read-only).

A data pack is loaded only with its `manifest.json` and the digests in it; without them it is an error, and `fab airlock --datapacks <dir>` syncs it again.

### Findings (`fab explain`)

It reads SARIF 2.1.0, the JSON of gitleaks and semgrep, JSON with `findings`, `issues` or `results`, and plain text with one finding per line. A report without findings exits `0` and says so, unless it also says that the tool failed or left something out: that is an error. No input, JSON that is cut or that it does not know, and more than 64 MiB on `stdin` are errors.

## 9. Answers

`fab <question>`, `fab ask`, `fab code`, `fab find` and the MCP tools `fab_ask`, `fab_code`, `fab_find` share one search over the synced knowledge, the recipes and the registry. It is deterministic, offline and uses no model.

- Exit `0` only when a result is stated as the answer. For an article that takes two things: its titles and keywords cover enough of the question, weighted by how rare each word is, and the question is close to one the article is known to answer. Otherwise `fab` lists the closest topics on `stderr`, writes nothing on `stdout`, and exits `1`. With `--json` and over MCP the same verdict is the `answered` field.
- A question about how to do something is not answered by an article that only defines a term, and a question about a meaning is not answered by a command.
- Only when `stdin` and `stderr` are both a terminal, and without `--json`, `fab` asks which topic to show; the exit code is then `0` if one is picked.
- The command cards of `fabgpt-faq` (`cmd/...`) are articles whose text is a command. `fab` shows them and has no option to run them.
- A question never starts a command. When a recipe fits, `fab` prints the line to type.
- `--exec`, `--yes` and `--copy` among the words of a question are not part of it and do nothing. `fab` shows the same answer, says so on `stderr` with the `fab cmd` line that runs (or copies) the command by its id, or the `fab cmd <words>` search that lists the ids when the answer has no command, and exits `1` with `ERR_USAGE`. With `--json` it is the `error` of the envelope, whose `report` still has the answer.
- Knowledge that fails its digest check is left out of the search and reported as a warning. Knowledge that was never synced is named, with the command that syncs it.

`fab eu-check` verdicts: `PASS`, `FAIL`, `PARTIAL` (exit `0`, some checks could not run) and `NOT CHECKED` (exit `1`, none ran). `coverage` counts the checks that ran. With `--strict` a check that cannot run is a failure: it does not count in `coverage`, and has `not_run: true`.
