# fab

[![CI](https://github.com/fabriziosalmi/fab-cli/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/fabriziosalmi/fab-cli/actions/workflows/ci.yml)

One command in front of many: ask for a command in plain words, check a repository before a push, and run your tools without network unless you say so. It is a single Go binary with no dependencies, for macOS and Linux, and an MCP server for AI agents. The commands answer in English and in Italian; most of the articles that you can add are in Italian.

```sh
fab who uses port 8006             # the command to type, with the port filled in
fab comprimi ferie.mp4             # questions work in English and in Italian
fab cmd sys.disk.usage --exec      # run a command of the dictionary
fab gate                           # check this repository
fab 10.0.0.0/24                    # a value: port, CIDR, cron expression
```

`fab` uses no model. The answers come from a dictionary of commands built into the binary and from a knowledge base that you sync once and then read offline.

## Install

It needs Go 1.25 or later. Build it with a Go release that still gets security fixes, 1.26.12 or 1.27.5 and later: `net/http` and `encoding/json` in older releases have known vulnerabilities that fab reaches.

```sh
git clone https://github.com/fabriziosalmi/fab-cli.git
cd fab-cli
make install                       # builds, and installs to ~/.local/bin/fab (it must be on your PATH)
fab --online airlock               # optional: the articles behind "fab ask"
eval "$(fab completion zsh)"       # in ~/.zshrc; also bash and fish
```

The zsh completion also lets you type `?` and apostrophes in a question as they are. Without it, quote the question, or run `fab ask` alone and type it at the prompt.

## What works out of the box

| You want | You need |
|---|---|
| Commands for a need, ports, CIDR, cron, `verify`, `explain` without fixes | Nothing else. A command needs its own program (`ffmpeg`, `openssl`, ...), and `fab` says when it is missing |
| Answers with an article (`ask`, `code`), fixes in `explain` | `fab --online airlock` |
| `repo`, `define` | The two other knowledge bases, below |
| `gate` | At least one of its checkers: `fab --online install l0-git` and `fab --online install def0`. [slopless](https://github.com/fabriziosalmi/slopless) is installed from its repository: the npm package with the same name is another project |
| `ship`, `guard`, `today` without `--dir` | [git-infra](https://github.com/fabriziosalmi/git-infra), the registry that knows how each of your repositories is tested. `git-infra scan` fills it |
| `eu-check` | Its three tools, from the catalog. `scanprivacy` also wants its browser (`scanprivacy install-browser`), and `certmate` asks your own [CertMate](https://github.com/fabriziosalmi/certmate) server (`CERTMATE_URL`, `CERTMATE_TOKEN`). What cannot run is left out of the verdict, and `fab` says so |

## Questions

When the first word is not a command, a tool or a value `fab` recognises, the whole line is a question. `fab` searches offline, and answers or says that it has no answer.

A question never starts a command: `fab` prints the line and you run it. `--exec`, `--yes` or `--copy` after a question do not change that: `fab` shows the answer, says that the option did nothing, gives the `fab cmd` line to type, and exits `1`. When it is not sure, it lists what comes close instead of stating one; at a terminal you pick by number, a script gets exit `1`. Words typed without the space between them are taken apart (`rinnovouncertificato`). The questions without an answer are kept in a file on your machine (`fab gaps`), which is never sent; `FAB_NO_GAPS=1` stops it.

An answer can be wrong: read the line before you run it. On 120 questions written by a model that had not seen `fab`, a third of them about things it may not cover, and judged by another that did not know which version had answered (14 December 2026):

| | Answers stated | Right | Near | Wrong | Listed or no answer |
|---|---|---|---|---|---|
| With the articles of fabgpt-faq | 51 | 37 | 10 | 4 | 69 |
| Commands only | 20 | 13 | 5 | 2 | 100 |

"Near" is the right subject and not exactly what was asked.

## Knowledge

The binary contains the dictionary of commands. The three knowledge bases are separate, public, and synced by you. `fab` records their digests and refuses a file that changed afterwards.

| Base | Used by | Language | Sync |
|---|---|---|---|
| [fabgpt-faq](https://github.com/fabriziosalmi/fabgpt-faq): articles and command cards on security, infrastructure and AI | `ask`, `code`, questions, `explain` | Italian, some in English | `fab --online airlock` |
| [repodocs](https://github.com/fabriziosalmi/repodocs): short documents of the author's public repositories | `repo` | English | clone it, then `fab airlock --repodocs <dir>` |
| [small-worlds](https://github.com/fabriziosalmi/small-worlds): 1,380 short definitions | `define` | Italian | clone it, then `fab airlock --small-worlds <dir>` |

A remote sync is protected by TLS only: there is no signature of the publisher.

## Network and isolation

- **No network by default.** Without `--online` or `FAB_ONLINE=1`, `fab` makes no request. On macOS the kernel also denies outbound connections to every tool that `fab` starts, through a Seatbelt profile. On Linux that second limit is declared and not enforced, and `fab posture` says so.
- **Exceptions.** The test command that `fab ship` runs, and local daemons reached through loopback, are outside the limit. [CONTRACT.md](CONTRACT.md#4-network-posture-contract) has the full list.
- **On request.** `--sandbox` gives the tool a clean environment, and `--jail` (macOS) confines the files it reads and writes.

## Commands

`fab <command> --help` has the options and the examples of each one.

| Command | Network | Description |
|---------|---------|-------------|
| `fab list` | offline | List registered public and private tools with aliases and readiness |
| `fab status` | offline | Network posture, registry and how many tools are ready |
| `fab doctor [--fast] [--verify-lock] [--audit-env]` | offline | Health of the tools; installed binaries against the recorded digests; permissions of the files that hold secrets, which are never opened |
| `fab posture` | offline | Show active network posture (`airgap`, `airlock`, `online`) |
| `fab install <tool>` | `--online` | Install a release binary, refused without a matching SHA256 (optional Ed25519 `--pubkey`), or a Python tool through `uv` |
| `fab upgrade <tool>` | `--online` | Upgrade static binary or `uv` tool (`--force`) |
| `fab verify <file>` | offline | Ed25519 signature and SHA256 of a local file (`--sig`, `--pubkey`) |
| `fab gate` | offline | Quality and security checks (`git-infra`, `l0-git`, `slopless`, `def0`, plus those of your registry). Blocks what is new since the pushed main branch, except findings accepted in `.fab/accepted.json` there; exports `--gitlab-codequality` and `--junit-out` |
| `fab ship` | offline | Runs the test command that `git-infra` has for this repository, then the gate, and leaves a receipt |
| `fab ship --check` | offline | Is that receipt still valid for the code as it is now? Runs nothing; exit `0` only if it is (`--commit HEAD` in a push hook) |
| `fab guard on\|off\|status` | offline | Stop every `git push` from this repository whose code has no valid `fab ship` receipt, through a pre-push hook. It stops who forgets: `git push --no-verify` skips it, and a merge done on the forge never meets it |
| `fab --online guard pr` | `--online` | A `PreToolUse` hook of Claude Code that stops a `gh pr create` to somebody else's repository unless it follows the rules of [PR_GUARD.md](docs/PR_GUARD.md): at most 3 in 7 days, 1 open where none is merged, a linked issue that is 7 days old or answered by a maintainer, an `AI disclosure:` line and no Claude Code footer |
| `fab today` | offline / `--online` | Where all your repositories stand: waiting for you, blocked, under way, done (`--since 3d`, `--all`, `--dir`). With `--online`, also the open pull requests, read through `gh` and `glab` |
| `fab eu-check <host>` | `--online` | Privacy, security headers and TLS of a site, through `scanprivacy`, `agssh` and `certmate` |
| `fab ctx <subcmd>` | offline | Manage shared environment profiles (`list`, `current`, `use`, `unset`, `show`, `set`); rejects secret-like keys in plaintext `--env` |
| `fab airlock` | local / `--online` | Sync the offline knowledge and record its SHA256 digests (see [Knowledge](#knowledge)); also recipe packs (`--recipes`) and data packs (`--datapacks`) |
| `fab gaps` | offline | The questions that had no answer, the most asked first: the tools you miss (`add <question>` for a wrong answer, `clear [number]`). A file on this machine, never sent |
| `fab cmd <id\|query>` | offline / `--exec` | Dictionary of commands for this system: 78 built-in recipes plus your own. Prints the command; `--exec` runs it without a shell, and one that changes something also wants `--yes` (`--graph`, `--copy`) |
| `fab <question>` | offline | Best answer across articles, recipes, definitions and tools; exit `1` with the closest topics when there is none |
| `fab ask <query>` | offline | The best article in full, then the related ones (`--limit N`: N in full); alone, it prompts for the question |
| `fab code <query>` | offline | Only the code of the articles that match |
| `fab repo <name>` | offline | Short document of a repository, in the size you ask (`--tokens 128..8192`), or `--list` |
| `fab define <query>` | offline | Search the 1,380 short definitions of `small-worlds` (in Italian, `--category`) |
| `fab find <query>` | offline | Everything on a subject, as a list: tools, commands, articles, repositories, definitions |
| `fab porta [query]` | offline | What a well-known TCP/UDP port is for (also `fab 8006`) |
| `fab explain` | offline | Read findings (SARIF 2.1.0, gitleaks, semgrep, plain text) on `stdin` or from `--file`, and show how to fix them |
| `fab mcp [--compact] [--progressive] [--profile P]` | offline | MCP server over stdio with 15 tools. `--progressive` lists 3 instead, with a tool list 81% smaller; `--profile gate\|kb\|ops\|full` limits what is offered |
| `fab completion <sh>` | offline | Emit shell completion script for `zsh`, `bash`, or `fish` |

### Global flags

They go before the command. Everything after the name of a tool is for the tool.

| Flag | Description |
|------|-------------|
| `--json` | Structured JSON output (`schema: "fab-cli-v1"`) for native commands |
| `--online` | Allow network-required operations for this invocation (default: `airgap`) |
| `--compact` | Wrap dispatched tool output with `l0-compressor` (fails closed if missing) |
| `--sandbox` | Scrub child process env to safe base + active `fab ctx` vars matching tool `env_prefix` |
| `--airgap-strict` | Also inject blackhole proxy env vars (`http://127.0.0.1:0`); with `--jail`, deny loopback too. A tool that ignores the proxy variables is not stopped by them; the chat tools stay offline, also with `--online` |
| `--jail` | Run dispatched tool inside a macOS Seatbelt (`sandbox-exec`) filesystem/network jail |
| `--config <dir>` | Override user config directory (default: `~/.config/fab`) |
| `-v, --version` | Print version and commit |
| `-h, --help` | Show usage (`fab <cmd> --help` for per-command reference) |

## Your own tools

`fab <tool>` runs a tool of the catalog, of your registry, or any executable called `fab-<name>` on your `PATH`.

- **Catalog**: 15 public tools by the same author, in [core.json](internal/registry/core.json). `fab list` shows them; none is included or needed. 14 install with `fab --online install <tool>`; `l0-graph` has no release yet and is built from its repository.
- **Your registry**: `~/.config/fab/registry.json`, or `fab register <name>`. A tool with `gate_args` becomes a check of `fab gate`.
- **Your commands**: `~/.config/fab/recipes.json`, in the format of [RECIPES_SPEC.md](docs/RECIPES_SPEC.md).

## AI agents

```json
{"mcpServers": {"fab": {"command": "fab", "args": ["mcp", "--profile", "gate"]}}}
```

The server never runs a command of the dictionary: `fab_cmd` only shows it. `fab_ship` can run the registered tests of a repository, and `fab_ctx` gives the names of the variables and never the values.

## Development

```sh
make build        # bin/fab
make test-race    # unit and contract tests
make test-e2e     # the built binary in an empty home
make test-recipes # every built-in command against the programs installed here (uses the network)
make eval         # the search on the question sets of fabgpt-faq, cloned beside this repository
```

[CONTRACT.md](CONTRACT.md) defines exit codes, JSON output and guarantees. How to contribute: [CONTRIBUTING.md](CONTRIBUTING.md). Vulnerabilities: [SECURITY.md](SECURITY.md). License: [MIT](LICENSE).
