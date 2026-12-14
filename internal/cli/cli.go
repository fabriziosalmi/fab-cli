package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"unicode"

	"github.com/fabriziosalmi/fab-cli/internal/chatbridge"
	"github.com/fabriziosalmi/fab-cli/internal/ctxprofile"
	"github.com/fabriziosalmi/fab-cli/internal/datapack"
	"github.com/fabriziosalmi/fab-cli/internal/dispatch"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/smart"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
	"github.com/fabriziosalmi/fab-cli/internal/version"
)

// exitInterrupted is the contractual code for a run stopped by a signal.
const exitInterrupted = 130

type Options struct {
	JSON         bool
	Online       bool
	Compact      bool
	Sandbox      bool
	AirgapStrict bool
	Jail         bool
	ConfigDir    string
}

type IO struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Run executes the fab CLI with a background context (used by tests).
func Run(args []string, streams IO) int {
	return RunContext(context.Background(), args, streams)
}

// RunContext executes the fab CLI with a caller-provided cancellable context
// and returns the contractual exit code.
func RunContext(ctx context.Context, args []string, streams IO) int {
	opts, rest, showHelp, showVersion, err := parseGlobalFlags(args)
	mode := posture.Resolve(opts.Online)

	if err != nil {
		return emitErrorHint(streams, opts.JSON, "fab", mode, output.ErrUsage, err.Error(), globalFlagHint(args))
	}
	if showVersion {
		return cmdVersion(streams, opts.JSON, mode)
	}
	if showHelp {
		return showText(streams, opts, "help", mode, printHelp)
	}
	if len(rest) == 0 && opts.JSON {
		rest = []string{"status"}
	}
	if len(rest) == 0 {
		printDashboard(streams.Stdout, opts, mode)
		return 0
	}

	target := rest[0]
	targetArgs := rest[1:]
	if flag := opts.isolation(); flag != "" && !isolates(opts, target) {
		return emitErrorHint(streams, opts.JSON, target, mode, output.ErrUsage,
			fmt.Sprintf("%s confines the tools and the recipes that fab starts, and does nothing for fab %s", flag, target), "fab --help")
	}

	// Allow trailing --json and --online on exact native commands without ever
	// mutating flags forwarded to external dispatched tools or fab-* plugins.
	if registry.ReservedNativeCommands[target] {
		var trailingJSON, trailingOnline bool
		targetArgs, trailingJSON, trailingOnline = stripTrailingNativeFlags(targetArgs)
		if trailingJSON {
			opts.JSON = true
		}
		if trailingOnline {
			opts.Online = true
			mode = posture.Resolve(opts.Online)
		}
	}

	if code, handled := runDirectNative(ctx, target, targetArgs, streams, opts, mode); handled {
		return code
	}

	reg, err := registry.Load(opts.ConfigDir)
	if err != nil {
		return emitError(streams, opts.JSON, target, mode, output.ErrRegistryInvalid, err.Error())
	}

	if code, handled := runRegistryNative(ctx, target, targetArgs, streams, opts, mode, reg); handled {
		return code
	}

	// Only resolve short native aliases (ls, tools, f, search, st, doc, v) if no
	// registered tool or fab-* plugin explicitly claims that name/alias.
	if _, isTool := reg.Lookup(target); !isTool {
		if _, isPlugin := dispatch.FindPlugin(target); !isPlugin {
			if canonical, ok := nativeAliases[target]; ok {
				aliasArgs, trailingJSON, trailingOnline := stripTrailingNativeFlags(targetArgs)
				if trailingJSON {
					opts.JSON = true
				}
				if trailingOnline {
					opts.Online = true
					mode = posture.Resolve(opts.Online)
				}
				if code, handled := runDirectNative(ctx, canonical, aliasArgs, streams, opts, mode); handled {
					return code
				}
				if code, handled := runRegistryNative(ctx, canonical, aliasArgs, streams, opts, mode, reg); handled {
					return code
				}
			}
		}
	}

	return dispatchExternal(ctx, streams, opts, mode, reg, target, targetArgs)
}

// showText prints a text, or puts it in the envelope: with --json nothing else
// goes to stdout.
func showText(streams IO, opts Options, command string, mode posture.Mode, print func(io.Writer)) int {
	if !opts.JSON {
		print(streams.Stdout)
		return 0
	}
	return jsonText(streams, command, mode, func(w io.Writer) int { print(w); return 0 })
}

func jsonText(streams IO, command string, mode posture.Mode, print func(io.Writer) int) int {
	var b bytes.Buffer
	code := print(&b)
	_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: command, OK: code == 0, Posture: mode, Data: map[string]any{"text": b.String()}})
	return code
}

// commandHelp shows the help of a command when it is asked for and there is one.
func commandHelp(streams IO, opts Options, mode posture.Mode, command string, asked bool) (int, bool) {
	if !asked || !printCommandHelp(io.Discard, command) {
		return 0, false
	}
	return showText(streams, opts, command, mode, func(w io.Writer) { printCommandHelp(w, command) }), true
}

// isolation returns the flag that asks for limits on a child, "" without one.
func (o Options) isolation() string {
	switch {
	case o.Jail:
		return "--jail"
	case o.Sandbox:
		return "--sandbox"
	case o.AirgapStrict:
		return "--airgap-strict"
	}
	return ""
}

// isolates reports whether the isolation flags mean something for target. A limit
// that is asked for and not applied is worse than an error.
func isolates(opts Options, target string) bool {
	if registry.ReservedNativeCommands[target] {
		return target == "cmd"
	}
	if _, native := nativeAliases[target]; !native {
		return true
	}
	if _, plugin := dispatch.FindPlugin(target); plugin {
		return true
	}
	reg, err := registry.Load(opts.ConfigDir)
	if err != nil {
		return true // it fails on this anyway, and says why
	}
	_, tool := reg.Lookup(target)
	return tool
}

// quoteArgs writes args as a person would type them.
func quoteArgs(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = recipes.ShellQuote(a)
	}
	return strings.Join(out, " ")
}

// ParityMatrix maps every MCP-exposed native CLI command to its canonical
// fab mcp tool name. Enforced mechanically by TestParityMatrixCLIToMCP.
var ParityMatrix = map[string]string{
	"status":   "fab_status",
	"list":     "fab_list",
	"ask":      "fab_ask",
	"code":     "fab_code",
	"porta":    "fab_porta",
	"gate":     "fab_gate",
	"ship":     "fab_ship",
	"explain":  "fab_explain",
	"eu-check": "fab_eu_check",
	"ctx":      "fab_ctx",
	"verify":   "fab_verify",
	"repo":     "fab_repo",
	"define":   "fab_define",
	"find":     "fab_find",
	"cmd":      "fab_cmd",
}

func runDirectNative(ctx context.Context, target string, args []string, streams IO, opts Options, mode posture.Mode) (int, bool) {
	if code, handled := commandHelp(streams, opts, mode, target, hasHelpFlag(args)); handled {
		return code, true
	}
	switch target {
	case "help":
		if len(args) > 0 {
			if code, handled := commandHelp(streams, opts, mode, args[0], true); handled {
				return code, true
			}
		}
		return showText(streams, opts, "help", mode, printHelp), true
	case "version":
		if len(args) > 0 {
			return emitError(streams, opts.JSON, target, mode, output.ErrUsage, unknownArg(args[0], target)), true
		}
		return cmdVersion(streams, opts.JSON, mode), true
	case "posture":
		if len(args) > 0 {
			return emitError(streams, opts.JSON, target, mode, output.ErrUsage, unknownArg(args[0], target)), true
		}
		return cmdPosture(streams, opts.JSON, mode), true
	case "porta":
		return cmdPorta(streams, opts.JSON, mode, args), true
	case "ask":
		if len(args) == 0 && interactive(streams, opts) {
			return cmdAskPrompt(ctx, streams, opts, mode), true
		}
		return cmdKnowledgeQuery(ctx, streams, opts, mode, "ask", false, args), true
	case "code":
		return cmdKnowledgeQuery(ctx, streams, opts, mode, "code", true, args), true
	case "airlock":
		return cmdAirlock(ctx, streams, opts, mode, args), true
	case "gate":
		return cmdGate(ctx, streams, opts, mode, args), true
	case "ship":
		return cmdShip(ctx, streams, opts, mode, args), true
	case "guard":
		return cmdGuard(ctx, streams, opts, mode, args), true
	case "today":
		return cmdToday(ctx, streams, opts, mode, args), true
	case "gaps":
		return cmdGaps(streams, opts, mode, args), true
	case "eu-check":
		return cmdEUCheck(ctx, streams, opts, mode, args), true
	case "ctx":
		return cmdCtx(streams, opts, mode, args), true
	case "verify":
		return cmdVerify(streams, opts, mode, args), true
	case "repo":
		return cmdRepo(streams, opts, mode, args), true
	case "define":
		return cmdDefine(streams, opts, mode, args), true
	case "cmd":
		return cmdCmd(ctx, streams, opts, mode, args), true
	case "register":
		return cmdRegister(streams, opts, mode, args), true
	case "explain":
		return cmdExplain(ctx, streams, opts, mode, args), true
	case "mcp":
		return cmdMCP(ctx, streams, opts, mode, args), true
	default:
		return 0, false
	}
}

func runRegistryNative(ctx context.Context, target string, args []string, streams IO, opts Options, mode posture.Mode, reg *registry.Registry) (int, bool) {
	switch target {
	case "list":
		return cmdList(ctx, streams, opts.JSON, mode, reg, args), true
	case "status":
		if len(args) > 0 {
			return emitError(streams, opts.JSON, target, mode, output.ErrUsage, unknownArg(args[0], target)), true
		}
		return cmdStatus(streams, opts, mode, reg), true
	case "doctor":
		return cmdDoctor(ctx, streams, opts, mode, reg, args), true
	case "install":
		return cmdInstall(ctx, streams, opts, mode, reg, args, false), true
	case "upgrade":
		return cmdInstall(ctx, streams, opts, mode, reg, args, true), true
	case "find":
		return cmdFind(ctx, streams, opts, mode, reg, args), true
	case "completion":
		return cmdCompletion(streams, opts, mode, reg, args), true
	default:
		return 0, false
	}
}

func dispatchExternal(ctx context.Context, streams IO, opts Options, mode posture.Mode, reg *registry.Registry, target string, targetArgs []string) int {
	cfgDir := opts.ConfigDir
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}

	if tool, ok := reg.Lookup(target); ok {
		if posture.CheckNetwork(mode, tool.Network) != nil && askOnline(ctx, streams, opts, tool.Name+" needs the network.") {
			mode = posture.Online
		}
		if err := posture.CheckNetwork(mode, tool.Network); err != nil {
			return emitErrorHint(streams, opts.JSON, tool.Name, mode, output.ErrAirgapBlocked,
				fmt.Sprintf("%s needs the network and fab is in airgap", tool.Name),
				strings.TrimSpace("fab --online "+target+" "+quoteArgs(targetArgs)))
		}
		binPath, err := installer.LookBinary(installer.DefaultBinDir(), tool.Binary)
		if err != nil {
			msg := fmt.Sprintf("tool %q (binary %q) not found on PATH or in %s", tool.Name, tool.Binary, installer.DefaultBinDir())
			return emitErrorHint(streams, opts.JSON, tool.Name, mode, output.ErrToolMissing, msg, missingToolHint(tool))
		}
		extraEnv, ctxErr := ctxprofile.ActiveEnvForTool(cfgDir, tool.EnvPrefix)
		if ctxErr != nil {
			return emitError(streams, opts.JSON, tool.Name, mode, output.ErrRuntime, fmt.Sprintf("load active ctx profile: %v", ctxErr))
		}
		return execWithOptionalCompact(streams, opts, mode, tool.Name, tool.Network, binPath, targetArgs, extraEnv)
	}

	if pluginPath, ok := dispatch.FindPlugin(target); ok {
		extraEnv, ctxErr := ctxprofile.ActiveEnvForTool(cfgDir, "")
		if ctxErr != nil {
			return emitError(streams, opts.JSON, target, mode, output.ErrRuntime, fmt.Sprintf("load active ctx profile: %v", ctxErr))
		}
		// A plugin declares no network policy, so it gets the cautious one.
		return execWithOptionalCompact(streams, opts, mode, target, "optional", pluginPath, targetArgs, extraEnv)
	}

	// Inline smart dispatch for ports (8006), CIDRs (10.0.0.0/24), and 5-field cron ("*/5 * * * *").
	if len(targetArgs) == 0 {
		if smartRes, ok := smart.Detect(target); ok {
			return cmdSmart(streams, opts.JSON, mode, smartRes)
		}
		if problem := smart.CronProblem(target); problem != "" {
			return emitErrorHint(streams, opts.JSON, target, mode, output.ErrUsage, "invalid cron expression: "+problem, "")
		}
	}
	// A cron expression without its quotes, where the shell left the stars alone.
	if len(targetArgs) == 4 {
		if cron, ok := smart.Detect(target + " " + strings.Join(targetArgs, " ")); ok && cron.Kind == "cron" {
			return cmdSmart(streams, opts.JSON, mode, cron)
		}
	}

	// L2: Operational recipe domains (net, sys, sec, app) and shortcut aliases (conns, ip, dns, tls, mem, disk...).
	if code, handled := tryRouteRecipeL2(ctx, streams, opts, mode, cfgDir, target, targetArgs); handled {
		return code
	}

	// L3: Airlock structured data packs (`fab <namespace> ...` for each pack synced with `fab airlock --datapacks`).
	if code, handled := tryRouteDatapackL3(streams, opts, mode, cfgDir, target, targetArgs); handled {
		return code
	}

	// L4: Airlock-synced fabgpt-faq tools.js bridge (27+ offline deterministic tools & 34+ live connectors).
	l4Args, l4TrailingJSON, l4TrailingOnline := stripTrailingNativeFlags(targetArgs)
	if l4TrailingJSON {
		opts.JSON = true
	}
	if l4TrailingOnline {
		opts.Online = true
		mode = posture.Resolve(opts.Online)
	}
	fullQuery := strings.TrimSpace(strings.Join(append([]string{target}, l4Args...), " "))
	if code, handled := tryRouteChatBridgeL4(ctx, streams, opts, mode, reg, target, fullQuery); handled {
		return code
	}

	if target == "price" {
		return emitError(streams, opts.JSON, target, mode, output.ErrUsage,
			"no price catalog synced: fab embeds none, because prices need a source and a date (fab airlock --datapacks <dir>)")
	}
	suggestion := ui.DidYouMean(target, collectCompletionWords(reg, cfgDir), 2)
	if suggestion != "" && looksLikeCommand(target, l4Args, reg) {
		return emitErrorHint(streams, opts.JSON, target, mode, output.ErrUsage,
			fmt.Sprintf("unknown command or tool %q: did you mean %q?", target, suggestion),
			fmt.Sprintf("fab %s (or, to search: fab find %s)", strings.Join(append([]string{suggestion}, l4Args...), " "), fullQuery))
	}
	if !strings.ContainsFunc(fullQuery, unicode.IsLetter) {
		return emitErrorHint(streams, opts.JSON, target, mode, output.ErrUsage,
			fmt.Sprintf("%q is not a command, a port, a CIDR, a cron expression or a question", fullQuery), "fab --help")
	}
	return cmdAnswer(ctx, streams, opts, mode, reg, fullQuery, suggestion)
}

// looksLikeCommand tells a mistyped command from a question. A mistyped command
// must fail: a script that relies on it cannot take an article for an answer.
func looksLikeCommand(target string, args []string, reg *registry.Registry) bool {
	if len(args) == 1 {
		if _, ok := reg.Lookup(args[0]); ok { // "instal lmget"
			return true
		}
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-") && strings.Trim(a, "-") != "" { // a lone dash is punctuation
			return true
		}
	}
	return len(args) == 0 && !strings.ContainsAny(target, " ?")
}

func execWithOptionalCompact(streams IO, opts Options, mode posture.Mode, name, network, binPath string, targetArgs, extraEnv []string) int {
	execBin := binPath
	execArgs := targetArgs
	if opts.Compact {
		compBin, err := installer.LookBinary(installer.DefaultBinDir(), "l0-compressor")
		if err != nil {
			return emitError(streams, opts.JSON, name, mode, output.ErrToolMissing, "l0-compressor not found on PATH (required for --compact)")
		}
		execBin = compBin
		execArgs = append([]string{"--", binPath}, targetArgs...)
	}
	// A tool that may use the network is the only one that can contradict the airgap.
	mayUseNetwork := mode == posture.Airgap && network != "offline"
	if mayUseNetwork && !netguard.Status().Enforced() {
		fmt.Fprintf(streams.Stderr, "fab: airgap is declared, not enforced: %s may still use the network (%s)\n", name, netguard.Status().Detail)
	}
	code, err := dispatch.ExecWithOptions(execBin, execArgs, dispatch.ExecOptions{
		ExtraEnv:     extraEnv,
		ScrubEnv:     opts.Sandbox,
		DenyNetwork:  mode == posture.Airgap,
		AirgapStrict: opts.AirgapStrict,
		Jail:         opts.Jail,
	}, streams.Stdin, streams.Stdout, streams.Stderr)
	if err != nil {
		return emitError(streams, opts.JSON, name, mode, output.ErrRuntime, err.Error())
	}
	if mayUseNetwork && code != 0 && netguard.Status().Enforced() {
		fmt.Fprintf(streams.Stderr, "fab: airgap: %s ran without network access and exited with %d; if it needs the network, run 'fab --online %s ...'\n", name, code, name)
	}
	return code
}

// readAllContext reads r up to limit bytes and gives up when ctx is cancelled,
// so a command waiting on stdin can still be interrupted.
func readAllContext(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(r, limit+1))
		if err == nil && int64(len(data)) > limit {
			err = fmt.Errorf("the input is over the limit of %d bytes", limit)
		}
		done <- result{data, err}
	}()
	select {
	case res := <-done:
		return res.data, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// parseGlobalFlags parses only flags appearing BEFORE the subcommand/tool name.
func parseGlobalFlags(args []string) (Options, []string, bool, bool, error) {
	var opts Options
	var showHelp, showVersion bool

	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return opts, args[i+1:], showHelp, showVersion, nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return opts, args[i:], showHelp, showVersion, nil
		}
		switch {
		case a == "--json":
			opts.JSON = true
		case a == "--online":
			opts.Online = true
		case a == "--compact":
			opts.Compact = true
		case a == "--sandbox":
			opts.Sandbox = true
		case a == "--airgap-strict":
			opts.AirgapStrict = true
		case a == "--jail":
			opts.Jail = true
		case a == "-h" || a == "--help":
			showHelp = true
		case a == "-v" || a == "--version":
			showVersion = true
		case a == "--config":
			if i+1 >= len(args) {
				return opts, nil, false, false, fmt.Errorf("flag --config requires a directory argument")
			}
			i++
			opts.ConfigDir = args[i]
		case strings.HasPrefix(a, "--config="):
			opts.ConfigDir = strings.TrimPrefix(a, "--config=")
		default:
			return opts, nil, false, false, fmt.Errorf("unknown global flag %q", a)
		}
	}
	return opts, nil, showHelp, showVersion, nil
}

func emitError(streams IO, asJSON bool, command string, mode posture.Mode, code, msg string) int {
	return emitErrorHint(streams, asJSON, command, mode, code, msg, hintFor(command, code, msg))
}

func emitErrorHint(streams IO, asJSON bool, command string, mode posture.Mode, code, msg, hint string) int {
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: command,
			OK:      false,
			Posture: mode,
			Error:   &output.ErrorInfo{Code: code, Message: msg, Hint: hint},
		})
		return 1
	}
	fmt.Fprintf(streams.Stderr, "fab: %s: %s\n", code, msg)
	if hint != "" {
		fmt.Fprintf(streams.Stderr, "  try: %s\n", hint)
	}
	return 1
}

func resolveLoopbackOverride() (string, error) {
	raw := strings.TrimSpace(os.Getenv("FAB_TEST_API_BASE"))
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid FAB_TEST_API_BASE: %w", err)
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", fmt.Errorf("FAB_TEST_API_BASE restricted to loopback hosts, got %q", host)
	}
	return raw, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

var nativeAliases = map[string]string{
	"ls":     "list",
	"tools":  "list",
	"f":      "find",
	"search": "find",
	"?":      "find",
	"st":     "status",
	"doc":    "doctor",
	"v":      "version",
}

func stripTrailingJSON(args []string) ([]string, bool) {
	out, foundJSON, _ := stripTrailingNativeFlags(args)
	return out, foundJSON
}

func stripTrailingNativeFlags(args []string) ([]string, bool, bool) {
	foundJSON := false
	foundOnline := false
	out := make([]string, 0, len(args))
	for _, a := range args {
		switch a {
		case "--json":
			foundJSON = true
			continue
		case "--online":
			foundOnline = true
			continue
		}
		out = append(out, a)
	}
	return out, foundJSON, foundOnline
}

func renderCockpitSummary(w io.Writer, opts Options, mode posture.Mode, reg *registry.Registry) {
	st := ui.NewStyle(w, false)
	cfgDir := opts.ConfigDir
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}
	if reg == nil {
		reg, _ = registry.Load(opts.ConfigDir)
	}

	ready, total, coreReady, coreTotal, localReady, localTotal := 0, 0, 0, 0, 0, 0
	if reg != nil {
		total = len(reg.Tools)
		binDir := installer.DefaultBinDir()
		for _, t := range reg.Tools {
			isReady := false
			if _, err := installer.LookBinary(binDir, t.Binary); err == nil {
				ready++
				isReady = true
			}
			if t.Source == "local" {
				localTotal++
				if isReady {
					localReady++
				}
			} else {
				coreTotal++
				if isReady {
					coreReady++
				}
			}
		}
	}

	activeCtx := "none"
	if cs, err := ctxprofile.Load(cfgDir); err == nil && cs.Active != "" {
		activeCtx = cs.Active
	}

	recipeCount := 0
	if rs, err := recipes.Load(cfgDir, recipes.DefaultAirlockDir()); err == nil {
		recipeCount = len(rs.Recipes)
	}

	repoCount := 0
	if repos, err := knowledge.ListRepoDocs(knowledge.DefaultRepoDocsDir()); err == nil {
		repoCount = len(repos)
	}
	conceptCount := 0
	if sw, err := knowledge.LoadSmallWorlds(knowledge.DefaultSmallWorldsDir()); err == nil {
		conceptCount = len(sw.Entries)
	}
	datapackCount := 0
	if ds, err := datapack.Load(cfgDir, datapack.DefaultAirlockDir()); err == nil {
		datapackCount = len(ds.Packs)
	}
	chatTools := "" // most people have none, and do not miss them
	if _, err := chatbridge.ResolveToolsBundle(knowledge.DefaultDir()); err == nil {
		chatTools = " · chat-tools=synced"
	}

	cfgPerm := "n/a"
	if info, err := os.Lstat(cfgDir); err == nil {
		perm := info.Mode().Perm()
		if perm&0o077 == 0 {
			cfgPerm = fmt.Sprintf("%04o %s", perm, st.Icon("ok"))
		} else {
			cfgPerm = fmt.Sprintf("%04o %s", perm, st.Icon("error"))
		}
	}

	fmt.Fprintf(w, "%s %s   %s\n",
		st.Bold(st.Cyan("fab")),
		st.Dim(fmt.Sprintf("%s (%s)", version.Version, version.Commit)),
		st.Pill(string(mode), string(mode)))
	fmt.Fprintln(w, st.Rule(68))
	fmt.Fprintf(w, "  %s  %s  %s %s\n",
		st.Bold("Tools  "),
		st.Bar(ready, total, 20),
		st.Bold(fmt.Sprintf("%d/%d ready", ready, total)),
		st.Dim(fmt.Sprintf("(%d/%d core · %d/%d local)", coreReady, coreTotal, localReady, localTotal)))
	fmt.Fprintf(w, "  %s  %s\n",
		st.Bold("Brain  "),
		fmt.Sprintf("%s · %s",
			st.Cyan(fmt.Sprintf("recipes=%d · datapacks=%d%s", recipeCount, datapackCount, chatTools)),
			st.Dim(fmt.Sprintf("repodocs=%d · small-worlds=%d", repoCount, conceptCount))))
	fmt.Fprintf(w, "  %s  ctx=%s · config=%s · mcp=%s\n",
		st.Bold("Runtime"),
		st.Bold(activeCtx),
		cfgPerm,
		st.Dim(fmt.Sprintf("%d tools (--progressive: 3)", len(ParityMatrix))))
}

type helpRow struct{ cmd, text string }

func printRowsTo(w io.Writer, st ui.Style, rows []helpRow) {
	width := 0
	for _, r := range rows {
		width = max(width, len([]rune(r.cmd)))
	}
	for _, r := range rows {
		fmt.Fprintf(w, "  %s%s  %s\n", st.Cyan(r.cmd), strings.Repeat(" ", width-len([]rune(r.cmd))), r.text)
	}
}

func printDashboard(w io.Writer, opts Options, mode posture.Mode) {
	st := ui.NewStyle(w, false)
	renderCockpitSummary(w, opts, mode, nil)
	fmt.Fprintln(w)
	printRowsTo(w, st, []helpRow{
		{"fab who uses port 8006", "ask for a command, in English or Italian"},
		{"fab shrink holiday.mp4", "with the values it needs already in it"},
		{"fab gate", "check this repository"},
		{"fab ship", "run its tests and the gate before a release"},
		{"fab today", "where all your repositories stand"},
		{"fab list", "your tools: run one with fab <tool>"},
		{"fab --help", "everything else"},
	})
}

func printHelp(w io.Writer) {
	st := ui.NewStyle(w, false)
	fmt.Fprintf(w, "%s: ask, check, ship. Offline unless you say --online.\n\n", st.Bold(st.Cyan("fab")))
	fmt.Fprintf(w, "%s fab [flags] <question | command | tool> [args...]\n", st.Bold("Usage:"))

	section := func(title string, rows []helpRow) {
		fmt.Fprintf(w, "\n%s\n", st.Bold(title))
		printRowsTo(w, st, rows)
	}
	section("Ask (offline)", []helpRow{
		{"<any question>     ", "The answer, or the command that gives it. Quote it if it has ' or ?"},
		{"find <words>", "Everything on a subject: answers, commands, tools, repositories"},
		{"cmd <words | id>", "Commands for this system (--exec runs one, --copy, --graph)"},
		{"ask, code <words>", "Only the articles, or only their code"},
		{"gaps", "The questions nothing answered: the tools you miss"},
		{"repo <name>", "The docs of a synced repository (--tokens 128..8192)"},
		{"<port|CIDR|cron>", "fab 8006, fab 10.0.0.0/24, fab \"*/5 * * * *\""},
	})
	section("Check", []helpRow{
		{"gate               ", "Quality and security checks on a repository"},
		{"ship", "Its tests plus the gate: is it ready for a release?"},
		{"guard", "Let no push out of a repository before fab ship passes"},
		{"today", "All your repositories: done, under way, blocked, waiting for you"},
		{"eu-check <site>", "Privacy, security headers and TLS of a site (--online)"},
		{"explain", "SARIF or JSON findings on stdin, with how to fix them"},
		{"verify <file>", "Ed25519 signature and SHA256 of a file"},
	})
	section("Tools", []helpRow{
		{"<tool> [args]      ", "Run a registered tool, without network unless --online"},
		{"list", "Registered tools and whether they are installed"},
		{"install, upgrade", "Get a tool, checked against its digest (--online)"},
		{"register <name>", "Add one of your own tools"},
		{"ctx", "Environment profiles for the tools (no plaintext secrets)"},
	})
	section("fab itself", []helpRow{
		{"status, doctor     ", "What is ready, what is missing, what does not match the lockfile"},
		{"posture", "What the airgap blocks on this system"},
		{"airlock", "Sync the offline knowledge"},
		{"mcp", "Serve all this to AI agents over MCP"},
		{"completion <shell>", "Completion for zsh, bash or fish"},
	})
	section("Flags (before the command)", []helpRow{
		{"--online           ", "Allow the network for this run"},
		{"--json", "Structured output"},
		{"--sandbox", "Give the tool a clean environment, without your variables"},
		{"--jail", "Also confine the files it can read and write (macOS)"},
		{"--airgap-strict", "Also block loopback (with --jail) and proxies"},
		{"--compact", "Compress the output of a tool with l0-compressor"},
		{"--config <dir>", "Use another configuration directory"},
	})
	fmt.Fprintf(w, "\n'fab <command> --help' has the options and examples of each command.\n")
}
