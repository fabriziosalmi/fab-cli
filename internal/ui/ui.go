package ui

import (
	"io"
	"os"
	"sort"
	"strings"
)

const (
	ansiReset  = "\033[0m"
	ansiBold   = "\033[1m"
	ansiDim    = "\033[2m"
	ansiRed    = "\033[31m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiBlue   = "\033[34m"
	ansiCyan   = "\033[36m"
)

// Style provides semantic, TTY-aware terminal styling.
// Color is automatically disabled on pipes, NO_COLOR, TERM=dumb, or JSON mode.
type Style struct {
	Enabled bool
	// Width is where Wrap breaks the lines, 0 for nowhere.
	Width int
}

func NewStyle(w io.Writer, asJSON bool) Style {
	if asJSON {
		return Style{}
	}
	st := Style{Enabled: useColor(w)}
	if f, ok := w.(*os.File); ok {
		st.Width = terminalWidth(f)
	}
	return st
}

func useColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || strings.EqualFold(os.Getenv("TERM"), "dumb") {
		return false
	}
	if os.Getenv("FAB_COLOR") == "1" {
		return true
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func (s Style) wrap(code, text string) string {
	if !s.Enabled || text == "" {
		return text
	}
	return code + text + ansiReset
}

func (s Style) Bold(t string) string   { return s.wrap(ansiBold, t) }
func (s Style) Dim(t string) string    { return s.wrap(ansiDim, t) }
func (s Style) Green(t string) string  { return s.wrap(ansiGreen, t) }
func (s Style) Yellow(t string) string { return s.wrap(ansiYellow, t) }
func (s Style) Red(t string) string    { return s.wrap(ansiRed, t) }
func (s Style) Blue(t string) string   { return s.wrap(ansiBlue, t) }
func (s Style) Cyan(t string) string   { return s.wrap(ansiCyan, t) }

// Status formats status labels with semantic coloring.
func (s Style) Status(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "ready", "pass", "valid", "green", "airgap":
		return s.Green(status)
	case "warn", "skipped", "partial", "airlock", "online":
		return s.Yellow(status)
	case "fail", "error", "missing", "failed", "blocked":
		return s.Red(status)
	default:
		return status
	}
}

// Icon returns a semantic Unicode icon colored for TTY (or plain ASCII/symbol when disabled).
func (s Style) Icon(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "ready", "pass", "valid", "green", "airgap":
		return s.Green("✓")
	case "warn", "skipped", "partial", "airlock", "online":
		return s.Yellow("◐")
	case "missing":
		return s.Dim("○")
	case "fail", "error", "failed", "blocked", "not checked":
		return s.Red("✗")
	default:
		return "·"
	}
}

// Pill renders a compact semantic status badge (e.g. "● AIRGAP").
func (s Style) Pill(label, status string) string {
	dot := "● " + strings.ToUpper(strings.TrimSpace(label))
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok", "ready", "pass", "valid", "green", "airgap":
		return s.Bold(s.Green(dot))
	case "warn", "skipped", "partial", "airlock", "online":
		return s.Bold(s.Yellow(dot))
	case "fail", "error", "failed", "blocked", "not checked":
		return s.Bold(s.Red(dot))
	default:
		return s.Bold(dot)
	}
}

// Rule renders a subtle horizontal divider of width characters.
func (s Style) Rule(width int) string {
	if width <= 0 {
		width = 64
	}
	return s.Dim(strings.Repeat("─", width))
}

// Bar renders a compact progress bar (filled █ + empty ░).
func (s Style) Bar(done, total, width int) string {
	if width <= 0 {
		width = 20
	}
	if total <= 0 {
		return s.Dim(strings.Repeat("░", width))
	}
	if done < 0 {
		done = 0
	}
	if done > total {
		done = total
	}
	filled := (done * width) / total
	empty := width - filled
	barFill := strings.Repeat("█", filled)
	barEmpty := strings.Repeat("░", empty)
	if filled == width {
		return s.Green(barFill)
	}
	if filled == 0 {
		return s.Dim(barEmpty)
	}
	return s.Cyan(barFill) + s.Dim(barEmpty)
}

// RenderMarkdown applies clean ANSI emphasis to headings, fenced code blocks,
// inline **bold**, and `code` spans when color is enabled; when disabled it
// strips raw inline Markdown markers for crisp plain-text output. At a terminal
// prose is wrapped between words; code and tables are left as they are.
func (s Style) RenderMarkdown(md string) string {
	lines := strings.Split(md, "\n")
	inCode := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			if s.Enabled {
				lines[i] = s.Dim(line)
			}
			continue
		}
		if inCode {
			if s.Enabled {
				lines[i] = s.Cyan(line)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			clean := wrapLine(s.renderInlineMarkdown(line), s.Width)
			if s.Enabled {
				lines[i] = s.Bold(s.Blue(clean))
			} else {
				lines[i] = clean
			}
			continue
		}
		line = s.renderInlineMarkdown(line)
		if strings.HasPrefix(trimmed, "|") { // a table has columns of its own
			lines[i] = strings.ReplaceAll(line, string(hardSpace), " ")
			continue
		}
		lines[i] = wrapLine(line, s.Width)
	}
	return strings.Join(lines, "\n")
}

func (s Style) renderInlineMarkdown(line string) string {
	if !strings.Contains(line, "**") && !strings.Contains(line, "`") {
		return line
	}
	var b strings.Builder
	b.Grow(len(line) + 16)
	for i := 0; i < len(line); {
		if i+1 < len(line) && line[i] == '*' && line[i+1] == '*' {
			if end := strings.Index(line[i+2:], "**"); end > 0 {
				inner := line[i+2 : i+2+end]
				if s.Enabled {
					b.WriteString(s.Bold(inner))
				} else {
					b.WriteString(inner)
				}
				i += end + 4
				continue
			}
		}
		if line[i] == '`' {
			if end := strings.IndexByte(line[i+1:], '`'); end > 0 {
				inner := strings.ReplaceAll(line[i+1:i+1+end], " ", string(hardSpace))
				if s.Enabled {
					b.WriteString(s.Cyan(inner))
				} else {
					b.WriteString(inner)
				}
				i += end + 2
				continue
			}
		}
		b.WriteByte(line[i])
		i++
	}
	return b.String()
}

// DidYouMean returns the closest candidate within maxDist Levenshtein edits.
// Short inputs are tightened automatically to avoid noisy false positives
// (e.g. "ip" -> "cd" or "net" -> "cert").
func DidYouMean(input string, candidates []string, maxDist int) string {
	q := strings.ToLower(strings.TrimSpace(input))
	if q == "" || len(candidates) == 0 || maxDist <= 0 {
		return ""
	}
	qLen := len([]rune(q))
	effMax := maxDist
	switch {
	case qLen <= 2:
		return ""
	case qLen <= 4 && effMax > 1:
		effMax = 1
	}
	sorted := append([]string(nil), candidates...)
	sort.Strings(sorted)

	best := ""
	bestDist := effMax + 1
	for _, c := range sorted {
		d := levenshtein(q, strings.ToLower(c))
		if d > 0 && d < bestDist {
			bestDist = d
			best = c
		}
	}
	return best
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}
