package cli

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

// tryRouteRecipeL2 implements Level-2 operational routing:
//  1. Domain shortcuts (`fab net`, `fab sys`, `fab sec`, `fab app`, ...)
//  2. Recipe operational aliases (`fab conns`, `fab ip`, `fab dns <host>`, `fab tls <host>`, `fab mem`, `fab disk`, ...)
//
// L2 runs strictly AFTER L0 (native/registry/fab-* plugins) and L1 (smart.Detect),
// so it can never shadow a registered tool or plugin.
func tryRouteRecipeL2(ctx context.Context, streams IO, opts Options, mode posture.Mode, cfgDir, target string, targetArgs []string) (int, bool) {
	store, err := recipes.Load(cfgDir, recipes.DefaultAirlockDir())
	if err != nil {
		return 0, false
	}

	binDir := installer.DefaultBinDir()

	// Support trailing --json and --online on L2 routed commands.
	args, trailingJSON, trailingOnline := stripTrailingNativeFlags(targetArgs)
	if trailingJSON {
		opts.JSON = true
	}
	if trailingOnline {
		opts.Online = true
		mode = posture.Resolve(opts.Online)
	}

	// 1. Operational alias match (e.g. conns, ip, dns, tls, mem, disk, procs, routes, docker).
	if r, ok := store.LookupAlias(target); ok && !isQuestionAboutAlias(r, args) {
		return runRecipeAliasL2(ctx, streams, opts, mode, store, binDir, target, r, args), true
	}

	// 2. Domain shortcut match (e.g. net, sys, sec, app).
	if store.HasDomain(target) && !isQuestionAboutDomain(store, binDir, target, args) {
		return runRecipeDomainL2(streams, opts, mode, store, binDir, strings.ToLower(target), args), true
	}

	return 0, false
}

// isQuestionAboutAlias reports whether the words after an alias are more than
// the command can use: "docker" and "dns example.com mx" are commands, "docker
// non parte" and "dns come funziona" are questions. Running the command and
// dropping the words would answer something nobody asked.
func isQuestionAboutAlias(r recipes.Recipe, args []string) bool {
	var words []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return false
		}
		if !strings.Contains(a, "=") {
			words = append(words, a)
		}
	}
	if recipes.PrimaryRequiredParam(r) == "" {
		return len(words) > 0
	}
	usable := 1
	if r.ID == "net.dns.records" {
		usable = 2
	}
	return len(words) > usable || len(words) > 1 && len(recipes.ParamsIn(r, words[0])) == 0
}

// isQuestionAboutDomain does the same for "net", "sys", "app" and the others:
// with words that no command of the domain is mostly about, they start a question.
func isQuestionAboutDomain(store *recipes.Store, binDir, domain string, args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return false
		}
	}
	if len(args) == 0 {
		return false
	}
	matches := store.Search(strings.Join(args, " "), domain, false, runtime.GOOS, binDir, 1)
	return len(matches) == 0 || matches[0].Coverage < knowledge.MinCoverage
}

func runRecipeDomainL2(streams IO, opts Options, mode posture.Mode, store *recipes.Store, binDir, domain string, args []string) int {
	var readyOnly bool
	var queryParts []string
	for _, a := range args {
		switch a {
		case "--ready-only":
			readyOnly = true
		case "-h", "--help":
			fmt.Fprintf(streams.Stdout, "Usage: fab %s [query] [--ready-only] [--json]\nLists deterministic %s-domain recipes (routed via L2).\n", domain, domain)
			return 0
		default:
			if strings.HasPrefix(a, "-") {
				return emitError(streams, opts.JSON, domain, mode, output.ErrUsage, unknownArg(a, domain))
			}
			queryParts = append(queryParts, a)
		}
	}
	query := strings.Join(queryParts, " ")
	matches := store.Search(query, domain, readyOnly, runtime.GOOS, binDir, 0)
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: domain,
			OK:      len(matches) > 0,
			Posture: mode,
			Data: map[string]any{
				"routed_via": "L2:recipe_domain",
				"domain":     domain,
				"query":      query,
				"matches":    matches,
			},
		})
		if len(matches) == 0 {
			return 1
		}
		return 0
	}
	return renderCommands(streams, opts, store, matches, query)
}

func runRecipeAliasL2(ctx context.Context, streams IO, opts Options, mode posture.Mode, store *recipes.Store, binDir, alias string, r recipes.Recipe, args []string) int {
	var doExec, printOnly, confirmYes, copyClip, showGraph bool
	params := make(map[string]string)
	var positional []string

	for _, a := range args {
		switch a {
		case "--exec":
			doExec = true
		case "--print", "--dry-run":
			printOnly = true
		case "--yes":
			confirmYes = true
		case "--copy":
			copyClip = true
		case "--graph":
			showGraph = true
		case "-h", "--help":
			return showText(streams, opts, alias, mode, func(w io.Writer) {
				fmt.Fprintf(w, "Usage: fab %s [value|key=value...] [--print|--exec] [--copy] [--graph] [--json]\nShortcut for recipe %s: %s\n", alias, r.ID, r.Title)
			})
		default:
			if strings.HasPrefix(a, "-") {
				return emitError(streams, opts.JSON, alias, mode, output.ErrUsage, unknownArg(a, alias))
			}
			if idx := strings.IndexByte(a, '='); idx > 0 {
				params[a[:idx]] = a[idx+1:]
			} else {
				positional = append(positional, a)
			}
		}
	}

	// "fab dns mx example.com" says the same as "fab dns example.com mx".
	if r.ID == "net.dns.records" && len(positional) == 2 && slices.Contains(r.Params["type"].Values, strings.ToUpper(positional[0])) {
		positional[0], positional[1] = positional[1], positional[0]
	}

	// Bind first positional arg to primary required param (e.g. `fab dns cloudflare.com` -> host=cloudflare.com).
	if primary := recipes.PrimaryRequiredParam(r); primary != "" && len(positional) > 0 {
		if _, exists := params[primary]; !exists {
			params[primary] = positional[0]
			positional = positional[1:]
		}
	}
	// Secondary positional binding for `net.dns.records` record type (e.g. `fab dns cloudflare.com MX`).
	if r.ID == "net.dns.records" && len(positional) > 0 {
		if _, exists := params["type"]; !exists {
			params["type"] = strings.ToUpper(positional[0])
			positional = positional[1:]
		}
	}

	if len(positional) > 0 {
		return emitErrorHint(streams, opts.JSON, alias, mode, output.ErrUsage, notTaken(r, positional), "fab "+alias+" --help")
	}

	if showGraph {
		g, err := store.BuildGraph(r.ID, params, 3)
		if err != nil {
			return emitError(streams, opts.JSON, alias, mode, output.ErrUsage, err.Error())
		}
		if opts.JSON {
			_ = output.WriteJSON(streams.Stdout, output.Envelope{
				Command: alias,
				OK:      true,
				Posture: mode,
				Data:    map[string]any{"routed_via": "L2:recipe_alias", "mode": "graph", "graph": g},
			})
			return 0
		}
		st := ui.NewStyle(streams.Stdout, false)
		printGraphNode(streams.Stdout, st, g, "", true)
		return 0
	}

	// If required params are missing (e.g. bare `fab dns` or `fab tls`), show matching recipes
	// and usage instead of a cryptic missing-param error.
	if primary := recipes.PrimaryRequiredParam(r); primary != "" {
		if _, provided := params[primary]; !provided && !doExec {
			matches := store.Search(alias, r.Domain, false, runtime.GOOS, binDir, 10)
			if opts.JSON {
				_ = output.WriteJSON(streams.Stdout, output.Envelope{
					Command: alias,
					OK:      true,
					Posture: mode,
					Data: map[string]any{
						"routed_via": "L2:recipe_alias",
						"mode":       "usage",
						"recipe_id":  r.ID,
						"usage":      fmt.Sprintf("fab %s <%s>", alias, primary),
						"matches":    matches,
					},
				})
				return 0
			}
			st := ui.NewStyle(streams.Stdout, false)
			fmt.Fprintf(streams.Stdout, "%s %s\n\n", st.Bold("Usage:"), st.Cyan(fmt.Sprintf("fab %s <%s>", alias, primary)))
			return renderCommands(streams, opts, store, matches, alias)
		}
	}

	res, err := store.Resolve(r.ID, params, runtime.GOOS, binDir)
	if err != nil {
		return emitError(streams, opts.JSON, alias, mode, output.ErrUsage, err.Error())
	}

	// Execution policy:
	// - Explicit --exec always attempts execution (subject to posture/risk/readiness gates).
	// - A recipe that fab does not ship is shown, and runs only with --exec: a pack
	//   or a local file must not decide what a bare word starts.
	// - Direct execution without --exec when: !printOnly && !copyClip && !opts.JSON && risk == "ro"
	//   AND (network == "offline" || mode == posture.Online).
	ours := res.Recipe.Source == recipes.SourceCore
	wantsExec := doExec || (ours && !printOnly && !copyClip && res.Recipe.Risk == "ro" && res.Ready)
	if wantsExec && mode == posture.Airgap && res.Recipe.Network == "required" {
		if askOnline(ctx, streams, opts, res.RenderedCommand+" needs the network.") {
			mode = posture.Online
		} else if ctx.Err() != nil {
			return exitInterrupted
		}
	}
	shouldExec := doExec || (ours && !printOnly && !copyClip && !opts.JSON && res.Recipe.Risk == "ro" && (res.Recipe.Network == "offline" || mode == posture.Online))
	if shouldExec {
		return execResolvedRecipe(ctx, streams, opts, mode, binDir, res, confirmYes)
	}

	copied := false
	if copyClip {
		if err := copyToClipboard(res.RenderedCommand); err != nil {
			return emitError(streams, opts.JSON, alias, mode, output.ErrRuntime, err.Error())
		}
		copied = true
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: alias,
			OK:      true,
			Posture: mode,
			Data: map[string]any{
				"routed_via": "L2:recipe_alias",
				"mode":       "render",
				"resolved":   res,
				"copied":     copied,
			},
		})
		return 0
	}

	code := renderResolvedRecipe(streams, false, mode, res, copied)
	if !ours && !printOnly && !copied && res.Recipe.Agent == nil {
		st := ui.NewStyle(streams.Stdout, false)
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Yellow(fmt.Sprintf("this recipe is not part of fab (%s): add --exec to run it", res.Recipe.Source)))
	}
	if res.Recipe.Network == "required" && mode == posture.Airgap {
		st := ui.NewStyle(streams.Stdout, false)
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Yellow(fmt.Sprintf("airgap: re-run with 'fab --online %s %s' to execute", alias, quoteArgs(args))))
	}
	return code
}
