package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/search"
)

func seedSourceDir(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "airlock"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "chunks"), 0o755); err != nil {
		t.Fatal(err)
	}
	snap := `{"schema":"fabgpt-airlock-v1","generated_at":"2026-11-29T00:00:00Z","tables":{}}`
	if err := os.WriteFile(filepath.Join(src, "airlock", "snapshot-v1.json"), []byte(snap), 0o644); err != nil {
		t.Fatal(err)
	}
	chunk := "{\"sql-injection\":[\"Usa sempre prepared statements.\\n\\n```python\\ncur.execute(\\\"SELECT * FROM u WHERE id=%s\\\", (uid,))\\n```\"],\"hardening-ssh\":[\"Disabilita PasswordAuthentication no.\"]}"
	if err := os.WriteFile(filepath.Join(src, "chunks", "faq-security.json"), []byte(chunk), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestSyncFromLocalAndSearch(t *testing.T) {
	src := seedSourceDir(t)
	dst := t.TempDir()

	rep1, err := SyncFromLocal(src, dst)
	if err != nil {
		t.Fatalf("SyncFromLocal failed: %v", err)
	}
	if len(rep1.Added) != 2 || rep1.SnapshotDate != "2026-11-29T00:00:00Z" {
		t.Fatalf("unexpected first sync report: %+v", rep1)
	}

	// Second sync must be idempotent (all unchanged).
	rep2, err := SyncFromLocal(src, dst)
	if err != nil {
		t.Fatalf("second SyncFromLocal failed: %v", err)
	}
	if len(rep2.Unchanged) != 2 || len(rep2.Added) != 0 || len(rep2.Updated) != 0 {
		t.Fatalf("expected idempotent unchanged sync, got %+v", rep2)
	}

	store, err := LoadStore(dst)
	if err != nil {
		t.Fatalf("LoadStore failed: %v", err)
	}
	matches := store.Search("sql injection", false, 5)
	if len(matches) != 1 || matches[0].Slug != "sql-injection" {
		t.Fatalf("unexpected search results: %+v", matches)
	}
	codeMatches := store.Search("sql injection", true, 5)
	if len(codeMatches) != 1 || len(codeMatches[0].Snippets) != 1 || codeMatches[0].Snippets[0].Language != "python" {
		t.Fatalf("unexpected code snippet match: %+v", codeMatches)
	}
}

func TestSyncFromRemote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/airlock/snapshot-v1.json" {
			_, _ = w.Write([]byte(`{"schema":"fabgpt-airlock-v1","generated_at":"2026-12-01T00:00:00Z"}`))
			return
		}
		if r.URL.Path == "/faq-index.json" {
			_, _ = w.Write([]byte(`{"entries":[{"id":"demo-topic","question":"Domanda di prova?","keywords":["prova"]}]}`))
			return
		}
		if r.URL.Path == "/commands.json" {
			_, _ = w.Write([]byte(`{"cards":[{"id":"demo_ls","q":"Come elenco i file?","keywords":["lista file"],"cmd":"ls -la","note":"Anche i nascosti."}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"demo-topic":["Risposta offline verificata."]}`))
	}))
	defer srv.Close()

	dst := t.TempDir()
	rep, err := SyncFromRemote(context.Background(), srv.URL, dst, srv.Client())
	if err != nil {
		t.Fatalf("SyncFromRemote failed: %v", err)
	}
	if want := 3 + len(DefaultChunkFiles); rep.TotalFiles != want {
		t.Fatalf("expected %d files, got %d", want, rep.TotalFiles)
	}
	store, err := LoadStore(dst)
	if err != nil {
		t.Fatal(err)
	}
	if m := store.Search("domanda di prova", false, 1); len(m) != 1 || m[0].Question != "Domanda di prova?" || !m[0].Confident {
		t.Fatalf("the questions did not reach the search: %+v", m)
	}
	for _, q := range []string{"come elenco i file", "cmd/demo_ls"} {
		m := store.Search(q, true, 1)
		if len(m) != 1 || m[0].Slug != "cmd/demo_ls" || !m[0].Confident || m[0].Snippets[0].Code != "ls -la" || !strings.Contains(m[0].Answers[0], "Anche i nascosti.") {
			t.Errorf("%q does not find the command card: %+v", q, m)
		}
	}
}

func TestAnUncertainEntryIsNotStatedAsTheAnswer(t *testing.T) {
	m := func(question string, coverage, asked float64) Match {
		return Match{Entry: Entry{Question: question}, Coverage: coverage, Asked: asked, matched: 2}
	}
	for _, c := range []struct {
		query string
		m     Match
		want  bool
	}{
		{"come rinnovo un certificato", m("Come rinnovo un certificato?", 1, 1), true},
		{"come rinnovo un certificato", m("Cos'è CertMate?", 1, 1), false}, // asked how, found what
		{"come funziona una cdn", m("Cos'è una CDN?", 1, 1), true},         // asked what, in other words
		{"why does renewal fail", m("Cos'è il rinnovo?", 1, 1), true},
		{"server backup", m("Come faccio il backup?", 0.7, 0.2), false}, // the words are there, the point is not
		{"server backup", m("Come faccio il backup?", 0.3, 1), false},
		{"server backup", m("Come funziona il server di backup del progetto?", 1, 0.2), false}, // all the words, in passing
		{"aggiornare il sistema", m("Cosa sono i sistemi immutabili?", 1, 1), false},
		{"server backup", m("", 0.5, 0), true}, // no search index: only the words to go by
		{"server backup", m("", 0.4, 0), false},
	} {
		if got := confident(c.query, c.m); got != c.want {
			t.Errorf("%q with %q (coverage %.1f, asked %.1f): confident = %v", c.query, c.m.Question, c.m.Coverage, c.m.Asked, got)
		}
	}
}

func TestACommandIsNotForAProductItNeverMentions(t *testing.T) {
	for _, c := range []struct {
		slug, query string
		missing     search.Missing
		want        bool
	}{
		{"cmd/demo", "svuotare la cache dns windows", search.Missing{Stem: "window"}, false},
		{"cmd/demo", "svuotare la cache dns windows", search.Missing{Stem: "window", Said: true}, true},
		{"cmd/demo", "svuotare la cache dns lenta", search.Missing{Stem: "lent"}, true},
		{"articolo", "svuotare la cache dns windows", search.Missing{Stem: "window"}, true}, // it may still explain it
	} {
		m := Match{Entry: Entry{Slug: c.slug, Question: "Come svuoto la cache DNS?"}, Coverage: 0.8, Asked: 0.8, matched: 3, missing: []search.Missing{c.missing}}
		if confident(c.query, m) != c.want {
			t.Errorf("%s for %q, missing %+v: confident = %v", c.slug, c.query, c.missing, !c.want)
		}
	}
}

func TestTroubleIsAnsweredByTrouble(t *testing.T) {
	entry := func(slug, question string) Entry {
		return Entry{Slug: slug, Question: question, Answers: []string{"x"}}
	}
	s := &Store{Entries: []Entry{
		entry("cmd/container_restart", "Come riavvio un container?"),
		entry("cmd/container_crashloop", "Il container si riavvia, continua a riavviarsi: come lo debuggo?"),
		entry("hardening-ssh", "Come si mette in sicurezza SSH?"),
		entry("cmd/ssh_debug", "SSH non si connette: come lo debuggo?"),
		entry("ssh", "Cos'è SSH?"),
	}}
	for _, c := range []struct {
		query, first string
		stated       bool
	}{
		{"il container continua a riavviarsi", "cmd/container_crashloop", true},
		{"il container si riavvia", "cmd/container_crashloop", true},
		{"come riavvio un container", "cmd/container_restart", true},
		{"ssh non funziona", "cmd/ssh_debug", false}, // for many reasons: proposed, not stated
		{"sicurezza ssh", "hardening-ssh", true},
	} {
		m := s.Search(c.query, false, 3)
		if len(m) == 0 || m[0].Slug != c.first || m[0].Confident != c.stated {
			t.Errorf("%q: %+v, want %s first, stated %v", c.query, m, c.first, c.stated)
		}
	}
}

func TestRemoteSyncNeverBringsExecutableCode(t *testing.T) {
	bundle := "// FabTools " + strings.Repeat("x", 80)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/airlock/snapshot-v1.json":
			_, _ = w.Write([]byte(`{"schema":"fabgpt-airlock-v1","generated_at":"2026-12-01T00:00:00Z"}`))
		case "/tools.js":
			_, _ = w.Write([]byte(bundle + "// from the network"))
		case "/faq-index.json":
			_, _ = w.Write([]byte(`{"entries":[{"id":"demo-topic","question":"Domanda di prova?"}]}`))
		case "/commands.json":
			http.NotFound(w, r) // a source without cards still syncs
		default:
			_, _ = w.Write([]byte(`{"demo-topic":["Risposta offline verificata."]}`))
		}
	}))
	defer srv.Close()
	dst := t.TempDir()
	toolsPath := filepath.Join(dst, "tools.js")

	rep, err := SyncFromRemote(context.Background(), srv.URL, dst, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(toolsPath); err == nil {
		t.Fatal("a remote sync installed unsigned code")
	}
	if rep.Trust != TrustTLS || len(rep.Skipped) != 2 {
		t.Fatalf("the report must say what is not proven: %+v", rep)
	}

	// A bundle synced from a local checkout survives a remote refresh...
	if _, err := writeSyncedFiles("local", dst, "", map[string][]byte{"tools.js": []byte(bundle)}); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncFromRemote(context.Background(), srv.URL, dst, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(toolsPath); string(b) != bundle {
		t.Fatalf("the local bundle was lost or replaced: %q", b)
	}
	// ...unless it changed on disk since then.
	if err := os.WriteFile(toolsPath, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncFromRemote(context.Background(), srv.URL, dst, srv.Client()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(toolsPath); err == nil {
		t.Fatal("a tampered bundle must not survive a sync")
	}
}

func TestKnowledgeChunksAreVerifiedOnLoad(t *testing.T) {
	dst := t.TempDir()
	chunk := map[string][]byte{"chunks/faq-a.json": []byte(`{"topic":["answer"]}`)}
	if _, err := writeSyncedFiles("local", dst, "", chunk); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadStore(dst); err != nil {
		t.Fatalf("intact chunks must load: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dst, "chunks", "faq-a.json"), []byte(`{"topic":["altered"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadStore(dst); err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("an altered chunk must not be served, got %v", err)
	}
}

func TestLookupPort(t *testing.T) {
	pve := LookupPort("8006")
	if len(pve) != 1 || pve[0].Service != "Proxmox VE" {
		t.Fatalf("unexpected port 8006 lookup: %+v", pve)
	}
	wg := LookupPort("wireguard")
	if len(wg) != 1 || wg[0].Port != 51820 {
		t.Fatalf("unexpected wireguard lookup: %+v", wg)
	}
	// The name is printed next to the description: "Proxmox VE Proxmox VE web UI".
	for _, p := range LookupPort("") {
		if strings.HasPrefix(strings.ToLower(p.Description), strings.ToLower(p.Service)) {
			t.Errorf("port %d repeats its name: %q %q", p.Port, p.Service, p.Description)
		}
	}
}

// A knowledge base that was altered after the sync is refused, whichever it is.
func TestAlteredKnowledgeIsRefused(t *testing.T) {
	jsonl := `{"id":"INF-001","slug":"waf","concept":"WAF","question":"Cos'è un WAF?","answer":"Un filtro."}`
	cases := map[string]struct {
		files map[string][]byte
		alter string
		load  func(dir string) error
	}{
		"small-worlds": {
			map[string][]byte{"all_definitions.jsonl": []byte(jsonl)}, "all_definitions.jsonl",
			func(d string) error { _, err := LoadSmallWorlds(d); return err },
		},
		"repodocs": {
			map[string][]byte{"demo/demo-128.md": []byte("# demo")}, "demo/demo-128.md",
			func(d string) error { _, err := LoadRepoDoc(d, "demo", 128); return err },
		},
		"repodocs summaries": {
			map[string][]byte{"demo/demo-128.md": []byte("# demo")}, "demo/demo-128.md",
			func(d string) error { _, err := LoadRepoSummaries(d); return err },
		},
		"search index": {
			map[string][]byte{"chunks/faq-a.json": []byte(`{"a":["b"]}`), searchIndexFile: []byte(`{"schema":"fab-search-v1","entries":{}}`)}, searchIndexFile,
			func(d string) error { _, err := LoadStore(d); return err },
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := writeSyncedFiles("local", dir, "", c.files); err != nil {
				t.Fatal(err)
			}
			if err := c.load(dir); err != nil {
				t.Fatalf("intact data refused: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, c.alter), append(c.files[c.alter], ' '), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := c.load(dir); err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") {
				t.Fatalf("altered data was accepted: %v", err)
			}
		})
	}
}

func TestRemoteSyncRefusesPlainHTTP(t *testing.T) {
	_, err := SyncFromRemote(context.Background(), "http://192.0.2.1", t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), "only https") {
		t.Errorf("got %v", err)
	}
}

// What is synced was written by others: a terminal and a model must get the text
// that a person sees.
func TestSyncedTextIsCleanWhenItIsLoaded(t *testing.T) {
	const want = "a[2Jb"
	hostile := "a" + string(rune(0x1b)) + "[2J" + string(rune(0x202e)) + "b"
	asJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	src, dst := seedSourceDir(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "chunks", "faq-security.json"), asJSON(map[string][]string{"pulizia-testo": {hostile}}), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncFromLocal(src, dst); err != nil {
		t.Fatal(err)
	}
	st, err := LoadStore(dst)
	if err != nil {
		t.Fatal(err)
	}
	if m := st.Search("pulizia testo", false, 1); len(m) != 1 || m[0].Answers[0] != want {
		t.Errorf("article: %+v", m)
	}

	docs, docsDst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(docs, "r"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docs, "r", "r-512.md"), []byte("# r\n\n"+hostile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncRepoDocsFromLocal(docs, docsDst); err != nil {
		t.Fatal(err)
	}
	doc, err := LoadRepoDoc(docsDst, "r", 512)
	if err != nil || !strings.Contains(doc.Content, "# r\n\n"+want) {
		t.Errorf("repodoc: %+v, %v", doc, err)
	}
	if all, err := LoadRepoSummaries(docsDst); err != nil || len(all) != 1 || !strings.Contains(all[0].Content, want) {
		t.Errorf("repodoc summary: %+v, %v", all, err)
	}

	ix, err := parseSearchIndex(asJSON(searchIndex{Schema: searchIndexSchema, Entries: map[string]searchIndexItem{"x": {Question: hostile}}}))
	if err != nil || ix.Entries["x"].Question != want {
		t.Errorf("search index: %+v, %v", ix, err)
	}

	worlds, worldsDst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(worlds, "data", "full"), 0o755); err != nil {
		t.Fatal(err)
	}
	line := asJSON(map[string]any{"id": "INF-001", "slug": "x", "category": "INF", "concept": hostile, "answer": hostile})
	meta := asJSON(map[string]any{"version": "1", "dataset_sha256": fmt.Sprintf("%x", sha256.Sum256(line)), "total_definitions": 1})
	if err := errors.Join(os.WriteFile(filepath.Join(worlds, "metadata.json"), meta, 0o644),
		os.WriteFile(filepath.Join(worlds, "data", "full", "all_definitions.jsonl"), line, 0o644)); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncSmallWorldsFromLocal(worlds, worldsDst); err != nil {
		t.Fatal(err)
	}
	if sw, err := LoadSmallWorlds(worldsDst); err != nil || len(sw.Entries) != 1 || sw.Entries[0].Concept != want || sw.Entries[0].Answer != want {
		t.Errorf("definition: %+v, %v", sw, err)
	}

	for name, report := range map[string][]byte{
		"sarif": asJSON(map[string]any{"version": "2.1.0", "runs": []any{map[string]any{"results": []any{
			map[string]any{"ruleId": "X", "message": map[string]string{"text": hostile}}}}}}),
		"json": asJSON([]map[string]string{{"rule_id": "X", "message": hostile}}),
		"text": []byte(hostile),
	} {
		f, err := ParseFindings(report)
		if err != nil || len(f) != 1 || f[0].Message != want {
			t.Errorf("%s: %+v, %v", name, f, err)
		}
	}
}
