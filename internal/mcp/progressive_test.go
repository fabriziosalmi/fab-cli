package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/posture"
)

func runRPC(t *testing.T, srv *Server, req string) string {
	t.Helper()
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	return strings.TrimSpace(out.String())
}

func TestMCPProgressiveDisclosureAndProxy(t *testing.T) {
	srv := NewServer(ServerOptions{
		ConfigDir:    t.TempDir(),
		BinDir:       t.TempDir(),
		KnowledgeDir: t.TempDir(),
		Posture:      posture.Airgap,
		Progressive:  true,
	})

	// 1. tools/list exposes ONLY 3 meta-tools and cuts schema size dramatically.
	rawList := runRPC(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if len(rawList) > 1600 {
		t.Fatalf("progressive tools/list too large (%d bytes), expected < 1600", len(rawList))
	}
	var listResp struct {
		Result struct {
			Tools []toolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(rawList), &listResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 3 {
		t.Fatalf("expected 3 meta-tools in progressive mode, got %d", len(listResp.Result.Tools))
	}

	// 2. fab_discover without args lists all 15 compact capabilities.
	discAll := runRPC(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fab_discover","arguments":{}}}`)
	if !strings.Contains(discAll, "fab_cmd") || !strings.Contains(discAll, `\"count\": 15`) {
		t.Fatalf("fab_discover catalog unexpected: %s", discAll)
	}

	// 3. fab_discover(tool="fab_cmd") returns full inputSchema on demand.
	discOne := runRPC(t, srv, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fab_discover","arguments":{"tool":"fab_cmd"}}}`)
	if !strings.Contains(discOne, "inputSchema") || !strings.Contains(discOne, "fab_cmd") {
		t.Fatalf("fab_discover single tool unexpected: %s", discOne)
	}

	// 4. fab_call routes to native tool fab_status cleanly.
	callRes := runRPC(t, srv, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fab_call","arguments":{"tool":"fab_status","arguments":{}}}}`)
	if !strings.Contains(callRes, "airgap") || strings.Contains(callRes, `"isError":true`) {
		t.Fatalf("fab_call fab_status failed: %s", callRes)
	}

	// 5. Break-test: recursive fab_call -> fab_call is rejected fail-closed.
	recRes := runRPC(t, srv, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fab_call","arguments":{"tool":"fab_call","arguments":{}}}}`)
	if !strings.Contains(recRes, "recursive call") || !strings.Contains(recRes, `"isError":true`) {
		t.Fatalf("expected recursive call refusal, got: %s", recRes)
	}
}

func TestMCPProfilesFailClosed(t *testing.T) {
	srv := NewServer(ServerOptions{
		ConfigDir:    t.TempDir(),
		BinDir:       t.TempDir(),
		KnowledgeDir: t.TempDir(),
		Posture:      posture.Airgap,
		Profile:      "gate",
	})

	rawList := runRPC(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var listResp struct {
		Result struct {
			Tools []toolDef `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(rawList), &listResp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(listResp.Result.Tools) != 4 {
		t.Fatalf("expected 4 tools in gate profile, got %d", len(listResp.Result.Tools))
	}

	// Break-test: calling fab_define under gate profile must fail closed.
	blocked := runRPC(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fab_define","arguments":{"query":"big-bang"}}}`)
	if !strings.Contains(blocked, "not enabled in MCP profile") || !strings.Contains(blocked, `"isError":true`) {
		t.Fatalf("expected profile block for fab_define, got: %s", blocked)
	}
}
