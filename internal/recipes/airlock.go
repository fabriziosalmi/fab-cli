package recipes

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
)

type airlockManifest struct {
	Schema     string            `json:"schema"`
	SyncedAt   string            `json:"synced_at"`
	Source     string            `json:"source"`
	Files      map[string]string `json:"files"`
	TotalPacks int               `json:"total_packs"`
}

// SyncFromLocal validates every fab-recipes-v1 JSON pack in srcDir (fail-closed)
// and atomically syncs them into targetDir with a SHA256 manifest.
func SyncFromLocal(srcDir, targetDir string) (*knowledge.SyncReport, error) {
	root, err := os.OpenRoot(srcDir)
	if err != nil {
		return nil, fmt.Errorf("open recipes source dir: %w", err)
	}
	defer root.Close()

	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return nil, fmt.Errorf("read recipes source dir: %w", err)
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "manifest.json" {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no fab-recipes-v1 *.json pack files found in %s", srcDir)
	}

	core, err := Load("", "")
	if err != nil {
		return nil, err
	}

	// Validate all packs before writing a single byte to targetDir (fail-closed).
	payloads := make(map[string][]byte, len(names))
	digests := make(map[string]string, len(names))
	for _, name := range names {
		data, err := root.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		pack, err := ParseAndValidatePack(data)
		if err != nil {
			return nil, fmt.Errorf("validate pack %s: %w", name, err)
		}
		for _, r := range pack.Recipes {
			if _, taken := core.Recipes[r.ID]; taken {
				return nil, fmt.Errorf("validate pack %s: %q is a recipe of fab, and a pack cannot replace it", name, r.ID)
			}
		}
		sum := sha256.Sum256(data)
		payloads[name] = data
		digests[name] = hex.EncodeToString(sum[:])
	}

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return nil, fmt.Errorf("create target recipes dir: %w", err)
	}

	rep := &knowledge.SyncReport{
		Source:       srcDir,
		TargetDir:    targetDir,
		SnapshotDate: time.Now().UTC().Format("2006-01-02"),
		TotalFiles:   len(names),
		Trust:        knowledge.TrustLocal,
	}

	for _, name := range names {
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
		Schema:     "fab-recipes-manifest-v1",
		SyncedAt:   time.Now().UTC().Format(time.RFC3339),
		Source:     srcDir,
		Files:      digests,
		TotalPacks: len(names),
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
