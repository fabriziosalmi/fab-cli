package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncAndSearchSmallWorlds(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "data", "full"), 0o755); err != nil {
		t.Fatal(err)
	}

	jsonl := `{"id":"AST-001","slug":"big-bang","year_display":"~13,8 miliardi di anni fa","era":"origins","category":"AST","discipline":"cosmology","concept":"Big Bang","question":"Che cos'è il Big Bang?","answer":"Origine cosmologica dell'universo.","prerequisites":[],"level":1,"tags":["cosmologia","universo"]}
{"id":"INF-001","slug":"macchina-di-turing","year_display":"1936","era":"contemporary","category":"INF","discipline":"theory","concept":"Macchina di Turing","question":"Cos'è?","answer":"Modello astratto di calcolo.","prerequisites":[],"level":1,"tags":["calcolo","algoritmi"]}
`
	sum := sha256.Sum256([]byte(jsonl))
	shaHex := hex.EncodeToString(sum[:])

	meta := fmt.Sprintf(`{"version":"1.0.0","dataset_sha256":%q,"total_definitions":2}`, shaHex)
	if err := os.WriteFile(filepath.Join(src, "metadata.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "data", "full", "all_definitions.jsonl"), []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Valid SHA256 sync.
	rep, err := SyncSmallWorldsFromLocal(src, dst)
	if err != nil {
		t.Fatalf("SyncSmallWorldsFromLocal failed: %v", err)
	}
	if len(rep.Added) != 2 {
		t.Fatalf("expected 2 added files, got %+v", rep)
	}

	store, err := LoadSmallWorlds(dst)
	if err != nil {
		t.Fatalf("LoadSmallWorlds failed: %v", err)
	}
	if len(store.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(store.Entries))
	}

	m := store.Search("ast-001", "", 3)
	if len(m) != 1 || m[0].Slug != "big-bang" {
		t.Fatalf("exact ID lookup failed: %+v", m)
	}
	mCat := store.Search("calcolo", "INF", 3)
	if len(mCat) != 1 || mCat[0].ID != "INF-001" {
		t.Fatalf("category search failed: %+v", mCat)
	}

	// 2. Break-test: count mismatch against metadata.json must fail closed.
	badMeta := fmt.Sprintf(`{"version":"1.0.0","dataset_sha256":%q,"total_definitions":999}`, strings.Repeat("0", 64))
	if err := os.WriteFile(filepath.Join(src, "metadata.json"), []byte(badMeta), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSmallWorldsFromLocal(src, t.TempDir()); err == nil {
		t.Fatal("expected fail-closed error on total_definitions count mismatch")
	}
}
