// Package search ranks short technical documents against questions written in
// Italian or English. It is deterministic, offline and has no dependencies:
// BM25 over weighted fields, light stemming, a bilingual lexicon and tolerance
// for one typo in a word.
package search

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// Field is a piece of a document. Title fields say what the document is about;
// the other fields only help the ranking. The Name field is its short name: a
// document whose whole name is in the query comes before one that only shares
// a word with it. In an Asks field each line is one way to ask for the document.
type Field struct {
	Text   string
	Weight float64
	Title  bool
	Name   bool
	Asks   bool
}

// Lexicon maps a word to words that mean the same.
type Lexicon map[string][]string

// Hit is a document that matches a query.
type Hit struct {
	Doc   int
	Score float64
	// Coverage is the share of the query, weighted by how specific each word
	// is, that the title fields of the document mention (0 to 1).
	Coverage float64
	// Named is the share of the name of the document that the query mentions.
	Named float64
	// Asked is how close the query is to the nearest line of the Asks fields (0
	// to 1): shared words over all the words of both.
	Asked float64
	// Matched is how many words of the query the title fields mention.
	Matched int
	// Missing are the words of the query the title fields do not mention.
	Missing []Missing
}

// Missing is a word of the query that a document is not about.
type Missing struct {
	Stem string
	// Said is whether the document has the word outside its title fields.
	Said bool
	// Known is whether another document is about the word.
	Known bool
}

const (
	k1         = 1.2
	b          = 0.5
	synonymCut = 0.8 // a translation counts a little less than the word itself
	typoCut    = 0.7
	nameBoost  = 0.4
	askBoost   = 0.5
)

type posting struct {
	tf    float64 // weighted and normalised by field length
	title bool
}

// Index is an immutable in-memory index.
type Index struct {
	n        int
	postings map[string]map[int]*posting
	lexicon  map[string][]string // stem -> stems
	names    [][]string          // stems of the name of each document
	asks     [][][]string        // stems of each line of the Asks fields
	titles   []string            // sorted stems of title fields, for typos
	words    map[string]bool     // words of title fields as written, to split what was typed as one
	peers    bool                // see Peers
}

// Peers says that the words of the lexicon are worth the same: a synonym that is
// rare in the documents does not count more than the word the query uses.
// Without it "creato" would mean "build" more than it means "creato".
func (ix *Index) Peers() *Index {
	ix.peers = true
	return ix
}

// New indexes docs, each one a list of fields.
func New(docs [][]Field, lexicon Lexicon) *Index {
	ix := &Index{n: len(docs), postings: make(map[string]map[int]*posting), lexicon: make(map[string][]string, len(lexicon)), names: make([][]string, len(docs)), asks: make([][][]string, len(docs)), words: make(map[string]bool)}
	for w, alts := range lexicon {
		key := Stem(strings.Join(Words(w), ""))
		for _, alt := range alts {
			for _, a := range Words(alt) {
				if s := Stem(a); !stopwords[a] && s != key && !slices.Contains(ix.lexicon[key], s) {
					ix.lexicon[key] = append(ix.lexicon[key], s)
				}
			}
		}
	}

	type prepared struct {
		stems []string
		f     Field
	}
	all := make([][]prepared, len(docs))
	var total, count [8]float64
	for i, fields := range docs {
		for j, f := range fields {
			stems := contentStems(f.Text)
			if f.Title {
				for _, w := range Words(f.Text) {
					ix.words[w] = true
				}
			}
			if f.Asks {
				for _, line := range strings.Split(f.Text, "\n") {
					if s := contentStems(line); len(s) > 0 {
						ix.asks[i] = append(ix.asks[i], s)
					}
				}
			}
			all[i] = append(all[i], prepared{stems, f})
			total[j%8] += float64(len(stems))
			count[j%8]++
		}
	}
	titles := make(map[string]bool)
	for i, fields := range all {
		for j, p := range fields {
			avg := total[j%8] / max(count[j%8], 1)
			if p.f.Name {
				ix.names[i] = p.stems
			}
			norm := 1 - b + b*float64(len(p.stems))/max(avg, 1)
			for _, s := range p.stems {
				docs := ix.postings[s]
				if docs == nil {
					docs = make(map[int]*posting)
					ix.postings[s] = docs
				}
				po := docs[i]
				if po == nil {
					po = &posting{}
					docs[i] = po
				}
				po.tf += p.f.Weight / norm
				if p.f.Title {
					po.title = true
					titles[s] = true
				}
			}
		}
	}
	for s := range titles {
		ix.titles = append(ix.titles, s)
	}
	sort.Strings(ix.titles)
	return ix
}

func (ix *Index) idf(stem string) float64 {
	df := float64(len(ix.postings[stem]))
	return math.Log(1 + (float64(ix.n)-df+0.5)/(df+0.5))
}

// nameShare is how much of the name of doc the query mentions.
func (ix *Index) nameShare(doc int, asked map[string]bool) float64 {
	var in, all float64
	for _, s := range ix.names[doc] {
		idf := ix.idf(s)
		all += idf
		if asked[s] {
			in += idf
		}
	}
	if all == 0 {
		return 0
	}
	return in / all
}

// askShare is how close the query is to the nearest way of asking for doc.
func (ix *Index) askShare(doc int, terms []term) float64 {
	best := 0.0
	for _, line := range ix.asks[doc] {
		var shared, all float64
		for _, s := range line {
			all += ix.idf(s)
		}
		for _, t := range terms {
			found := 0.0
			for _, alt := range t.alts {
				if slices.Contains(line, alt.stem) {
					found = max(found, ix.idf(alt.stem))
				}
			}
			if found == 0 {
				all += t.specific
			}
			shared += found
		}
		if all > 0 {
			best = max(best, min(1, shared/all))
		}
	}
	return best
}

func contentStems(text string) []string {
	var out []string
	for _, w := range Words(text) {
		if !stopwords[w] {
			out = append(out, Stem(w))
		}
	}
	return out
}

// term is a word of the query: what can stand for it and how specific it is.
type term struct {
	alts     []alternative
	specific float64
	about    map[int]bool    // the documents whose title fields have it
	said     map[int]float64 // the documents that have it anywhere
}

type alternative struct {
	stem string
	cut  float64
}

// alternatives lists the stems that stand for a query word.
func (ix *Index) alternatives(stem string) []alternative {
	out := []alternative{{stem, 1}}
	for _, s := range ix.lexicon[stem] {
		out = append(out, alternative{s, synonymCut})
	}
	if len(ix.postings[stem]) == 0 && len(out) == 1 && len(stem) >= 5 {
		for _, t := range ix.titles {
			if oneEdit(stem, t) {
				out = append(out, alternative{t, typoCut})
			}
		}
	}
	return out
}

// Search returns the best documents for query, best first.
func (ix *Index) Search(query string, limit int) []Hit {
	stems := ix.queryStems(query)
	if len(stems) == 0 {
		return nil
	}
	hits := make(map[int]*Hit)
	asked := make(map[string]bool)
	var weight float64
	var terms []term
	for _, stem := range stems {
		best := make(map[int]float64)
		about := make(map[int]bool)
		specific := 0.0
		alts := ix.alternatives(stem)
		most := math.Inf(1)
		if ix.peers && len(ix.postings[stem]) > 0 {
			most = ix.idf(stem)
		}
		for _, alt := range alts {
			asked[alt.stem] = true
			idf := min(ix.idf(alt.stem), most)
			if len(ix.postings[alt.stem]) > 0 {
				specific = max(specific, idf)
			}
			for doc, po := range ix.postings[alt.stem] {
				best[doc] = max(best[doc], alt.cut*idf*po.tf*(k1+1)/(po.tf+k1))
				if po.title {
					about[doc] = true
				}
			}
		}
		if specific == 0 || ix.peers && len(ix.postings[stem]) == 0 {
			specific = ix.idf("") // no document has this word: it is as specific as a word can be
		}
		weight += specific
		terms = append(terms, term{alts, specific, about, best})
		for doc, s := range best {
			h := hits[doc]
			if h == nil {
				h = &Hit{Doc: doc}
				hits[doc] = h
			}
			h.Score += s
			if about[doc] {
				h.Coverage += specific
				h.Matched++
			}
		}
	}
	out := make([]Hit, 0, len(hits))
	for _, h := range hits {
		h.Coverage /= weight
		h.Named = ix.nameShare(h.Doc, asked)
		h.Asked = ix.askShare(h.Doc, terms)
		for i, t := range terms {
			if !t.about[h.Doc] {
				h.Missing = append(h.Missing, Missing{Stem: stems[i], Said: t.said[h.Doc] > 0, Known: len(t.about) > 0})
			}
		}
		h.Score *= (0.5 + 0.5*h.Coverage) * (1 + nameBoost*h.Named) * (1 + askBoost*h.Asked)
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Doc < out[j].Doc
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Near reports whether two roots are the same word but for one letter: "tolg"
// and "togl" both come from togliere.
func Near(a, b string) bool { return a == b || min(len(a), len(b)) >= 4 && oneEdit(a, b) }

// oneEdit reports whether a and b differ by one insertion, deletion,
// substitution or swap of neighbours.
func oneEdit(a, b string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	if len(a) < len(b) {
		return a[i:] == b[i+1:]
	}
	if i == len(a) {
		return false
	}
	return a[i+1:] == b[i+1:] || (i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:])
}
