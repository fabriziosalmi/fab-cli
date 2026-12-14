package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/answer"
	"github.com/fabriziosalmi/fab-cli/internal/chatbridge"
	"github.com/fabriziosalmi/fab-cli/internal/dispatch"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

// tryRouteChatBridgeL4 delegates unmatched queries to the Airlock-synced
// fabgpt-faq tools.js bundle (27+ offline deterministic tools and 34+ live
// zero-API-key connectors). Strictly respects airgap-by-default.
func tryRouteChatBridgeL4(ctx context.Context, streams IO, opts Options, mode posture.Mode, reg *registry.Registry, commandName, fullQuery string) (int, bool) {
	res, matched, err := chatbridge.Query(ctx, knowledge.DefaultDir(), mode, dispatch.ExecOptions{Jail: opts.Jail, AirgapStrict: opts.AirgapStrict}, fullQuery)
	if err != nil {
		return emitError(streams, opts.JSON, commandName, mode, output.ErrRuntime, err.Error()), true
	}
	if !matched || res == nil {
		return 0, false
	}

	if res.Kind == "connector_blocked" {
		// "immagine di anteprima per github" is not only a search on Wikimedia: a
		// command that does it comes before asking for the network.
		if rep := answer.Find(answer.DefaultSources(reg, opts.ConfigDir), fullQuery, 1); rep.CommandFits() {
			return cmdAnswer(ctx, streams, opts, mode, reg, fullQuery, ""), true
		}
		hosts := strings.ReplaceAll(strings.Join(res.Origins, ", "), "https://", "")
		if askOnline(ctx, streams, opts, fmt.Sprintf("%s: the answer is at %s, which gets: %s.", res.Label, hosts, res.DataSent)) {
			return tryRouteChatBridgeL4(ctx, streams, opts, posture.Online, reg, commandName, fullQuery)
		}
		if ctx.Err() != nil {
			return exitInterrupted, true
		}
		origins := strings.Join(res.Origins, ", ")
		msg := fmt.Sprintf("live connector %q (%s) requires --online (origins: %s; data sent: %s) — re-run with: fab --online %s",
			res.ID, res.Label, origins, res.DataSent, fullQuery)
		if opts.AirgapStrict {
			msg = fmt.Sprintf("live connector %q (%s) needs the network (origins: %s), and --airgap-strict keeps the chat tools off it", res.ID, res.Label, origins)
		}
		return emitError(streams, opts.JSON, commandName, mode, output.ErrAirgapBlocked, msg), true
	}

	routedVia := "L4:chat_offline_tool"
	if res.Kind == "connector_live" {
		routedVia = "L4:chat_connector_live"
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: commandName,
			OK:      true,
			Posture: mode,
			Data: map[string]any{
				"routed_via": routedVia,
				"kind":       res.Kind,
				"id":         res.ID,
				"label":      res.Label,
				"answer":     res.Answer,
				"origins":    res.Origins,
				"suggest":    res.Suggest,
				"meta":       res.Meta,
			},
		})
		return 0, true
	}

	st := ui.NewStyle(streams.Stdout, false)
	badge := "offline"
	if res.Kind == "connector_live" {
		badge = "online"
	}
	fmt.Fprintf(streams.Stdout, "%s %s\n\n", st.Bold(st.Cyan(res.Label)), st.Dim(fmt.Sprintf("[%s · %s]", res.ID, badge)))
	fmt.Fprintln(streams.Stdout, st.RenderMarkdown(strings.TrimSpace(res.Answer)))
	if len(res.Origins) > 0 && res.Kind == "connector_live" {
		fmt.Fprintf(streams.Stdout, "\n%s\n", st.Dim("source: "+strings.Join(res.Origins, ", ")))
	}
	return 0, true
}
