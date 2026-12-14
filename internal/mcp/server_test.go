package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
)

func TestMCPHandshakeListAndToolCalls(t *testing.T) {
	kDir := t.TempDir()
	src := t.TempDir()
	_ = os.MkdirAll(filepath.Join(src, "airlock"), 0o755)
	_ = os.MkdirAll(filepath.Join(src, "chunks"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "airlock", "snapshot-v1.json"),
		[]byte(`{"schema":"fabgpt-airlock-v1","generated_at":"2026-11-29T00:00:00Z"}`), 0o644)
	_ = os.WriteFile(filepath.Join(src, "chunks", "faq-security.json"),
		[]byte("{\"sql-injection\":[\"Usa prepared statements.\\n\\n```python\\ncur.execute(q, (x,))\\n```\"]}"), 0o644)
	if _, err := knowledge.SyncFromLocal(src, kDir); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(ServerOptions{
		ConfigDir:    t.TempDir(),
		BinDir:       t.TempDir(),
		KnowledgeDir: kDir,
	})

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fab_porta","arguments":{"query":"8006"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fab_ask","arguments":{"query":"sql injection"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses (notification produces none), got %d:\n%s", len(lines), out.String())
	}

	var initResp rpcResponse
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil || initResp.Error != nil {
		t.Fatalf("bad initialize response: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"fab_explain"`) || !strings.Contains(lines[1], `"fab_gate"`) {
		t.Fatalf("tools/list missing expected tools: %s", lines[1])
	}
	if !strings.Contains(lines[2], "Proxmox VE") {
		t.Fatalf("fab_porta did not return Proxmox VE: %s", lines[2])
	}
	if !strings.Contains(lines[3], "sql-injection") {
		t.Fatalf("fab_ask did not return sql-injection: %s", lines[3])
	}
}

func TestMCPAllToolsAndCompactTruncation(t *testing.T) {
	cfgDir := t.TempDir()
	kDir := t.TempDir()
	src := t.TempDir()
	_ = os.MkdirAll(filepath.Join(src, "airlock"), 0o755)
	_ = os.MkdirAll(filepath.Join(src, "chunks"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "airlock", "snapshot-v1.json"),
		[]byte(`{"schema":"fabgpt-airlock-v1","generated_at":"2026-11-29T00:00:00Z"}`), 0o644)
	_ = os.WriteFile(filepath.Join(src, "chunks", "faq-security.json"),
		[]byte("{\"sql-injection\":[\""+strings.Repeat("prepared-statements ", 80)+"\\n\\n```python\\ncur.execute(q, (x,))\\n```\"]}"), 0o644)
	if _, err := knowledge.SyncFromLocal(src, kDir); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(ServerOptions{
		ConfigDir:    cfgDir,
		BinDir:       t.TempDir(),
		KnowledgeDir: kDir,
		Compact:      true,
		CompactBytes: 200,
	})

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":2,"method":"unknown/method"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fab_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fab_list","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fab_code","arguments":{"query":"sql injection"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"fab_explain","arguments":{"payload":"SQL injection"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"fab_ctx","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"fab_eu_check","arguments":{"target":"example.eu"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"fab_verify","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"nonexistent_tool","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 10 {
		t.Fatalf("expected 10 responses, got %d", len(lines))
	}
	if !strings.Contains(lines[1], "-32601") {
		t.Fatalf("expected method not found error: %s", lines[1])
	}
	if !strings.Contains(lines[5], "fab mcp --compact omitted") {
		t.Fatalf("expected compact truncation marker in fab_explain output: %s", lines[5])
	}
	// Calls that start processes are answered when they are done: match by id.
	for _, line := range lines {
		if strings.Contains(line, `"id":8,`) && !strings.Contains(line, "airgap") {
			t.Fatalf("expected airgap block on fab_eu_check: %s", line)
		}
	}
}
