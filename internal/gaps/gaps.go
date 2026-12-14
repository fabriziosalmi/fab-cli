// Package gaps remembers the questions fab had no answer for. Each one is a tool
// that is missing, or one that fab does not know about yet. The list stays in a
// file of this machine: nothing sends it anywhere.
package gaps

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/search"
)

const (
	fileName = "gaps.jsonl"
	// maxSize is where the older half of the list goes away.
	maxSize     = 512 << 10
	maxQuestion = 200
	// sameNeed is the share of words two questions have in common to be the same
	// need: "trascrivi un audio" and "trascrivi questa registrazione audio".
	sameNeed = 0.6
)

// Entry is one question.
type Entry struct {
	At       time.Time `json:"at"`
	Question string    `json:"question"`
	// By is "person" at a terminal, "script" for everything else, agents included.
	By string `json:"by,omitempty"`
	// Wrong is set when fab did answer, and the person says it was not that.
	Wrong bool `json:"wrong,omitempty"`
}

// Need is a group of questions about the same thing.
type Need struct {
	Question string    `json:"question"` // the last way it was asked
	Times    int       `json:"times"`
	Last     time.Time `json:"last"`
	Wrong    bool      `json:"wrong,omitempty"`
	Others   []string  `json:"others,omitempty"` // the other ways it was asked

	stems   []string
	entries []int
}

// Off reports whether the person does not want the list.
func Off() bool { return os.Getenv("FAB_NO_GAPS") != "" }

// Path is the file of the list in the data directory of fab.
func Path(dir string) string { return filepath.Join(dir, fileName) }

// Hidden stands for what may be a credential.
const Hidden = "[hidden]"

var (
	assignedRe = regexp.MustCompile(`(?i)\b(\w*(?:pass|pwd|token|secret|key|bearer)\w*\s*[=:]\s*)\S+`)
	// postgres://user:password@host, and the same without the scheme.
	userInfoRe = regexp.MustCompile(`(://)\S*@|[^\s:/@]+:[^\s/]+@`)
	// curl -u admin:pass, -uadmin:pass, -su 'admin:pa ss'. Without a colon it is the
	// name of something (journalctl -u nginx), and before a slash that of a host.
	basicRe = regexp.MustCompile(`(\s(?:-u\s*|-[A-Za-z]+u\s+|--user(?:\s+|=)))(?:'[^']*:[^']*'|"[^"]*:[^"]*"|[^\s:'"]*:[^\s/]\S*)`)
	// "the password is s3cret": a plain word after "is" says what is wrong with it
	// ("is expired"), so one that is the password stays. After "is:" anything goes.
	saidRe   = regexp.MustCompile(`(?i)\b((?:pass\w*|pwd|token|secret|api[ _-]?key)\s+(?:is|è|e')\s+)\S*[0-9!#$%^&*_]\S*`)
	colonRe  = regexp.MustCompile(`(?i)\b((?:pass\w*|pwd|token|secret|api[ _-]?key)\s+(?:is|è|e')\s*[:=]\s*)\S+`)
	opaqueRe = regexp.MustCompile(`[A-Za-z0-9_+=-]{20,}`)
)

// hideSecrets masks what may be a credential pasted in a question.
func hideSecrets(q string) string {
	q = userInfoRe.ReplaceAllString(q, "${1}"+Hidden+"@")
	q = basicRe.ReplaceAllString(q, "${1}"+Hidden)
	q = saidRe.ReplaceAllString(q, "${1}"+Hidden)
	q = colonRe.ReplaceAllString(q, "${1}"+Hidden)
	q = assignedRe.ReplaceAllString(q, "${1}"+Hidden)
	return opaqueRe.ReplaceAllStringFunc(q, func(w string) string {
		if strings.ContainsFunc(w, unicode.IsDigit) && strings.ContainsFunc(w, unicode.IsLetter) {
			return Hidden
		}
		return w
	})
}

// Record adds a question to the list in dir.
func Record(dir string, e Entry) error {
	e.Question = hideSecrets(output.Clean(e.Question))
	if r := []rune(e.Question); len(r) > maxQuestion {
		e.Question = string(r[:maxQuestion])
	}
	if e.Question == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(Path(dir)); err == nil && info.Size() > maxSize {
		if all, err := Load(dir); err == nil {
			if err := save(dir, all[len(all)/2:]); err != nil {
				return err
			}
		}
	}
	f, err := os.OpenFile(Path(dir), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	line, err := json.Marshal(e)
	if err == nil {
		_, err = f.Write(append(line, '\n')) // one write: two fab at once do not mix their lines
	}
	return errors.Join(err, f.Close())
}

// Load reads the list, oldest first. A line that does not parse is left out.
func Load(dir string) ([]Entry, error) {
	f, err := os.Open(Path(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Question != "" {
			e.Question = output.Clean(e.Question)
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

func save(dir string, entries []Entry) error {
	if len(entries) == 0 {
		err := os.Remove(Path(dir))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	tmp, err := os.CreateTemp(dir, fileName+".*") // 0600
	if err != nil {
		return err
	}
	enc := json.NewEncoder(tmp)
	for _, e := range entries {
		err = errors.Join(err, enc.Encode(e))
	}
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), Path(dir))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// Needs groups the questions, the most asked first.
func Needs(entries []Entry) []Need {
	var needs []Need
	for i, e := range entries {
		stems := stemsOf(e.Question)
		at := slices.IndexFunc(needs, func(n Need) bool { return n.Wrong == e.Wrong && alike(n.stems, stems) })
		if at < 0 {
			needs = append(needs, Need{Question: e.Question, Times: 1, Last: e.At, Wrong: e.Wrong, stems: stems, entries: []int{i}})
			continue
		}
		n := &needs[at]
		n.Times++
		n.entries = append(n.entries, i)
		if e.Question != n.Question {
			n.Others = slices.DeleteFunc(n.Others, func(q string) bool { return q == e.Question })
			n.Others = append(n.Others, n.Question)
			n.Question = e.Question
		}
		if e.At.After(n.Last) {
			n.Last = e.At
		}
	}
	slices.SortStableFunc(needs, func(a, b Need) int {
		if a.Times != b.Times {
			return b.Times - a.Times
		}
		return b.Last.Compare(a.Last)
	})
	return needs
}

// Forget drops one need from the list, or all of it without one.
func Forget(dir string, need *Need) error {
	if need == nil {
		return save(dir, nil)
	}
	entries, err := Load(dir)
	if err != nil {
		return err
	}
	var keep []Entry
	for i, e := range entries {
		if !slices.Contains(need.entries, i) {
			keep = append(keep, e)
		}
	}
	return save(dir, keep)
}

func stemsOf(q string) []string {
	var out []string
	for _, w := range search.Words(q) {
		if s := search.Stem(w); !search.Filler(w) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 { // only filler words: take them as they are
		out = search.Words(q)
	}
	return out
}

func alike(a, b []string) bool {
	common := 0
	for _, s := range a {
		if slices.ContainsFunc(b, func(t string) bool { return search.Near(s, t) }) {
			common++
		}
	}
	all := len(a) + len(b) - common
	return all == 0 || float64(common)/float64(all) >= sameNeed
}
