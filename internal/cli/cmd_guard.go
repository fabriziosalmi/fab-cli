package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/guard"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
	"github.com/fabriziosalmi/fab-cli/internal/workflows"
)

type guardReport struct {
	State       string `json:"state"`
	Hook        string `json:"hook"`
	Repo        string `json:"repo"`
	TestCommand string `json:"test_command,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func cmdGuard(ctx context.Context, streams IO, opts Options, mode posture.Mode, args []string) int {
	fail := func(code, msg, hint string) int {
		return emitErrorHint(streams, opts.JSON, "guard", mode, code, msg, hint)
	}
	if len(args) == 0 {
		return fail(output.ErrUsage, "say what to do: on, off or status", "fab guard status")
	}
	action, dir := args[0], "."
	if action == "push" { // what the hook runs; git adds the name and the URL of the remote
		return guardPush(ctx, streams, mode)
	}
	if action != "on" && action != "off" && action != "status" {
		return fail(output.ErrUsage, unknownArg(action, "guard"), "fab guard --help")
	}
	for i := 1; i < len(args); i++ {
		if args[i] != "--dir" {
			return fail(output.ErrUsage, unknownArg(args[i], "guard"), "fab guard --help")
		}
		if i++; i >= len(args) || args[i] == "" {
			return fail(output.ErrUsage, "--dir requires a value", "")
		}
		dir = args[i]
	}

	hook, err := guard.Find(ctx, dir)
	if err != nil {
		return fail(output.ErrRuntime, err.Error(), "")
	}
	repo, command, reason, err := workflows.RegisteredTests(ctx, dir, mode == posture.Online)
	if err != nil {
		return fail(output.ErrRuntime, err.Error(), "")
	}
	switch action {
	case "on":
		if reason != "" { // no push could ever pass
			return fail(output.ErrRuntime, "not turned on: "+reason, "")
		}
		err = hook.Install()
	case "off":
		err = hook.Remove()
	}
	if errors.Is(err, guard.ErrNotOurs) {
		return fail(output.ErrRuntime, fmt.Sprintf("%v, or one that was changed: %s was left as it is", err, hook.Path), "")
	}
	if err != nil {
		return fail(output.ErrRuntime, err.Error(), "")
	}
	state, err := hook.State()
	if err != nil {
		return fail(output.ErrRuntime, err.Error(), "")
	}

	rep := guardReport{State: state, Hook: hook.Path, Repo: repo, TestCommand: command, Reason: reason}
	ok := state == guard.On || action == "off"
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "guard", OK: ok, Posture: mode, Data: rep})
		return exitFor(ok)
	}
	w, st := streams.Stdout, ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(w, "fab guard: %s  %s\n", repo, strings.ToUpper(state))
	switch state {
	case guard.On:
		fmt.Fprintf(w, "  hook:  %s %s\n", hook.Path, st.Dim("(all the work trees)"))
		if reason != "" {
			fmt.Fprintf(w, "  %s no push can pass: %s\n", st.Icon("warn"), reason)
			break
		}
		fmt.Fprintf(w, "  tests: %s\n", command)
		fmt.Fprintf(w, "  %s\n", st.Dim("A push passes when the commit it sends has a valid 'fab ship' receipt."))
		fmt.Fprintf(w, "  %s\n", st.Dim("Not covered: merges done on the forge, and git push --no-verify."))
	case guard.Other:
		fmt.Fprintf(w, "  hook:  %s is not the one fab writes\n", hook.Path)
	}
	return exitFor(ok)
}

// guardPush is the pre-push hook. Git writes the refs on stdin and stops the
// push unless the exit code is 0, so anything unclear has to fail.
func guardPush(ctx context.Context, streams IO, mode posture.Mode) int {
	stop := func(format string, a ...any) int {
		fmt.Fprintf(streams.Stderr, "fab guard: push stopped, "+format+"\n", a...)
		return 1
	}
	raw, err := io.ReadAll(streams.Stdin)
	if err != nil {
		return stop("cannot read the refs: %v", err)
	}
	updates, err := guard.ParseUpdates(string(raw))
	if err != nil {
		return stop("%v", err)
	}
	var untested []string
	judged := map[string]string{} // commit -> why it cannot go, "" when it can
	for _, u := range updates {
		why, done := judged[u.Commit]
		if !done {
			rep, err := workflows.CheckReceipt(ctx, workflows.CheckOptions{Commit: u.Commit, Online: mode == posture.Online})
			switch {
			case err != nil:
				why = err.Error()
			case !rep.Valid:
				why = rep.State + ": " + strings.ReplaceAll(rep.Reason, u.Commit, u.Commit[:7])
			}
			judged[u.Commit] = why
		}
		if why != "" {
			untested = append(untested, fmt.Sprintf("  %s  %s", u.Ref, why))
		}
	}
	if len(untested) == 0 {
		return 0
	}
	return stop("the code was not tested as it is\n%s\n  next: commit, run 'fab ship', push again", strings.Join(untested, "\n"))
}
