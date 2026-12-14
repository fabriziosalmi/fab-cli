package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/today"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

const todayTimeout = 2 * time.Minute

func cmdToday(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	usage := func(msg string) int { return emitError(streams, opts.JSON, "today", mode, output.ErrUsage, msg) }
	tOpts := today.Options{BinDir: installer.DefaultBinDir(), Window: 24 * time.Hour, Online: mode == posture.Online, Now: time.Now()}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--all":
			tOpts.All = true
		case "--since", "--dir":
			if i+1 >= len(args) || args[i+1] == "" {
				return usage(args[i] + " requires a value")
			}
			i++
			if args[i-1] == "--dir" {
				tOpts.Dir = args[i]
				continue
			}
			window, err := parseWindow(args[i])
			if err != nil {
				return usage(err.Error())
			}
			tOpts.Window = window
		default:
			return usage(unknownArg(args[i], "today"))
		}
	}

	tctx, cancel := context.WithTimeout(ctx, todayTimeout)
	defer cancel()
	rep, err := today.Build(tctx, tOpts)
	if errors.Is(err, today.ErrNoList) {
		return emitErrorHint(streams, opts.JSON, "today", mode, output.ErrToolMissing, err.Error(), "fab today --dir <where you keep them>")
	}
	if errors.Is(err, today.ErrNothing) && tOpts.Dir == "" {
		return emitErrorHint(streams, opts.JSON, "today", mode, output.ErrRuntime, err.Error(), "git-infra scan, or fab today --dir <where you keep them>")
	}
	if err != nil {
		return emitError(streams, opts.JSON, "today", mode, output.ErrRuntime, err.Error())
	}
	complete := len(rep.Problems) == 0
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "today", OK: complete, Posture: mode, Data: rep})
		return exitFor(complete)
	}
	printToday(streams.Stdout, rep, tOpts)
	return exitFor(complete)
}

// parseWindow reads 12h, 3d or 2w.
func parseWindow(s string) (time.Duration, error) {
	units := map[byte]time.Duration{'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour}
	unit := units[s[len(s)-1]]
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || unit == 0 || n < 1 || n > 10000 {
		return 0, fmt.Errorf("--since wants a number of hours, days or weeks, like 12h, 3d or 2w, not %q", s)
	}
	return time.Duration(n) * unit, nil
}

// todayRow is one line: the items of one repository that belong together.
type todayRow struct {
	repo, where string
	what        []string
	when        time.Time
}

func printToday(w io.Writer, rep *today.Report, opts today.Options) {
	all := opts.All
	st := ui.NewStyle(w, false)
	fmt.Fprintf(w, "%s  %s\n", st.Bold(opts.Now.Format("Mon 2 Jan")),
		st.Dim(fmt.Sprintf("%s, last %s", today.Count(rep.Repositories, "repository", "repositories"), window(opts.Window))))

	width := 0
	sections := []struct {
		title string
		paint func(string) string
		rows  []todayRow
	}{
		{"Waiting for you", st.Yellow, todayRows(rep.NeedsYou)},
		{"Blocked", st.Red, todayRows(rep.Blocked)},
		{"Under way", st.Cyan, todayRows(rep.InProgress)},
		{"Done", st.Green, todayRows(rep.Done)},
	}
	if all {
		sections = append(sections, struct {
			title string
			paint func(string) string
			rows  []todayRow
		}{"Left behind", st.Dim, todayRows(rep.LeftBehind)})
	}
	for _, s := range sections {
		for _, r := range s.rows {
			width = max(width, len([]rune(r.repo)))
		}
	}
	const limit = 10
	for _, s := range sections {
		if len(s.rows) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s\n", st.Bold(s.paint(s.title)))
		for i, r := range s.rows {
			if i == limit && !all {
				fmt.Fprintf(w, "  %s\n", st.Dim(fmt.Sprintf("and %d more: fab today --all", len(s.rows)-limit)))
				break
			}
			where := ""
			if r.where != "" {
				where = st.Cyan(r.where) + "  "
			}
			fmt.Fprintf(w, "  %-*s  %s%s  %s\n", width, r.repo, where, strings.Join(r.what, ", "), st.Dim(ago(opts.Now.Sub(r.when))))
		}
	}

	fmt.Fprintln(w)
	if len(rep.NeedsYou)+len(rep.Blocked)+len(rep.InProgress)+len(rep.Done) == 0 {
		fmt.Fprintln(w, "Nothing moved.")
	}
	if n := len(rep.LeftBehind); n > 0 && !all {
		fmt.Fprintf(w, "Left behind: older unfinished work in %s, not counting old branches (fab today --all)\n", today.Count(distinctRepos(rep.LeftBehind), "repository", "repositories"))
	}
	if n := len(rep.Bots); n > 0 {
		fmt.Fprintf(w, "Bots: %s open in %s\n", today.Count(n, "pull request", "pull requests"), today.Count(distinctRepos(rep.Bots), "repository", "repositories"))
	}
	if !rep.PullRequestsAsked {
		fmt.Fprintln(w, "Not checked: pull requests, they need the network (fab --online today)")
	}
	for _, p := range rep.PullRequestsNotAsked {
		fmt.Fprintf(w, "Not asked about pull requests on %s\n", p)
	}
	for _, p := range rep.Problems {
		fmt.Fprintf(w, "%s %s\n", st.Red("Not read:"), p)
	}
}

// todayRows puts together what is about the same branch, and the pull requests
// of one person on one repository.
func todayRows(items []today.Item) []todayRow {
	var rows []todayRow
	at := map[string]int{}
	prs := map[string][]today.Item{}
	for _, it := range items {
		key := it.Repo + "\x00" + it.Branch
		if it.Kind == today.KindPullRequest {
			key = it.Repo + "\x00@" + it.Author
			prs[key] = append(prs[key], it)
		}
		i, seen := at[key]
		if !seen {
			i = len(rows)
			at[key] = i
			rows = append(rows, todayRow{repo: shorten(it.Repo, 24), where: it.Branch, when: it.When})
		}
		if it.Kind != today.KindPullRequest {
			rows[i].what = append(rows[i].what, shorten(it.What, 70))
		}
	}
	for key, list := range prs {
		r := &rows[at[key]]
		by := "by " + list[0].Author
		if list[0].Mine {
			by = "by you"
		}
		if len(list) == 1 {
			r.what = []string{fmt.Sprintf("#%d %s, %s", list[0].Number, shorten(list[0].What, 50), by)}
			continue
		}
		const show = 5
		var numbers []string
		for _, it := range list[:min(show, len(list))] {
			numbers = append(numbers, "#"+strconv.Itoa(it.Number))
		}
		if len(list) > show {
			numbers = append(numbers, "...")
		}
		r.what = []string{fmt.Sprintf("%d pull requests %s: %s", len(list), by, strings.Join(numbers, " "))}
	}
	return rows
}

func distinctRepos(items []today.Item) int {
	seen := map[string]bool{}
	for _, it := range items {
		seen[it.Repo] = true
	}
	return len(seen)
}

func window(d time.Duration) string {
	if h := int(d.Hours()); h%24 != 0 || h == 24 {
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dd", int(d.Hours())/24)
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}
