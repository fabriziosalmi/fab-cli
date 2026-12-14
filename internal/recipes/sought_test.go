package recipes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/search"
)

const placesPack = `{"schema":"fab-recipes-v1","pack":"p","version":"1","recipes":[
	{"id":"app.diary.search","domain":"app","title":"Search the diary","ask":["cerca nel diario","trova una pagina del diario","search my diary","find a diary entry"],"tags":["diario","diary"],"risk":"ro","network":"offline",
	 "params":{"query":{"type":"pattern","required":true}},"variants":[{"os":["any"],"requires":[],"stages":[["echo","{query}"]]}]},
	{"id":"app.diary.tasks","domain":"app","title":"List the open tasks","ask":["cosa devo fare","what do I have to do"],"tags":["todo"],"risk":"ro","network":"offline",
	 "variants":[{"os":["any"],"requires":[],"stages":[["true"]]}]}]}`

func withPlaces(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "recipes.json"), []byte(placesPack), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// What a person looks for is the value of the command, wherever it is in the
// sentence, and not a part of the question that fab does not understand.
func TestWhatIsSoughtIsAValue(t *testing.T) {
	st := withPlaces(t)
	for _, c := range []struct{ query, id, param, want string }{
		{"cerca vacanza nel mio diario", "app.diary.search", "query", "vacanza"},
		{"cerca nel mio diario vacanza", "app.diary.search", "query", "vacanza"},
		{"trova una pagina del diario su vacanza in montagna", "app.diary.search", "query", "vacanza in montagna"},
		{"search my diary for holiday", "app.diary.search", "query", "holiday"},
		{"find holiday in my diary", "app.diary.search", "query", "holiday"},
		{"cerca TODO dentro i file", "sys.file.grep", "text", "TODO"}, // as it is written
		{"search the git history for parseConfig", "dev.git.search", "text", "parseConfig"},
		{"find a file named invoice", "sys.file.find", "name", "invoice"},
		{"look for connection refused inside the files here", "sys.file.grep", "text", "connection refused"},
		{"quali file contengono la parola timeout", "sys.file.grep", "text", "timeout"},
		{"in quali file compare la parola timeout", "sys.file.grep", "text", "timeout"},
		{"which files mention DATABASE_URL", "sys.file.grep", "text", "DATABASE_URL"},
		{"in quale commit è stato aggiunto max_retries", "dev.git.search", "text", "max_retries"},
		{"where is the file called budget.csv", "sys.file.find", "name", "budget.csv"},
		{"nel mio diario ho scritto qualcosa su vacanza?", "app.diary.search", "query", "vacanza"},
		{"what did I write about holiday in my diary", "app.diary.search", "query", "holiday"},
		// These say what kind of thing is sought, not what it is.
		{"cerca una parola dentro i file", "sys.file.grep", "text", ""},
		{"search my diary", "app.diary.search", "query", ""},
		// Another command is all about it.
		{"cerca segreti nel repo", "sec.secrets.scan", "", ""},
		{"find secrets in git history", "sec.secrets.scan", "", ""},
	} {
		m := st.Search(c.query, "", false, "darwin", t.TempDir(), 1)
		if len(m) != 1 || m[0].ID != c.id || m[0].Params[c.param] != c.want || m[0].Coverage < seekCoverage {
			t.Errorf("%q: got %+v, want %s %s=%q", c.query, m, c.id, c.param, c.want)
		}
	}
	// Where the person is says nothing about what they look for.
	if m := st.Search("find a file on my mac", "", false, "darwin", t.TempDir(), 1); len(m) != 1 || m[0].ID != "sys.file.find" || len(m[0].Params) != 0 {
		t.Errorf("the machine is taken for a name: %+v", m)
	}
	for _, q := range []string{"cerca un volo per londra", "find a cheap hotel in my city", "trova un idraulico",
		"cerca -rf dentro i file", "cerca --output=x.txt dentro i file", // they would be options
		"cosa ha scritto il container prima di morire"} /* "contain" is not a container */ {
		if m := st.Search(q, "", false, "darwin", t.TempDir(), 1); len(m) > 0 && (m[0].Coverage >= seekCoverage || len(m[0].Params) > 0) {
			t.Errorf("%q is about no command, got %+v", q, m[0])
		}
	}
}

// Nothing but common words is left in "cosa devo fare oggi": the phrase is
// compared as a whole.
func TestAQuestionOfCommonWords(t *testing.T) {
	st := withPlaces(t)
	for _, q := range []string{"cosa devo fare", "cosa devo fare oggi", "oggi cosa ho da fare?", "what do I have to do today"} {
		if m := st.Search(q, "", false, "linux", "", 1); len(m) != 1 || m[0].ID != "app.diary.tasks" || m[0].Coverage != 1 {
			t.Errorf("%q: %+v", q, m)
		}
	}
	for _, q := range []string{"cosa", "cosa fai", "what can you do"} {
		if m := st.Search(q, "", false, "linux", "", 1); len(m) != 0 {
			t.Errorf("%q: %+v", q, m)
		}
	}
}

// The same need in words that no recipe has.
func TestOtherWordsForTheSameNeed(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for q, id := range map[string]string{
		"fondere due pdf":                                         "docs.pdf.merge",
		"append a pdf to another pdf":                             "docs.pdf.merge",
		"turn a png into a jpeg":                                  "media.image.convert",
		"downscale a picture":                                     "media.image.resize",
		"dimagrire un filmato":                                    "media.video.compress",
		"impacchetta una directory":                               "sys.file.archive",
		"fetch a url":                                             "net.file.download",
		"elimina i metadati da una foto":                          "media.meta.strip",
		"mostra le mr su gitlab":                                  "dev.mr.open",
		"validare il workflow github":                             "dev.actions.lint",
		"la ventola va a mille, chi sta macinando il processore?": "sys.proc.topcpu",
		"ho librerie con una falla":                               "sec.deps.vulns",
		"who is eating my memory":                                 "sys.proc.topmem",
		"calcola l'impronta di un archivio":                       "sec.file.hash",
	} {
		if m := st.Search(q, "", false, "darwin", t.TempDir(), 1); len(m) != 1 || m[0].ID != id || m[0].Coverage < 0.6 {
			t.Errorf("%q: got %+v, want %s", q, m, id)
		}
	}
	// The object is there and the action is another one.
	for _, q := range []string{"firma un pdf", "togli lo sfondo da una foto", "sottotitola un video", "traduci un testo in giapponese", "ruota un video", "remove the background from this photo", "delete all unused docker images", "merge this pull request", "metti una password a questo pdf"} {
		if m := st.Search(q, "", false, "darwin", t.TempDir(), 1); len(m) == 1 && !m[0].Aside && m[0].Coverage >= 0.6 {
			t.Errorf("%q is not %s (%.2f)", q, m[0].ID, m[0].Coverage)
		}
	}
}

// A word that the search drops would be a dead entry.
func TestLexiconHasNoDeadWords(t *testing.T) {
	for i, line := range strings.Split(strings.TrimSpace(sameWords), "\n") {
		words := strings.Fields(strings.ReplaceAll(line, ">", " "))
		if len(words) < 2 {
			t.Errorf("line %d is not a group: %q", i+1, line)
		}
		for _, w := range words {
			if search.Filler(w) {
				t.Errorf("line %d: the search drops %q", i+1, w)
			}
		}
	}
}
