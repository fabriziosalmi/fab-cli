package ui

import (
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unsafe"
)

// hardSpace stands for a space that a line must not break at, such as those of
// a command written inline.
const hardSpace = '\x00'

// minWidth is the narrowest terminal worth wrapping for.
const minWidth = 20

// terminalWidth returns the columns of the terminal f writes to, 0 when f is
// not a terminal or does not know.
func terminalWidth(f *os.File) int {
	var size struct{ rows, cols, x, y uint16 }
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	if errno != 0 {
		return 0
	}
	return int(size.cols)
}

// Wrap breaks the lines of a prose text between words, so that the terminal
// does not break them inside one. Away from a terminal it changes nothing.
func (s Style) Wrap(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = wrapLine(line, s.Width)
	}
	return strings.Join(lines, "\n")
}

// leadRe is what the next lines of a paragraph are indented by: the indent and
// the mark of a list item or of a quote.
var leadRe = regexp.MustCompile(`^\s*(?:(?:[-*+>]|\d+[.)])\s+)?`)

func wrapLine(line string, width int) string {
	soft := strings.ReplaceAll(line, string(hardSpace), " ")
	if width < minWidth || columns(soft) <= width {
		return soft
	}
	lead := leadRe.FindString(line)
	indent := columns(lead)
	if indent > width/2 {
		lead, indent = "", 0
	}
	var b strings.Builder
	b.WriteString(lead)
	at, first := indent, true
	put := func(word string) {
		n := columns(word)
		switch {
		case first:
		case at+1+n > width:
			b.WriteString("\n" + strings.Repeat(" ", indent))
			at = indent
		default:
			b.WriteByte(' ')
			at++
		}
		b.WriteString(word)
		at, first = at+n, false
	}
	for _, word := range strings.Fields(line[len(lead):]) {
		if columns(word) <= width-indent {
			put(strings.ReplaceAll(word, string(hardSpace), " "))
			continue
		}
		// Longer than a line: a command breaks at its spaces after all.
		for _, part := range strings.Split(word, string(hardSpace)) {
			put(part)
		}
	}
	return b.String()
}

// columns counts the terminal columns a text takes, without its ANSI codes.
func columns(s string) int {
	n, escape := 0, false
	for _, r := range s {
		switch {
		case escape:
			escape = r != 'm'
		case r == '\033':
			escape = true
		case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		case r >= 0x1100 && r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf, r >= 0xac00 && r <= 0xd7a3,
			r >= 0xf900 && r <= 0xfaff, r >= 0xfe30 && r <= 0xfe6f, r >= 0xff00 && r <= 0xff60,
			r >= 0x1f300 && r <= 0x1faff:
			n += 2
		default:
			n++
		}
	}
	return n
}
