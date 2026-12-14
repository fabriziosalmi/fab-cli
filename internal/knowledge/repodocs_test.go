package knowledge

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncAndLoadRepoDocs(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()

	if err := os.MkdirAll(filepath.Join(src, "CertMate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "CertMate", "CertMate-512.md"), []byte("# CertMate 512\nTLS lifecycle."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "CertMate", "CertMate-1024.md"), []byte("# CertMate 1024\nFull TLS lifecycle."), 0o644); err != nil {
		t.Fatal(err)
	}

	rep, err := SyncRepoDocsFromLocal(src, dst)
	if err != nil {
		t.Fatalf("SyncRepoDocsFromLocal failed: %v", err)
	}
	if len(rep.Added) != 2 {
		t.Fatalf("expected 2 added files, got %+v", rep)
	}

	// Idempotent second sync.
	rep2, err := SyncRepoDocsFromLocal(src, dst)
	if err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	if len(rep2.Unchanged) != 2 || len(rep2.Added) != 0 {
		t.Fatalf("expected 2 unchanged, got %+v", rep2)
	}

	repos, err := ListRepoDocs(dst)
	if err != nil || len(repos) != 1 || repos[0] != "CertMate" {
		t.Fatalf("ListRepoDocs unexpected: %v err=%v", repos, err)
	}

	// Case-insensitive lookup.
	doc, err := LoadRepoDoc(dst, "certmate", 512)
	if err != nil {
		t.Fatalf("LoadRepoDoc failed: %v", err)
	}
	if doc.Repo != "CertMate" || doc.Tokens != 512 || !strings.Contains(doc.Content, "TLS lifecycle") {
		t.Fatalf("unexpected doc: %+v", doc)
	}

	if _, err := LoadRepoDoc(dst, "certmate", 999); err == nil {
		t.Fatal("expected error for invalid token budget 999")
	}
}

// The public repository has the documents in docs/, and other directories beside
// it. A repository can also be called "docs".
func TestRepoDocsAreFoundInACheckout(t *testing.T) {
	for name, files := range map[string][]string{
		"checkout":             {"docs/app/app-512.md", "docs/index.html", "tests/data/x.md", "README.md"},
		"a repo named docs":    {"docs/docs-512.md", "app/app-512.md"},
		"documents at the top": {"app/app-512.md"},
	} {
		src, dst := t.TempDir(), t.TempDir()
		for _, f := range files {
			if err := os.MkdirAll(filepath.Join(src, filepath.Dir(f)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(src, f), []byte("# "+f), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := SyncRepoDocsFromLocal(src, dst); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		repos, err := ListRepoDocs(dst)
		if want := map[string]string{"a repo named docs": "app docs"}[name]; err != nil || strings.Join(repos, " ") != cmp.Or(want, "app") {
			t.Errorf("%s: got %q, %v", name, repos, err)
		}
	}
}
