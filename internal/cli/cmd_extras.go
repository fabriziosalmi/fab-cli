package cli

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/answer"
	"github.com/fabriziosalmi/fab-cli/internal/datapack"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/names"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/smart"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

func cmdDefine(streams IO, opts Options, mode posture.Mode, args []string) int {
	var category string
	limit := 3
	var queryParts []string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--category", "-c":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "define", mode, output.ErrUsage, "--category requires a 3-letter code (e.g. INF, PHY, MAT)")
			}
			i++
			category = args[i]
		case "--limit", "-n":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "define", mode, output.ErrUsage, "--limit requires a positive integer")
			}
			i++
			parsed, err := strconv.Atoi(args[i])
			if err != nil || parsed <= 0 {
				return emitError(streams, opts.JSON, "define", mode, output.ErrUsage, fmt.Sprintf("invalid --limit %q", args[i]))
			}
			limit = parsed
		default:
			if strings.HasPrefix(args[i], "-") {
				return emitError(streams, opts.JSON, "define", mode, output.ErrUsage, unknownArg(args[i], "define"))
			}
			queryParts = append(queryParts, args[i])
		}
	}

	query := strings.TrimSpace(strings.Join(queryParts, " "))
	if query == "" {
		return emitError(streams, opts.JSON, "define", mode, output.ErrUsage, "usage: fab define [--category CAT] [--limit N] <query|slug|id>")
	}

	store, err := knowledge.LoadSmallWorlds(knowledge.DefaultSmallWorldsDir())
	if err != nil {
		return emitError(streams, opts.JSON, "define", mode, output.ErrRuntime, err.Error())
	}

	matches := store.Search(query, category, limit)
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "define",
			OK:      len(matches) > 0,
			Posture: mode,
			Data:    map[string]any{"query": query, "category": category, "matches": matches},
		})
		if len(matches) == 0 {
			return 1
		}
		return 0
	}

	if len(matches) == 0 {
		fmt.Fprintf(streams.Stderr, "fab define: no offline match for %q\n", query)
		return 1
	}

	st := ui.NewStyle(streams.Stdout, false)
	for i, m := range matches {
		if i > 0 {
			fmt.Fprintln(streams.Stdout, st.Dim("---"))
		}
		fmt.Fprintf(streams.Stdout, "%s %s %s\n",
			st.Bold(st.Cyan("["+m.ID+"]")),
			st.Bold(m.Concept),
			st.Dim(fmt.Sprintf("(%s · %s · %s)", m.Category, m.Era, m.YearDisplay)))
		fmt.Fprintf(streams.Stdout, "%s\n", st.Wrap(m.Answer))
		if len(m.Prerequisites) > 0 {
			fmt.Fprintf(streams.Stdout, "%s %s\n", st.Dim("prerequisites:"), strings.Join(m.Prerequisites, ", "))
		}
	}
	return 0
}

func cmdFind(ctx context.Context, streams IO, opts Options, mode posture.Mode, reg *registry.Registry, args []string) int {
	limit := 3
	var queryParts []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--limit" || args[i] == "-n" {
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "find", mode, output.ErrUsage, "--limit requires a positive integer")
			}
			i++
			parsed, err := strconv.Atoi(args[i])
			if err != nil || parsed <= 0 {
				return emitError(streams, opts.JSON, "find", mode, output.ErrUsage, fmt.Sprintf("invalid --limit %q", args[i]))
			}
			limit = parsed
			continue
		}
		queryParts = append(queryParts, args[i])
	}
	query := strings.TrimSpace(strings.Join(queryParts, " "))
	if query == "" {
		return emitError(streams, opts.JSON, "find", mode, output.ErrUsage, "usage: fab find [--limit N] <query>")
	}

	rep := answer.FindAll(answer.DefaultSources(reg, opts.ConfigDir), query, limit)
	found := rep.Found()

	// Nothing offline answers it: the fabgpt-faq tools and connectors may (the
	// live ones stay blocked without --online).
	if !found {
		if code, handled := tryRouteChatBridgeL4(ctx, streams, opts, mode, reg, "find", query); handled {
			return code
		}
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "find", OK: found, Posture: mode, Data: rep})
		return exitFor(found)
	}
	warnProblems(streams, rep.Report)
	if !found {
		return renderNearest(ctx, streams, opts, rep.Report, query)
	}

	st := ui.NewStyle(streams.Stdout, false)
	section := func(title string, rows [][2]string) {
		if len(rows) == 0 {
			return
		}
		fmt.Fprintln(streams.Stdout, st.Bold(title))
		width := 0
		for _, r := range rows {
			width = max(width, len(r[0]))
		}
		for _, r := range rows {
			fmt.Fprintf(streams.Stdout, "  %s  %s\n", st.Cyan(fmt.Sprintf("%-*s", width, r[0])), r[1])
		}
	}
	var tools, cmds, packs, repos, faq, defs [][2]string
	for _, name := range rep.Tools {
		if t, ok := reg.Lookup(name); ok {
			tools = append(tools, [2]string{"fab " + name, t.Description})
		}
	}
	for _, r := range rep.Recipes {
		cmds = append(cmds, [2]string{"fab cmd " + r.ID, r.Title})
	}
	for _, dp := range rep.Datapacks {
		packs = append(packs, [2]string{dp.Command, fmt.Sprintf("%d rows in %s", dp.Matches, dp.Namespace)})
	}
	for _, r := range rep.Repos {
		repos = append(repos, [2]string{"fab repo " + r, "offline docs"})
	}
	for _, m := range rep.FAQMatches {
		faq = append(faq, [2]string{"fab ask " + m.Slug, titleOf(m)})
	}
	for _, d := range rep.Definitions {
		defs = append(defs, [2]string{d.Concept, d.Answer})
	}
	section("tools:", tools)
	section("answers:", faq)
	section("commands:", cmds)
	section("datapacks:", packs)
	section("repositories:", repos)
	section("definitions:", defs)
	return 0
}

func cmdSmart(streams IO, asJSON bool, mode posture.Mode, res *smart.Result) int {
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "smart",
			OK:      true,
			Posture: mode,
			Data:    res,
		})
		return 0
	}

	st := ui.NewStyle(streams.Stdout, false)
	switch res.Kind {
	case "port":
		for _, p := range res.Ports {
			fmt.Fprintf(streams.Stdout, "%s %-7s %s %s\n",
				st.Bold(st.Cyan(fmt.Sprintf("%d", p.Port))), p.Proto, st.Bold(p.Service), st.Dim(p.Description))
		}
	case "cidr":
		c := res.CIDR
		fmt.Fprintf(streams.Stdout, "%s %s (IPv%d /%d)\n", st.Bold(st.Cyan("CIDR:")), c.Input, c.Version, c.PrefixBits)
		fmt.Fprintf(streams.Stdout, "  network:   %s\n", c.Network)
		if c.Broadcast != "" {
			fmt.Fprintf(streams.Stdout, "  broadcast: %s\n", c.Broadcast)
			fmt.Fprintf(streams.Stdout, "  netmask:   %s\n", c.Netmask)
		}
		fmt.Fprintf(streams.Stdout, "  range:     %s .. %s\n", c.FirstHost, c.LastHost)
		if c.Version == 4 {
			fmt.Fprintf(streams.Stdout, "  hosts:     %d usable (%d total)\n", c.UsableHosts, c.TotalAddrs)
		} else {
			fmt.Fprintf(streams.Stdout, "  addresses: %s\n", c.Total)
		}
	case "cron":
		cr := res.Cron
		fmt.Fprintf(streams.Stdout, "%s %s\n", st.Bold(st.Cyan("CRON:")), cr.Expression)
		fmt.Fprintf(streams.Stdout, "  %s\n", cr.Summary)
	}
	return 0
}

//go:embed question.zsh
var questionZsh string

func cmdCompletion(streams IO, opts Options, mode posture.Mode, reg *registry.Registry, args []string) int {
	if len(args) != 1 {
		return emitError(streams, opts.JSON, "completion", mode, output.ErrUsage, "usage: fab completion <zsh|bash|fish>")
	}
	shell := strings.ToLower(strings.TrimSpace(args[0]))

	words := collectCompletionWords(reg, opts.ConfigDir)
	wordList := strings.Join(words, " ")

	cfgDir := opts.ConfigDir
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}
	var recipeIDs []string
	if rs, err := recipes.Load(cfgDir, recipes.DefaultAirlockDir()); err == nil {
		recipeIDs = plainNames(rs.Order)
	}
	recipeList := strings.Join(recipeIDs, " ")

	var toolNames []string
	if reg != nil {
		for _, t := range reg.Tools {
			toolNames = append(toolNames, t.Name)
		}
	}
	toolList := strings.Join(plainNames(toolNames), " ")
	if opts.JSON && slices.Contains([]string{"zsh", "bash", "fish"}, shell) {
		return jsonText(streams, "completion", mode, func(w io.Writer) int {
			return cmdCompletion(IO{Stdin: streams.Stdin, Stdout: w, Stderr: streams.Stderr}, Options{ConfigDir: opts.ConfigDir}, mode, reg, args)
		})
	}

	switch shell {
	case "zsh":
		fmt.Fprintf(streams.Stdout, `#compdef fab
_fab() {
  local -a top_cmds sub_words
  top_cmds=(%s)
  if (( CURRENT == 2 )); then
    _describe 'fab command or tool' top_cmds
    return
  fi
  case "${words[2]}" in
    cmd)        sub_words=(%s --list --graph --exec --yes --copy --domain --ready-only --json) ;;
    doctor)     sub_words=(--fast --verify-lock --audit-env --json) ;;
    gate)       sub_words=(--strict --repo --dir --gitlab-codequality --junit-out --json) ;;
    ship)       sub_words=(--check --commit --dry-run --strict --repo --dir --env --json) ;;
    ctx)        sub_words=(list current use unset show set) ;;
    airlock)    sub_words=(--source --repodocs --small-worlds --recipes --datapacks --url --json) ;;
    mcp)        sub_words=(--compact --progressive --profile) ;;
    install|upgrade) sub_words=(%s --version --sha256 --pubkey --dry-run) ;;
    completion) sub_words=(zsh bash fish) ;;
    *)          return ;;
  esac
  _describe 'subcommand or flag' sub_words
}
(( $+functions[compdef] )) && compdef _fab fab
`, wordList, recipeList, toolList)
		fmt.Fprint(streams.Stdout, questionZsh)
		return 0
	case "bash":
		fmt.Fprintf(streams.Stdout, `_fab_completions() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "%s" -- "$cur") )
    return
  fi
  case "${COMP_WORDS[1]}" in
    cmd)        COMPREPLY=( $(compgen -W "%s --list --graph --exec --yes --copy --domain --ready-only --json" -- "$cur") ) ;;
    doctor)     COMPREPLY=( $(compgen -W "--fast --verify-lock --audit-env --json" -- "$cur") ) ;;
    gate)       COMPREPLY=( $(compgen -W "--strict --repo --dir --gitlab-codequality --junit-out --json" -- "$cur") ) ;;
    ship)       COMPREPLY=( $(compgen -W "--check --commit --dry-run --strict --repo --dir --env --json" -- "$cur") ) ;;
    ctx)        COMPREPLY=( $(compgen -W "list current use unset show set" -- "$cur") ) ;;
    airlock)    COMPREPLY=( $(compgen -W "--source --repodocs --small-worlds --recipes --datapacks --url --json" -- "$cur") ) ;;
    mcp)        COMPREPLY=( $(compgen -W "--compact --progressive --profile" -- "$cur") ) ;;
    install|upgrade) COMPREPLY=( $(compgen -W "%s --version --sha256 --pubkey --dry-run" -- "$cur") ) ;;
    completion) COMPREPLY=( $(compgen -W "zsh bash fish" -- "$cur") ) ;;
  esac
}
complete -F _fab_completions fab
`, wordList, recipeList, toolList)
		return 0
	case "fish":
		for _, w := range words {
			fmt.Fprintf(streams.Stdout, "complete -c fab -n '__fish_use_subcommand' -f -a %q\n", w)
		}
		for _, r := range recipeIDs {
			fmt.Fprintf(streams.Stdout, "complete -c fab -n '__fish_seen_subcommand_from cmd' -f -a %q\n", r)
		}
		for _, f := range []string{"--fast", "--verify-lock", "--audit-env", "--json"} {
			fmt.Fprintf(streams.Stdout, "complete -c fab -n '__fish_seen_subcommand_from doctor' -f -a %q\n", f)
		}
		for _, s := range []string{"list", "current", "use", "unset", "show", "set"} {
			fmt.Fprintf(streams.Stdout, "complete -c fab -n '__fish_seen_subcommand_from ctx' -f -a %q\n", s)
		}
		for _, sh := range []string{"zsh", "bash", "fish"} {
			fmt.Fprintf(streams.Stdout, "complete -c fab -n '__fish_seen_subcommand_from completion' -f -a %q\n", sh)
		}
		return 0
	default:
		return emitError(streams, opts.JSON, "completion", mode, output.ErrUsage, fmt.Sprintf("unsupported shell %q (expected zsh|bash|fish)", shell))
	}
}

func plainNames(in []string) []string {
	return slices.DeleteFunc(slices.Clone(in), func(s string) bool { return names.Check("word", s) != nil })
}

func collectCompletionWords(reg *registry.Registry, cfgDir string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(w string) {
		// A shell evaluates these words: what is not a plain name stays out, even if
		// a loader let it in.
		if names.Check("word", w) == nil && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	for cmd := range registry.ReservedNativeCommands {
		add(cmd)
	}
	if reg != nil {
		for _, t := range reg.Tools {
			add(t.Name)
			for _, a := range t.Aliases {
				add(a)
			}
		}
	}
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}
	if store, err := recipes.Load(cfgDir, recipes.DefaultAirlockDir()); err == nil {
		for _, d := range store.Domains() {
			add(d)
		}
		for _, a := range store.Aliases() {
			add(a)
		}
	}
	if dpStore, err := datapack.Load(cfgDir, datapack.DefaultAirlockDir()); err == nil {
		for _, ns := range dpStore.Namespaces() {
			add(ns)
		}
	}
	slices.Sort(out)
	return out
}

func hasHelpFlag(args []string) bool {
	if len(args) > 0 && args[0] == "help" {
		return true
	}
	for _, a := range args {
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}

var commandHelpText = map[string]string{
	"list": `fab list [--json]
List all registered public (core) and private (local) tools, aliases, layer, network posture, and readiness.
Examples:
  fab list
  fab list --json`,
	"status": `fab status [--json]
Show active network posture, registry state, and ready/missing tool counts.
Examples:
  fab status
  fab status --json`,
	"posture": `fab posture [--json]
Show active network posture (airgap by default; online with --online or FAB_ONLINE=1).
Examples:
  fab posture
  fab --online posture --json`,
	"version": `fab version [--json]
Print fab version and git commit metadata.
Examples:
  fab version
  fab version --json`,
	"doctor": `fab doctor [--fast] [--verify-lock] [--audit-env] [--json]
Check toolchain dependencies, registered tool health, lockfile integrity, and secret-file metadata.
A tool of the catalog that you never installed is listed as missing and is not a failure.
  --fast         Check binary presence only (skip sub-tool probes)
  --verify-lock  Compare managed binaries with the digest recorded at install; fails on any mismatch or missing digest
  --audit-env    Metadata-only permission audit (<= 0600, never reads values) on config and file:// secret_refs
Examples:
  fab doctor --fast --audit-env
  fab doctor --verify-lock --json`,
	"gate": `fab gate [--repo NAME] [--dir PATH] [--strict] [--all | --base REV] [--gitlab-codequality FILE] [--junit-out FILE] [--json]
Run fast deterministic quality & security gate: git-infra, l0-git (command lgit), slopless, def0, plus registry gate_args.
A tool that is not installed, or finds nothing it can read, is skipped. The findings of slopless are advice: they never fail the gate.
What was already on the main branch that origin has does not block: only new findings do. Secrets always block.
  --all                       Old findings block too
  --base REV                  Compare with this revision instead of the main branch
  --strict                    Fail when a check is skipped (forbids partial verdicts)
  --gitlab-codequality FILE   Write GitLab Code Quality JSON report (fingerprinted by stable_id)
  --junit-out FILE            Write JUnit XML report with <skipped> and <failure> entries
Examples:
  fab gate
  fab gate --strict --gitlab-codequality gl-codequality.json --junit-out junit.xml`,
	"ship": `fab ship [--repo NAME] [--dir PATH] [--env NAME] [--dry-run] [--strict] [--json]
fab ship --check [--commit REV] [--strict] [--repo NAME] [--dir PATH] [--json]
Run the test command that git-infra registers for this repo, then fab gate, and leave a receipt of what ran.
Blocks repos that are decommissioned or not at status 1. Stops after 30 minutes.
Verdicts: green, partial (tests passed, some gate checks missing), blocked, dry-run (preflight only, never ready).
  --check       Run nothing: is the receipt still valid for the code as it is now? Exit 0 only if it is
  --commit REV  With --check, judge a commit instead of the work tree (for a push hook: --commit HEAD)
  --strict      Want every gate check, not only the ones installed here
The receipt expires when a file or the registered command changes. Committing the tested content keeps it.
It covers tracked and new files, not the ignored ones, and it is a record, not a signature.
Examples:
  fab ship --dry-run
  fab ship
  fab ship --check && git push`,
	"guard": `fab guard on|off|status [--dir PATH] [--json]
fab --online guard pr
Stop every git push from this repository whose code has no valid fab ship receipt.
  on      Write the pre-push hook. Needs a test command registered in git-infra
  off     Remove it
  status  Is it there? Exit 0 only if it is on
  pr      The PreToolUse hook of Claude Code on Bash: reads the tool call on stdin and stops,
          with exit 2 and the reason, a gh pr create to a repository that is not yours or of
          your organizations, unless: R1 at most 3 such new pull requests in 7 days; R2 at most
          1 open where none of yours is merged; R3 the body names an open issue of the repository,
          7 days old or opened or answered by a maintainer; R4 one line "AI disclosure: ..." and
          no "Generated with Claude Code". gh api calls that open a pull request are stopped.
          The rules: docs/PR_GUARD.md
One hook covers all the work trees of the repository, and a receipt taken in one of them is good in the others.
Every branch and tag counts, deletions do not. Only the last commit of each is judged, not the ones before it.
A hook that fab did not write is never changed.
It stops who forgets, not who wants to pass: git push --no-verify skips it, and a merge done on the forge never meets it.
Examples:
  fab guard on
  fab ship && git push`,
	"today": `fab today [--since 24h|3d|2w] [--all] [--dir PATH] [--json]
Where all your repositories stand: what waits for you, what is blocked, under way and done.
Looks at the repositories of git-infra and at the ones beside them, with all their worktrees. Reads only.
  --since WINDOW  What counts as recent (default 24h). Older unfinished work is only counted
  --all           List everything, with the older work and the old branches. Slower
  --dir PATH      Look in PATH, two levels deep, instead of asking git-infra
With --online it also reads the open pull requests, through gh and glab and the login they have, and says about which repositories it did not ask.
Offline, the remote branches are as of the last git fetch. CI results are not read.
Exit 1 when something could not be read: the list may miss something. The same when there is no repository to look at.
Examples:
  fab today
  fab --online today --since 3d
  fab today --all --dir ~/src`,
	"gaps": `fab gaps [--json] | add <question> | clear [number]
The questions fab had no answer for, the most asked first: each is a tool you miss, or one fab does not know yet.
Those that a newer recipe or article answers are marked.
  add <question>  Note a question that got the wrong answer
  clear [number]  Forget one need, or the whole list
The list is a file on this machine, readable only by you. Nothing sends it anywhere, and what looks like a password or a token is masked.
FAB_NO_GAPS=1 stops the notes.
Examples:
  fab gaps
  fab gaps add quante visite ha il sito
  fab gaps clear 2`,
	"eu-check": `fab --online eu-check [--strict] <domain|url>
Parallel EU compliance and edge audit (scanprivacy + agssh + certmate). Blocked in airgap unless --online.
Verdicts: pass, fail, partial (some checks could not run), not checked (none ran, exit 1).
scanprivacy needs its browser (scanprivacy install-browser), and certmate your CertMate server (CERTMATE_URL, CERTMATE_TOKEN).
  --strict  A check that cannot run is a failure
Examples:
  fab --online eu-check example.com
  fab --online eu-check example.com --json`,
	"ctx": `fab ctx <list|current|use|unset|show|set>
Manage shared environment profiles in ~/.config/fab/contexts.json (0600).
Refuses in --env what looks like a secret, by its name or by its value: --secret-ref takes where the secret is, never the secret.
One that is already in the file is shown as [hidden].
Examples:
  fab ctx set prod --env CERTMATE_URL=https://cert.example.com --secret-ref CERT_KEY=file://~/.secrets/cert.env
  fab ctx use prod`,
	"verify": `fab verify <file> --sig <sig-file|hex> --pubkey <key-file|hex>
Offline Ed25519 signature + SHA256 verification of any local artifact (0 bytes network).
The three are regular files: at most 1 GiB for the artifact, 64 KiB for the key and the signature.
Examples:
  fab verify release.tar.gz --sig release.tar.gz.sig --pubkey release.pub`,
	"airlock": `fab airlock [--source <fabgpt-faq-dir> | --repodocs <repodocs-dir> | --small-worlds <dir> | --recipes <dir> | --datapacks <dir> | --url <url>]
Sync a snapshot and record its SHA256 digests; later changes on disk are refused at load.
A remote --url sync is unsigned (TLS only) and never installs executable code (tools.js): use --source for that.
Without a flag it syncs the public fabgpt-faq, which needs --online, as --url does. The flags with a directory work offline.
Examples:
  fab --online airlock
  fab airlock --small-worlds ~/src/small-worlds
  fab airlock --recipes ./my-recipe-packs`,
	"cmd": `fab cmd [<id|query>] [key=value...] [--domain net|sys|app|sec|dev|media|docs|pve] [--list] [--ready-only] [--graph] [--copy] [--exec [--yes]]
Deterministic, OS/tool-aware command dictionary and operational graph (shell-free argv/os.Pipe).
  --graph       Show cycle-safe operational graph reachable from <id>
  --copy        Copy rendered command directly to system clipboard
  --exec        Execute resolved recipe directly without /bin/sh (requires --yes for risk=mut)
  --ready-only  Show only recipes whose required binaries are installed locally
Examples:
  fab cmd chi usa la porta 8006
  fab cmd --list --domain net
  fab cmd net.tls.expiry host=example.com --copy
  fab cmd --graph net.tls.expiry host=example.com`,
	"ask": `fab ask [--limit N] [--copy] <query>
Show the FabGPT FAQ article or command card that answers the question, then the related ones (offline, Italian or English).
When fab is not sure it lists what comes close and exits 1; at a terminal you pick one by number.
Without a question, at a terminal, it asks for one: no quotes needed for ? and apostrophes.
  --limit N  Show the N best articles in full
  --copy     Copy the answer to the clipboard
Examples:
  fab ask certificato scaduto
  fab ask --limit 5 nginx --json`,
	"code": `fab code [--limit N] [--copy] <query>
Extract deterministic fenced code snippets from offline FabGPT knowledge base (0 bytes network).
Examples:
  fab code caddy tls --copy
  fab code systemd harden`,
	"repo": `fab repo [--list | <name> [--tokens 128|256|512|1024|2048|4096|8192]]
Read offline token-budgeted documentation for synced public repositories (default 1024 tokens).
Examples:
  fab repo --list
  fab repo certmate --tokens 512`,
	"define": `fab define [--category CAT] [--limit N] <query|slug|id>
Search offline Small Worlds knowledge base (1,380 Italian concepts, <= 255 bytes each).
Examples:
  fab define big-bang
  fab define --category INF crittografia`,
	"find": `fab find [--limit N] <query>   (shortcut: fab f <query>)
List what matches across registry tools, recipes, repodocs, fabgpt-faq, and small-worlds (offline).
Exits 1 when nothing answers the query.
Examples:
  fab f certmate
  fab find tls --limit 5 --json`,
	"porta": `fab porta [query]
Offline TCP/UDP infrastructure port reference (or inline: fab 8006, fab 10.0.0.0/24, fab "*/5 * * * *").
Examples:
  fab porta 8006
  fab 10.0.0.0/24
  fab "*/5 * * * *"`,
	"explain": `fab explain [--file <path>] [--limit N]
Pipe the findings of a tool on stdin (or --file, *os.Root confined) to offline remediation snippets.
It reads SARIF 2.1.0, the JSON of gitleaks and semgrep, and plain text with one finding per line.
Examples:
  fab explain --file results.sarif`,
	"mcp": `fab mcp [--compact] [--progressive] [--profile full|gate|kb|ops]
Start unified JSON-RPC 2.0 (2024-11-05) MCP server over stdio exposing all 15 ParityMatrix tools.
  --compact      Truncate verbose tool outputs to save agent context tokens
  --progressive  Expose only 3 meta-tools (fab_discover, fab_call, fab_find) to cut schema overhead ~80%
  --profile P    Restrict exposed tools to a focused profile: full (15), gate (4), kb (7), ops (6)
Examples:
  fab mcp --progressive --compact
  fab mcp --profile gate`,
	"completion": `fab completion <zsh|bash|fish>
Emit 2nd-level shell completion script for native commands, recipe IDs, flags, registry tools, and aliases.
For zsh it also lets you type questions as they are: fab cos'è un WAF? (put the line below in ~/.zshrc)
Examples:
  eval "$(fab completion zsh)"`,
	"install": `fab --online install [--version TAG] [--sha256 HEX] [--pubkey KEY] [--dry-run] <tool|alias>
Install static binary (SHA256 + optional Ed25519 fail-closed) or uv tool. Blocked in airgap.
uv checks no digest and no signature: --sha256 and --pubkey are errors for a uv tool.
Examples:
  fab --online install lmget --dry-run`,
	"upgrade": `fab --online upgrade [--version TAG] [--sha256 HEX] [--pubkey KEY] [--dry-run] <tool|alias>
Upgrade static binary or uv tool (--force). Blocked in airgap.
Examples:
  fab --online upgrade proxxx`,
	"register": `fab register <name> [--bin BIN] [--alias a1,a2] [--layer infra|gate|ai|topology] [--network offline|optional|required] [--desc TEXT] [--doctor-args ARGS] [--gate-args ARGS]
fab register --remove <name>
Add, update, or remove a local CLI in ~/.config/fab/registry.json (0600, validated fail-closed).
Examples:
  fab register mytool --bin mytool --alias mt --layer gate --desc "Custom analyzer" --gate-args "scan ."
  fab register --remove mytool`,
}

func printCommandHelp(w io.Writer, cmd string) bool {
	if cmd == "?" {
		cmd = "find"
	}
	txt, ok := commandHelpText[cmd]
	if !ok {
		return false
	}
	st := ui.NewStyle(w, false)
	lines := strings.Split(txt, "\n")
	for i, line := range lines {
		switch {
		case i == 0:
			fmt.Fprintln(w, st.Bold(st.Cyan(line)))
		case line == "Examples:":
			fmt.Fprintln(w, st.Bold(line))
		case strings.HasPrefix(line, "  fab "):
			fmt.Fprintln(w, st.Dim(line))
		default:
			fmt.Fprintln(w, line)
		}
	}
	return true
}
