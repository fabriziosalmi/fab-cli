package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestLiveRewritesOneLineAndClearsIt(t *testing.T) {
	var out bytes.Buffer
	l := startLive(&out, 30, time.Millisecond, time.Millisecond)
	l.Set("checking " + strings.Repeat("x", 80))
	time.Sleep(50 * time.Millisecond)
	l.Close()
	got := out.String()
	if strings.Contains(got, "\n") || !strings.HasSuffix(got, "\r\033[K") {
		t.Fatalf("a live line must stay on its line and leave it empty: %q", got)
	}
	seen := false
	for _, frame := range strings.Split(got, "\r\033[K") {
		if len(frame) > 29 {
			t.Fatalf("the line is as wide as the terminal, it would wrap: %q", frame)
		}
		seen = seen || strings.HasPrefix(frame, "checking xx") && strings.HasSuffix(frame, "  0s")
	}
	if !seen {
		t.Fatalf("no frame with the text and the seconds: %q", got)
	}
}

func TestLiveIsSilentWhenItEndsAtOnceOrThereIsNoTerminal(t *testing.T) {
	var out bytes.Buffer
	l := startLive(&out, 80, time.Hour, time.Hour)
	l.Set("checking")
	l.Close()
	if out.Len() != 0 {
		t.Fatalf("a quick run must not flash a line: %q", out.String())
	}
	if l := NewLive(&out); l != nil {
		t.Fatal("a buffer is not a terminal")
	}
	var none *Live
	none.Set("x")
	none.Close()
}
