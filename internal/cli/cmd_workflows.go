package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/answer"
	"github.com/fabriziosalmi/fab-cli/internal/datapack"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/mcp"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
	"github.com/fabriziosalmi/fab-cli/internal/workflows"
)

// gateLine is the line that a person sees while the gate runs.
func gateLine(running []string, done, total int) string {
	line := fmt.Sprintf("fab gate: %d of %d checks done", done, total)
	if len(running) > 0 {
		line += ", running " + strings.Join(running, ", ")
	}
	return line
}

func cmdGate(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	gOpts := workflows.GateOptions{BinDir: installer.DefaultBinDir(), ConfigDir: opts.ConfigDir, Online: mode == posture.Online}
	var glCodeQualityOut, junitOut string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--strict":
			gOpts.Strict = true
		case "--all":
			gOpts.All = true
		case "--base":
			if i+1 >= len(args) || args[i+1] == "" {
				return emitError(streams, opts.JSON, "gate", mode, output.ErrUsage, "--base requires a revision")
			}
			i++
			gOpts.Base = args[i]
		case "--repo":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "gate", mode, output.ErrUsage, "--repo requires a value")
			}
			i++
			gOpts.Repo = args[i]
		case "--dir":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "gate", mode, output.ErrUsage, "--dir requires a path")
			}
			i++
			gOpts.Dir = args[i]
		case "--gitlab-codequality":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "gate", mode, output.ErrUsage, "--gitlab-codequality requires an output file path")
			}
			i++
			glCodeQualityOut = args[i]
		case "--junit-out":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "gate", mode, output.ErrUsage, "--junit-out requires an output file path")
			}
			i++
			junitOut = args[i]
		default:
			return emitError(streams, opts.JSON, "gate", mode, output.ErrUsage, unknownArg(args[i], "gate"))
		}
	}
	if gOpts.All && gOpts.Base != "" {
		return emitError(streams, opts.JSON, "gate", mode, output.ErrUsage, "--all and --base exclude each other")
	}

	gctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	var live *ui.Live
	if !opts.JSON {
		live = ui.NewLive(streams.Stderr)
	}
	gOpts.OnProgress = func(running []string, done, total int) { live.Set(gateLine(running, done, total)) }
	rep, err := workflows.RunGate(gctx, gOpts)
	live.Close()
	if errors.Is(err, workflows.ErrStopped) {
		_ = emitError(streams, opts.JSON, "gate", mode, output.ErrRuntime, err.Error())
		return exitInterrupted
	}
	if err != nil {
		return emitError(streams, opts.JSON, "gate", mode, output.ErrRuntime, err.Error())
	}

	if glCodeQualityOut != "" {
		if err := workflows.WriteGitLabCodeQuality(glCodeQualityOut, rep); err != nil {
			return emitError(streams, opts.JSON, "gate", mode, output.ErrRuntime, fmt.Sprintf("write gitlab codequality: %v", err))
		}
	}
	if junitOut != "" {
		if err := workflows.WriteJUnitXML(junitOut, rep); err != nil {
			return emitError(streams, opts.JSON, "gate", mode, output.ErrRuntime, fmt.Sprintf("write junit xml: %v", err))
		}
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "gate",
			OK:      rep.Passed,
			Posture: mode,
			Data:    rep,
		})
	} else {
		stUI := ui.NewStyle(streams.Stdout, false)
		fmt.Fprintf(streams.Stdout, "%s %s  %s  %s\n",
			stUI.Bold("fab gate:"), stUI.Cyan(rep.Repo), stUI.Pill(rep.Verdict, rep.Verdict), stUI.Dim("coverage="+rep.Coverage))
		fmt.Fprintln(streams.Stdout, stUI.Rule(72))
		for _, c := range rep.Checks {
			fmt.Fprintf(streams.Stdout, "  %s [%s] %-22s %s (%dms) %s\n",
				stUI.Icon(c.Status), stUI.Status(fmt.Sprintf("%-7s", c.Status)), c.Tool, stUI.Dim(c.StableID), c.DurationMs, c.Detail)
			if len(c.Findings) > 1 {
				for _, f := range c.Findings {
					fmt.Fprintf(streams.Stdout, "      %s\n", f)
				}
			}
		}
		fmt.Fprintln(streams.Stdout, stUI.Rule(72))
		fmt.Fprintf(streams.Stdout, "  %s  coverage=%s · passed=%v\n",
			stUI.Bar(rep.Executed, rep.Total, 20), rep.Coverage, rep.Passed)
		if rep.Base != "" {
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim("what was already in "+rep.Base[:12]+" does not block; --all counts everything"))
		} else if rep.BaseNote != "" {
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim(rep.BaseNote))
		}
		printAccepted(streams, stUI, rep)
		if rep.Executed == 0 {
			if reg, err := registry.Load(opts.ConfigDir); err == nil {
				if line := getLine(reg, []string{"l0-git", "def0"}); line != "" {
					fmt.Fprintf(streams.Stdout, "  %s\n", line)
				}
			}
		}
	}
	if !rep.Passed {
		return 1
	}
	return 0
}

func cmdAirlock(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	var sourceDir, repoDocsDir, smallWorldsDir, recipesDir, datapacksDir, remoteURL string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--source":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "airlock", mode, output.ErrUsage, "--source requires a directory path")
			}
			i++
			sourceDir = args[i]
		case "--repodocs":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "airlock", mode, output.ErrUsage, "--repodocs requires a directory path")
			}
			i++
			repoDocsDir = args[i]
		case "--small-worlds":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "airlock", mode, output.ErrUsage, "--small-worlds requires a directory path")
			}
			i++
			smallWorldsDir = args[i]
		case "--recipes":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "airlock", mode, output.ErrUsage, "--recipes requires a directory path")
			}
			i++
			recipesDir = args[i]
		case "--datapacks":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "airlock", mode, output.ErrUsage, "--datapacks requires a directory path")
			}
			i++
			datapacksDir = args[i]
		case "--url":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "airlock", mode, output.ErrUsage, "--url requires a base URL")
			}
			i++
			remoteURL = args[i]
		default:
			return emitError(streams, opts.JSON, "airlock", mode, output.ErrUsage, unknownArg(args[i], "airlock"))
		}
	}

	targetDir := knowledge.DefaultDir()
	var rep *knowledge.SyncReport
	var err error
	activePosture := mode

	switch {
	case datapacksDir != "":
		rep, err = datapack.SyncFromLocal(datapacksDir, datapack.DefaultAirlockDir())
	case recipesDir != "":
		rep, err = recipes.SyncFromLocal(recipesDir, recipes.DefaultAirlockDir())
	case smallWorldsDir != "":
		rep, err = knowledge.SyncSmallWorldsFromLocal(smallWorldsDir, knowledge.DefaultSmallWorldsDir())
	case repoDocsDir != "":
		rep, err = knowledge.SyncRepoDocsFromLocal(repoDocsDir, knowledge.DefaultRepoDocsDir())
	case sourceDir != "":
		rep, err = knowledge.SyncFromLocal(sourceDir, targetDir)
	default:
		if netErr := posture.CheckNetwork(mode, "required"); netErr != nil {
			return emitError(streams, opts.JSON, "airlock", mode, output.ErrAirgapBlocked, netErr.Error())
		}
		activePosture = posture.Airlock
		actx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		rep, err = knowledge.SyncFromRemote(actx, remoteURL, targetDir, nil)
	}

	if err != nil {
		return emitError(streams, opts.JSON, "airlock", activePosture, output.ErrRuntime, err.Error())
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "airlock",
			OK:      true,
			Posture: activePosture,
			Data:    rep,
		})
		return 0
	}

	fmt.Fprintf(streams.Stdout, "fab airlock: synced %d files from %s (snapshot=%s)\n", rep.TotalFiles, rep.Source, rep.SnapshotDate)
	fmt.Fprintf(streams.Stdout, "  added=%d updated=%d unchanged=%d -> %s\n", len(rep.Added), len(rep.Updated), len(rep.Unchanged), rep.TargetDir)
	if rep.Trust != "" {
		fmt.Fprintf(streams.Stdout, "  trust: %s\n", rep.Trust)
	}
	for _, s := range rep.Skipped {
		fmt.Fprintf(streams.Stdout, "  skipped: %s\n", s)
	}
	fmt.Fprintf(streams.Stdout, "  posture returned to: %s\n", posture.Airgap)
	return 0
}

func cmdKnowledgeQuery(ctx context.Context, streams IO, opts Options, mode posture.Mode, cmdName string, codeOnly bool, args []string) int {
	limit, full := 3, false
	copyClip := false
	var queryParts []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--copy" {
			copyClip = true
			continue
		}
		if args[i] == "--limit" {
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, "--limit requires a positive integer")
			}
			i++
			parsed, err := strconv.Atoi(args[i])
			if err != nil || parsed <= 0 {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, fmt.Sprintf("invalid --limit value %q", args[i]))
			}
			limit, full = parsed, true
			continue
		}
		queryParts = append(queryParts, args[i])
	}
	query := strings.TrimSpace(strings.Join(queryParts, " "))
	if query == "" {
		return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, fmt.Sprintf("usage: fab %s [--limit N] [--copy] <query>", cmdName))
	}

	store, err := knowledge.LoadStore(knowledge.DefaultDir())
	if err != nil {
		return emitError(streams, opts.JSON, cmdName, mode, output.ErrRuntime, err.Error())
	}

	matches := store.Search(query, codeOnly, limit)
	answered := len(matches) > 0 && matches[0].Confident
	copied := false
	if copyClip && answered {
		var clipText string
		if codeOnly && len(matches[0].Snippets) > 0 {
			clipText = matches[0].Snippets[0].Code
		} else if len(matches[0].Answers) > 0 {
			clipText = strings.Join(matches[0].Answers, "\n\n")
		}
		if clipText != "" {
			if err := copyToClipboard(clipText); err != nil {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrRuntime, err.Error())
			}
			copied = true
		}
	}
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: cmdName,
			OK:      answered,
			Posture: mode,
			Data: map[string]any{
				"query":   query,
				"matches": matches,
				"copied":  copied,
			},
		})
		return exitFor(answered)
	}
	if !answered {
		return renderNearest(ctx, streams, opts, answer.Report{FAQMatches: matches}, query)
	}

	stUI := ui.NewStyle(streams.Stdout, false)
	if copied {
		fmt.Fprintf(streams.Stderr, "%s\n", stUI.Green("copied the first result to the clipboard"))
	}
	// Without --limit: the best result in full, the others as pointers.
	shown := matches[:1]
	if full {
		shown = matches
	}
	for idx, m := range shown {
		if idx > 0 {
			fmt.Fprintln(streams.Stdout, stUI.Dim("---"))
		}
		if !codeOnly {
			renderFAQ(streams, m)
			continue
		}
		fmt.Fprintf(streams.Stdout, "%s %s\n", stUI.Bold(titleOf(m)), stUI.Dim("["+m.Category+" · "+m.Slug+"]"))
		for _, sn := range m.Snippets {
			fmt.Fprintln(streams.Stdout, stUI.RenderMarkdown(fmt.Sprintf("```%s\n%s\n```", sn.Language, sn.Code)))
		}
	}
	renderMore(streams, answer.Report{FAQMatches: matches}, len(shown))
	return 0
}

func cmdPorta(streams IO, asJSON bool, mode posture.Mode, args []string) int {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return emitError(streams, asJSON, "porta", mode, output.ErrUsage, unknownArg(a, "porta"))
		}
	}
	query := strings.TrimSpace(strings.Join(args, " "))
	ports := knowledge.LookupPort(query)
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "porta",
			OK:      len(ports) > 0,
			Posture: mode,
			Data:    map[string]any{"query": query, "ports": ports},
		})
		if len(ports) == 0 {
			return 1
		}
		return 0
	}
	if len(ports) == 0 {
		fmt.Fprintf(streams.Stderr, "fab porta: no port found for %q\n", query)
		return 1
	}
	fmt.Fprintf(streams.Stdout, "%-6s %-8s %-14s %s\n", "PORT", "PROTO", "SERVICE", "DESCRIPTION")
	for _, p := range ports {
		fmt.Fprintf(streams.Stdout, "%-6d %-8s %-14s %s\n", p.Port, p.Proto, p.Service, p.Description)
	}
	return 0
}

func readFileConfined(path string) ([]byte, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.Base(abs))
}

// maxReportBytes is the largest report that fab reads: more is an error, because
// half a report is not a report.
const maxReportBytes = 64 << 20

func cmdExplain(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	var filePath string
	limit := 2
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--file", "-f":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "explain", mode, output.ErrUsage, "--file requires a path")
			}
			i++
			filePath = args[i]
		case "--limit":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "explain", mode, output.ErrUsage, "--limit requires a positive integer")
			}
			i++
			parsed, err := strconv.Atoi(args[i])
			if err != nil || parsed <= 0 {
				return emitError(streams, opts.JSON, "explain", mode, output.ErrUsage, fmt.Sprintf("invalid --limit value %q", args[i]))
			}
			limit = parsed
		default:
			return emitError(streams, opts.JSON, "explain", mode, output.ErrUsage, unknownArg(args[i], "explain"))
		}
	}

	var raw []byte
	var err error
	if filePath != "" {
		raw, err = readFileConfined(filePath)
	} else {
		raw, err = readAllContext(ctx, streams.Stdin, maxReportBytes)
	}
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if err != nil {
		return emitError(streams, opts.JSON, "explain", mode, output.ErrRuntime, err.Error())
	}

	findings, err := knowledge.ParseFindings(raw)
	if err != nil {
		return emitError(streams, opts.JSON, "explain", mode, output.ErrUsage, err.Error()+" (stdin or --file)")
	}

	explanations := []knowledge.Explanation{}
	if len(findings) > 0 { // a clean report needs no knowledge to be read
		store, err := knowledge.LoadStore(knowledge.DefaultDir())
		if err != nil {
			return emitError(streams, opts.JSON, "explain", mode, output.ErrRuntime, err.Error())
		}
		explanations = store.ExplainFindings(findings, limit)
	}
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "explain",
			OK:      true,
			Posture: mode,
			Data: map[string]any{
				"findings_count": len(findings),
				"explanations":   explanations,
			},
		})
		return 0
	}

	if len(findings) == 0 {
		fmt.Fprintln(streams.Stdout, "the report has no findings")
	}
	for idx, ex := range explanations {
		if idx > 0 {
			fmt.Fprintln(streams.Stdout, "===")
		}
		fmt.Fprintf(streams.Stdout, "Finding: %s %s\n", ex.Finding.RuleID, ex.Finding.Message)
		if ex.Finding.File != "" {
			fmt.Fprintf(streams.Stdout, "  file: %s\n", ex.Finding.File)
		}
		if len(ex.Matches) == 0 {
			fmt.Fprintln(streams.Stdout, "  no offline remediation match")
			continue
		}
		for _, m := range ex.Matches {
			fmt.Fprintf(streams.Stdout, "  -> [%s] %s (score=%d)\n", m.Category, m.Slug, m.Score)
			for _, sn := range m.Snippets {
				fmt.Fprintf(streams.Stdout, "```%s\n%s\n```\n", sn.Language, sn.Code)
			}
		}
	}
	return 0
}

func cmdMCP(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	compact := opts.Compact
	progressive := false
	profile := "full"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--compact":
			compact = true
		case "--progressive":
			progressive = true
		case "--profile":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "mcp", mode, output.ErrUsage, "--profile requires full|gate|kb|ops")
			}
			i++
			profile = strings.ToLower(strings.TrimSpace(args[i]))
			if !mcp.IsValidProfile(profile) {
				return emitError(streams, opts.JSON, "mcp", mode, output.ErrUsage, fmt.Sprintf("unknown --profile %q (expected full|gate|kb|ops)", profile))
			}
		default:
			return emitError(streams, opts.JSON, "mcp", mode, output.ErrUsage, unknownArg(args[i], "mcp"))
		}
	}

	srv := mcp.NewServer(mcp.ServerOptions{
		ConfigDir:    opts.ConfigDir,
		BinDir:       installer.DefaultBinDir(),
		KnowledgeDir: knowledge.DefaultDir(),
		Posture:      mode,
		Compact:      compact,
		Progressive:  progressive,
		Profile:      profile,
	})
	err := srv.Serve(ctx, streams.Stdin, streams.Stdout)
	if ctx.Err() != nil {
		return exitInterrupted
	}
	if err != nil {
		fmt.Fprintf(streams.Stderr, "fab mcp: %v\n", err)
		return 1
	}
	return 0
}

func cmdEUCheck(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	var target string
	var strict bool
	for _, a := range args {
		switch a {
		case "--strict":
			strict = true
		default:
			if strings.HasPrefix(a, "-") {
				return emitError(streams, opts.JSON, "eu-check", mode, output.ErrUsage, unknownArg(a, "eu-check"))
			}
			if target != "" {
				return emitError(streams, opts.JSON, "eu-check", mode, output.ErrUsage, fmt.Sprintf("expected single target domain/URL, got extra arg %q", a))
			}
			target = a
		}
	}
	if target == "" {
		return emitError(streams, opts.JSON, "eu-check", mode, output.ErrUsage, "usage: fab --online eu-check [--strict] <domain|url>")
	}
	if err := posture.CheckNetwork(mode, "required"); err != nil {
		return emitError(streams, opts.JSON, "eu-check", mode, output.ErrAirgapBlocked, err.Error())
	}

	ectx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	rep, err := workflows.RunEUCheck(ectx, workflows.EUCheckOptions{
		Target: target,
		Strict: strict,
		BinDir: installer.DefaultBinDir(),
	})
	if err != nil {
		return emitError(streams, opts.JSON, "eu-check", mode, output.ErrRuntime, err.Error())
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "eu-check",
			OK:      rep.Passed,
			Posture: mode,
			Data:    rep,
		})
	} else {
		st := ui.NewStyle(streams.Stdout, false)
		verdict := "pass"
		switch {
		case strings.HasPrefix(rep.Coverage, "0/") && !strict:
			verdict = "not checked"
		case !rep.Passed:
			verdict = "fail"
		case rep.Partial:
			verdict = "partial"
		}
		fmt.Fprintf(streams.Stdout, "fab eu-check: %s  %s  coverage=%s\n", rep.Domain, strings.ToUpper(verdict), rep.Coverage)
		var missing []string
		for _, c := range rep.Checks {
			fmt.Fprintf(streams.Stdout, "  %s %-14s %s %s\n", st.Status(c.Status), c.Tool, c.Detail, st.Dim(fmt.Sprintf("(%dms)", c.DurationMs)))
			if strings.HasSuffix(c.Detail, "not installed") {
				missing = append(missing, c.Tool)
			}
		}
		if reg, err := registry.Load(opts.ConfigDir); err == nil {
			if line := getLine(reg, missing); line != "" {
				fmt.Fprintf(streams.Stdout, "  %s\n", line)
			}
		}
	}
	if !rep.Passed {
		return 1
	}
	return 0
}

func cmdVerify(streams IO, opts Options, mode posture.Mode, args []string) int {
	var filePath, sigInput, pubKey string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--sig":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "verify", mode, output.ErrUsage, "--sig requires a signature file or hex/base64 string")
			}
			i++
			sigInput = args[i]
		case "--pubkey":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "verify", mode, output.ErrUsage, "--pubkey requires a key file or hex/base64 string")
			}
			i++
			pubKey = args[i]
		default:
			if strings.HasPrefix(args[i], "-") {
				return emitError(streams, opts.JSON, "verify", mode, output.ErrUsage, unknownArg(args[i], "verify"))
			}
			if filePath != "" {
				return emitError(streams, opts.JSON, "verify", mode, output.ErrUsage, fmt.Sprintf("expected single file argument, got extra arg %q", args[i]))
			}
			filePath = args[i]
		}
	}
	if filePath == "" || sigInput == "" || pubKey == "" {
		return emitError(streams, opts.JSON, "verify", mode, output.ErrUsage, "usage: fab verify <file> --sig <sig-file|hex> --pubkey <key-file|hex>")
	}

	res, err := installer.VerifyFileEd25519(filePath, sigInput, pubKey)
	if err != nil {
		return emitError(streams, opts.JSON, "verify", mode, output.ErrRuntime, err.Error())
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "verify",
			OK:      res.Valid,
			Posture: mode,
			Data:    res,
		})
	} else {
		fmt.Fprintf(streams.Stdout, "fab verify [%s]: %s\n  sha256: %s\n  pubkey: %s\n", res.Status, res.File, res.SHA256,
			cmp.Or(res.PublicKeyHex, "sha256:"+res.PublicKeySHA256))
	}
	if !res.Valid {
		return 1
	}
	return 0
}

func cmdRepo(streams IO, opts Options, mode posture.Mode, args []string) int {
	var repoName string
	var listOnly bool
	tokens := 1024

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--list", "-l":
			listOnly = true
		case "--tokens", "-t":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "repo", mode, output.ErrUsage, "--tokens requires a budget (128|256|512|1024|2048|4096|8192)")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || !knowledge.IsValidTokenBudget(n) {
				return emitError(streams, opts.JSON, "repo", mode, output.ErrUsage, fmt.Sprintf("invalid --tokens %q (valid: 128, 256, 512, 1024, 2048, 4096, 8192)", args[i]))
			}
			tokens = n
		default:
			if strings.HasPrefix(args[i], "-") {
				return emitError(streams, opts.JSON, "repo", mode, output.ErrUsage, unknownArg(args[i], "repo"))
			}
			if repoName != "" {
				return emitError(streams, opts.JSON, "repo", mode, output.ErrUsage, fmt.Sprintf("expected single repo name, got extra arg %q", args[i]))
			}
			repoName = args[i]
		}
	}

	dir := knowledge.DefaultRepoDocsDir()
	if listOnly || repoName == "" {
		repos, err := knowledge.ListRepoDocs(dir)
		if err != nil {
			return emitError(streams, opts.JSON, "repo", mode, output.ErrRuntime, err.Error())
		}
		if opts.JSON {
			_ = output.WriteJSON(streams.Stdout, output.Envelope{
				Command: "repo",
				OK:      true,
				Posture: mode,
				Data:    map[string]any{"count": len(repos), "repos": repos},
			})
			return 0
		}
		fmt.Fprintf(streams.Stdout, "repodocs (%d repos, budgets: 128..8192):\n", len(repos))
		for _, r := range repos {
			fmt.Fprintf(streams.Stdout, "  %s\n", r)
		}
		return 0
	}

	doc, err := knowledge.LoadRepoDoc(dir, repoName, tokens)
	if err != nil {
		if repos, listErr := knowledge.ListRepoDocs(dir); listErr == nil && !slices.Contains(repos, repoName) {
			return emitErrorHint(streams, opts.JSON, "repo", mode, output.ErrRuntime, fmt.Sprintf("no offline docs for %q", repoName), unknownRepoHint(repoName, repos))
		}
		return emitError(streams, opts.JSON, "repo", mode, output.ErrRuntime, err.Error())
	}
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "repo",
			OK:      true,
			Posture: mode,
			Data:    doc,
		})
		return 0
	}
	stUI := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s\n\n%s\n", stUI.Bold(stUI.Blue(fmt.Sprintf("# %s (%d tokens)", doc.Repo, doc.Tokens))), stUI.RenderMarkdown(strings.TrimSpace(doc.Content)))
	return 0
}

// printAccepted says what .fab/accepted.json did, and how to accept a finding
// when one blocks.
func printAccepted(streams IO, stUI ui.Style, rep *workflows.GateReport) {
	if a := rep.Accepted; a != nil {
		switch {
		case a.Error != "":
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim("no acceptance counts: "+a.File+" of the base: "+a.Error))
		case a.OnBase:
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim(fmt.Sprintf("%s of the base: %s in force, %s let through",
				a.File, workflows.Counted(a.Counted, "acceptance"), workflows.Counted(a.Used, "finding"))))
		}
		if len(a.BranchOnly) > 0 {
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim(fmt.Sprintf("%s only in this tree, which count once on the main branch: %s",
				workflows.Counted(len(a.BranchOnly), "acceptance"), strings.Join(a.BranchOnly, "; "))))
		}
		if len(a.Expired) > 0 {
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim("ended: "+strings.Join(a.Expired, "; ")))
		}
		if len(a.Unused) > 0 {
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim("let nothing through, to remove: "+strings.Join(a.Unused, "; ")))
		}
		if a.TreeError != "" {
			fmt.Fprintf(streams.Stdout, "  %s %s\n", stUI.Icon("fail"), "the gate fails: "+a.File+" of this tree is not valid: "+a.TreeError)
		}
	}
	for _, c := range rep.Checks {
		if len(c.Accept) > 0 {
			fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim("to accept a finding: put its entry ('fab gate --json', accept) in "+workflows.AcceptedFile+
				" with a reason and an end, and merge that to the main branch first"))
			return
		}
	}
}
