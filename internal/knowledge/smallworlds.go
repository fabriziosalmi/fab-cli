package knowledge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/search"
)

type SmallWorldsEntry struct {
	ID            string   `json:"id"`
	Slug          string   `json:"slug"`
	YearDisplay   string   `json:"year_display"`
	Era           string   `json:"era"`
	Category      string   `json:"category"`
	Discipline    string   `json:"discipline"`
	Concept       string   `json:"concept"`
	Question      string   `json:"question"`
	Answer        string   `json:"answer"`
	Prerequisites []string `json:"prerequisites,omitempty"`
	Level         int      `json:"level"`
	Tags          []string `json:"tags,omitempty"`
}

type SmallWorldsMatch struct {
	SmallWorldsEntry
	Score int `json:"score"`
	// These mean the same as in Match.
	Coverage  float64 `json:"coverage"`
	Confident bool    `json:"confident"`
	Named     float64 `json:"-"`
}

type SmallWorldsStore struct {
	Entries []SmallWorldsEntry

	once  sync.Once
	index *search.Index
}

func DefaultSmallWorldsDir() string {
	return filepath.Join(DefaultDir(), "small-worlds")
}

// SyncSmallWorldsFromLocal copies metadata.json and data/full/all_definitions.jsonl
// from a local small-worlds checkout into targetDir, verifying dataset_sha256
// fail-closed before writing.
func SyncSmallWorldsFromLocal(sourceDir, targetDir string) (*SyncReport, error) {
	srcRoot, err := os.OpenRoot(sourceDir)
	if err != nil {
		return nil, fmt.Errorf("open small-worlds source %s: %w", sourceDir, err)
	}
	defer srcRoot.Close()

	metaBytes, err := srcRoot.ReadFile("metadata.json")
	if err != nil {
		return nil, fmt.Errorf("read metadata.json: %w", err)
	}
	var meta struct {
		Version          string `json:"version"`
		DatasetSHA256    string `json:"dataset_sha256"`
		TotalDefinitions int    `json:"total_definitions"`
	}
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return nil, fmt.Errorf("parse metadata.json: %w", err)
	}
	if strings.TrimSpace(meta.DatasetSHA256) == "" {
		return nil, errors.New("metadata.json missing dataset_sha256")
	}

	jsonlBytes, err := srcRoot.ReadFile("data/full/all_definitions.jsonl")
	if err != nil {
		return nil, fmt.Errorf("read data/full/all_definitions.jsonl: %w", err)
	}
	parsedCount, err := validateSmallWorldsJSONL(jsonlBytes)
	if err != nil {
		return nil, err
	}
	if meta.TotalDefinitions > 0 && parsedCount != meta.TotalDefinitions {
		return nil, fmt.Errorf("small-worlds count mismatch: metadata=%d actual=%d", meta.TotalDefinitions, parsedCount)
	}

	files := map[string][]byte{
		"metadata.json":         metaBytes,
		"all_definitions.jsonl": jsonlBytes,
	}
	rep, err := writeSyncedFiles("local:"+sourceDir, targetDir, "v"+meta.Version, files)
	if err != nil {
		return nil, err
	}
	return rep, nil
}

func validateSmallWorldsJSONL(raw []byte) (int, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	count := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e SmallWorldsEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return 0, fmt.Errorf("corrupt small-worlds jsonl line %d: %w", count+1, err)
		}
		if e.ID == "" || e.Slug == "" || e.Answer == "" {
			return 0, fmt.Errorf("incomplete small-worlds record at line %d", count+1)
		}
		count++
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	return count, nil
}

// LoadSmallWorlds reads all_definitions.jsonl offline using *os.Root confinement.
func LoadSmallWorlds(dir string) (*SmallWorldsStore, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notSynced(fmt.Sprintf("offline small-worlds KB not found at %s (clone https://github.com/fabriziosalmi/small-worlds and run 'fab airlock --small-worlds <dir>')", dir))
		}
		return nil, err
	}
	defer root.Close()

	raw, err := root.ReadFile("all_definitions.jsonl")
	if err != nil {
		return nil, fmt.Errorf("read all_definitions.jsonl: %w", err)
	}
	manifest, err := LoadManifest(dir)
	if err != nil {
		return nil, fmt.Errorf("read small-worlds manifest: %w", err)
	}
	if err := CheckDigest(manifest.Files, "all_definitions.jsonl", raw); err != nil {
		return nil, err
	}

	store := &SmallWorldsStore{}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e SmallWorldsEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("parse small-worlds jsonl: %w", err)
		}
		output.CleanAll(&e)
		store.Entries = append(store.Entries, e)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return store, nil
}

// Search ranks the concepts against a question; an exact ID, slug or concept
// name always comes first.
func (s *SmallWorldsStore) Search(query, category string, limit int) []SmallWorldsMatch {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	if limit <= 0 {
		limit = 3
	}
	s.once.Do(func() {
		docs := make([][]search.Field, len(s.Entries))
		for i, e := range s.Entries {
			docs[i] = []search.Field{
				{Text: e.Concept, Weight: 4, Title: true, Name: true},
				{Text: e.Slug + " " + strings.Join(e.Tags, " "), Weight: 1.5, Title: true},
				{Text: e.Question, Weight: 1.5, Title: true},
				{Text: e.Answer, Weight: 1},
			}
		}
		s.index = search.New(docs, nil)
	})
	inCategory := func(e SmallWorldsEntry) bool {
		c := strings.TrimSpace(category)
		return c == "" || strings.EqualFold(e.Category, c)
	}
	exact := func(e SmallWorldsEntry) bool {
		return strings.EqualFold(e.ID, q) || strings.EqualFold(e.Slug, q) || strings.EqualFold(e.Concept, q)
	}

	var matches []SmallWorldsMatch
	for _, e := range s.Entries {
		if exact(e) && inCategory(e) {
			matches = append(matches, SmallWorldsMatch{SmallWorldsEntry: e, Score: 1000, Coverage: 1, Confident: true, Named: 1})
		}
	}
	for _, h := range s.index.Search(query, 0) {
		if len(matches) >= limit {
			break
		}
		e := s.Entries[h.Doc]
		if exact(e) || !inCategory(e) {
			continue
		}
		matches = append(matches, SmallWorldsMatch{SmallWorldsEntry: e, Score: int(h.Score * 10), Coverage: h.Coverage, Confident: h.Coverage >= MinCoverage, Named: h.Named})
	}
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}
