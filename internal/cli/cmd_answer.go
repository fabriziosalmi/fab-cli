package cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/answer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/search"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

// cmdAnswer is where fab ends when its first argument is not a command, a tool
// or a value it recognises: it takes the whole line as a question. Exit 0 means
// answered; 1 means that fab only has nearby topics, or nothing, or that the
// question came with an option that only a command chosen by its id can take.
func cmdAnswer(ctx context.Context, streams IO, opts Options, mode posture.Mode, reg *registry.Registry, query, didYouMean string) int {
	query, refused := splitCmdFlags(query)
	src := answer.DefaultSources(reg, opts.ConfigDir)
	rep := answer.Find(src, query, 3)

	if opts.JSON {
		data := map[string]any{"routed_via": "answer", "report": rep}
		if didYouMean != "" {
			data["did_you_mean"] = didYouMean
		}
		env := output.Envelope{Command: "answer", OK: rep.Answered, Posture: mode, Data: data}
		if !rep.Answered {
			noteGap(streams, opts, query)
			env.Error = &output.ErrorInfo{
				Code:    output.ErrUsage,
				Message: fmt.Sprintf("%q is not a command or a tool, and has no offline answer", query),
				Hint:    "fab --help",
			}
		}
		if len(refused) > 0 {
			msg, hint := cmdFlagsRefusal(src, rep, query, refused)
			env.OK = false
			env.Error = &output.ErrorInfo{Code: output.ErrUsage, Message: msg, Hint: hint}
		}
		_ = output.WriteJSON(streams.Stdout, env)
		return exitFor(rep.Answered && len(refused) == 0)
	}

	warnProblems(streams, rep)
	// "porte aperte sul server" is close to "porta" and is still a question.
	if didYouMean != "" && query != "" && !search.Filler(strings.Fields(query)[0]) && (!rep.Answered || len(strings.Fields(query)) <= 2) {
		fmt.Fprintf(streams.Stderr, "fab: %q is not a command, taken as a question; did you mean 'fab %s'?\n", strings.Fields(query)[0], didYouMean)
	}
	// The answer is still shown: the person asked for it. What fab did not do is
	// said after it, and the exit code is the one of a refusal.
	done := func(code int) int {
		if len(refused) == 0 || code == exitInterrupted {
			return code
		}
		msg, hint := cmdFlagsRefusal(src, rep, query, refused)
		return emitErrorHint(streams, false, "answer", mode, output.ErrUsage, msg, hint)
	}
	if !rep.Answered {
		return done(renderNearest(ctx, streams, opts, rep, query))
	}

	st := ui.NewStyle(streams.Stdout, false)
	recipe := rep.Recipe()
	if rep.AsksMeaning() {
		recipe = nil // who asks what something is gets no command
	}
	var line recipeLine
	if recipe != nil {
		line = recipeCommand(src, *recipe)
	}
	shownFAQ := 0
	if recipe != nil && asksForMachineState(rep, line.complete) {
		renderRecipeAnswer(streams, *recipe, line)
		recipe = nil
	} else {
		switch faq, def := rep.FAQ(), rep.Definition(); {
		case faq != nil && (def == nil || faq.Coverage > def.Coverage || faq.Coverage == def.Coverage && faq.Named >= def.Named):
			renderFAQ(streams, *faq)
			shownFAQ = 1
		case def != nil:
			renderDefinition(streams, *def)
		}
	}
	if recipe != nil && recipe.Agent != nil {
		fmt.Fprintf(streams.Stdout, "\n%s %s\n", st.Bold("Your agent can do it:"), st.Dim(recipe.Title))
	} else if recipe != nil {
		fmt.Fprintf(streams.Stdout, "\n%s %s  %s\n", st.Bold("On this machine:"), st.Cyan(line.fab), st.Dim(recipe.Title))
	}
	if len(rep.Tools) > 0 {
		fmt.Fprintf(streams.Stdout, "\n%s %s\n", st.Bold("Tools:"), st.Cyan("fab "+strings.Join(rep.Tools, ", fab ")))
	}
	renderMore(streams, rep, shownFAQ)
	return done(0)
}

func exitFor(ok bool) int {
	if ok {
		return 0
	}
	return 1
}

// splitCmdFlags takes out of a question the options of 'fab cmd' that act on a
// command: --exec, --yes and --copy. A question never runs or copies anything,
// because fab chose its command by reading a sentence; the person runs it by id.
func splitCmdFlags(query string) (string, []string) {
	words := strings.Fields(query)
	var flags, kept []string
	for _, w := range words {
		switch w {
		case "--exec", "--yes", "--copy":
			if !slices.Contains(flags, w) {
				flags = append(flags, w)
			}
		default:
			kept = append(kept, w)
		}
	}
	if len(flags) == 0 {
		return query, nil
	}
	return strings.Join(kept, " "), flags
}

// cmdFlagsRefusal says what a question did not do with flags, and gives the line
// that does it: the command of the answer by its id or, without one, the search
// that lists the ids.
func cmdFlagsRefusal(src answer.Sources, rep answer.Report, query string, flags []string) (msg, hint string) {
	runs := slices.Contains(flags, "--exec") || slices.Contains(flags, "--yes")
	if runs {
		msg = fmt.Sprintf("a question never runs a command, so %s did nothing: fab runs one only by its id", strings.Join(flags, " "))
	} else {
		msg = "a question never copies a command, so --copy did nothing: fab copies one only by its id"
	}
	if r := rep.Recipe(); rep.Answered && r != nil && !rep.AsksMeaning() && r.Agent == nil {
		line := recipeCommand(src, *r)
		if runs {
			return msg, line.fab
		}
		return msg, line.copy
	}
	return msg, strings.TrimSpace("fab cmd " + quoteArgs(strings.Fields(query)))
}

// asksForMachineState reports whether the person wants to look at a machine
// rather than read about a subject: the question carries the value a command
// needs ("chi usa la porta 8006"), or a command that needs nothing else fits it
// at least as well as the best article ("quanto spazio ho sul disco").
func asksForMachineState(rep answer.Report, complete bool) bool {
	r, faq := rep.Recipe(), rep.FAQ()
	return r != nil && !rep.AsksMeaning() && (len(r.Params) > 0 || faq == nil && rep.CommandFits() || faq != nil && (complete && r.Coverage >= faq.Coverage || r.Coverage > faq.Coverage))
}

func warnProblems(streams IO, rep answer.Report) {
	for _, p := range rep.Problems {
		fmt.Fprintf(streams.Stderr, "fab: warning: left out of the search: %s\n", p)
	}
}

// nearby is something close to the question, and how to show it.
type nearby struct {
	command, title string
	show           func()
}

// renderNearest is the honest no: nothing answers the question for sure, here is
// what is close. A person at a terminal picks one by number; a script gets exit
// code 1 and an empty stdout.
func renderNearest(ctx context.Context, streams IO, opts Options, rep answer.Report, query string) int {
	st := ui.NewStyle(streams.Stderr, false)
	var near []nearby
	unsure := false
	for _, m := range rep.FAQMatches {
		if m.Coverage > 0 { // otherwise it only shares words in passing
			unsure = unsure || m.Coverage >= knowledge.CandidateCoverage
			near = append(near, nearby{"fab ask " + m.Slug, titleOf(m), func() { renderFAQ(streams, m) }})
		}
	}
	for _, r := range rep.Recipes {
		if len(near) < 5 && r.Coverage >= knowledge.CandidateCoverage {
			near = append(near, nearby{"fab cmd " + r.ID, r.Title, func() {
				renderRecipeAnswer(streams, r, recipeCommand(answer.DefaultSources(nil, opts.ConfigDir), r))
			}})
		}
	}
	for _, d := range rep.Definitions {
		if len(near) < 5 && d.Confident {
			near = append(near, nearby{"fab define " + d.Slug, d.Concept, func() { renderDefinition(streams, d) }})
		}
	}

	if unsure {
		fmt.Fprintf(streams.Stderr, "fab: not sure what answers %q\n\n%s\n", query, st.Bold("It may be one of these:"))
	} else {
		fmt.Fprintf(streams.Stderr, "fab: no offline answer for %q\n", query)
		if len(near) > 0 {
			fmt.Fprintf(streams.Stderr, "\n%s\n", st.Bold("Closest topics:"))
		}
	}
	if len(near) > 0 && interactive(streams, opts) {
		for i, n := range near {
			fmt.Fprintf(streams.Stderr, "  %s %s\n", st.Cyan(fmt.Sprint(i+1)), n.title)
		}
		if i := choose(ctx, streams, len(near)); i > 0 {
			fmt.Fprintln(streams.Stderr)
			near[i-1].show()
			return 0
		}
		if ctx.Err() != nil {
			return exitInterrupted
		}
		if noteGap(streams, opts, query) {
			fmt.Fprintln(streams.Stderr, st.Dim("Noted in 'fab gaps'."))
		}
		return 1
	}
	width := 0
	for _, n := range near {
		width = min(max(width, len(n.command)), 40)
	}
	for _, n := range near {
		fmt.Fprintf(streams.Stderr, "  %s  %s\n", st.Cyan(fmt.Sprintf("%-*s", width, n.command)), st.Dim(n.title))
	}
	if hint := answer.SyncHint(rep); hint != "" {
		fmt.Fprintf(streams.Stderr, "\n%s\n", hint)
	}
	fmt.Fprintf(streams.Stderr, "\n%s 'fab list' for the tools, 'fab cmd' for the commands, 'fab --help' for the rest\n", st.Bold("Next:"))
	if noteGap(streams, opts, query) {
		fmt.Fprintln(streams.Stderr, st.Dim("Noted in 'fab gaps'."))
	}
	return 1
}

func titleOf(m knowledge.Match) string {
	if m.Question != "" {
		return m.Question
	}
	return strings.ReplaceAll(m.Slug, "-", " ")
}

func renderFAQ(streams IO, m knowledge.Match) {
	st := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s %s\n\n", st.Bold(titleOf(m)), st.Dim("["+m.Category+" · "+m.Slug+"]"))
	for i, a := range m.Answers {
		if i > 0 {
			fmt.Fprintln(streams.Stdout)
		}
		fmt.Fprintln(streams.Stdout, st.RenderMarkdown(strings.TrimSpace(siteLinkRe.ReplaceAllString(a, "$1"))))
	}
}

// siteLinkRe matches links that only work on the pages of the FAQ site.
var siteLinkRe = regexp.MustCompile(`\[([^\]]+)\]\((?:q|trasparenza|tag)/[^)]*\)`)

func renderDefinition(streams IO, m knowledge.SmallWorldsMatch) {
	st := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s %s\n%s\n", st.Bold(m.Concept), st.Dim("["+m.ID+" · "+m.YearDisplay+"]"), st.Wrap(m.Answer))
}

// recipeLine is how to run a recipe.
type recipeLine struct {
	fab      string // through fab
	copy     string // through fab, to the clipboard
	tool     string // the command itself, "<name>" for the values still to choose
	optional string // the values it has a default for, that the question did not give
	complete bool   // it has every value it needs
}

func recipeCommand(src answer.Sources, m recipes.SearchMatch) recipeLine {
	store, err := recipes.Load(src.ConfigDir, filepath.Join(src.KnowledgeDir, "recipes"))
	if err != nil {
		return recipeLine{fab: "fab cmd " + m.ID, copy: "fab cmd " + m.ID + " --copy"}
	}
	var l recipeLine
	l.fab, l.complete = answer.CommandFor(m, store.Recipes[m.ID])
	l.copy = answer.CopyCommandFor(m, store.Recipes[m.ID])
	l.tool = store.Preview(m.ID, m.Params, runtime.GOOS, src.BinDir)
	var defaults []string
	for _, name := range recipes.ParamNames(store.Recipes[m.ID]) {
		if spec := store.Recipes[m.ID].Params[name]; !spec.Required && spec.Default != "" && m.Params[name] == "" {
			defaults = append(defaults, name+"="+recipes.ShellQuote(spec.Default))
		}
	}
	l.optional = strings.Join(defaults, " ")
	return l
}

// renderRecipeAnswer shows a command, it never runs it: fab picked it by
// reading a sentence, so the person decides.
func renderRecipeAnswer(streams IO, m recipes.SearchMatch, l recipeLine) {
	st := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s %s\n\n", st.Bold(m.Title), st.Dim("["+m.ID+"]"))
	if m.Agent != nil {
		renderAgent(streams.Stdout, st, *m.Agent)
		return
	}
	fmt.Fprintf(streams.Stdout, "  %s\n", st.Cyan(l.fab))
	if l.tool != "" {
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Dim(l.tool))
	}
	if l.optional != "" {
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Dim("optional: "+l.optional))
	}
	if len(m.Unused) > 0 {
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Yellow("not in the command: "+strings.Join(m.Unused, ", ")))
	}
	if !m.Ready {
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Yellow("missing on this machine: "+strings.Join(m.MissingBinaries, ", ")))
	}
}

func renderAgent(w io.Writer, st ui.Style, a recipes.Agent) {
	name := a.Server
	if a.Tool != "" {
		name += " (" + a.Tool + ")"
	}
	fmt.Fprintf(w, "  No command: ask an agent that has the MCP server %s\n  %s\n", st.Cyan(name), st.Dim(a.Say))
}

// renderMore points to the other results, skipping the first skip FAQ entries.
func renderMore(streams IO, rep answer.Report, skip int) {
	if rep.FAQ() == nil || len(rep.FAQMatches) <= skip {
		return
	}
	st := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "\n%s\n", st.Bold("See also:"))
	for _, m := range rep.FAQMatches[skip:] {
		fmt.Fprintf(streams.Stdout, "  %s  %s\n", st.Cyan("fab ask "+m.Slug), st.Dim(titleOf(m)))
	}
}

// cmdAskPrompt reads the question from the terminal, where no shell interprets
// its question marks and apostrophes.
func cmdAskPrompt(ctx context.Context, streams IO, opts Options, mode posture.Mode) int {
	fmt.Fprint(streams.Stderr, "Ask: ")
	query, err := readLine(ctx, streams.Stdin)
	if err != nil || query == "" {
		fmt.Fprintln(streams.Stderr)
		if ctx.Err() != nil {
			return exitInterrupted
		}
		return 1
	}
	reg, err := registry.Load(opts.ConfigDir)
	if err != nil {
		return emitError(streams, opts.JSON, "ask", mode, output.ErrRegistryInvalid, err.Error())
	}
	fmt.Fprintln(streams.Stderr)
	return cmdAnswer(ctx, streams, opts, mode, reg, query, "")
}
