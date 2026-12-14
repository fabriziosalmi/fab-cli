package knowledge

import (
	"regexp"
	"slices"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/search"
)

// The limits below were chosen with TestRetrievalEval. The distance between the
// first and the second result is not among them on purpose: it is the same when
// the first one is right and when it is wrong.
const (
	// MinCoverage is how much of a question a command or a tool has to be about
	// before fab proposes it.
	MinCoverage = 0.5

	// CandidateCoverage is what an entry needs to be worth choosing from a list.
	CandidateCoverage = 0.4
	// minAgreement is for coverage (the words are there) plus closeness to a
	// known way of asking (and they are the point).
	minAgreement = 1.0
	// minAsked is how close the question has to be to a known way of asking: an
	// entry can have all its words in a long title about something else.
	minAsked = 0.25
)

// confident reports whether the first entry found for query can be presented as
// the answer. Otherwise it is one of a few to choose from.
func confident(query string, m Match) bool {
	if m.Question == "" { // synced without the search index
		return m.Coverage >= MinCoverage
	}
	return m.Coverage >= CandidateCoverage && m.Asked >= minAsked && m.Coverage+m.Asked >= minAgreement &&
		!(asksHow(query) && onlyDefines(m.Question)) &&
		!(AsksMeaning(query) && strings.HasPrefix(m.Slug, cardPrefix)) &&
		!vagueTrouble(query, m) && !commandForAnother(query, m)
}

// commandForAnother reports whether the entry is a command and the question
// names a product, a format or a system that the entry never mentions. An
// article may still be the answer, a command for something else is not.
func commandForAnother(query string, m Match) bool {
	missing := slices.DeleteFunc(slices.Clone(m.missing), func(w search.Missing) bool { return w.Said })
	return strings.HasPrefix(m.Slug, cardPrefix) && search.IgnoresName(query, missing, "")
}

var (
	meaningRe = regexp.MustCompile(`(?i)cos'è|cos'e\b|cosa (sono|significa)|significa|what (is|are) (a|an|the)\b|what does .*mean|` +
		`\bcome funziona(no)?\b|\bhow (do|does) .*\bworks?\b|\bcome (fa|fanno) .+ a \w+r(e|si)\b|\bwhy (do|does) .*\bexists?\b|\bdifferen(za|ze|ce|ces)\b.*\b(tra|fra|between)\b|\ba (che )?cosa serv(e|ono)\b|\ba che serv(e|ono)\b|\bperch[eé] (si usa|esist)|\bwhy (use|do (we|people))\b|\bexplain\b|\bvs\b|\bwhat (is|are) (it|they)\b|\bspiega(mi)?\b`)
	// "what are embeddings" asks for a meaning, "what is using port 80" does not.
	bareWhatRe = regexp.MustCompile(`(?i)^\W*what(?:'s| is| are) ([\w-]+)(?: [\w-]+)?\W*$`)

	// "how does ocr recognize letters" too, "how does my disk look" does not.
	howDoesRe = regexp.MustCompile(`(?i)\bhow does (?:an? |the )?([\w-]+) [a-z]+`)

	notSubjectRe = regexp.MustCompile(`(?i)^(\w+ing|my|our|your|this|that|these|those|in|on|at|up|new|wrong|left|open)$`)

	howRe = regexp.MustCompile(`^(come|how|set ?up|install\w*|configur\w*|crea\w*|expand|add|remove|enable)\b`)
	// With one of these, "come" and "how" ask for an explanation after all.
	whatRe = regexp.MustCompile(`cos'|cosa |che cos|what (is|are|does)|funziona|\bworks?\b|significa|mean|differen|\bvs\b|perch|why|serve`)
)

// AsksMeaning reports whether the question is about what something is: a command
// does not answer it. "Why" is not here: a diagnostic command may.
func AsksMeaning(query string) bool {
	if meaningRe.MatchString(query) {
		return true
	}
	for _, re := range []*regexp.Regexp{bareWhatRe, howDoesRe} {
		if m := re.FindStringSubmatch(query); m != nil && !notSubjectRe.MatchString(m[1]) {
			return true
		}
	}
	return false
}

// vagueTrouble reports whether the question only says that something does not
// work ("ssh does not work"): there are many reasons, so none is the answer.
func vagueTrouble(query string, m Match) bool { return m.matched < 2 && search.ReportsTrouble(query) }

func describesTrouble(e Entry) bool { return search.AboutTrouble(e.Question) }

// asksHow reports whether the question is about doing something ("come rinnovo
// un certificato"), not about what something is.
func asksHow(q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	return (howRe.MatchString(q) || search.AsksChange(q)) && !whatRe.MatchString(q)
}

func onlyDefines(question string) bool {
	q := strings.ToLower(question)
	return strings.HasPrefix(q, "cos'") || strings.HasPrefix(q, "cosa ") || strings.HasPrefix(q, "che cos")
}
