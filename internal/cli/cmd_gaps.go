package cli

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/answer"
	"github.com/fabriziosalmi/fab-cli/internal/gaps"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

// shownGaps is how many needs fab lists, and asks itself again.
const shownGaps = 20

func gapsDir() string { return filepath.Dir(knowledge.DefaultDir()) }

// noteGap remembers a question without an answer. It returns false when the
// question was not written: a list that cannot be kept never stops an answer.
func noteGap(streams IO, opts Options, query string) bool {
	if gaps.Off() {
		return false
	}
	by := "script"
	if !opts.JSON && isTerminal(streams.Stderr) {
		by = "person"
	}
	return gaps.Record(gapsDir(), gaps.Entry{At: time.Now().UTC().Truncate(time.Second), Question: query, By: by}) == nil
}

// shownNeed is a need of the list and whether fab can answer it by now.
type shownNeed struct {
	gaps.Need
	Number   int  `json:"number"`
	Answered bool `json:"answered"`
}

func cmdGaps(streams IO, opts Options, mode posture.Mode, args []string) int {
	fail := func(code, msg string) int { return emitError(streams, opts.JSON, "gaps", mode, code, msg) }
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			return fail(output.ErrUsage, unknownArg(a, "gaps"))
		}
	}
	dir := gapsDir()
	entries, err := gaps.Load(dir)
	if err != nil {
		return fail(output.ErrRuntime, fmt.Sprintf("read the list: %v", err))
	}
	needs := gaps.Needs(entries)

	if len(args) > 0 {
		switch args[0] {
		case "add":
			question := strings.Join(args[1:], " ")
			if output.Clean(question) == "" {
				return fail(output.ErrUsage, "gaps add needs the question that got the wrong answer")
			}
			if err := gaps.Record(dir, gaps.Entry{At: time.Now().UTC().Truncate(time.Second), Question: question, By: "person", Wrong: true}); err != nil {
				return fail(output.ErrRuntime, fmt.Sprintf("write the list: %v", err))
			}
			return gapsDone(streams, opts, mode, "noted: "+output.Clean(question))
		case "clear":
			return clearGaps(streams, opts, mode, dir, needs, args[1:])
		default:
			return fail(output.ErrUsage, fmt.Sprintf("unknown argument %q for gaps (add <question>, clear [number])", args[0]))
		}
	}

	reg, err := registry.Load(opts.ConfigDir)
	if err != nil {
		return fail(output.ErrRegistryInvalid, err.Error())
	}
	src := answer.DefaultSources(reg, opts.ConfigDir)
	shown := make([]shownNeed, 0, min(len(needs), shownGaps))
	for i, n := range needs[:min(len(needs), shownGaps)] {
		// A person who marked an answer as wrong got one, and a masked question is
		// not the one that was asked: asking again says nothing.
		again := !n.Wrong && !strings.Contains(n.Question, gaps.Hidden)
		if again {
			rep := answer.Find(src, n.Question, 1)
			again = rep.Answered
		}
		shown = append(shown, shownNeed{Need: n, Number: i + 1, Answered: again})
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "gaps", OK: true, Posture: mode, Data: map[string]any{
			"file": gaps.Path(dir), "questions": len(entries), "needs": len(needs), "shown": shown, "recording": !gaps.Off(),
		}})
		return 0
	}
	st := ui.NewStyle(streams.Stdout, false)
	if len(needs) == 0 {
		fmt.Fprintln(streams.Stdout, "No question without an answer so far.")
	} else {
		fmt.Fprintf(streams.Stdout, "%s\n", st.Bold(fmt.Sprintf("What fab could not answer: %d needs, %d questions since %s", len(needs), len(entries), entries[0].At.Local().Format("2006-01-02"))))
	}
	for _, n := range shown {
		note := ""
		switch {
		case n.Wrong:
			note = st.Yellow("wrong answer")
		case n.Answered:
			note = st.Green("has an answer now")
		}
		fmt.Fprintf(streams.Stdout, "  %s %3dx  %s  %s\n", st.Cyan(fmt.Sprintf("%2d", n.Number)), n.Times, n.Question, note)
		if len(n.Others) > 0 {
			fmt.Fprintf(streams.Stdout, "           %s\n", st.Dim("also: "+strings.Join(n.Others[:min(3, len(n.Others))], "; ")))
		}
	}
	if len(needs) > len(shown) {
		fmt.Fprintf(streams.Stdout, "  %s\n", st.Dim(fmt.Sprintf("and %d more in the file", len(needs)-len(shown))))
	}
	fmt.Fprintf(streams.Stdout, "\n%s\n", st.Dim("Only on this machine: "+gaps.Path(dir)+" (fab gaps clear [number])"))
	if gaps.Off() {
		fmt.Fprintf(streams.Stdout, "%s\n", st.Yellow("FAB_NO_GAPS is set: new questions are not noted"))
	}
	return 0
}

func clearGaps(streams IO, opts Options, mode posture.Mode, dir string, needs []gaps.Need, args []string) int {
	var one *gaps.Need
	what := fmt.Sprintf("%d needs", len(needs))
	if len(args) > 0 {
		if len(needs) == 0 {
			return emitErrorHint(streams, opts.JSON, "gaps", mode, output.ErrUsage, "the list is empty: there is nothing to clear", "")
		}
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 || n > len(needs) || len(args) > 1 {
			return emitError(streams, opts.JSON, "gaps", mode, output.ErrUsage, fmt.Sprintf("gaps clear takes one number from 1 to %d, or nothing for the whole list", len(needs)))
		}
		one = &needs[n-1]
		what = one.Question
	}
	if err := gaps.Forget(dir, one); err != nil {
		return emitError(streams, opts.JSON, "gaps", mode, output.ErrRuntime, fmt.Sprintf("write the list: %v", err))
	}
	return gapsDone(streams, opts, mode, "removed: "+what)
}

func gapsDone(streams IO, opts Options, mode posture.Mode, msg string) int {
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "gaps", OK: true, Posture: mode, Data: map[string]any{"message": msg}})
	} else {
		fmt.Fprintln(streams.Stdout, msg)
	}
	return 0
}
