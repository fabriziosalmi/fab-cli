package ui

import (
	"strings"
	"testing"
)

func TestProseBreaksBetweenWords(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"short", "one two", "one two"},
		{"paragraph", "the quick brown fox jumps over the dog", "the quick brown fox\njumps over the dog"},
		{"exactly full", "12345678901234567890", "12345678901234567890"},
		{"list item", "- the quick brown fox jumps", "- the quick brown\n  fox jumps"},
		{"numbered item", "  1. the quick brown fox", "  1. the quick brown\n     fox"},
		{"accents count once", "perché così è già più giù di là", "perché così è già\npiù giù di là"},
		{"long word stays whole", "see https://example.com/a/long/path now", "see\nhttps://example.com/a/long/path\nnow"},
		{"command stays on a line", "then type `docker ps -a` again", "then type\ndocker ps -a again"},
		{"command longer than a line", "`docker run --rm -it alpine sh`", "docker run --rm -it\nalpine sh"},
		{"code", "```sh\ndocker run --rm -it --name box alpine sh\n```", "```sh\ndocker run --rm -it --name box alpine sh\n```"},
		{"table", "| a column | another `b c` | third |", "| a column | another b c | third |"},
		{"heading", "## the quick brown fox jumps", "## the quick brown\nfox jumps"},
	} {
		if got := (Style{Width: 20}).RenderMarkdown(tc.in); got != tc.want {
			t.Errorf("%s:\ngot  %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func TestColorsTakeNoColumns(t *testing.T) {
	const md = "the **quick brown** fox `jumps` over **the lazy** dog and `runs away` fast"
	strip := strings.NewReplacer(ansiReset, "", ansiBold, "", ansiCyan, "")
	plain := Style{Width: 24}.RenderMarkdown(md)
	if got := strip.Replace(Style{Enabled: true, Width: 24}.RenderMarkdown(md)); got != plain {
		t.Fatalf("colors move the line breaks:\n%s\n\n%s", got, plain)
	}
}

func TestNoTerminalNoWrap(t *testing.T) {
	long := strings.Repeat("word ", 200) + "`a b`"
	want := strings.Repeat("word ", 200) + "a b"
	if got := NewStyle(&strings.Builder{}, false).RenderMarkdown(long); got != want {
		t.Fatal("text that does not go to a terminal was changed")
	}
}
