package datapack

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPackQueriesAndStaleness(t *testing.T) {
	if empty, err := Load(t.TempDir(), t.TempDir()); err != nil || len(empty.Packs) != 0 {
		t.Fatalf("fab must not embed datasets, got %d packs (err=%v)", len(empty.Packs), err)
	}
	dst := t.TempDir()
	if _, err := SyncFromLocal("testdata", dst); err != nil {
		t.Fatalf("SyncFromLocal failed: %v", err)
	}
	store, err := Load(t.TempDir(), dst)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	pack, ok := store.Lookup("price")
	if !ok {
		t.Fatal("expected price pack after sync")
	}

	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	// fab price vps acme
	res := pack.Query(QueryOptions{Tokens: []string{"vps", "acme"}}, now)
	if res.Total == 0 {
		t.Fatal("expected acme vps matches")
	}
	for _, r := range res.Rows {
		if r["provider"] != "acme" || r["category"] != "vps" {
			t.Fatalf("unexpected row: %+v", r)
		}
	}
	if res.Stale {
		t.Fatal("expected fresh pack at 4 days age")
	}

	// fab price vps eu (sorted ascending by price_eur_month)
	resEU := pack.Query(QueryOptions{Tokens: []string{"vps", "eu"}}, now)
	if resEU.Total < 5 {
		t.Fatalf("expected >=5 EU VPS rows, got %d", resEU.Total)
	}
	prevPrice := 0.0
	for _, r := range resEU.Rows {
		if r["region"] != "eu" {
			t.Fatalf("expected region=eu, got %v", r["region"])
		}
		p, _ := toFloat(r["price_eur_month"])
		if p < prevPrice {
			t.Fatalf("expected ascending price sort, got %v < %v", p, prevPrice)
		}
		prevPrice = p
	}

	// fab price gpu --max price_eur_month=600
	resGPU := pack.Query(QueryOptions{Tokens: []string{"gpu"}, Max: map[string]float64{"price_eur_month": 600}}, now)
	if resGPU.Total == 0 {
		t.Fatal("expected GPU rows under 600 EUR")
	}
	for _, r := range resGPU.Rows {
		if r["category"] != "gpu" {
			t.Fatalf("expected category=gpu, got %v", r["category"])
		}
		p, _ := toFloat(r["price_eur_month"])
		if p > 600 {
			t.Fatalf("expected price <= 600, got %v", p)
		}
	}

	// Staleness check after 45 days (> 30d TTL)
	staleRes := pack.Query(QueryOptions{Tokens: []string{"gpu"}}, now.Add(45*24*time.Hour))
	if !staleRes.Stale || staleRes.AgeDays < 45 {
		t.Fatalf("expected stale=true, age>=45, got stale=%v age=%d", staleRes.Stale, staleRes.AgeDays)
	}
}

func TestAirlockSyncAndTamperFailClosed(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()

	packJSON := `{
		"schema": "fab-datapack-v1",
		"namespace": "eol",
		"title": "EOL Test Pack",
		"version": "1.0.0",
		"updated_at": "2026-12-11T00:00:00Z",
		"ttl_days": 14,
		"facets": ["product"],
		"columns": ["product", "cycle", "eol"],
		"rows": [{"product": "python", "cycle": "3.13", "eol": "2029-10-31"}]
	}`
	if err := os.WriteFile(filepath.Join(src, "eol.json"), []byte(packJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err := SyncFromLocal(src, dst)
	if err != nil {
		t.Fatalf("SyncFromLocal failed: %v", err)
	}
	if rep.TotalFiles != 1 || len(rep.Added) != 1 {
		t.Fatalf("unexpected sync report: %+v", rep)
	}

	store, err := Load(t.TempDir(), dst)
	if err != nil {
		t.Fatalf("Load synced pack failed: %v", err)
	}
	if _, ok := store.Lookup("eol"); !ok {
		t.Fatal("expected eol pack after Airlock sync")
	}

	// Tamper with synced file -> Load must fail closed!
	if err := os.WriteFile(filepath.Join(dst, "eol.json"), []byte(packJSON+" "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(t.TempDir(), dst); err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("expected SHA256 mismatch error, got %v", err)
	}
}

func TestAPackIsNotLoadedWithoutItsManifestOrWithAnOddName(t *testing.T) {
	const pack = `{"schema":"fab-datapack-v1","namespace":%q,"title":"T","version":"1","updated_at":"2026-12-11T00:00:00Z","ttl_days":14,"facets":["p"],"columns":["p"],"rows":[{"p":"x"}]}`
	src, dst := t.TempDir(), t.TempDir()
	write := func(dir, namespace string) {
		if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte(fmt.Sprintf(pack, namespace)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SyncFromLocal(src, dst); err == nil || !strings.Contains(err.Error(), "no fab-datapack-v1") {
		t.Errorf("an empty source: got %v", err)
	}
	write(src, "ok-name")
	if _, err := SyncFromLocal(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dst, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(t.TempDir(), dst); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Errorf("packs without a manifest: got %v", err)
	}
	// The words of the completion come from here, and a shell evaluates them.
	for _, bad := range []string{"x)\n}\necho\tpwned", "$(id)", "a;b", "-x", "a.b", ""} {
		write(src, bad)
		if _, err := SyncFromLocal(src, t.TempDir()); err == nil {
			t.Errorf("namespace %q was accepted", bad)
		}
	}
}

func TestRowsAreCleanWhenTheyAreLoaded(t *testing.T) {
	hostile := "a" + string(rune(0x1b)) + "[2J" + string(rune(0x202e)) + "b"
	raw, err := json.Marshal(map[string]any{"schema": SchemaVersion, "namespace": "x", "columns": []string{"n"},
		"rows": []any{map[string]any{"n": hostile}}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseAndValidate(raw)
	if err != nil || p.Rows[0]["n"] != "a[2Jb" {
		t.Errorf("got %+v, %v", p, err)
	}
}
