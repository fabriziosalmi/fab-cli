package knowledge

import (
	"encoding/json"
	"fmt"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"slices"
	"strings"
)

const (
	searchIndexSchema = "fab-search-v1"
	searchIndexFile   = "search-index.json"
	faqIndexFile      = "faq-index.json"

	cardsFile      = "commands.json"
	cardsChunkFile = "chunks/faq-commands.json"
	cardPrefix     = "cmd/" // fabgpt-faq names its command cards this way
)

// searchIndex is what the search needs from faq-index.json: the question each
// answer belongs to, its keywords, and the words that mean the same.
type searchIndex struct {
	Schema   string                     `json:"schema"`
	Entries  map[string]searchIndexItem `json:"entries"`
	Synonyms map[string][]string        `json:"synonyms,omitempty"`
}

type searchIndexItem struct {
	Question string   `json:"question"`
	Keywords []string `json:"keywords,omitempty"`
}

// addCards adds the command cards of fabgpt-faq to the files to sync: each one
// becomes an entry, with the command as its answer. fab shows it and never runs
// it. The questions of the cards go in the search index, so they need one.
func addCards(files map[string][]byte, raw []byte) error {
	if _, taken := files[cardsChunkFile]; taken {
		return fmt.Errorf("the source has its own %s, the name fab gives to %s", cardsChunkFile, cardsFile)
	}
	var src struct {
		Cards []struct {
			ID       string   `json:"id"`
			Question string   `json:"q"`
			Keywords []string `json:"keywords"`
			Command  string   `json:"cmd"`
			Note     string   `json:"note"`
		} `json:"cards"`
	}
	if err := json.Unmarshal(raw, &src); err != nil {
		return fmt.Errorf("invalid %s: %w", cardsFile, err)
	}
	if len(src.Cards) == 0 {
		return fmt.Errorf("invalid %s: no cards", cardsFile)
	}
	index, err := parseSearchIndex(files[searchIndexFile])
	if err != nil {
		return err
	}
	chunk := make(map[string][]string, len(src.Cards))
	for _, c := range src.Cards {
		if c.ID == "" || c.Command == "" {
			return fmt.Errorf("invalid %s: a card without an id or a command", cardsFile)
		}
		id := cardPrefix + c.ID
		chunk[id] = []string{strings.TrimSpace("```bash\n" + c.Command + "\n```\n\n" + c.Note)}
		index.Entries[id] = searchIndexItem{Question: c.Question, Keywords: c.Keywords}
	}
	if files[cardsChunkFile], err = json.Marshal(chunk); err != nil {
		return err
	}
	files[searchIndexFile], err = json.Marshal(index)
	return err
}

// buildSearchIndex reduces faq-index.json, which also carries what a browser
// needs, to a searchIndex.
func buildSearchIndex(raw []byte) ([]byte, error) {
	var src struct {
		Lexicon struct {
			EnToIt   map[string]string   `json:"en_to_it"`
			Synonyms map[string][]string `json:"synonyms"`
		} `json:"lexicon"`
		Entries []struct {
			ID       string   `json:"id"`
			Question string   `json:"question"`
			Keywords []string `json:"keywords"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(raw, &src); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", faqIndexFile, err)
	}
	if len(src.Entries) == 0 {
		return nil, fmt.Errorf("invalid %s: no entries", faqIndexFile)
	}
	out := searchIndex{
		Schema:   searchIndexSchema,
		Entries:  make(map[string]searchIndexItem, len(src.Entries)),
		Synonyms: make(map[string][]string),
	}
	for _, e := range src.Entries {
		out.Entries[e.ID] = searchIndexItem{Question: e.Question, Keywords: e.Keywords}
	}
	for w, alts := range src.Lexicon.Synonyms {
		out.Synonyms[w] = append(out.Synonyms[w], alts...)
	}
	for en, it := range src.Lexicon.EnToIt {
		if en != it && !slices.Contains(out.Synonyms[en], it) {
			out.Synonyms[en] = append(out.Synonyms[en], it)
		}
	}
	return json.Marshal(out)
}

func parseSearchIndex(raw []byte) (*searchIndex, error) {
	var ix searchIndex
	if err := json.Unmarshal(raw, &ix); err != nil {
		return nil, fmt.Errorf("parse %s: %w", searchIndexFile, err)
	}
	if ix.Schema != searchIndexSchema {
		return nil, fmt.Errorf("%s: unexpected schema %q", searchIndexFile, ix.Schema)
	}
	output.CleanAll(&ix)
	return &ix, nil
}
