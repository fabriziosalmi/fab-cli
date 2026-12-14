package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/receipt"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
	"github.com/fabriziosalmi/fab-cli/internal/workflows"
)

func cmdShip(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	sOpts := workflows.ShipOptions{BinDir: installer.DefaultBinDir(), ConfigDir: opts.ConfigDir, Online: mode == posture.Online}
	check, commit := false, ""
	values := map[string]*string{"--repo": &sOpts.Repo, "--dir": &sOpts.Dir, "--env": &sOpts.Env, "--commit": &commit}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dry-run":
			sOpts.DryRun = true
		case "--strict":
			sOpts.Strict = true
		case "--check":
			check = true
		case "--repo", "--dir", "--env", "--commit":
			if i+1 >= len(args) || args[i+1] == "" {
				return emitError(streams, opts.JSON, "ship", mode, output.ErrUsage, args[i]+" requires a value")
			}
			*values[args[i]] = args[i+1]
			i++
		default:
			return emitError(streams, opts.JSON, "ship", mode, output.ErrUsage, unknownArg(args[i], "ship"))
		}
	}
	switch {
	case commit != "" && !check:
		return emitError(streams, opts.JSON, "ship", mode, output.ErrUsage, "--commit only goes with --check: the tests run on the work tree")
	case check && (sOpts.DryRun || sOpts.Env != ""):
		return emitError(streams, opts.JSON, "ship", mode, output.ErrUsage, "--check runs nothing: it takes no --dry-run and no --env")
	}

	sctx, cancel := context.WithTimeout(ctx, workflows.ShipTimeout)
	defer cancel()
	if check {
		return cmdShipCheck(sctx, streams, opts, mode, workflows.CheckOptions{
			Repo: sOpts.Repo, Dir: sOpts.Dir, Commit: commit, Strict: sOpts.Strict, BinDir: sOpts.BinDir, Online: sOpts.Online,
		})
	}

	if !opts.JSON {
		sOpts.Progress = streams.Stderr
	}
	rep, err := workflows.RunShip(sctx, sOpts)
	if err != nil {
		return emitError(streams, opts.JSON, "ship", mode, output.ErrRuntime, err.Error())
	}

	// A dry run succeeds when the preflight does, but it never reports "ready".
	ok := rep.Ready || (rep.DryRun && rep.PreflightOK)
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ship", OK: ok, Posture: mode, Data: rep})
		return exitFor(ok)
	}

	w, st := streams.Stdout, ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(w, "fab ship: %s  %s\n", rep.Repo, strings.ToUpper(rep.Verdict))
	if rep.Reason != "" {
		fmt.Fprintf(w, "  reason:  %s\n", rep.Reason)
	}
	if rep.TestCommand != "" {
		fmt.Fprintf(w, "  command: %s  %s\n", rep.TestCommand, st.Dim("["+rep.Env+"]"))
	}
	if rep.PreflightOK && !rep.DryRun && !rep.TestPassed && rep.TestOutput != "" {
		fmt.Fprintf(w, "  last lines of the output:\n    %s\n", strings.ReplaceAll(rep.TestOutput, "\n", "\n    "))
	}
	if rep.Gate != nil {
		fmt.Fprintf(w, "  gate:    %s %s\n", rep.Gate.Verdict, rep.Gate.Coverage)
		for _, c := range rep.Gate.Checks {
			if c.Status == "fail" {
				fmt.Fprintf(w, "    %s %s: %s\n", st.Icon(c.Status), c.Tool, c.Detail)
			}
		}
	}
	if rep.Receipt != nil && rep.Ready {
		fmt.Fprintf(w, "  content: %s\n  receipt: valid until the code or the test command changes ('fab ship --check')\n", contentOf(rep.Receipt))
	}
	if rep.ReceiptNote != "" {
		fmt.Fprintf(w, "  %s\n", rep.ReceiptNote)
	}
	if rep.PreflightOK && !rep.DryRun && mode == posture.Airgap {
		fmt.Fprintln(w, st.Dim("  note:    your test command ran with network access; the gate tools did not"))
	}
	return exitFor(ok)
}

func cmdShipCheck(ctx context.Context, streams IO, opts Options, mode posture.Mode, cOpts workflows.CheckOptions) int {
	rep, err := workflows.CheckReceipt(ctx, cOpts)
	if err != nil {
		return emitError(streams, opts.JSON, "ship", mode, output.ErrRuntime, err.Error())
	}
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ship", OK: rep.Valid, Posture: mode, Data: rep})
		return exitFor(rep.Valid)
	}

	w, st := streams.Stdout, ui.NewStyle(streams.Stdout, false)
	name := "receipt"
	if rep.Receipt != nil {
		name = rep.Receipt.Repo
	}
	fmt.Fprintf(w, "fab ship --check: %s  %s\n", name, strings.ToUpper(rep.State))
	if rep.Reason != "" {
		fmt.Fprintf(w, "  reason:  %s\n", rep.Reason)
	}
	if r := rep.Receipt; r != nil {
		fmt.Fprintf(w, "  command: %s  %s\n", r.Command, st.Dim("["+r.Env+"]"))
		fmt.Fprintf(w, "  result:  %s, exit %d in %s, %s ago\n", r.Verdict, r.ExitCode,
			(time.Duration(r.DurationMs) * time.Millisecond).Round(100*time.Millisecond), ago(time.Since(r.StartedAt)))
		fmt.Fprintf(w, "  content: %s\n", contentOf(r))
	}
	if !rep.Valid {
		fmt.Fprintf(w, "  next:    fab ship\n")
	}
	return exitFor(rep.Valid)
}

// contentOf says in words what the receipt is about.
func contentOf(r *receipt.Receipt) string {
	short := func(id string) string { return id[:min(7, len(id))] }
	switch {
	case r.Commit == "":
		return "tree " + short(r.Tree) + ", nothing committed yet"
	case r.Dirty:
		return "commit " + short(r.Commit) + " plus uncommitted changes"
	default:
		return "commit " + short(r.Commit)
	}
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
