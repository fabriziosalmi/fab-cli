package search

import (
	"slices"
	"unicode"
)

// minSplit is the shortest word worth taking apart. minAlone is the shortest
// title word that justifies a split on its own: "makefile" is not "make file".
const (
	minSplit = 6
	minAlone = 5
)

// split takes apart words typed without the space between them, such as
// "rinnovouncertificato". Every piece has to be a word that the titles use, a
// number or a stopword, and the title words have to be the substance of it. It
// returns nil
// when there is no such split, and the one with the fewest pieces otherwise.
func (ix *Index) split(word string) []string {
	r := []rune(word)
	if len(r) < minSplit || word == "unused" { // not "un used", two words that say nothing
		return nil
	}
	// best[i] is the split of the first i letters.
	best := make([][]string, len(r)+1)
	best[0] = []string{}
	for end := 1; end <= len(r); end++ {
		for start := 0; start < end; start++ {
			if best[start] == nil || start == 0 && end == len(r) {
				continue
			}
			piece := string(r[start:end])
			if !ix.isPiece(piece) || splitsNumber(r, start) || splitsNumber(r, end) {
				continue
			}
			if best[end] == nil || len(best[start])+1 < len(best[end]) {
				best[end] = append(slices.Clone(best[start]), piece)
			}
		}
	}
	subjects, longest, letters, filler := 0, 0, 0, 0
	for _, p := range best[len(r)] {
		switch {
		case stopwords[p]:
			filler += len(p)
		case ix.words[p]:
			subjects++
			letters += len(p)
			longest = max(longest, len(p))
		}
	}
	if p := best[len(r)]; len(p) == 2 && filler == len(word) && min(len(p[0]), len(p[1])) > 1 {
		return p // "dasolo" is two words that say nothing, not a rare one
	}
	if subjects > 1 || longest >= minAlone || letters > filler {
		return best[len(r)]
	}
	return nil
}

func (ix *Index) isPiece(p string) bool {
	if stopwords[p] {
		return len(p) > 1 || p == "e" || p == "a" || p == "i"
	}
	return len(p) >= 3 && ix.words[p] || isNumber(p)
}

func isNumber(p string) bool {
	return p != "" && !slices.ContainsFunc([]rune(p), func(r rune) bool { return !unicode.IsDigit(r) })
}

func splitsNumber(r []rune, at int) bool {
	return at > 0 && at < len(r) && unicode.IsDigit(r[at-1]) && unicode.IsDigit(r[at])
}

// queryStems returns the stems of the words of a query that say something. A
// word that nothing knows, not even with a typo, is taken apart if it can be.
func (ix *Index) queryStems(query string) []string {
	var out []string
	add := func(w string) {
		if s := Stem(w); !stopwords[w] && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, w := range Words(query) {
		s := Stem(w)
		if !stopwords[w] && len(ix.postings[s]) == 0 && len(ix.alternatives(s)) == 1 {
			if pieces := ix.split(w); pieces != nil {
				for _, p := range pieces {
					add(p)
				}
				continue
			}
		}
		add(w)
	}
	return out
}
