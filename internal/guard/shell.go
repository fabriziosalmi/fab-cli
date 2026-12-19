package guard

import (
	"errors"
	"strings"
)

// This file reads a shell command far enough to find the programs it runs and
// their arguments. It is not a shell: it knows quotes, escapes, the operators
// that separate commands, redirections and here-documents. What a word gets
// from an expansion it cannot know (a variable, a command) is marked dynamic,
// so that the caller can refuse to judge it. The one expansion it does read is
// the form agents use to pass a long text: "$(cat <<'EOF' ... EOF)". The
// commands of a command substitution, $(...) or `...`, run too: they are
// listed before the command whose word holds them.

// word is a shell word after quote removal.
type word struct {
	text    string
	dynamic bool // part of it comes from an expansion that is not known here
	quoted  bool // some of it was quoted or escaped
	// refs are the plain $NAME and ${NAME} of a dynamic word, at the place of
	// text where their value goes; opaque is set by every other expansion.
	refs   []ref
	opaque bool
}

type ref struct {
	at   int
	name string
}

// simpleCmd is one command of a list, with its here-documents.
type simpleCmd struct {
	words    []word
	heredocs []*heredoc
}

type heredoc struct {
	delim  string
	quoted bool // the delimiter was quoted: the body is not expanded
	strip  bool // <<- removes the leading tabs
	body   string
}

var errUnreadable = errors.New("the command cannot be read: an unclosed quote, parenthesis or substitution")

type shellParser struct {
	s       string
	i       int
	pending []*heredoc  // here-documents whose body starts at the next newline
	subs    []simpleCmd // commands of the substitutions of the command being read
}

// parseShell splits a command line into its simple commands. Commands inside a
// subshell or a group are listed as if they were outside it.
func parseShell(src string) ([]simpleCmd, error) {
	p := &shellParser{s: src}
	cmds, err := p.list(false)
	if err != nil {
		return nil, err
	}
	if p.i < len(p.s) { // a ")" with no "(" before it
		return nil, errUnreadable
	}
	if len(p.pending) > 0 { // the body never started; read it from what is left
		p.readHeredocs()
	}
	// The body of an unquoted here-document is expanded: a substitution in it
	// runs, and it is not read here.
	for _, c := range cmds {
		for _, h := range c.heredocs {
			if !h.quoted && (strings.Contains(h.body, "$(") || strings.Contains(h.body, "`")) {
				return nil, errUnreadable
			}
		}
	}
	return cmds, nil
}

// list reads commands until the end of the input or, when inSubst is true, the
// ")" that closes a command substitution.
func (p *shellParser) list(inSubst bool) ([]simpleCmd, error) {
	var out []simpleCmd
	cur := simpleCmd{}
	depth := 0 // parentheses opened inside this list
	flush := func() {
		out = append(out, p.subs...)
		p.subs = nil
		if len(cur.words) > 0 || len(cur.heredocs) > 0 {
			out = append(out, cur)
		}
		cur = simpleCmd{}
	}
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == ' ' || c == '\t':
			p.i++
		case c == '\\' && p.i+1 < len(p.s) && p.s[p.i+1] == '\n':
			p.i += 2
		case c == '\n':
			p.i++
			flush()
			p.readHeredocs()
		case c == '#' && p.atWordStart():
			for p.i < len(p.s) && p.s[p.i] != '\n' {
				p.i++
			}
		case c == ';' || c == '&' || c == '|':
			p.i++
			flush()
		case c == '(':
			p.i++
			depth++
			flush()
		case c == ')':
			if depth == 0 {
				flush()
				if inSubst {
					return out, nil
				}
				return out, errUnreadable
			}
			p.i++
			depth--
			flush()
		case c == '<' || c == '>':
			if err := p.redirection(&cur); err != nil {
				return nil, err
			}
		default:
			w, err := p.word()
			if err != nil {
				return nil, err
			}
			// "2>file": the digits name a file descriptor, they are not a word.
			if !w.quoted && !w.dynamic && isDigits(w.text) && p.i < len(p.s) && (p.s[p.i] == '>' || p.s[p.i] == '<') {
				continue
			}
			cur.words = append(cur.words, w)
		}
	}
	if inSubst {
		return nil, errUnreadable
	}
	flush()
	return out, nil
}

func (p *shellParser) atWordStart() bool {
	if p.i == 0 {
		return true
	}
	switch p.s[p.i-1] {
	case ' ', '\t', '\n', ';', '&', '|', '(', ')':
		return true
	}
	return false
}

// redirection reads "<", ">", ">>", "<<", "<<-", "<<<", ">&", "&>"... and the
// word that follows it. A here-document is registered for the next newline.
func (p *shellParser) redirection(cur *simpleCmd) error {
	if strings.HasPrefix(p.s[p.i:], "<<<") {
		p.i += 3
		p.skipBlanks()
		_, err := p.word()
		return err
	}
	if strings.HasPrefix(p.s[p.i:], "<<") {
		p.i += 2
		h := &heredoc{}
		if p.i < len(p.s) && p.s[p.i] == '-' {
			h.strip = true
			p.i++
		}
		p.skipBlanks()
		w, err := p.word()
		if err != nil {
			return err
		}
		if w.text == "" {
			return errUnreadable
		}
		h.delim, h.quoted = w.text, w.quoted
		cur.heredocs = append(cur.heredocs, h)
		p.pending = append(p.pending, h)
		return nil
	}
	p.i++
	for p.i < len(p.s) && (p.s[p.i] == '>' || p.s[p.i] == '&' || p.s[p.i] == '|') {
		p.i++
	}
	p.skipBlanks()
	if p.i < len(p.s) && p.s[p.i] == '-' { // ">&-" closes the descriptor
		p.i++
		return nil
	}
	_, err := p.word()
	return err
}

func (p *shellParser) skipBlanks() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
}

// readHeredocs reads the bodies of the pending here-documents, which start at
// the current position, one after the other.
func (p *shellParser) readHeredocs() {
	for _, h := range p.pending {
		var body strings.Builder
		for p.i < len(p.s) {
			end := strings.IndexByte(p.s[p.i:], '\n')
			line := p.s[p.i:]
			if end >= 0 {
				line = p.s[p.i : p.i+end]
				p.i += end + 1
			} else {
				p.i = len(p.s)
			}
			if h.strip {
				line = strings.TrimLeft(line, "\t")
			}
			if line == h.delim {
				break
			}
			body.WriteString(line)
			body.WriteByte('\n')
		}
		h.body = body.String()
	}
	p.pending = nil
}

// word reads one word, up to an unquoted blank or operator.
func (p *shellParser) word() (word, error) {
	var w word
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch c {
		case ' ', '\t', '\n', ';', '&', '|', '(', ')', '<', '>':
			w.text = b.String()
			return w, nil
		case '\\':
			w.quoted = true
			if p.i+1 < len(p.s) {
				if p.s[p.i+1] != '\n' {
					b.WriteByte(p.s[p.i+1])
				}
				p.i += 2
			} else {
				p.i++
			}
		case '\'':
			w.quoted = true
			end := strings.IndexByte(p.s[p.i+1:], '\'')
			if end < 0 {
				return w, errUnreadable
			}
			b.WriteString(p.s[p.i+1 : p.i+1+end])
			p.i += end + 2
		case '"':
			w.quoted = true
			p.i++
			if err := p.doubleQuoted(&b, &w); err != nil {
				return w, err
			}
		case '$':
			if p.i+1 < len(p.s) && p.s[p.i+1] == '\'' {
				w.quoted = true
				p.i += 2
				if err := p.ansiQuoted(&b); err != nil {
					return w, err
				}
				continue
			}
			if err := p.dollar(&b, &w); err != nil {
				return w, err
			}
		case '`':
			if err := p.backquote(); err != nil {
				return w, err
			}
			w.dynamic, w.opaque = true, true
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	w.text = b.String()
	return w, nil
}

// doubleQuoted reads up to the closing quote; p.i is past the opening one.
func (p *shellParser) doubleQuoted(b *strings.Builder, w *word) error {
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch c {
		case '"':
			p.i++
			return nil
		case '\\':
			if p.i+1 < len(p.s) && strings.IndexByte("$`\"\\\n", p.s[p.i+1]) >= 0 {
				if p.s[p.i+1] != '\n' {
					b.WriteByte(p.s[p.i+1])
				}
				p.i += 2
				continue
			}
			b.WriteByte(c)
			p.i++
		case '$':
			if err := p.dollar(b, w); err != nil {
				return err
			}
		case '`':
			if err := p.backquote(); err != nil {
				return err
			}
			w.dynamic, w.opaque = true, true
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	return errUnreadable
}

// ansiQuoted reads $'...'; p.i is past the opening quote.
func (p *shellParser) ansiQuoted(b *strings.Builder) error {
	escapes := map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', '\\': '\\', '\'': '\'', '"': '"', 'a': '\a', 'e': 0x1b}
	for p.i < len(p.s) {
		c := p.s[p.i]
		if c == '\'' {
			p.i++
			return nil
		}
		if c == '\\' && p.i+1 < len(p.s) {
			if e, ok := escapes[p.s[p.i+1]]; ok {
				b.WriteByte(e)
			} else {
				b.WriteByte(c)
				b.WriteByte(p.s[p.i+1])
			}
			p.i += 2
			continue
		}
		b.WriteByte(c)
		p.i++
	}
	return errUnreadable
}

// dollar reads an expansion that starts at p.i. Only the substitution of a
// cat of one here-document gives text; every other one marks the word dynamic.
func (p *shellParser) dollar(b *strings.Builder, w *word) error {
	rest := p.s[p.i+1:]
	switch {
	case strings.HasPrefix(rest, "(("): // arithmetic
		end := strings.Index(rest, "))")
		if end < 0 {
			return errUnreadable
		}
		p.i += 1 + end + 2
		w.dynamic, w.opaque = true, true
	case strings.HasPrefix(rest, "("):
		p.i += 2
		outer := p.subs
		p.subs = nil
		inner, err := p.list(true)
		p.subs = outer
		if err != nil {
			return err
		}
		p.i++ // the closing ")"
		if text, ok := catHeredoc(inner); ok {
			b.WriteString(text)
			return nil
		}
		p.subs = append(p.subs, inner...)
		w.dynamic, w.opaque = true, true
	case strings.HasPrefix(rest, "{"):
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			return errUnreadable
		}
		inner := rest[1:end]
		if strings.Contains(inner, "$(") || strings.Contains(inner, "`") { // ${X:-$(cmd)}
			return errUnreadable
		}
		p.i += 1 + end + 1
		w.dynamic = true
		if isName(inner) {
			w.refs = append(w.refs, ref{at: b.Len(), name: inner})
		} else {
			w.opaque = true
		}
	case rest != "" && (isNameByte(rest[0]) || strings.IndexByte("@*#?$!-0123456789", rest[0]) >= 0):
		p.i += 2
		start := p.i - 1
		if isNameByte(rest[0]) && !isDigit(rest[0]) {
			for p.i < len(p.s) && isNameByte(p.s[p.i]) {
				p.i++
			}
			w.refs = append(w.refs, ref{at: b.Len(), name: p.s[start:p.i]})
		} else {
			w.opaque = true
		}
		w.dynamic = true
	default: // a "$" that starts nothing is itself
		b.WriteByte('$')
		p.i++
	}
	return nil
}

// backquote reads `...`, whose commands run like those of $(...).
func (p *shellParser) backquote() error {
	end := strings.IndexByte(p.s[p.i+1:], '`')
	if end < 0 {
		return errUnreadable
	}
	body := p.s[p.i+1 : p.i+1+end]
	p.i += end + 2
	// Inside backquotes a backslash quotes only $, ` and itself.
	body = strings.NewReplacer("\\\\", "\\", "\\$", "$", "\\`", "`").Replace(body)
	inner, err := parseShell(body)
	if err != nil {
		return err
	}
	p.subs = append(p.subs, inner...)
	return nil
}

// catHeredoc tells whether a substitution is "cat <<EOF ... EOF" and gives the
// text it prints, without the newlines at the end, as the shell removes them.
// An unquoted delimiter lets the shell expand the body: when the body has
// something to expand, the text is not known.
func catHeredoc(cmds []simpleCmd) (string, bool) {
	if len(cmds) != 1 || len(cmds[0].heredocs) != 1 || len(cmds[0].words) != 1 {
		return "", false
	}
	if w := cmds[0].words[0]; w.text != "cat" || w.dynamic {
		return "", false
	}
	h := cmds[0].heredocs[0]
	if !h.quoted && strings.ContainsAny(h.body, "$`\\") {
		return "", false
	}
	return strings.TrimRight(h.body, "\n"), true
}

func isNameByte(c byte) bool {
	return c == '_' || isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'z')
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}
