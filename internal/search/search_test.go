package search

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestStemMakesInflectionsMeet(t *testing.T) {
	for _, group := range [][]string{
		{"aggiornare", "aggiorno", "aggiornamento", "aggiornamenti"},
		{"configurare", "configuro", "configurazione", "configurazioni"},
		{"certificato", "certificati"},
		{"disco", "dischi"},
		{"migrare", "migrazione"},
		{"server", "servers"},
		{"container", "containers"},
	} {
		for _, w := range group[1:] {
			if Stem(w) != Stem(group[0]) {
				t.Errorf("%s -> %s, %s -> %s", group[0], Stem(group[0]), w, Stem(w))
			}
		}
	}
	for _, w := range []string{"waf", "dns", "x509", "s3", "tls"} {
		if Stem(w) != w {
			t.Errorf("acronym %q became %q", w, Stem(w))
		}
	}
}

func docs() *Index {
	doc := func(name, title, body string) []Field {
		return []Field{{Text: name, Weight: 1.5, Title: true, Name: true}, {Text: title, Weight: 3, Title: true}, {Text: body, Weight: 1}}
	}
	return New([][]Field{
		doc("waf", "Cos'è un WAF?", "filtra le richieste"),
		doc("waf-bypass-unicode", "Come si aggira un WAF con Unicode?", "waf waf waf"),
		doc("certificato-scaduto", "Certificato TLS scaduto: come evitarlo?", "rinnovo automatico"),
		doc("proxmox-backup", "Come si fa il backup di Proxmox?", "parla anche di certificati e di nginx"),
	}, Lexicon{"expired": {"scaduto"}, "certificate": {"certificato"}})
}

func TestSearch(t *testing.T) {
	ix := docs()
	for _, c := range []struct {
		query string
		want  int
	}{
		{"cos'è un waf", 0},             // the document that is only about it, not the one that says it most
		{"waf unicode", 1},              //
		{"CERTIFICATI SCADUTI", 2},      // case and plural
		{"expired certificate", 2},      // English question, Italian document
		{"certifcato scaduto", 2},       // one letter missing
		{"proxmx backup", 3},            // typo in the only specific word
		{"perché è scaduto il cert", 2}, // accents and function words
	} {
		hits := ix.Search(c.query, 0)
		if len(hits) == 0 || hits[0].Doc != c.want {
			t.Errorf("%q: got %+v, want document %d first", c.query, hits, c.want)
		}
	}
	if hits := ix.Search("come si fa", 0); hits != nil {
		t.Errorf("a query without a subject found %+v", hits)
	}
	first := ix.Search("waf certificato proxmox", 0)
	for range 20 {
		if again := docs().Search("waf certificato proxmox", 0); !reflect.DeepEqual(first, again) {
			t.Fatalf("not deterministic: %+v then %+v", first, again)
		}
	}
}

// Words that no document knows lower the coverage: they are the part of the
// question nobody answers.
func TestCoverageCountsUnknownWords(t *testing.T) {
	ix := docs()
	if h := ix.Search("waf", 1)[0]; h.Coverage != 1 {
		t.Fatalf("coverage of a full match: %v", h.Coverage)
	}
	if h := ix.Search("waf carbonara guanciale pecorino", 1)[0]; h.Coverage >= 0.5 {
		t.Fatalf("three unknown words out of four and coverage is %v", h.Coverage)
	}
	if h := ix.Search("nginx", 1)[0]; h.Coverage != 0 {
		t.Fatalf("a word seen only in the body counts as the subject: %v", h.Coverage)
	}
}

func TestOneEdit(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"proxmx", "proxmox", true}, {"proxmox", "proxmxo", true}, {"nginx", "nginy", true}, {"abc", "abc", false}, {"abc", "axy", false}, {"a", "abc", false}} {
		if got := oneEdit(c.a, c.b); got != c.want {
			t.Errorf("oneEdit(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestWordsTypedWithoutSpaces(t *testing.T) {
	ix := New([][]Field{
		{{Text: "Come rinnovo un certificato TLS?", Weight: 1, Title: true, Asks: true}},
		{{Text: "Aprire la porta 8006 nel file di configurazione", Weight: 1, Title: true}},
		{{Text: "Cos'è un WAF?", Weight: 1, Title: true}},
	}, nil)
	for word, want := range map[string]string{
		"rinnovouncertificato": "rinnovo un certificato",
		"certificatotls":       "certificato tls",
		"porta8006":            "porta 8006",
		"unwaf":                "",            // too short to take apart
		"makefile":             "",            // a word of its own, not "make file"
		"certificatoxyz":       "",            // a piece that nothing knows
		"perchecome":           "perche come", // only filler: it says nothing, joined or not
		"perchecomecosa":       "",            // three pieces may be a real word, such as "perdite"
		"certificato":          "",
	} {
		if got := strings.Join(ix.split(word), " "); got != want {
			t.Errorf("split(%q) = %q, want %q", word, got, want)
		}
	}
	if h := ix.Search("come rinnovouncertificato", 1); len(h) != 1 || h[0].Doc != 0 || h[0].Coverage != 1 || h[0].Asked < 0.5 {
		t.Errorf("the split words did not reach the search: %+v", h)
	}
}

func TestAskedPrefersTheEntryWithThatQuestion(t *testing.T) {
	ix := New([][]Field{
		{{Text: "permission denied docker socket", Weight: 1, Title: true, Asks: true}},
		{{Text: "permission denied\naccesso negato", Weight: 1, Title: true, Asks: true}},
	}, nil)
	h := ix.Search("permission denied", 0)
	if len(h) != 2 || h[0].Doc != 1 || h[0].Asked != 1 || h[1].Asked >= 1 {
		t.Errorf("%+v", h)
	}
}

func TestIntent(t *testing.T) {
	for _, c := range []struct {
		q               string
		trouble, change bool
	}{
		{"ssh does not work", true, false},
		{"site down", true, false},
		{"il container si riavvia", true, false},
		{"la vm non parte", true, false},
		{"i don't know what a vlan is", false, false},
		{"come funziona ssh", false, false},
		{"open port 8080", false, true},
		{"how do i block an ip", false, true},
		{"comeblocco un ip", false, true},
		{"open ports on linux", false, false},
		{"which ports are open", false, false},
		{"come vedo le porte aperte", false, false},
		{"converti video.mov in mp4", false, true},
		{"aggiornare il sistema operativo", false, true},
		{"i committed a key, remove it from the history", false, true},
	} {
		if ReportsTrouble(c.q) != c.trouble || AsksChange(c.q) != c.change {
			t.Errorf("%q: trouble %v, change %v", c.q, ReportsTrouble(c.q), AsksChange(c.q))
		}
	}
	for title, want := range map[string]bool{
		"SSH non si connette: come lo debuggo?":     true,
		"Errore 502 Bad Gateway: cause e soluzioni": true,
		"Come riavvio un container?":                false,
		"Come si configura fail2ban?":               false,
	} {
		if AboutTrouble(title) != want {
			t.Errorf("AboutTrouble(%q) = %v", title, !want)
		}
	}
}

// Equivalent words are worth the same, whichever of them the documents use.
func TestAsksLook(t *testing.T) {
	for q, want := range map[string]bool{
		"find large files on my mac": true, "trova i file più grandi": true, "how much space is left": true, "quali porte sono aperte": true,
		"shrink a video": false, "how do i find my keys": false, "comprimi la lista": false,
	} {
		if AsksLook(q) != want {
			t.Errorf("AsksLook(%q) = %v", q, !want)
		}
	}
}

func TestIgnoresName(t *testing.T) {
	ix := New([][]Field{
		{{Text: "shrink a big image on disk", Weight: 1, Title: true}, {Text: "works with png", Weight: 1}},
		{{Text: "list docker containers", Weight: 1, Title: true}},
	}, nil)
	for _, c := range []struct {
		q, goos string
		want    bool
	}{
		{"why is my docker image so big", "linux", true},
		{"why is my image so big", "linux", false},
		{"shrink a blurry image", "linux", false}, // not a name
		{"shrink an image on my mac", "darwin", false},
		{"shrink an image on heavy disk", "darwin", true},
		{"shrink a png image now blurry", "linux", true}, // "png" is said, but not what it is about
		{"shrink a big blurry image", "linux", false},    // "big" is there, "blurry" is not
		{"shrink an image on my mac", "linux", true},
	} {
		h := ix.Search(c.q, 1)
		if len(h) != 1 || h[0].Doc != 0 || IgnoresName(c.q, h[0].Missing, c.goos) != c.want {
			t.Errorf("%q on %s: %+v, want %v", c.q, c.goos, h, c.want)
		}
	}
	h := ix.Search("shrink a png list", 0)
	want := []Missing{{Stem: "png", Said: true}, {Stem: "list", Known: true}}
	if i := slices.IndexFunc(h, func(h Hit) bool { return h.Doc == 0 }); i < 0 || !slices.Equal(h[i].Missing, want) {
		t.Errorf("got %+v, want %+v", h, want)
	}
}

func TestPeers(t *testing.T) {
	docs := [][]Field{
		{{Text: "remove metadata photo", Weight: 1, Title: true}},
		{{Text: "services list", Weight: 1, Title: true}},
		{{Text: "services log", Weight: 1, Title: true}},
		{{Text: "services status", Weight: 1, Title: true}},
	}
	lexicon := Lexicon{"background": {"services"}, "photo": {"picture"}}
	// No document has "background": that some have a synonym of it does not make
	// it a common word, so the first document is not about most of the question.
	hits := New(docs, lexicon).Peers().Search("remove background", 1)
	plain := New(docs, lexicon).Search("remove background", 1)
	if len(hits) != 1 || len(plain) != 1 || hits[0].Coverage >= plain[0].Coverage || hits[0].Coverage > 0.5 {
		t.Errorf("got %+v, without Peers %+v", hits, plain)
	}
}

func TestProcessorIsNotAProcess(t *testing.T) {
	if Stem("processore") == Stem("process") || Stem("processore") != Stem("processor") {
		t.Errorf("%q %q %q", Stem("processore"), Stem("processor"), Stem("process"))
	}
}
