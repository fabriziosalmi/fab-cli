package datapack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/names"
	"github.com/fabriziosalmi/fab-cli/internal/output"
)

const (
	SchemaVersion  = "fab-datapack-v1"
	ManifestSchema = "fab-datapack-manifest-v1"
)

// Pack is a declarative, Airlock-syncable structured offline dataset (schema: fab-datapack-v1).
type Pack struct {
	Schema      string           `json:"schema"`
	Namespace   string           `json:"namespace"`
	Title       string           `json:"title"`
	Version     string           `json:"version"`
	UpdatedAt   string           `json:"updated_at"`
	TTLDays     int              `json:"ttl_days,omitempty"`
	Source      string           `json:"source,omitempty"`
	Facets      []string         `json:"facets,omitempty"`
	DefaultSort string           `json:"default_sort,omitempty"`
	Columns     []string         `json:"columns"`
	Rows        []map[string]any `json:"rows"`
	Origin      string           `json:"origin,omitempty"` // airlock, local
}

type airlockManifest struct {
	Schema     string            `json:"schema"`
	SyncedAt   string            `json:"synced_at"`
	Source     string            `json:"source"`
	Files      map[string]string `json:"files"`
	TotalPacks int               `json:"total_packs"`
}

// Store holds all merged datapacks keyed by lowercase namespace.
type Store struct {
	Packs map[string]*Pack
}

// QueryOptions controls deterministic offline filtering and sorting over a Pack.
type QueryOptions struct {
	Tokens []string
	Where  map[string]string
	Min    map[string]float64
	Max    map[string]float64
	SortBy string
	Desc   bool
	Limit  int
}

// QueryResult is the structured payload returned for CLI and JSON/MCP consumers.
type QueryResult struct {
	Namespace string            `json:"namespace"`
	Title     string            `json:"title"`
	UpdatedAt string            `json:"updated_at"`
	Origin    string            `json:"origin"`
	Source    string            `json:"source,omitempty"`
	Stale     bool              `json:"stale"`
	AgeDays   int               `json:"age_days"`
	Filters   map[string]string `json:"filters,omitempty"`
	Columns   []string          `json:"columns"`
	Total     int               `json:"total"`
	Rows      []map[string]any  `json:"rows"`
}

// DefaultAirlockDir returns ~/.local/share/fab/knowledge/datapacks.
func DefaultAirlockDir() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "fab", "knowledge", "datapacks")
}

// ParseAndValidate parses and strictly validates a fab-datapack-v1 JSON payload.
func ParseAndValidate(data []byte) (*Pack, error) {
	var p Pack
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("invalid datapack JSON: %w", err)
	}
	output.CleanAll(&p)
	if p.Schema != SchemaVersion {
		return nil, fmt.Errorf("unsupported datapack schema %q (expected %q)", p.Schema, SchemaVersion)
	}
	p.Namespace = strings.ToLower(strings.TrimSpace(p.Namespace))
	if strings.Contains(p.Namespace, ".") {
		return nil, fmt.Errorf("invalid datapack namespace %q", p.Namespace)
	}
	if err := names.Check("datapack namespace", p.Namespace); err != nil {
		return nil, err
	}
	if len(p.Columns) == 0 {
		return nil, fmt.Errorf("datapack %q must declare at least one column", p.Namespace)
	}
	if len(p.Rows) == 0 {
		return nil, fmt.Errorf("datapack %q must contain at least one row", p.Namespace)
	}
	return &p, nil
}

// Load merges the datapack layers: Airlock packs, then local config overrides.
// fab embeds no dataset: facts that expire, like prices, need a source and a date.
func Load(configDir, airlockDir string) (*Store, error) {
	st := &Store{Packs: make(map[string]*Pack)}

	// 1. Airlock synced packs (~/.local/share/fab/knowledge/datapacks), checked against their SHA256.
	if airlockDir != "" {
		if err := st.mergeDir(airlockDir, "airlock", true); err != nil {
			return nil, err
		}
	}

	// 2. Local user packs (~/.config/fab/datapacks).
	if configDir != "" {
		localDir := filepath.Join(configDir, "datapacks")
		if err := st.mergeDir(localDir, "local", false); err != nil {
			return nil, err
		}
	}

	return st, nil
}

func (s *Store) mergeDir(dir, origin string, verifyManifest bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open datapacks dir %s: %w", dir, err)
	}
	defer root.Close()

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read datapacks dir %s: %w", dir, err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "manifest.json" {
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil
	}

	var manifest airlockManifest
	if verifyManifest { // without the digests nobody knows whether the packs were changed
		mb, err := root.ReadFile("manifest.json")
		if err != nil {
			return fmt.Errorf("read datapacks manifest (sync again with 'fab airlock --datapacks <dir>'): %w", err)
		}
		if err := json.Unmarshal(mb, &manifest); err != nil {
			return fmt.Errorf("parse datapacks manifest.json: %w", err)
		}
	}

	for _, name := range files {
		data, err := root.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read datapack %s: %w", name, err)
		}
		if verifyManifest {
			if err := knowledge.CheckDigest(manifest.Files, name, data); err != nil {
				return fmt.Errorf("datapack: %w", err)
			}
		}
		p, err := ParseAndValidate(data)
		if err != nil {
			return fmt.Errorf("validate datapack %s: %w", name, err)
		}
		p.Origin = origin
		s.Packs[p.Namespace] = p
	}
	return nil
}

// Namespaces returns all loaded datapack namespaces sorted alphabetically.
func (s *Store) Namespaces() []string {
	out := make([]string, 0, len(s.Packs))
	for ns := range s.Packs {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}

// Lookup returns the Pack for a given namespace (case-insensitive).
func (s *Store) Lookup(ns string) (*Pack, bool) {
	p, ok := s.Packs[strings.ToLower(strings.TrimSpace(ns))]
	return p, ok
}

// Query filters and sorts rows deterministically against the pack's facets and columns.
func (p *Pack) Query(opts QueryOptions, now time.Time) *QueryResult {
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// Build value -> facet column index so positional tokens like "vps", "eu", "contabo" bind automatically.
	facetIndex := make(map[string]string)
	for _, f := range p.Facets {
		for _, row := range p.Rows {
			if v, ok := row[f]; ok {
				sv := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
				if sv != "" {
					if _, exists := facetIndex[sv]; !exists {
						facetIndex[sv] = f
					}
				}
			}
		}
	}

	activeFilters := make(map[string]string)
	for k, v := range opts.Where {
		activeFilters[strings.ToLower(strings.TrimSpace(k))] = strings.ToLower(strings.TrimSpace(v))
	}
	var freeTokens []string
	for _, tok := range opts.Tokens {
		t := strings.ToLower(strings.TrimSpace(tok))
		if t == "" {
			continue
		}
		if col, ok := facetIndex[t]; ok {
			activeFilters[col] = t
		} else {
			freeTokens = append(freeTokens, t)
		}
	}

	matched := make([]map[string]any, 0, len(p.Rows))
	for _, row := range p.Rows {
		if !rowMatches(row, activeFilters, freeTokens, opts.Min, opts.Max) {
			continue
		}
		matched = append(matched, row)
	}

	sortCol := strings.TrimSpace(opts.SortBy)
	if sortCol == "" {
		sortCol = p.DefaultSort
	}
	if sortCol != "" {
		sort.SliceStable(matched, func(i, j int) bool {
			less := compareValues(matched[i][sortCol], matched[j][sortCol])
			if opts.Desc {
				return !less && !equalValues(matched[i][sortCol], matched[j][sortCol])
			}
			return less
		})
	}

	total := len(matched)
	if opts.Limit > 0 && len(matched) > opts.Limit {
		matched = matched[:opts.Limit]
	}

	ageDays, stale := computeStaleness(p.UpdatedAt, p.TTLDays, now)
	return &QueryResult{
		Namespace: p.Namespace,
		Title:     p.Title,
		UpdatedAt: p.UpdatedAt,
		Origin:    p.Origin,
		Source:    p.Source,
		Stale:     stale,
		AgeDays:   ageDays,
		Filters:   activeFilters,
		Columns:   p.Columns,
		Total:     total,
		Rows:      matched,
	}
}

func rowMatches(row map[string]any, where map[string]string, freeTokens []string, minMap, maxMap map[string]float64) bool {
	for col, want := range where {
		got, ok := row[col]
		if !ok {
			return false
		}
		if !strings.EqualFold(strings.TrimSpace(fmt.Sprint(got)), want) {
			return false
		}
	}
	for col, minVal := range minMap {
		num, ok := toFloat(row[col])
		if !ok || num < minVal {
			return false
		}
	}
	for col, maxVal := range maxMap {
		num, ok := toFloat(row[col])
		if !ok || num > maxVal {
			return false
		}
	}
	if len(freeTokens) > 0 {
		var sb strings.Builder
		for _, v := range row {
			sb.WriteString(strings.ToLower(fmt.Sprint(v)))
			sb.WriteByte(' ')
		}
		hay := sb.String()
		for _, tok := range freeTokens {
			if !strings.Contains(hay, tok) {
				return false
			}
		}
	}
	return true
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func compareValues(a, b any) bool {
	fa, okA := toFloat(a)
	fb, okB := toFloat(b)
	if okA && okB {
		return fa < fb
	}
	return strings.ToLower(fmt.Sprint(a)) < strings.ToLower(fmt.Sprint(b))
}

func equalValues(a, b any) bool {
	fa, okA := toFloat(a)
	fb, okB := toFloat(b)
	if okA && okB {
		return fa == fb
	}
	return strings.EqualFold(fmt.Sprint(a), fmt.Sprint(b))
}

func computeStaleness(updatedAt string, ttlDays int, now time.Time) (int, bool) {
	s := strings.TrimSpace(updatedAt)
	if s == "" {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t, err = time.Parse("2006-01-02", s)
		if err != nil {
			return 0, false
		}
	}
	age := int(now.Sub(t).Hours() / 24)
	if age < 0 {
		age = 0
	}
	if ttlDays > 0 && age > ttlDays {
		return age, true
	}
	return age, false
}

// SyncFromLocal validates every fab-datapack-v1 JSON pack in srcDir (fail-closed)
// and syncs them into targetDir with a SHA256 manifest.
func SyncFromLocal(srcDir, targetDir string) (*knowledge.SyncReport, error) {
	root, err := os.OpenRoot(srcDir)
	if err != nil {
		return nil, fmt.Errorf("open datapacks source dir: %w", err)
	}
	defer root.Close()

	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return nil, fmt.Errorf("read datapacks source dir: %w", err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "manifest.json" {
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("no fab-datapack-v1 *.json files found in %s", srcDir)
	}

	payloads := make(map[string][]byte, len(files))
	digests := make(map[string]string, len(files))
	for _, name := range files {
		data, err := root.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		if _, err := ParseAndValidate(data); err != nil {
			return nil, fmt.Errorf("validate datapack %s: %w", name, err)
		}
		sum := sha256.Sum256(data)
		payloads[name] = data
		digests[name] = hex.EncodeToString(sum[:])
	}

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return nil, fmt.Errorf("create target datapacks dir: %w", err)
	}

	rep := &knowledge.SyncReport{
		Source:       srcDir,
		TargetDir:    targetDir,
		SnapshotDate: time.Now().UTC().Format("2006-01-02"),
		TotalFiles:   len(files),
		Trust:        knowledge.TrustLocal,
	}
	for _, name := range files {
		dst := filepath.Join(targetDir, name)
		prev, readErr := os.ReadFile(dst)
		switch {
		case readErr != nil:
			rep.Added = append(rep.Added, name)
		case string(prev) == string(payloads[name]):
			rep.Unchanged = append(rep.Unchanged, name)
			continue
		default:
			rep.Updated = append(rep.Updated, name)
		}
		if err := os.WriteFile(dst, payloads[name], 0o600); err != nil {
			return nil, fmt.Errorf("write %s: %w", dst, err)
		}
	}

	// Packs that the source no longer has must not outlive their digest.
	if old, err := os.ReadDir(targetDir); err == nil {
		for _, e := range old {
			if _, kept := digests[e.Name()]; kept || e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "manifest.json" {
				continue
			}
			if err := os.Remove(filepath.Join(targetDir, e.Name())); err != nil {
				return nil, fmt.Errorf("remove stale pack %s: %w", e.Name(), err)
			}
			rep.Removed = append(rep.Removed, e.Name())
		}
	}

	m := airlockManifest{
		Schema:     ManifestSchema,
		SyncedAt:   time.Now().UTC().Format(time.RFC3339),
		Source:     srcDir,
		Files:      digests,
		TotalPacks: len(files),
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	mb = append(mb, '\n')
	if err := os.WriteFile(filepath.Join(targetDir, "manifest.json"), mb, 0o600); err != nil {
		return nil, err
	}
	return rep, nil
}
