package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/answer"
	"github.com/fabriziosalmi/fab-cli/internal/dispatch"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

func cmdCmd(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	cfgDir := opts.ConfigDir
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}
	store, err := recipes.Load(cfgDir, recipes.DefaultAirlockDir())
	if err != nil {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrRegistryInvalid, err.Error())
	}

	var domain string
	var listOnly, readyOnly, showGraph, doExec, confirmYes, copyClip bool
	limit := 10
	var positional []string
	params := make(map[string]string)

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--list":
			listOnly = true
		case "--ready-only":
			readyOnly = true
		case "--graph":
			showGraph = true
		case "--exec":
			doExec = true
		case "--yes":
			confirmYes = true
		case "--copy":
			copyClip = true
		case "--domain", "-d":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, "--domain requires one of "+strings.Join(store.Domains(), "|"))
			}
			i++
			domain = args[i]
		case "--limit", "-n":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, "--limit requires a positive integer")
			}
			i++
			parsed, err := strconv.Atoi(args[i])
			if err != nil || parsed <= 0 {
				return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, fmt.Sprintf("invalid --limit %q", args[i]))
			}
			limit = parsed
		default:
			if strings.HasPrefix(a, "-") {
				return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, unknownArg(a, "cmd"))
			}
			if idx := strings.IndexByte(a, '='); idx > 0 && len(positional) > 0 {
				params[a[:idx]] = a[idx+1:]
			} else {
				positional = append(positional, a)
			}
		}
	}

	binDir := installer.DefaultBinDir()

	if listOnly || len(positional) == 0 {
		return renderRecipeSearch(streams, opts.JSON, mode, store, "", domain, readyOnly, binDir, 0)
	}

	first := positional[0]
	if showGraph {
		if _, ok := store.Recipes[first]; !ok {
			return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, fmt.Sprintf("unknown recipe id %q for --graph", first))
		}
		g, err := store.BuildGraph(first, params, 3)
		if err != nil {
			return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, err.Error())
		}
		if opts.JSON {
			_ = output.WriteJSON(streams.Stdout, output.Envelope{
				Command: "cmd",
				OK:      true,
				Posture: mode,
				Data:    map[string]any{"mode": "graph", "graph": g},
			})
			return 0
		}
		st := ui.NewStyle(streams.Stdout, false)
		printGraphNode(streams.Stdout, st, g, "", true)
		return 0
	}

	// Exact recipe ID match -> resolve/render (or execute if --exec).
	if r, exact := store.Recipes[first]; exact {
		if rest := bindPositional(r, params, positional[1:]); len(rest) > 0 {
			return emitErrorHint(streams, opts.JSON, "cmd", mode, output.ErrUsage, notTaken(r, rest), "fab cmd "+first+" <key=value>...")
		}
		res, err := store.Resolve(first, params, runtime.GOOS, binDir)
		if err != nil {
			return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, err.Error())
		}
		if doExec {
			return execResolvedRecipe(ctx, streams, opts, mode, binDir, res, confirmYes)
		}
		copied := false
		if copyClip && res.Recipe.Agent == nil {
			if err := copyToClipboard(res.RenderedCommand); err != nil {
				return emitError(streams, opts.JSON, "cmd", mode, output.ErrRuntime, err.Error())
			}
			copied = true
		}
		return renderResolvedRecipe(streams, opts.JSON, mode, res, copied)
	}

	if doExec {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage, fmt.Sprintf("--exec requires an exact recipe id, got %q", first))
	}

	query := strings.Join(positional, " ")
	return renderRecipeSearch(streams, opts.JSON, mode, store, query, domain, readyOnly, binDir, limit)
}

// bindPositional gives the first of words to the parameter it can only be for:
// the one that is required, or the only one there is. It returns the others.
func bindPositional(r recipes.Recipe, params map[string]string, words []string) []string {
	if len(words) == 0 {
		return nil
	}
	name := recipes.PrimaryRequiredParam(r)
	if all := recipes.ParamNames(r); name == "" && len(all) == 1 {
		name = all[0]
	}
	if _, given := params[name]; name == "" || given {
		return words
	}
	params[name] = words[0]
	return words[1:]
}

// notTaken says which words a recipe has no use for. Dropping them would run
// something other than what was asked.
func notTaken(r recipes.Recipe, words []string) string {
	msg := fmt.Sprintf("recipe %q does not take %s", r.ID, strings.Join(words, " "))
	if params := recipes.ParamNames(r); len(params) > 0 {
		msg += ": its parameters are " + strings.Join(params, ", ")
	}
	return msg
}

func renderRecipeSearch(streams IO, asJSON bool, mode posture.Mode, store *recipes.Store, query, domain string, readyOnly bool, binDir string, limit int) int {
	matches := store.Search(query, domain, readyOnly, runtime.GOOS, binDir, limit)
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "cmd",
			OK:      len(matches) > 0,
			Posture: mode,
			Data:    map[string]any{"mode": "search", "query": query, "domain": domain, "matches": matches},
		})
		if len(matches) == 0 {
			return 1
		}
		return 0
	}
	if len(matches) == 0 {
		fmt.Fprintf(streams.Stderr, "fab cmd: no recipes matching %q\n", query)
		if reg, err := registry.Load(""); err == nil {
			if tool, ok := reg.Lookup(strings.TrimSpace(query)); ok {
				fmt.Fprintf(streams.Stderr, "  hint: %q is a registered tool (%s) — run 'fab %s --help'\n", query, tool.Name, tool.Name)
			}
		}
		return 1
	}
	st := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s\n", st.Bold(fmt.Sprintf("%-22s %-6s %-4s %-9s %-8s %s", "RECIPE ID", "DOMAIN", "RISK", "NETWORK", "STATUS", "TITLE")))
	for _, m := range matches {
		status := "missing"
		if m.Agent != nil {
			status = "agent"
		} else if m.Ready {
			status = "ready"
		}
		fmt.Fprintf(streams.Stdout, "%s %-6s %-4s %-9s %s %s\n",
			st.Cyan(fmt.Sprintf("%-22s", m.ID)), m.Domain, m.Risk, m.Network, st.Status(fmt.Sprintf("%-8s", status)), m.Title)
	}
	return 0
}

// renderCommands lists recipes by the line that runs them.
func renderCommands(streams IO, opts Options, store *recipes.Store, matches []recipes.SearchMatch, query string) int {
	if len(matches) == 0 {
		fmt.Fprintf(streams.Stderr, "fab: no command here about %q\n", query)
		return 1
	}
	reg, _ := registry.Load(opts.ConfigDir)
	lines, width := make([]string, len(matches)), 0
	for i, m := range matches {
		lines[i] = shortCommand(reg, store, m)
		width = min(max(width, len(lines[i])), 56)
	}
	st := ui.NewStyle(streams.Stdout, false)
	for i, m := range matches {
		var notes []string
		if m.Network == "required" {
			notes = append(notes, "online")
		}
		if m.Risk == "mut" {
			notes = append(notes, "makes changes")
		}
		if m.Agent != nil {
			notes = append(notes, "ask your agent: "+m.Agent.Server)
		} else if !m.Ready {
			notes = append(notes, "missing: "+strings.Join(m.MissingBinaries, ", "))
		}
		note := ""
		if len(notes) > 0 {
			note = " " + st.Dim("["+strings.Join(notes, "; ")+"]")
		}
		fmt.Fprintf(streams.Stdout, "  %s  %s%s\n", st.Cyan(fmt.Sprintf("%-*s", width, lines[i])), m.Title, note)
	}
	return 0
}

// shortCommand is the shortest line that runs a recipe: its alias, unless a
// command, a tool or a plugin of that name comes first.
func shortCommand(reg *registry.Registry, store *recipes.Store, m recipes.SearchMatch) string {
	r := store.Recipes[m.ID]
	for _, alias := range r.Aliases {
		if first, ok := store.LookupAlias(alias); !ok || first.ID != r.ID || isTaken(reg, alias) {
			continue
		}
		line := "fab " + alias
		primary := recipes.PrimaryRequiredParam(r)
		if primary != "" {
			line += " <" + primary + ">"
		}
		for _, name := range recipes.ParamNames(r) {
			if r.Params[name].Required && name != primary {
				line += " " + name + "=<" + name + ">"
			}
		}
		return line
	}
	line, _ := answer.CommandFor(m, r)
	return line
}

// isTaken reports whether fab reads a word as something else before it looks at
// the aliases of the recipes.
func isTaken(reg *registry.Registry, word string) bool {
	if registry.ReservedNativeCommands[word] {
		return true
	}
	if reg != nil {
		if _, ok := reg.Lookup(word); ok {
			return true
		}
	}
	_, plugin := dispatch.FindPlugin(word)
	return plugin
}

func renderResolvedRecipe(streams IO, asJSON bool, mode posture.Mode, res *recipes.ResolvedRecipe, copied bool) int {
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "cmd",
			OK:      true,
			Posture: mode,
			Data:    map[string]any{"mode": "render", "resolved": res, "copied": copied},
		})
		return 0
	}
	st := ui.NewStyle(streams.Stdout, false)
	if a := res.Recipe.Agent; a != nil {
		fmt.Fprintf(streams.Stdout, "%s %s %s\n", st.Bold(st.Cyan(res.Recipe.ID)), st.Bold(res.Recipe.Title), st.Dim("["+res.Recipe.Source+"]"))
		renderAgent(streams.Stdout, st, *a)
		return 0
	}
	readyStr := "ready"
	if !res.Ready {
		readyStr = "missing"
	}
	fmt.Fprintf(streams.Stdout, "%s %s %s\n",
		st.Bold(st.Cyan(res.Recipe.ID)),
		st.Bold(res.Recipe.Title),
		st.Dim(fmt.Sprintf("[%s · risk=%s · net=%s · %s]", res.Recipe.Source, res.Recipe.Risk, res.Recipe.Network, readyStr)))
	fmt.Fprintf(streams.Stdout, "  %s %s\n", st.Bold("cmd:"), res.RenderedCommand)
	if copied {
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Green("copied to clipboard"))
	}
	if len(res.MissingBinaries) > 0 {
		fmt.Fprintf(streams.Stdout, "  %s %s\n", st.Red("missing:"), strings.Join(res.MissingBinaries, ", "))
	}
	if len(res.Next) > 0 {
		fmt.Fprintln(streams.Stdout, st.Dim("  next:"))
		for _, n := range res.Next {
			when := ""
			if n.When != "" {
				when = " — " + n.When
			}
			fmt.Fprintf(streams.Stdout, "    -> %s%s\n", st.Cyan(n.Command), st.Dim(when))
		}
	}
	return 0
}

func execResolvedRecipe(ctx context.Context, streams IO, opts Options, mode posture.Mode, binDir string, res *recipes.ResolvedRecipe, confirmYes bool) int {
	if a := res.Recipe.Agent; a != nil {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage,
			fmt.Sprintf("recipe %q has no command to run: ask an agent that has the MCP server %s", res.Recipe.ID, a.Server))
	}
	if err := posture.CheckNetwork(mode, res.Recipe.Network); err != nil {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrAirgapBlocked, err.Error())
	}
	if res.Recipe.Risk == "mut" && !confirmYes {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage,
			fmt.Sprintf("recipe %q is mutating (risk=mut); pass --exec --yes to confirm execution", res.Recipe.ID))
	}
	if !res.Ready {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrToolMissing,
			fmt.Sprintf("recipe %q missing required binaries: %s", res.Recipe.ID, strings.Join(res.MissingBinaries, ", ")))
	}
	if there := res.Overwrites(); there != "" {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrUsage,
			fmt.Sprintf("%s is already there and recipe %q would write over it: move it or choose another name", there, res.Recipe.ID))
	}

	if mode == posture.Airgap && res.Recipe.Network != "offline" && !netguard.Status().Enforced() {
		fmt.Fprintf(streams.Stderr, "fab: airgap is declared, not enforced: recipe %s may still use the network (%s)\n", res.Recipe.ID, netguard.Status().Detail)
	}
	if opts.Compact {
		fmt.Fprintln(streams.Stderr, "fab: --compact does not apply to recipes; output is not compressed")
	}

	stdout, stderr := streams.Stdout, streams.Stderr
	var out, errOut cappedBuffer
	if opts.JSON {
		stdout, stderr = &out, &errOut
	}
	code, err := recipes.ExecStages(ctx, binDir, res.Stages, res.Stdin, dispatch.ExecOptions{
		ScrubEnv:     opts.Sandbox,
		DenyNetwork:  mode == posture.Airgap,
		AirgapStrict: opts.AirgapStrict,
		Jail:         opts.Jail,
	}, streams.Stdin, stdout, stderr)
	if err != nil {
		return emitError(streams, opts.JSON, "cmd", mode, output.ErrRuntime, err.Error())
	}
	if opts.JSON {
		env := output.Envelope{Command: "cmd", OK: code == 0, Posture: mode, Data: map[string]any{
			"mode": "exec", "id": res.Recipe.ID, "command": res.RenderedCommand, "exit_code": code,
			"stdout": out.buf.String(), "stderr": errOut.buf.String(), "truncated": out.cut || errOut.cut,
		}}
		if code == 1 && res.Recipe.Exit1 != "" {
			env.Error = &output.ErrorInfo{Code: output.ErrVerdict, Message: res.Recipe.Exit1}
		}
		_ = output.WriteJSON(streams.Stdout, env)
		return code
	}
	if code == 1 && res.Recipe.Exit1 != "" {
		fmt.Fprintf(streams.Stderr, "fab: %s\n", res.Recipe.Exit1)
	}
	return code
}

// maxExecOutput is how much of each stream of a command goes in the envelope.
const maxExecOutput = 8 << 20

// cappedBuffer keeps the first maxExecOutput bytes and says when there were more.
// The buffer is not embedded: io.Copy would use its ReadFrom, which has no limit.
type cappedBuffer struct {
	buf bytes.Buffer
	cut bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	keep := p[:min(len(p), maxExecOutput-b.buf.Len())]
	b.cut = b.cut || len(keep) < len(p)
	b.buf.Write(keep)
	return len(p), nil
}

func printGraphNode(w io.Writer, st ui.Style, n *recipes.GraphNode, prefix string, isLast bool) {
	connector := "├── "
	if isLast {
		connector = "└── "
	}
	if prefix == "" {
		connector = ""
	}
	meta := ""
	if n.When != "" {
		meta += " (" + n.When + ")"
	}
	if len(n.Params) > 0 {
		keys := make([]string, 0, len(n.Params))
		for k := range n.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var kv []string
		for _, k := range keys {
			kv = append(kv, k+"="+n.Params[k])
		}
		meta += " [" + strings.Join(kv, " ") + "]"
	}
	if n.Cycle {
		meta += " [cycle]"
	}
	fmt.Fprintf(w, "%s%s%s%s\n", prefix, connector, st.Cyan(n.ID), st.Dim(meta))

	nextPrefix := prefix
	if prefix != "" || len(n.Children) > 0 {
		if prefix == "" {
			nextPrefix = "  "
		} else if isLast {
			nextPrefix += "    "
		} else {
			nextPrefix += "│   "
		}
	}
	for i := range n.Children {
		printGraphNode(w, st, &n.Children[i], nextPrefix, i == len(n.Children)-1)
	}
}
