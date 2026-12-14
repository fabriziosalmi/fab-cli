package recipes

import (
	"regexp"
	"slices"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/search"
)

// Some recipes look for something in a place: the notes, the files, the mail,
// the history of git. In "cerca postgres nelle mie note" the place says which
// recipe it is and "postgres" is what to look for, so it must not count as a
// part of the question that the recipe knows nothing about.

func setOf(words string) map[string]bool {
	m := make(map[string]bool)
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

var (
	seekVerbs = setOf(`cerca cercare cercami cerco trova trovare trovami trovo rintraccia localizza search find look locate seek grep dove where`)
	// Between what is sought and the place, or before the place.
	inside = setOf(`in nel nella nelle nei negli nell dentro tra fra sulle sugli sui sul sulla inside within into among from through across my mie miei mia mio`)
	// Between the thing that is found and what it is about.
	about = setOf(`su sul sulla sulle sui sugli con di del della dei delle dello dell da dal dalla about on for with of from regarding containing contains contain mentioning named called
		contiene contengono contenente chiamato chiamata chiamati chiama nome parla parlano riguardo circa`)
	// A file holds what is sought.
	holds  = setOf(`contiene contengono contenente contain contains containing mention mentions mentioning menziona menzionano compare compaiono appare appears appear`)
	wrote  = setOf(`scritto scrissi scrivevo annotato appuntato segnato write wrote written noted`)
	naming = setOf(`named called chiamato chiamata chiamati chiama titled intitolato`)
	// These stand for what is sought, they are not it: "cerca una parola nei file".
	anything = setOf(`parola parole word words testo testi text texts frase frasi phrase phrases stringa stringhe string strings riga righe line lines termine term cosa qualcosa something anything
		nome name contenuto content questo questa questi queste this that these those`)
)

// ended follows "dove" and says nothing: "dove è finita la mail con la fattura".
var ended = setOf(`finito finita finiti finite messo messa messi messe scritto scritta scritti scritte salvato salvata put saved written`)

// maxSought is the longest phrase, in words, taken for what to look for.
const maxSought = 4

// sought returns what the query looks for with r, which has to be a recipe that
// looks for something, and the query without it.
func (r Recipe) sought(query string) (value, rest string, ok bool) {
	if !r.seeks() {
		return "", "", false
	}
	raw := valueWords(query)
	words := make([]string, len(raw))
	for i, w := range raw {
		words[i] = strings.Join(search.Words(w), " ")
	}
	verb := slices.IndexFunc(words, func(w string) bool { return seekVerbs[w] })
	places := r.places()
	place := func(i int) bool { return i < len(words) && places[search.Stem(words[i])] }
	if !slices.ContainsFunc(words, func(w string) bool { return places[search.Stem(w)] }) {
		return "", "", false
	}
	byName := r.soughtParam() == "name"
	without := func(from, to int) string { return strings.Join(slices.Concat(raw[:from], raw[to:]), " ") }

	// "in quale commit è stato aggiunto max_retries": a name that no sentence has
	// is what to look for, wherever it is.
	if i := slices.IndexFunc(raw, isLiteral); i >= 0 && !slices.ContainsFunc(raw[i+1:], isLiteral) {
		// The name of a file is for the recipe that finds files by name, unless it
		// is sought inside something. Any other name is not.
		file := fileType(raw[i]) != ""
		if byName && (!file || inFiles(words)) || !byName && file && !slices.ContainsFunc(words, func(w string) bool { return inside[w] || about[w] }) {
			return "", "", false
		}
		for j, w := range words {
			if naming[w] {
				raw[j] = ""
			}
		}
		return raw[i], without(i, i+1), true
	}

	if verb >= 0 && words[verb] == "dove" {
		for i := verb + 1; i < len(words); i++ {
			if ended[words[i]] {
				words[i], raw[i] = "", ""
				break
			}
		}
	}
	filler := func(i int) bool { return words[i] == "" || search.Filler(words[i]) }
	// cut takes the words from..to as the value, without the filler around them
	// and the words that only announce it: "la parola timeout".
	cut := func(from, to int) (string, string, bool) {
		for from < to && (filler(from) || anything[words[from]]) {
			from++
		}
		for to > from && filler(to-1) {
			to--
		}
		if from == to || to-from > maxSought || strings.HasPrefix(raw[from], "-") || slices.ContainsFunc(words[from:to], func(w string) bool { return anything[w] || seekVerbs[w] }) {
			return "", "", false
		}
		return strings.Join(raw[from:to], " "), without(from, to), true
	}
	// upTo is where the place that comes after from begins, or the end.
	upTo := func(from int) int {
		for i := from; i < len(words); i++ {
			if !place(i) {
				continue
			}
			start := i
			for start > from && (inside[words[start-1]] || filler(start-1)) {
				start--
			}
			if slices.ContainsFunc(words[start:i], func(w string) bool { return inside[w] }) {
				return start
			}
		}
		return len(words)
	}

	if byName && inFiles(words) {
		return "", "", false // what is in the files is not the name of one
	}

	// "quali file contengono timeout", "which files mention timeout".
	if i := slices.IndexFunc(words, func(w string) bool { return holds[w] }); i >= 0 {
		return cut(i+1, upTo(i+1))
	}
	// "what did i write about holiday in my notes"
	if i := slices.IndexFunc(words, func(w string) bool { return wrote[w] }); verb < 0 && i >= 0 {
		raw[i] = ""
		for j := i + 1; j < len(words); j++ {
			if about[words[j]] && !place(j+1) {
				return cut(j+1, upTo(j+1))
			}
		}
	}
	if verb < 0 {
		return "", "", false
	}
	for i := verb + 1; i < len(words); i++ {
		if !place(i) {
			continue
		}
		// The last of the words that belong to the place: "storia di git".
		end := i + 1
		for end < len(words) && (place(end) || filler(end) && place(end+1)) {
			end++
		}
		start := i
		for start > verb+1 && (inside[words[start-1]] || filler(start-1)) {
			start--
		}
		entered := slices.ContainsFunc(words[start:i], func(w string) bool { return inside[w] })
		if entered && start > verb+1 { // "cerca postgres nelle mie note"
			return cut(verb+1, start)
		}
		if end == len(words) {
			return "", "", false
		}
		if entered || about[words[end]] { // "cerca nelle mie note postgres", "una nota su postgres"
			for end < len(words) && about[words[end]] {
				raw[end] = "" // "named" is not about the recipe either
				end++
			}
			if slices.ContainsFunc(words[end:], func(w string) bool { return here[w] }) { // "find old files on my mac"
				return "", "", false
			}
			return cut(end, len(words))
		}
		return "", "", false
	}
	return "", "", false
}

// inFiles reports whether the query is about what files have in them.
func inFiles(words []string) bool {
	for i, w := range words {
		if holds[w] {
			return true
		}
		if !inside[w] {
			continue
		}
		for _, next := range words[i+1:] {
			if next == "file" || next == "files" {
				return true
			}
			if !search.Filler(next) && !inside[next] {
				break
			}
		}
	}
	return false
}

// literalRe matches the names that people give to things in code and on disk:
// max_retries, parseConfig, DATABASE_URL, docker-compose.yml.
var literalRe = regexp.MustCompile(`^(\w+_\w+|[a-z]+[A-Z]\w*|\w[\w-]*(\.[\w-]+)*\.[A-Za-z][A-Za-z0-9]{1,5})$`)

func isLiteral(word string) bool {
	return literalRe.MatchString(word) && !strings.Contains(word, "://")
}

// seeks reports whether r looks for something the person names: an agent does it,
// or the only value it needs is a free text.
func (r Recipe) seeks() bool {
	return (r.Agent != nil || r.soughtParam() != "") && slices.ContainsFunc(r.Ask, func(ask string) bool {
		words := search.Words(ask)
		return len(words) > 0 && seekVerbs[words[0]]
	})
}

// soughtParam names the parameter that takes what is sought.
func (r Recipe) soughtParam() string {
	found := ""
	for name, spec := range r.Params {
		if !spec.Required {
			continue
		}
		if found != "" || spec.Type != "pattern" {
			return ""
		}
		found = name
	}
	return found
}

// places are the roots of the words that say where r looks, with their synonyms.
func (r Recipe) places() map[string]bool {
	out := make(map[string]bool)
	for _, w := range search.Words(strings.Join(slices.Concat(r.Ask, r.Tags), " ")) {
		if search.Filler(w) || seekVerbs[w] || anything[w] || holds[w] || wrote[w] {
			continue
		}
		out[search.Stem(w)] = true
		for _, alt := range lexicon[w] {
			out[search.Stem(alt)] = true
		}
	}
	return out
}
