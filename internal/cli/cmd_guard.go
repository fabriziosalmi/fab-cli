package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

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
	if action == "pr" { // what the PreToolUse hook of Claude Code runs
		if len(args) > 1 {
			return fail(output.ErrUsage, unknownArg(args[1], "guard"), "fab guard --help")
		}
		return guardPR(ctx, streams, mode)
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

// prDeadline is how long guardPR may ask GitHub. It stays below the timeout of
// the hook, so that fab says no before Claude Code gives up on it.
const prDeadline = 45 * time.Second

// guardPR is the PreToolUse hook of Claude Code on Bash. It reads the tool
// call on stdin and stops, with exit 2 and the reason on stderr, a command that
// opens a pull request on somebody else's repository and breaks a rule of
// docs/PR_GUARD.md. Every other command passes at once, without the network.
func guardPR(ctx context.Context, streams IO, mode posture.Mode) int {
	stop := func(lines ...string) int {
		fmt.Fprintf(streams.Stderr, "fab guard: pull request stopped\n  %s\n  rules: fab guard --help, docs/PR_GUARD.md in fab-cli\n", strings.Join(lines, "\n  "))
		return 2
	}
	raw, err := io.ReadAll(io.LimitReader(streams.Stdin, 8<<20))
	if err != nil {
		return stop("cannot read the tool call: " + err.Error())
	}
	in, err := guard.ParseHookInput(raw)
	if err != nil {
		if guard.MayOpenPR(string(raw)) {
			return stop(err.Error())
		}
		return 0
	}
	if in.ToolName != "Bash" {
		return 0
	}
	home, _ := os.UserHomeDir()
	env := map[string]string{}
	if v := os.Getenv("GH_REPO"); v != "" {
		env["GH_REPO"] = v
	}
	calls, err := guard.FindPRCalls(in.ToolInput.Command, in.Cwd, home, env)
	if err != nil {
		return stop(err.Error())
	}
	if len(calls) == 0 {
		return 0
	}
	// What cannot be judged is said first: a call fab cannot read is only
	// counted as one that may open a pull request.
	var unjudgeable []string
	seen := map[string]bool{}
	for _, c := range calls {
		for _, u := range c.Unjudgeable {
			if !seen[u] {
				seen[u] = true
				unjudgeable = append(unjudgeable, u)
			}
		}
	}
	if len(unjudgeable) > 0 {
		return stop(unjudgeable...)
	}
	if len(calls) > 1 {
		return stop("one command opens more than one pull request: open them one at a time")
	}
	if mode != posture.Online {
		return stop("judging a pull request needs GitHub: the hook must run as 'fab --online guard pr'")
	}
	path, err := guard.DefaultLedgerPath()
	if err != nil {
		return stop("cannot place the ledger: " + err.Error())
	}
	ledger := guard.FileLedger{Path: path}
	ctx, cancel := context.WithTimeout(ctx, prDeadline)
	defer cancel()
	now := time.Now()
	v := guard.Judge(ctx, calls[0], guard.GH{}, ledger, now)
	if len(v.Problems) > 0 {
		if v.Repo != "" {
			return stop(append([]string{"to " + v.Repo + ":"}, v.Problems...)...)
		}
		return stop(v.Problems...)
	}
	if !v.Own {
		if err := ledger.Add(guard.LedgerEntry{Time: now.UTC(), Repo: v.Repo}); err != nil {
			return stop("cannot write the ledger, which the next check needs: " + err.Error())
		}
	}
	return 0
}
