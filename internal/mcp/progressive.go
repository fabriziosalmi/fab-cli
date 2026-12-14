package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ValidProfiles enumerates supported MCP tool profiles.
var profileTools = map[string]map[string]bool{
	"gate": {
		"fab_gate":    true,
		"fab_ship":    true,
		"fab_explain": true,
		"fab_verify":  true,
	},
	"kb": {
		"fab_find":   true,
		"fab_cmd":    true,
		"fab_ask":    true,
		"fab_code":   true,
		"fab_repo":   true,
		"fab_define": true,
		"fab_porta":  true,
	},
	"ops": {
		"fab_status":   true,
		"fab_list":     true,
		"fab_ctx":      true,
		"fab_cmd":      true,
		"fab_eu_check": true,
		"fab_porta":    true,
	},
}

// IsValidProfile reports whether p is a recognized MCP profile name.
func IsValidProfile(p string) bool {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "" || p == "full" {
		return true
	}
	_, ok := profileTools[p]
	return ok
}

func progressiveToolDefinitions() []toolDef {
	return []toolDef{
		{
			Name:        "fab_discover",
			Description: "Progressive tool discovery: list compact fab capabilities or fetch the exact inputSchema for a single tool.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tool":  map[string]any{"type": "string", "description": "Exact tool name to fetch full schema (e.g. fab_cmd, fab_gate)"},
					"query": map[string]any{"type": "string", "description": "Optional keyword filter across tool names and descriptions"},
				},
			},
		},
		{
			Name:        "fab_call",
			Description: "Invoke any discovered fab native tool by name with JSON arguments (enforces airgap and fail-closed guardrails).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"tool"},
				"properties": map[string]any{
					"tool":      map[string]any{"type": "string", "description": "Target fab tool name (from fab_discover)"},
					"arguments": map[string]any{"type": "object", "description": "Arguments object matching the target tool inputSchema"},
				},
			},
		},
		{
			Name:        "fab_find",
			Description: "Unified offline search across registry tools, recipes, data packs, repodocs, fabgpt-faq, and small-worlds.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query"},
					"limit": map[string]any{"type": "integer", "description": "Max matches per source (default 3)"},
				},
			},
		},
	}
}

func (s *Server) activeToolDefinitions() []toolDef {
	if s.opts.Progressive {
		defs := progressiveToolDefinitions()
		if !s.isToolAllowedInProfile("fab_find") {
			defs = defs[:2] // discover and call
		}
		return defs
	}
	all := toolDefinitions()
	p := strings.ToLower(strings.TrimSpace(s.opts.Profile))
	if p == "" || p == "full" {
		return all
	}
	allowed, ok := profileTools[p]
	if !ok {
		return all
	}
	filtered := make([]toolDef, 0, len(allowed))
	for _, td := range all {
		if allowed[td.Name] {
			filtered = append(filtered, td)
		}
	}
	return filtered
}

func (s *Server) isToolAllowedInProfile(name string) bool {
	p := strings.ToLower(strings.TrimSpace(s.opts.Profile))
	if p == "" || p == "full" {
		return true
	}
	allowed, ok := profileTools[p]
	if !ok {
		return true
	}
	return allowed[name]
}

func (s *Server) toolDiscover(rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Tool  string `json:"tool"`
		Query string `json:"query"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}

	all := toolDefinitions()
	if strings.TrimSpace(a.Tool) != "" {
		target := strings.TrimSpace(a.Tool)
		if !s.isToolAllowedInProfile(target) {
			return map[string]string{"error": fmt.Sprintf("tool %q is not enabled in profile %q", target, s.opts.Profile)}, true
		}
		for _, td := range all {
			if td.Name == target {
				return td, false
			}
		}
		return map[string]string{"error": fmt.Sprintf("unknown tool %q", target)}, true
	}

	qLow := strings.ToLower(strings.TrimSpace(a.Query))
	type compactEntry struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	entries := make([]compactEntry, 0, len(all))
	for _, td := range all {
		if !s.isToolAllowedInProfile(td.Name) {
			continue
		}
		if qLow != "" && !strings.Contains(strings.ToLower(td.Name+" "+td.Description), qLow) {
			continue
		}
		entries = append(entries, compactEntry{Name: td.Name, Description: td.Description})
	}
	return map[string]any{
		"mode":    "progressive",
		"profile": s.opts.Profile,
		"count":   len(entries),
		"tools":   entries,
	}, false
}

func (s *Server) toolCallProxy(ctx context.Context, rawArgs json.RawMessage) (any, bool) {
	var a struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := decodeArgs(rawArgs, &a); err != nil {
		return map[string]string{"error": err.Error()}, true
	}
	target := strings.TrimSpace(a.Tool)
	if target == "" {
		return map[string]string{"error": "tool is required"}, true
	}
	if target == "fab_call" || target == "fab_discover" {
		return map[string]string{"error": fmt.Sprintf("recursive call to meta-tool %q is not allowed", target)}, true
	}
	if !s.isToolAllowedInProfile(target) {
		return map[string]string{"error": fmt.Sprintf("tool %q is not enabled in profile %q", target, s.opts.Profile)}, true
	}
	if len(a.Arguments) == 0 {
		a.Arguments = json.RawMessage(`{}`)
	}
	return s.dispatchNativeTool(ctx, target, a.Arguments)
}
