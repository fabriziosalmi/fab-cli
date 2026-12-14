package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/search"
)

type Snippet struct {
	Language string `json:"language"`
	Code     string `json:"code"`
}

type Entry struct {
	Slug     string    `json:"slug"`
	Question string    `json:"question,omitempty"`
	Category string    `json:"category"`
	Answers  []string  `json:"answers"`
	Snippets []Snippet `json:"snippets,omitempty"`

	keywords []string
}

type Match struct {
	Entry
	Score int `json:"score"`
	// Coverage is how much of the question the entry is about (0 to 1).
	// Confident is false when the entry is a candidate and not an answer.
	Coverage  float64 `json:"coverage"`
	Confident bool    `json:"confident"`
	// Named is how much of the name of the entry the question mentions.
	Named float64 `json:"-"`
	// Asked is how close the question is to one the entry is known to answer.
	Asked float64 `json:"-"`

	matched int              // words of the question that the entry is about
	missing []search.Missing // and the ones it is not
}

type Store struct {
	Entries []Entry

	synonyms map[string][]string
	once     sync.Once
	index    *search.Index
}

// notSynced is the message of a knowledge base that was never synced. It matches
// fs.ErrNotExist, so callers can tell it from one that is there but broken.
type notSynced string

func (e notSynced) Error() string        { return string(e) }
func (e notSynced) Is(target error) bool { return target == fs.ErrNotExist }

// LoadStore reads all synced chunks/faq-*.json files from knowledgeDir offline.
func LoadStore(knowledgeDir string) (*Store, error) {
	root, err := os.OpenRoot(knowledgeDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notSynced(fmt.Sprintf("offline knowledge snapshot not found at %s (run 'fab --online airlock', or 'fab airlock --source <fabgpt-faq-dir>')", knowledgeDir))
		}
		return nil, err
	}
	defer root.Close()

	dirEntries, err := fs.ReadDir(root.FS(), "chunks")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, notSynced(fmt.Sprintf("offline knowledge snapshot not found in %s (run 'fab --online airlock', or 'fab airlock --source <fabgpt-faq-dir>')", knowledgeDir))
	}
	if err != nil {
		return nil, fmt.Errorf("read chunks in %s: %w", knowledgeDir, err)
	}

	manifest, err := LoadManifest(knowledgeDir)
	if err != nil {
		return nil, fmt.Errorf("read airlock manifest: %w", err)
	}

	store := &Store{}
	var questions map[string]searchIndexItem
	if manifest.Files[searchIndexFile] != "" {
		raw, err := root.ReadFile(searchIndexFile)
		if err != nil {
			return nil, err
		}
		if err := CheckDigest(manifest.Files, searchIndexFile, raw); err != nil {
			return nil, err
		}
		ix, err := parseSearchIndex(raw)
		if err != nil {
			return nil, err
		}
		questions, store.synonyms = ix.Entries, ix.Synonyms
	}
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		cat := strings.TrimSuffix(strings.TrimPrefix(de.Name(), "faq-"), ".json")
		rel := filepath.ToSlash(filepath.Join("chunks", de.Name()))
		raw, err := root.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		if len(manifest.Files) > 0 {
			if err := CheckDigest(manifest.Files, rel, raw); err != nil {
				return nil, err
			}
		}
		var chunk map[string][]string
		if err := json.Unmarshal(raw, &chunk); err != nil {
			return nil, fmt.Errorf("parse %s: %w", rel, err)
		}
		output.CleanAll(&chunk)
		for slug, answers := range chunk {
			var snippets []Snippet
			for _, a := range answers {
				snippets = append(snippets, ExtractSnippets(a)...)
			}
			store.Entries = append(store.Entries, Entry{
				Slug:     slug,
				Question: questions[slug].Question,
				Category: cat,
				Answers:  answers,
				Snippets: snippets,
				keywords: questions[slug].Keywords,
			})
		}
	}

	sort.Slice(store.Entries, func(i, j int) bool {
		return store.Entries[i].Slug < store.Entries[j].Slug
	})
	return store, nil
}

// Search ranks the entries against a question in Italian or English.
func (s *Store) Search(query string, codeOnly bool, limit int) []Match {
	if limit <= 0 {
		limit = 5
	}
	s.once.Do(func() {
		docs := make([][]search.Field, len(s.Entries))
		for i, e := range s.Entries {
			docs[i] = []search.Field{
				{Text: e.Question, Weight: 3, Title: true, Asks: true},
				{Text: strings.Join(e.keywords, "\n"), Weight: 3, Title: true, Asks: true},
				{Text: strings.TrimPrefix(e.Slug, cardPrefix), Weight: 1.5, Title: true, Name: true},
				{Text: strings.Join(e.Answers, "\n"), Weight: 1},
			}
		}
		s.index = search.New(docs, s.synonyms)
	})
	slug := strings.ToLower(strings.TrimSpace(query))
	var matches []Match
	for _, h := range s.index.Search(query, 0) {
		e := s.Entries[h.Doc]
		if codeOnly && len(e.Snippets) == 0 {
			continue
		}
		m := Match{Entry: e, Score: int(h.Score * 10), Coverage: h.Coverage, Named: h.Named, Asked: h.Asked, matched: h.Matched, missing: h.Missing}
		m.Confident = confident(query, m)
		if strings.ToLower(e.Slug) == slug {
			m.Coverage, m.Confident = 1, true
			matches = append([]Match{m}, matches...)
			continue
		}
		matches = append(matches, m)
	}
	if search.ReportsTrouble(query) {
		troubleFirst(query, matches)
	}
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}

// troubleFirst gives the first place to an entry about something that does not
// work, if it is about as much of the question as the one that has it. A
// command that does something ("Come riavvio un container?") gives it up, because
// who says that a container keeps restarting does not want to restart it. When
// the question has no other subject, all the entries about trouble come first.
func troubleFirst(query string, matches []Match) {
	if len(matches) == 0 {
		return
	}
	top := matches[0].Coverage
	about := func(m Match) bool { return m.Coverage >= top && describesTrouble(m.Entry) }
	if vagueTrouble(query, matches[0]) {
		slices.SortStableFunc(matches, func(a, b Match) int {
			switch aa, ab := about(a), about(b); {
			case aa == ab:
				return 0
			case aa:
				return -1
			default:
				return 1
			}
		})
		return
	}
	if !strings.HasPrefix(matches[0].Slug, cardPrefix) || describesTrouble(matches[0].Entry) {
		return
	}
	if i := slices.IndexFunc(matches[:min(len(matches), 10)], about); i > 0 {
		m := matches[i]
		copy(matches[1:i+1], matches[:i])
		matches[0] = m
	}
}

// ExtractSnippets extracts fenced markdown code blocks from an answer.
func ExtractSnippets(md string) []Snippet {
	var out []Snippet
	lines := strings.Split(md, "\n")
	inFence := false
	lang := ""
	var buf []string

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				inFence = true
				lang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				buf = nil
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			out = append(out, Snippet{
				Language: lang,
				Code:     strings.Join(buf, "\n"),
			})
			inFence = false
			lang = ""
			buf = nil
			continue
		}
		buf = append(buf, line)
	}
	return out
}

type PortInfo struct {
	Port        int    `json:"port"`
	Proto       string `json:"proto"`
	Service     string `json:"service"`
	Description string `json:"description"`
}

var knownPorts = []PortInfo{
	{22, "TCP", "SSH", "Secure Shell remote administration"},
	{53, "TCP/UDP", "DNS", "Domain Name System (Unbound, PowerDNS, BIND)"},
	{80, "TCP", "HTTP", "Cleartext HTTP / ACME HTTP-01 challenge"},
	{123, "UDP", "NTP", "Network Time Protocol (critical for TLS/TOTP)"},
	{443, "TCP/UDP", "HTTPS", "HTTP over TLS / QUIC (HTTP/3)"},
	{465, "TCP", "SMTPS", "Implicit TLS mail submission"},
	{587, "TCP", "Submission", "Authenticated SMTP mail submission (STARTTLS)"},
	{853, "TCP", "DoT", "DNS over TLS"},
	{2019, "TCP", "Caddy Admin", "Local admin API (keep loopback-only)"},
	{3000, "TCP", "Grafana", "Observability dashboards"},
	{5335, "TCP/UDP", "Unbound", "Local recursive DNS resolver behind Pi-hole/AdGuard"},
	{5432, "TCP", "PostgreSQL", "SQL database, also TimescaleDB"},
	{6379, "TCP", "Redis", "In-memory data store, also Valkey"},
	{8006, "TCP", "Proxmox VE", "Web UI and REST API (HTTPS)"},
	{8007, "TCP", "Proxmox PBS", "Proxmox Backup Server web UI and API (HTTPS)"},
	{8443, "TCP", "HTTPS Alt", "Alternate HTTPS / control plane API"},
	{9000, "TCP", "MinIO", "S3-compatible object storage API"},
	{9090, "TCP", "Prometheus", "Metrics server"},
	{51820, "UDP", "WireGuard", "VPN tunnel"},
}

// LookupPort finds port entries by exact port number or service substring.
func LookupPort(query string) []PortInfo {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return knownPorts
	}
	if num, err := strconv.Atoi(q); err == nil {
		var out []PortInfo
		for _, p := range knownPorts {
			if p.Port == num {
				out = append(out, p)
			}
		}
		return out
	}
	var out []PortInfo
	for _, p := range knownPorts {
		if strings.Contains(strings.ToLower(p.Service), q) || strings.Contains(strings.ToLower(p.Description), q) {
			out = append(out, p)
		}
	}
	return out
}
