package ui

import (
	"bytes"
	"strings"
	"testing"
)

func TestStyleRespectsNoColorAndNonTTY(t *testing.T) {
	var buf bytes.Buffer
	st := NewStyle(&buf, false)
	if st.Enabled {
		t.Fatal("non-TTY writer should disable ANSI color")
	}
	if got := st.Status("ready"); got != "ready" {
		t.Fatalf("expected plain status, got %q", got)
	}

	stOn := Style{Enabled: true}
	if !strings.Contains(stOn.Status("ready"), "\033[32m") {
		t.Fatal("expected green ANSI code for ready")
	}
	md := "# Title\n**Bold** and `code`\n```go\nfmt.Println()\n```"
	rendered := stOn.RenderMarkdown(md)
	if !strings.Contains(rendered, "\033[36m") || !strings.Contains(rendered, "\033[1mBold\033[0m") {
		t.Fatalf("expected ANSI bold and cyan in rendered markdown, got %q", rendered)
	}
	plain := st.RenderMarkdown("**Bold** and `code`")
	if plain != "Bold and code" {
		t.Fatalf("expected clean plain text without raw markdown markers, got %q", plain)
	}
}

func TestDidYouMean(t *testing.T) {
	cands := []string{"proxxx", "certmate", "verify", "doctor", "status", "repo"}
	if got := DidYouMean("proxx", cands, 2); got != "proxxx" {
		t.Fatalf("expected proxxx, got %q", got)
	}
	if got := DidYouMean("verfy", cands, 2); got != "verify" {
		t.Fatalf("expected verify, got %q", got)
	}
	if got := DidYouMean("zzzzzzzz", cands, 2); got != "" {
		t.Fatalf("expected empty suggestion for distant input, got %q", got)
	}
	// Short inputs must never emit noisy 2-edit false positives (e.g. "ip" -> "cd", "net" -> "cert").
	noisy := []string{"cd", "cert", "conns"}
	if got := DidYouMean("ip", noisy, 2); got != "" {
		t.Fatalf("expected empty suggestion for 2-char input 'ip', got %q", got)
	}
	if got := DidYouMean("net", noisy, 2); got != "" {
		t.Fatalf("expected empty suggestion for 3-char 'net' vs 'cert', got %q", got)
	}
	if got := DidYouMean("comms", noisy, 2); got != "conns" {
		t.Fatalf("expected 'conns' for 'comms', got %q", got)
	}
}
