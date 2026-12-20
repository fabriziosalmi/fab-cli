# Changelog

All notable changes to `fab-cli` are documented in this file. The versions up to v1.3.0 came before the public repository and have no tag in it.

## [Unreleased]

## [v1.4.8] - 2026-12-20

### Fixed
- `fab guard pr` lets through a pull request to your own repository whose body it cannot read, such as `gh pr create --fill`: the rules that need the body apply only to somebody else's repository. Before, such a call was stopped on any repository.
- docs/PR_GUARD.md gives the measured cost of a command that is not a `gh` call: about 5 ms, not 11 ms.

### Security
- Build fab with Go 1.26.12, 1.27.5 or later. govulncheck finds GO-2026-7049, GO-2026-7051, GO-2026-7052 (`net/http`) and GO-2026-7038 (`encoding/json`) reachable from fab built with Go 1.27.4, and older 1.26 releases are in the affected range of the first three. With Go 1.27.5 it finds no vulnerability. The README says which Go releases to use, and the project's own builds use Go 1.26.12.

## [v1.4.7] - 2026-12-19

### Fixed
- `fab guard pr` sees a pull request opened inside a command substitution, as in `url=$(gh pr create ...)` or backquotes: before, such a command was let through without being judged.
- `fab guard pr` reads a `for NAME in WORD...` loop turn by turn: a `gh api` POST whose path uses the loop variable, such as a CVE request for each security advisory, is no longer taken for a pull request, and a loop that opens two pull requests is counted as two. A pull request inside a loop whose turns cannot be counted is stopped.
- When `fab guard pr` cannot read a call, it says why, instead of reporting that the command opens more than one pull request.

## [v1.4.6] - 2026-12-19

### Fixed
- `fab guard pr` counts a link to an issue only when github.com is its own host, with no user and no port, and the link starts the word: an issue address inside another address, such as a redirect or a query, no longer counts as a reference (CodeQL `go/regex/missing-regexp-anchor`).

## [v1.4.5] - 2026-12-19

### Added
- `fab guard pr`, a `PreToolUse` hook of Claude Code on Bash: a `gh pr create` to a repository that is not yours or of your organizations is stopped, with the reasons, unless there were fewer than 3 such new pull requests in the last 7 days, the repository has none of yours open or one of yours merged, the body names an open issue of the repository that is 7 days old or was opened or answered by a maintainer, and the body has one `AI disclosure:` line and no `Generated with Claude Code` footer. What fab cannot read, or cannot ask GitHub, is stopped; `gh api` calls that open a pull request are stopped. A ledger of what it let through covers the delay of the GitHub search. The rules and the install are in `docs/PR_GUARD.md`.

## [v1.4.4] - 2026-12-18

### Security
- A branch could turn off the `l0-git` checks that judge it, the secrets scan included, by adding them to its own `.l0git.json`: `fab gate` passed with conflict markers that it blocks without that file. The gate now gives `lgit` the `.l0git.json` of the main branch (`LGIT_CONFIG`), so what a branch turns off counts once it is there, and it fails the check when `lgit` does not say it read that file. It needs l0-git 0.4.3 or later.

### Added
- `fab gate` and `fab ship` let through the findings accepted in `.fab/accepted.json` on the main branch: one entry per finding, with its tool, rule, file and line, a reason and an end at most 90 days ahead. An entry that a branch adds counts once it is on the main branch, so a change cannot let itself through. Findings of `l0-git` (secrets) and `slopless` cannot be accepted. A new finding comes with the entry that would accept it, and the report says what each acceptance did.

## [v1.4.3] - 2026-12-18

### Fixed
- `fab gate` counted as new, every time, a finding without a line on a symbolic link to a directory (`def0` D0-IDE-008 on `.claude -> .agents`), because a directory has no content to compare, and one on a link to a file (D0-AI-003 on `CLAUDE.md -> AGENTS.md`) whenever the file it points to changed. Such a finding is now compared by where the link points: it stays old while the link is the same, and is new when the link points elsewhere.
- `--exec`, `--yes` or `--copy` after a question were dropped in silence: `fab` showed the command, ran nothing, said nothing, and exited `0` when it had an answer. A question still runs nothing; it now says that the option did nothing, gives the `fab cmd` line that runs or copies the command by its id (or the search that lists the ids), and exits `1` with `ERR_USAGE`, also in the `--json` envelope.

## [v1.4.2] - 2026-12-14

The first steps say what to do next, and a check that did not run is not counted.

### Added
- How to contribute, a code of conduct, forms for issues and pull requests, code scanning and updates of the pinned actions.

### Changed
- `fab today` with no repository to look at is an error, with what to do: `git-infra` lists none, or there is none in `--dir`. It said "Nothing moved" and exited `0`.

### Fixed
- With `--strict`, `coverage` of `fab gate` and `fab eu-check` counted as run the checks that could not run: `3/3` with one tool that worked. Such a check now has `not_run: true`, also without `--strict`.
- `fab ship` and `fab guard on` on a repository that `git-infra` does not know said only "Repo not found". They say to run `git-infra scan`, as `fab gate` did.
- `fab eu-check` says what its tools miss on a new machine: the browser of `scanprivacy`, and a CertMate server for `certmate`.
- "1 repositories" in `fab today`.

## [v1.4.1] - 2026-12-14

`fab doctor` is green for who has only what they need.

### Fixed
- `fab doctor` failed for who does not have every tool of the catalog, and `--verify-lock` and `--audit-env` with it: a file that had changed could not be told from a tool that was never installed. A missing tool counts when it is in your registry or `fab` installed it.

## [v1.4.0] - 2026-12-14

`fab` states an answer only when it fits the question, and a check that could not judge is no longer a pass.

### Added
- The commands know words that mean the same, in Italian and in English: `fab shrink a video`, `fab join pdfs` and `fab impacchetta una directory` find the command that the words in its description did not.
- What a question looks for is the value of the command: `fab cerca timeout dentro i file` answers with `text=timeout`, and `fab which files mention DATABASE_URL` with `text=DATABASE_URL`. It works for the recipes that search: files, git history, and private ones that start an `ask` with "cerca", "trova", "search" or "find" and need one free text.
- A question made only of common words is compared as a whole with the phrases of the recipes: one of your own recipes can answer "what do I do today".
- A number in a question is the value of a command when its unit says so: `fab resize photo.jpg to 800px` answers with `pixels=800`. `to 25 MB` is not taken for a quality. A recipe declares the words in `units`.
- `fab merge a.pdf and b.pdf` answers with both names, in the order they are said. `append b.pdf to a.pdf` still leaves them to choose.
- The answer lists the optional values of the command with their defaults.
- What comes after "with" is for one of the values of the command, and does not count as its subject.

### Security
- `fab 10.0.0.0/24` could run a program of the current directory: a name with a slash is no longer looked up as a plugin.
- A value of a recipe could become an option of the tool (`-x`), an instruction to it (`jpg:x`), or a pattern for the file to write (`%d`). These are errors now, and so are the words that a recipe does not take, which were dropped.
- A child without network could have macOS start something for it (`open`, a `launchd` job), outside the limit. Both are denied, and `--jail` also refuses a directory that has a credential store inside.
- `--jail`, `--sandbox` and `--airgap-strict` did nothing on native commands and said nothing. They are errors there.
- `fab ctx` kept a secret in clear when only its value gave it away, repeated it in the error, and gave every value to the agents over MCP. It refuses it, hides the old ones, and MCP gets names only.
- Downloads are over `https` only, redirects included. `--pubkey` was not looked at in a dry run, and `--sha256` and `--pubkey` were ignored for the tools of `uv`.
- `fab verify` repeated the content of a file given as the key, and hung on a pipe.
- A data pack without its digests was loaded as if it were verified.
- Every text that `fab` did not write loses control and invisible characters when it is loaded. Over MCP they reached the model.
- The names in the registry and in the packs are checked: they end up in the completion script, which the shell runs.
- `git` runs without network, hooks, `fsmonitor` and replaced objects, whatever the repository asks for.
- A shortcut such as `fab disk` runs at once only a recipe that comes with `fab`. One of a data pack or of your own file is shown, and runs with `--exec`. A pack can no longer take the shortcut of a built-in recipe, nor replace the recipe under its id.
- The limits of `--jail` and `--airgap-strict` reach the chat tools (`fab meteo genova`), which ignored them. `--airgap-strict` keeps them offline also with `--online`, because the proxy variables it sets do not stop `node`.
- `fab install` refuses what is not a program of this machine: an error page, an archive of a kind it does not read, a binary of another system or processor. A digest without a name counts only in `<asset>.sha256`, and two different digests for one file are an error.
- `fab gaps` hides the passwords in URLs, in `curl -u` and after "the password is", when they have a digit or a symbol or follow a colon. It is a filter on the form of the words: a password that is a plain word stays in the file.

### Fixed
- `fab gate` passed when a tool exited `0` with an error in its SARIF report, when `git-infra` could not answer, and when the registry could not be read. A finding that it could not compare with the base counted as old.
- `fab gate` and `fab ship` started from a subdirectory or through a link used the name of that directory. `ship` judged only that directory and its receipt vouched for the whole repository.
- `fab gate` reads the level of a finding from its rule when the finding has none, and reads a report that starts with a byte order mark. A report that is cut, that cannot be read or that has no run is "could not judge", not a pass, and so is a tool that was asked for a SARIF report and printed something else.
- `fab ship` gives no receipt for a work tree that lacks files of its commit: a sparse checkout, a submodule that was not fetched, or a file that git was told to ignore inside one.
- `fab explain` said "no findings" for the report of a run that had failed, that has no list of results, or of a `semgrep` that could not read a file.
- `fab today` said nothing of a listed folder that is not a repository, of a broken `.git`, and of work trees whose repository it does not look at, those beside your repositories included.
- Over MCP, a `null` argument counted as an empty one, also inside `params`, and a request longer than 8 MiB ended the server. The answer to a request that cannot be read has `"id": null`.
- Two `fab install` at the same time could lose a record. `fab install` of a `uv` tool without a program is an error, and 32-bit ARM gets its own binary.
- A receipt taken with `--repo` of another repository was valid for this one, and for `fab guard`.
- A submodule at another commit, with `ignore = all`, got a receipt.
- A check that was stopped left its children running, and one that was cut short could pass for what it had printed.
- `fab explain` took the lines of JSON that it did not know, or that was cut, for findings, and a clean report for a missing one. It reads the reports of gitleaks and semgrep too.
- `fab today` said nothing of a default branch that follows no remote, of a repository with its git directory elsewhere, of a bare one with work trees, of one that `git-infra` lists and is gone, and of those it does not ask a forge about.
- With `--json`, the help, the completion and `cmd --exec` wrote plain text, and a negative verdict had no `error`. It is `ERR_VERDICT`.
- `fab status x`, `posture x`, `version x` and `list x` ignored the word.
- `fab "*/15,3 * * * *"` said "every 15,3 minutes", `MON` and `JAN` were not read, and nothing said that cron runs when either the day of the month or the day of the week matches.
- The range of an IPv6 network had no end.
- `fab riduci foto.jpg del 50%` did not say that the 50% is not in the command.
- Two `fab ctx` at the same time lost one of the changes.
- Over MCP, `fab_find` left out the data packs and ignored the profile in progressive mode, and `fab_ship` ignored `commit` without `check`.
- `fab gate` passed on a repository that is decommissioned in `git-infra`, with a warning that it could not read the answer. It now refuses it, and an answer that it cannot read is a failure.
- `fab ship` on a decommissioned repository says so. It was blocked, with the advice to fill in how it is tested.
- `fab today` counts the decommissioned repositories and leaves them out. They came back as repositories that `git-infra` does not know.
- `fab gate` shows which checks are running and for how long. It stayed silent until the end, and looked stuck.
- `fab gate` stopped with Ctrl-C says that there is no verdict and exits with 130. It printed a FAIL, as if the checks that were cut short had judged something.
- `fab gate` started from the home folder refuses at once. It sent the checks through every file of the user.
- `fab remove the gps from photo.jpg` left the name of the photo out: the copy that `exiftool` keeps made it look like a file to write.
- `fab 8006` and six other ports said the name of the service twice.
- `net.tls.expiry` and `sec.cert.file` failed with the `openssl` of macOS, which has no `-ext`.
- `fab install agssh` and `fab install certmate` failed: the first has release binaries now, the second is on PyPI. `l0-graph` has no release, and `fab` says where to get it.
- `fab airlock --repodocs` reads a checkout of the public `repodocs`.
- `fab porta 22 --exec` searched for "22 --exec". An unknown flag is an error.

### Changed
- The README says what works out of the box and what is synced or installed apart.
- A question about how something works, what it is for or how two things differ gets no command, not even next to the article.
- When a sentence tells something and then asks ("la ventola va a mille, chi sta macinando il processore?"), the last part can find the command alone.
- A command that does what was asked comes before a lookup that needs `--online`.
- A request to merge, approve, stop, rename, split, undo, encrypt or sign is not answered with a command that only looks.
- `fab` states fewer answers and lists more. When the question has a word that another command is about, a product or a format that the command does not mention, or asks to change something and the command only looks, the command is the first of a list and the exit code is `1`. An article far from every known way of asking for it is listed too.
- `cert`, `compress`, `hard`, `privacy`, `models`, `logs`, `audit` and `graph` are no longer names of tools in the catalog: they are words, and begin questions.
- `make install` creates `~/.local/bin` and says when it is not in `PATH`.
- `fab <domain> words` takes the words as a question when no command of the domain is about half of them.

## [v1.3.0] - 2026-12-13

`fab` knows the tools that do everyday jobs, and the gate blocks only what is new.

### Changed
- `fab gate` and `fab ship` block what is new, not what the main branch of `origin` already had. Old findings are counted as a warning. Secrets, conflict markers and a tool that cannot judge block as before. It needs a SARIF report from the tool: `def0` gives one, and a registry tool does when its `gate_args` ask for it.
- A command is the answer when it covers 60% of the question, up from half, unless the question has a value for it.
- `fab ip` prints one line for each address of this machine, without loopback and link-local ones.
- `fab net`, `fab sys`, `fab app` and the others list the line to type for each command, not its identifier.
- A request to register, renew, revoke, change or train something is not answered with a command that only looks.

### Added
- 36 recipes for everyday needs, done by tools that are already there: video, audio and images (`ffmpeg`, `magick`, `exiftool`), PDF and Markdown (`poppler`, `ocrmypdf`, `pandoc`), scripts, JSON and SQLite, secrets and vulnerable dependencies, GitHub and GitLab, files, copies and downloads. `fab comprimi ferie.mp4` answers with the line to run and the command behind it.
- 9 recipes for domains, certificates and files: the network and operator of an IP address, who registered a domain and when it expires, SPF and DMARC, the certificates issued for a domain (Cert Spotter), a certificate request with its key, whether a key and a certificate go together, DER to PEM, a favicon from an image, a text read aloud.
- `fab gaps`: the questions that had no answer, the most asked first. The list stays on this machine; `FAB_NO_GAPS=1` stops it.
- A recipe can name a tool that only has an MCP server (`agent`): `fab` says which one and what to ask.
- `fab cmd --exec` does not write over a file that is already there.
- `def0` and `l0-git` (`lgit`) are in the catalog: `fab --online install l0-git` gets the checkers of the gate.
- At a terminal, `fab meteo genova` or `fab dns example.com` asks whether it may go online for that run. Scripts, agents and `--json` get the refusal as before.
- `fab gate --all` blocks on old findings too, and `--base REV` compares with another revision. The report lists what to fix in `findings`.

### Fixed
- `fab ship --check` could say `valid` on a file changed after the tests, when the size was the same and the change came in the same second as the last `git add` or commit. `fab guard` relies on that answer.
- The line shown for a recipe that makes changes has the `--yes` it needs.
- A question about an address, `porte aperte su 10.0.0.5`, is for the recipe that takes one, not for the one about this machine.
- `fab cmd` no longer fills both paths of a recipe with the same one.
- `fab install` finds a binary that has the name of its archive, such as `lgit-darwin-arm64`.

### Removed
- `websites-monitor` and its recipe `sec.site.monitor` are no longer in the catalog. `fab --online eu-check <site>` checks a site.

## [v1.2.0] - 2026-12-13

`fab` answers questions, keeps untested code from being pushed, and does what it promises.

### Added
- `fab guard on`: a `git push` leaves the repository only with a valid `fab ship` receipt for the commit it sends. One hook covers all the work trees, and it never touches a hook that `fab` did not write.
- `fab today`: where all the repositories stand, with their work trees: waiting for you, blocked, under way, done. With `--online` also the open pull requests of GitHub and GitLab, those of bots apart. It reads only, and exits 1 when something could not be read.
- `fab ship` leaves a receipt: the content tested, the command, its result and the gate checks. `fab ship --check` tells whether it still holds and runs nothing. It expires when a file or the registered command changes, and survives the commit of what was tested. Over MCP: `fab_ship` with `check`.
- `fab <question>`: a line that is not a command, a tool or a value is searched offline, in Italian and English. Exit 0 with the answer, exit 1 with the closest topics. A question never starts a command.
- The search reads the questions, keywords, synonyms and the 427 command cards of `fabgpt-faq` (re-run `fab airlock --source <dir>` to sync them). On its question sets the right entry is first for 103 Italian questions of 128 and 103 English ones of 127; on sets never used for tuning, 45 of 75 and 18 of 28. A wrong entry is stated as the answer for 11 of 255, and 9 of 103 on the sets never used for tuning. Off-topic questions presented as answered: 1 of 170. Questions close to a subject it covers, but with no entry that answers them: 18 of 116.
- When `fab` is not sure it lists up to five candidates instead of stating one. At a terminal you pick by number; `fab ask` alone prompts for the question.
- Words typed without the space between them are taken apart.
- `fab completion zsh` also lets questions keep their `?` and apostrophes.
- `fab mcp` tells the agent when to use it (`instructions`): before a release, only a `valid` receipt lets it through.
- `hint` in the JSON error object, and a `try:` line on stderr: the next thing to type.
- `fab cmd <question>` fills in the host, port, path or record type found in the question.
- `make eval` and `make test-recipes`.

### Changed
- **Airgap is enforced, not only declared.** On macOS every tool, plugin, recipe, gate check and chat tool started in `airgap` runs under a Seatbelt profile without outbound network. Tools marked `"optional"` (for example `proxxx`) now need `--online` to reach a remote host. `fab posture` reports who enforces the limit; on Linux nobody does, and it says so.
- `fab ship --dry-run` reports `dry-run` with `ready: false` instead of GREEN. New `verdict` and `preflight_ok` fields; passing tests with missing gate checks are `partial`.
- `fab --online airlock` no longer installs `tools.js`: the host publishes no signature for that code. Use `--source`. A copy synced from a local source is kept.
- `fab gate --strict` fails when `git-infra` cannot answer.
- `fab gate` runs `def0` on git-tracked files only, when the installed `def0` has `--tracked-only` and the directory is the top of a work tree. A local build output no longer fails the gate. An older `def0` keeps scanning everything.
- MCP `fab_status` reports `enforcement`.
- `fab ship` and `fab gate` work in linked work trees: they use the name of the main repository instead of the directory name, which `git-infra` does not know. `fab ship --check --commit` accepts a receipt taken in any work tree.
- `fab` reads what the person is after, not only the subject. "ssh does not work" lists the entries about ssh problems instead of stating how to harden it; "docker container keeps restarting" gives the debugging steps, not the command that restarts a container.
- A request to change something ("open port 8080") is no longer answered with a command that only looks. JSON and MCP mark such a recipe with `aside`.
- "on my machine", "problem" and words joined without meaning ("dasolo") no longer count as the subject of a question.
- At a terminal, answers break between words and list items keep their indent. Code, tables and anything sent to a pipe or a file stay as they are.
- `fab gate` with no check run is `not checked` and exits 1. It used to pass, for example when started with a `PATH` that has none of the tools.
- `fab mcp` answers while tests or gates run, and `notifications/cancelled` stops them with everything they started. Those answers come when they are done: match them by `id`.
- MCP tools refuse unknown or mistyped arguments instead of dropping them. `fab_ship` and `fab_gate` require `dir`, an absolute path.
- `fab ship` is blocked when the code changes while the tests run. It stops after 30 minutes instead of 5 and says so. The last lines of a failed test command are printed.
- `fab ask` shows the best article in full and links to the others. `ask`, `code` and `find` exit 1 when nothing answers; JSON and MCP carry `answered`.
- `fab eu-check` reports `partial` and `coverage`. A check that cannot run is no longer a failure, except with `--strict`.
- Airgap sandbox exceptions include `/usr/bin/log` and the plain `launchctl list`, which macOS refuses to run under a profile.
- The core catalog has 34 recipes. `sec.audit.repo` is gone.

### Fixed
- `fab gate` could not run three of its checks, installed or not. `l0-git` is now called by its command, `lgit`, and judged by its report: it exits `0` even when it finds a secret. `slopless` reads the files of the repository, where `slopless .` reads none and reports them clean; its errors are advice, and a run that covered no file is `skipped`. `ai-dependency-guard` is no longer a check: it has no such command, and it needs the network.
- `fab eu-check` always failed: it called `agssh` with arguments that `agssh` does not accept.
- Recipes that failed or did not do what their title says: `pve.nodes.status`, `pve.cert.status`, `pve.cf.drift`, `app.lmget.list`, `app.logs.inspect`, `sec.agssh.check`, `sec.privacy.scan`, `sys.svc.failed` on macOS.
- `fab docker <words>` ignored the words and ran `docker ps`.
- `repodocs` and `small-worlds` were loaded without checking their recorded digests.
- `fab doctor --verify-lock` reported any file as ok. It now compares each managed binary with the digest recorded at install. Entries written by v1.1.0 or earlier have no such digest and fail until reinstalled.
- `--jail` was ignored by recipes with more than one stage.
- `--jail` started from the home directory left `~/.ssh` and the other credential stores readable.
- A `tools.js`, recipe pack or datapack missing from its manifest was loaded anyway. FAQ chunks were never checked.
- `fab mcp` and `fab explain` ignored `SIGINT` and `SIGTERM` while waiting on stdin.
- The chat tools process received every environment variable of the caller, credentials included.
- A pipeline whose last stage closes early (`head`) returned 255.
- Cron expressions out of range (`99 99 * * *`) were explained as if they were valid.
- `fab_ship` over MCP ignored the server's config directory.

### Removed
- The embedded VPS and GPU price list: it had no source. Sync a pack with `fab airlock --datapacks <dir>`; the table footer now shows the declared source.

## [v1.1.0] - 2026-12-11

Progressive MCP disclosure, public/private repo separation, data-driven cockpit UI, and zero-friction CLI extensibility.

### Added
- `fab mcp --progressive`: exposes 3 meta-tools (`fab_discover`, `fab_call`, `fab_find`) cutting `tools/list` schema overhead by 79% (`1,174 B` vs `5,593 B`), with recursive call refusal and full guardrail parity.
- `fab mcp --profile <full|gate|kb|ops>`: focused MCP tool profiles with fail-closed enforcement on `tools/call`.
- `fab register <name>` / `fab register --remove <name>`: zero-friction local CLI registration into `~/.config/fab/registry.json` (`0600`) with fail-closed validation against alias collisions and reserved commands.
- Registry-driven `fab gate`: any tool in the core or local registry declaring `gate_args` is automatically executed by `fab gate`, eliminating hardcoded private tool names from Go source.
- Open-source governance and CI: added `LICENSE` (MIT), `SECURITY.md`, and `.github/workflows/ci.yml` (`ubuntu-latest` + `macos-latest`).

### Changed
- Data-driven TTY-aware cockpit UI (`internal/ui`): status pills (`● AIRGAP`, `● PARTIAL`), progress bars (`█░`), semantic icons (`✓`, `◐`, `○`, `✗`), horizontal rules, rich `fab` / `fab st` / `fab posture` / `fab ls` / `fab doctor` / `fab gate` views, with 100% unchanged `fab-cli-v1` `--json` output.
- Positional `fab <cmd> help` now works across every native command alongside `-h` and `--help`.
- Clean public/private separation: core embedded recipes (`35` public/OS recipes) decoupled from local user `~/.config/fab/recipes.json` (`0600`).

## [v1.0.1] - 2026-12-11

Real-world UX, doctor probe, and catalog polish.

### Fixes & Improvements
- Replace `?` shortcut in dashboard/help with zsh-safe `fab f <query>` and `fab search <query>` (avoiding zsh glob `no matches found: ?`).
- Add intuitive native command aliases: `ls` / `tools` (`list`), `f` / `search` (`find`), `st` (`status`), `doc` (`doctor`), `v` (`version`).
- Fix ANSI width padding alignment in the bare `fab` mini-dashboard and `fab cmd` tables (pad plain text before wrapping ANSI color codes).
- Fix noisy/broken `fab doctor` probes: JSON-aware `summarizeProbeOutput` for `sec-audit version` (prints `sec-audit 0.2.2` instead of `{`), clean presence check for `cf-data-export`/`cf-analytics`/`cf-ip-manager`, and compact status badges.
- Add `l0-graph` (`graph`) and `websites-monitor` (`wmon`) to core public registry (14 public core tools).
- Expand `fab cmd` core catalog with public tool recipes (`sec.agssh.check`, `sec.privacy.scan`, `sec.graph.check`, `sec.site.monitor`, `app.lmget.list`) plus local `~/.config/fab/recipes.json` override support and registry-aware fallback hints.

## [v1.0.0] - 2026-12-11

Initial production release of `fab`, the unified sovereign meta-CLI and local MCP control plane.

### Core Architecture & Isolation
- Zero external Go dependencies (`go 1.25+`, stdlib-only with `*os.Root` confinement and `crypto/ed25519`).
- Three-state network posture: `airgap` (0 bytes network default), `airlock` (SHA256-verified sync returning immediately to `airgap`), and `online` (explicit `--online` or `FAB_ONLINE=1`).
- Two-tier registry (embedded public `core.json` + optional `~/.config/fab/registry.json` for private/local tools) plus git-style `fab-*` `PATH` plugin discovery.
- Transparent stdio, TTY, signal (`SIGINT`/`SIGTERM`/`SIGWINCH`), and exact exit-code pass-through.
- Process isolation flags: `--sandbox` (allowlist env scrubbing), `--airgap-strict` (loopback-blackhole proxy env), `--jail` (macOS Seatbelt `sandbox-exec` filesystem/network jail), and `--compact` (`l0-compressor` wrapper).

### Quality Gate, Ship Guardrail & Hardening
- `fab gate`: fast deterministic gate (`l0-git`, `slopless`, `ai-dependency-guard`, `def0`, plus registry `gate_args`) with explicit `coverage`, `partial` verdict, `--strict`, deterministic `stable_id`, `--gitlab-codequality`, and `--junit-out` exporters.
- `fab ship`: pre-release guardrail enforcing `git-infra` state `1`, executing the registered test command and `fab gate`.
- `fab eu-check`: parallel EU compliance and edge audit (`scanprivacy` + `agssh` + `certmate`, `--online`).
- `fab ctx`: shared environment profiles (`0600`) rejecting secret-like keys in plaintext `--env`.
- `fab doctor`: concurrent health probes (`--fast`), lockfile SHA256 verification (`--verify-lock`), and metadata-only secret-file permission audit (`--audit-env`, never opens or reads secret values).
- `fab verify`: offline Ed25519 signature and SHA256 verification of local artifacts.

### Offline Knowledge, Command Dictionary & MCP
- `fab airlock`: verified SHA256 sync for `fabgpt-faq` (`--source`), `repodocs` (`--repodocs`), `small-worlds` (`--small-worlds`), and `recipes` (`--recipes`).
- `fab cmd`: deterministic, OS/tool-aware command dictionary and operational graph (30 canonical seed recipes across `net`, `sys`, `app`, `sec`, `pve`, 10 typed parameter validators, shell-free `argv`/`os.Pipe` execution, `--graph`, `--copy`, `--exec [--yes]`).
- `fab ask`, `fab code`, `fab repo`, `fab define`, `fab porta`, `fab explain`, `fab find` (shortcut `fab ?`), and inline smart dispatch (`fab 8006`, `fab 10.0.0.0/24`, `fab "*/5 * * * *"`).
- `fab mcp`: zero-dependency JSON-RPC 2.0 (`2024-11-05`) stdio MCP server exposing 15 tools with mechanical 1:1 CLI-to-MCP parity (`TestParityMatrixCLIToMCP`).
- Daily UX: live mini-dashboard on bare `fab`, 4-section TTY-aware `--help`, 100% per-command `--help` with examples, trailing `--json` on native commands, 2nd-level shell completions (`zsh`, `bash`, `fish`), and `--copy` clipboard support.

### Verification Baseline
- `go vet ./...`: 0 warnings.
- `go test -race -count=1 ./...`: 13/13 packages PASS.
- `make test-e2e`: 17/17 hermetic sandboxed E2E suites PASS (0 host writes).
- Static analysis: 0 performance findings; `def0`: CLEAN.
- CI: green with `CGO_ENABLED=0` and `bin/checksums.txt`.
