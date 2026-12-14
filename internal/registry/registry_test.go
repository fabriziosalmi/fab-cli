package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCoreRegistry(t *testing.T) {
	reg, err := Load(t.TempDir())
	if err != nil {
		t.Fatalf("Load core registry failed: %v", err)
	}
	if reg.LocalLoaded {
		t.Fatal("expected LocalLoaded=false when no local registry exists")
	}
	if len(reg.Tools) != 15 {
		t.Fatalf("expected 15 core tools, got %d", len(reg.Tools))
	}

	cases := map[string]string{
		"pve":       "proxxx",
		"flare":     "flareover",
		"cf-export": "cf-data-export",
		"cf-ip":     "cf-ip-manager",
		"cf-stats":  "cf-analytics",
		"lgit":      "l0-git",
	}
	for alias, want := range cases {
		tool, ok := reg.Lookup(alias)
		if !ok {
			t.Fatalf("expected alias %q to resolve", alias)
		}
		if tool.Name != want {
			t.Fatalf("alias %q resolved to %q, want %q", alias, tool.Name, want)
		}
	}
}

func TestLoadLocalMergePrivateTools(t *testing.T) {
	dir := t.TempDir()
	localJSON := `{
  "schema": "fab-registry-v1",
  "tools": [
    {
      "name": "my-metrics",
      "aliases": ["metrics"],
      "binary": "my-metrics",
      "layer": "gate",
      "visibility": "private",
      "description": "Deep evidence-verified audit engine",
      "install": {"method": "uv", "forge": "gitlab.example.com", "repo": "fab/my-metrics"},
      "network": "offline",
      "capabilities": {"tty": false, "json": true, "sarif": false, "mcp": true},
      "doctor_args": ["doctor"]
    },
    {
      "name": "git-infra",
      "aliases": ["infra"],
      "binary": "git-infra",
      "layer": "topology",
      "visibility": "private",
      "description": "Single source of truth for repo test targets and CI",
      "install": {"method": "uv", "forge": "gitlab.example.com", "repo": "fab/git-infra"},
      "network": "offline",
      "capabilities": {"tty": false, "json": true, "sarif": false, "mcp": true},
      "doctor_args": ["summary", "--json"]
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, "registry.json"), []byte(localJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load with local registry failed: %v", err)
	}
	if !reg.LocalLoaded {
		t.Fatal("expected LocalLoaded=true")
	}
	if len(reg.Tools) != 17 {
		t.Fatalf("expected 17 merged tools, got %d", len(reg.Tools))
	}
	m, ok := reg.Lookup("metrics")
	if !ok || m.Name != "my-metrics" || m.Source != "local" {
		t.Fatalf("unexpected lookup for metrics: %+v, ok=%v", m, ok)
	}
	i, ok := reg.Lookup("infra")
	if !ok || i.Name != "git-infra" || i.Source != "local" {
		t.Fatalf("unexpected lookup for infra: %+v, ok=%v", i, ok)
	}
}

func TestLoadRejectsDuplicateAlias(t *testing.T) {
	dir := t.TempDir()
	badJSON := `{
  "schema": "fab-registry-v1",
  "tools": [
    {
      "name": "custom-tool",
      "aliases": ["pve"],
      "binary": "custom-tool",
      "layer": "infra",
      "visibility": "private",
      "description": "Conflicts with proxxx alias",
      "install": {"method": "path"},
      "network": "offline"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, "registry.json"), []byte(badJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("expected duplicate alias error")
	}
}

func TestLoadRejectsReservedCommandCollision(t *testing.T) {
	dir := t.TempDir()
	badJSON := `{
  "schema": "fab-registry-v1",
  "tools": [
    {
      "name": "custom-tool",
      "aliases": ["doctor"],
      "binary": "custom-tool",
      "layer": "infra",
      "visibility": "private",
      "description": "Conflicts with native command",
      "install": {"method": "path"},
      "network": "offline"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(dir, "registry.json"), []byte(badJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("expected reserved native command collision error")
	}
}

// The names end up in the completion script, which a shell runs.
func TestLoadRejectsNamesThatAreNotNames(t *testing.T) {
	for entry, want := range map[string]string{
		`"name":"a;b"`:                           "invalid tool name",
		`"name":"ok","aliases":["fine","$(id)"]`: "invalid alias of ok",
	} {
		dir := t.TempDir()
		raw := `{"schema":"fab-registry-v1","tools":[{` + entry + `,"binary":"x","layer":"gate","visibility":"private","network":"offline","install":{"method":"path"}}]}`
		if err := os.WriteFile(filepath.Join(dir, "registry.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", entry, err, want)
		}
	}
}

// The first word of a question may be any word: a tool of the catalog must not
// answer to one that people use for something else.
func TestNoToolOfTheCatalogTakesACommonWord(t *testing.T) {
	reg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range strings.Fields("cert certificate compress hard privacy models logs audit graph scan test check clean deploy docker file disk image key network port process proxy search server service site user video web") {
		if tool, ok := reg.Lookup(w); ok {
			t.Errorf("%q runs %s", w, tool.Name)
		}
	}
}
