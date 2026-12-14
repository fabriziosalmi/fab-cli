package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
)

const (
	ManifestSchema = "fab-knowledge-v1"
	SnapshotSchema = "fabgpt-airlock-v1"
	DefaultBaseURL = "https://chat.fabriziosalmi.com"
)

var DefaultChunkFiles = []string{
	"chunks/faq-ai.json",
	"chunks/faq-cloudflare.json",
	"chunks/faq-creative.json",
	"chunks/faq-meta.json",
	"chunks/faq-proxmox.json",
	"chunks/faq-security.json",
	"chunks/faq-tools.json",
}

type Manifest struct {
	Schema       string            `json:"schema"`
	SyncedAt     string            `json:"synced_at"`
	Source       string            `json:"source"`
	SnapshotDate string            `json:"snapshot_date,omitempty"`
	Files        map[string]string `json:"files"` // relpath -> sha256
}

type SyncReport struct {
	Source       string   `json:"source"`
	TargetDir    string   `json:"target_dir"`
	SnapshotDate string   `json:"snapshot_date,omitempty"`
	Added        []string `json:"added,omitempty"`
	Updated      []string `json:"updated,omitempty"`
	Unchanged    []string `json:"unchanged,omitempty"`
	TotalFiles   int      `json:"total_files"`
	Removed      []string `json:"removed,omitempty"`
	Skipped      []string `json:"skipped,omitempty"`
	Trust        string   `json:"trust,omitempty"`
}

// What a recorded digest proves. fab computes digests while syncing: they detect
// later changes on disk, they do not prove who published the content.
const (
	TrustLocal = "local directory you chose; digests recorded now detect later changes"
	TrustTLS   = "unsigned: origin vouched for by TLS only; digests recorded now detect later changes"
)

func DefaultDir() string {
	return filepath.Join(installer.DefaultDataDir(), "knowledge")
}

func LoadManifest(targetDir string) (*Manifest, error) {
	m := &Manifest{Schema: ManifestSchema, Files: make(map[string]string)}
	root, err := os.OpenRoot(targetDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return m, nil
		}
		return nil, err
	}
	defer root.Close()

	data, err := root.ReadFile("manifest.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return m, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, err
	}
	if m.Files == nil {
		m.Files = make(map[string]string)
	}
	return m, nil
}

// SyncFromLocal copies airlock/snapshot-v1.json and chunks/faq-*.json from a
// local fabgpt-faq checkout into targetDir, computing SHA256 digests and diff.
func SyncFromLocal(sourceDir, targetDir string) (*SyncReport, error) {
	srcRoot, err := os.OpenRoot(sourceDir)
	if err != nil {
		return nil, fmt.Errorf("open source %s: %w", sourceDir, err)
	}
	defer srcRoot.Close()

	files := make(map[string][]byte)

	snapBytes, err := srcRoot.ReadFile("airlock/snapshot-v1.json")
	if err != nil {
		return nil, fmt.Errorf("read airlock/snapshot-v1.json: %w", err)
	}
	snapDate, err := validateSnapshot(snapBytes)
	if err != nil {
		return nil, err
	}
	files["airlock/snapshot-v1.json"] = snapBytes

	entries, err := fs.ReadDir(srcRoot.FS(), "chunks")
	if err != nil {
		return nil, fmt.Errorf("read chunks dir: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rel := filepath.ToSlash(filepath.Join("chunks", e.Name()))
		b, err := srcRoot.ReadFile(rel)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", rel, err)
		}
		if err := validateChunkJSON(rel, b); err != nil {
			return nil, err
		}
		files[rel] = b
	}
	if len(files) < 2 {
		return nil, errors.New("no faq chunk json files found in source chunks/")
	}

	// Optional: also sync tools.js bundle if present so fab's chat bridge stays 1:1 with fabgpt-faq.
	if tb, err := srcRoot.ReadFile("tools.js"); err == nil && isValidToolsBundle(tb) {
		files["tools.js"] = tb
	}

	// Questions, keywords and synonyms. Without them the search still works, on the answers only.
	fb, err := srcRoot.ReadFile(faqIndexFile)
	switch {
	case err == nil:
		if files[searchIndexFile], err = buildSearchIndex(fb); err != nil {
			return nil, err
		}
		cards, err := srcRoot.ReadFile(cardsFile)
		if err == nil {
			err = addCards(files, cards)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("read %s: %w", faqIndexFile, err)
	}

	rep, err := writeSyncedFiles("local:"+sourceDir, targetDir, snapDate, files)
	if err != nil {
		return nil, err
	}
	rep.Trust = TrustLocal
	return rep, nil
}

// SyncFromRemote performs a 1-shot controlled HTTP sync from a static fabgpt-faq
// host (e.g., https://chat.fabriziosalmi.com).
func SyncFromRemote(ctx context.Context, baseURL, targetDir string, client *http.Client) (*SyncReport, error) {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	client = installer.SecureClient(client, 30*time.Second)

	files := make(map[string][]byte)

	snapBytes, err := httpGetBytes(ctx, client, baseURL+"/airlock/snapshot-v1.json")
	if err != nil {
		return nil, fmt.Errorf("fetch airlock/snapshot-v1.json: %w", err)
	}
	snapDate, err := validateSnapshot(snapBytes)
	if err != nil {
		return nil, err
	}
	files["airlock/snapshot-v1.json"] = snapBytes

	type chunkFetch struct {
		rel  string
		data []byte
		err  error
	}
	fetched := make([]chunkFetch, len(DefaultChunkFiles))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, rel := range DefaultChunkFiles {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, r string) {
			defer wg.Done()
			defer func() { <-sem }()
			b, fetchErr := httpGetBytes(ctx, client, baseURL+"/"+r)
			if fetchErr != nil {
				fetched[idx] = chunkFetch{rel: r, err: fmt.Errorf("fetch %s: %w", r, fetchErr)}
				return
			}
			if valErr := validateChunkJSON(r, b); valErr != nil {
				fetched[idx] = chunkFetch{rel: r, err: valErr}
				return
			}
			fetched[idx] = chunkFetch{rel: r, data: b}
		}(i, rel)
	}
	wg.Wait()

	for _, f := range fetched {
		if f.err != nil {
			return nil, f.err
		}
		files[f.rel] = f.data
	}

	var skipped []string
	if fb, err := httpGetBytes(ctx, client, baseURL+"/"+faqIndexFile); err != nil {
		skipped = append(skipped, fmt.Sprintf("%s (%v): the search covers the answers but not their questions and keywords", faqIndexFile, err))
	} else if files[searchIndexFile], err = buildSearchIndex(fb); err != nil {
		return nil, err
	} else if cards, err := httpGetBytes(ctx, client, baseURL+"/"+cardsFile); err != nil {
		skipped = append(skipped, fmt.Sprintf("%s (%v): no command cards", cardsFile, err))
	} else if err := addCards(files, cards); err != nil {
		return nil, err
	}

	// tools.js is code. The host publishes no signature for it, so a remote sync
	// brings data only: the bundle comes from a local checkout (--source), and one
	// synced that way earlier stays if it still matches its digest.
	toolsNote := "tools.js (executable code without a signature: use --source <fabgpt-faq-dir>)"
	if prev, err := LoadManifest(targetDir); err == nil && prev.Files["tools.js"] != "" {
		if b, err := os.ReadFile(filepath.Join(targetDir, "tools.js")); err == nil && CheckDigest(prev.Files, "tools.js", b) == nil {
			files["tools.js"] = b
			toolsNote = "tools.js (kept the copy you synced from a local source)"
		}
	}

	rep, err := writeSyncedFiles(baseURL, targetDir, snapDate, files)
	if err != nil {
		return nil, err
	}
	rep.Trust = TrustTLS
	rep.Skipped = append(skipped, toolsNote)
	return rep, nil
}

// CheckDigest verifies data against the digest a manifest recorded for name.
// A file the manifest does not list fails too: nobody vouched for it.
func CheckDigest(files map[string]string, name string, data []byte) error {
	expected := files[name]
	if expected == "" {
		return fmt.Errorf("%s is not listed in the airlock manifest (sync it again with 'fab airlock')", name)
	}
	sum := sha256.Sum256(data)
	if actual := hex.EncodeToString(sum[:]); !strings.EqualFold(actual, expected) {
		return fmt.Errorf("%s SHA256 mismatch: expected %s, got %s (sync it again with 'fab airlock')", name, expected, actual)
	}
	return nil
}

func isValidToolsBundle(b []byte) bool {
	if len(b) < 64 {
		return false
	}
	trimmed := strings.TrimSpace(string(b[:min(len(b), 256)]))
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "<") {
		return false
	}
	return strings.Contains(string(b), "FabTools")
}

func validateSnapshot(data []byte) (string, error) {
	var snap struct {
		Schema      string `json:"schema"`
		GeneratedAt string `json:"generated_at"`
	}
	if err := json.Unmarshal(data, &snap); err != nil {
		return "", fmt.Errorf("invalid snapshot-v1.json: %w", err)
	}
	if snap.Schema != SnapshotSchema {
		return "", fmt.Errorf("unexpected snapshot schema %q (expected %q)", snap.Schema, SnapshotSchema)
	}
	return snap.GeneratedAt, nil
}

func validateChunkJSON(rel string, data []byte) error {
	var m map[string][]string
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("invalid chunk json %s: %w", rel, err)
	}
	return nil
}

func httpGetBytes(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "fab-cli-airlock")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16<<20))
}

func writeSyncedFiles(source, targetDir, snapDate string, files map[string][]byte) (*SyncReport, error) {
	prev, err := LoadManifest(targetDir)
	if err != nil {
		return nil, err
	}

	rep := &SyncReport{
		Source:       source,
		TargetDir:    targetDir,
		SnapshotDate: snapDate,
		TotalFiles:   len(files),
	}

	next := &Manifest{
		Schema:       ManifestSchema,
		SyncedAt:     time.Now().UTC().Format(time.RFC3339),
		Source:       source,
		SnapshotDate: snapDate,
		Files:        make(map[string]string, len(files)),
	}

	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, rel := range keys {
		data := files[rel]
		sum := sha256.Sum256(data)
		hexSum := hex.EncodeToString(sum[:])
		next.Files[rel] = hexSum

		prevSum, existed := prev.Files[rel]
		dst := filepath.Join(targetDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return nil, err
		}
		tmp := dst + ".tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, dst); err != nil {
			_ = os.Remove(tmp)
			return nil, err
		}

		switch {
		case !existed:
			rep.Added = append(rep.Added, rel)
		case prevSum != hexSum:
			rep.Updated = append(rep.Updated, rel)
		default:
			rep.Unchanged = append(rep.Unchanged, rel)
		}
	}

	// Files of the previous snapshot that this one no longer has would stay
	// behind without a digest: remove them.
	for rel := range prev.Files {
		if _, kept := next.Files[rel]; kept || !filepath.IsLocal(filepath.FromSlash(rel)) {
			continue
		}
		if err := os.Remove(filepath.Join(targetDir, filepath.FromSlash(rel))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		rep.Removed = append(rep.Removed, rel)
	}
	sort.Strings(rep.Removed)

	manifestBytes, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return nil, err
	}
	manifestBytes = append(manifestBytes, '\n')
	tmpM := filepath.Join(targetDir, ".manifest.json.tmp")
	if err := os.WriteFile(tmpM, manifestBytes, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpM, filepath.Join(targetDir, "manifest.json")); err != nil {
		_ = os.Remove(tmpM)
		return nil, err
	}

	return rep, nil
}
