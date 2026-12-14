package recipes

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestParamsIn(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, query string
		want      map[string]string
	}{
		{"net.port.owner", "chi usa la porta 8006?", map[string]string{"port": "8006"}},
		{"net.port.owner", "chi usa la porta 99999", nil},
		{"net.port.owner", "porta 80 o 443", nil}, // two candidates: do not choose
		{"net.tls.expiry", "quando scade https://example.com/login", map[string]string{"host": "example.com"}},
		{"net.tls.expiry", "quando scade il certificato.", nil}, // the end of a sentence is not a domain
		{"net.dns.records", "che mx ha example.com", map[string]string{"host": "example.com", "type": "MX"}},
		{"net.dns.records", "a record of example.com", map[string]string{"host": "example.com"}}, // "a" is an article too
		{"sys.disk.top", "cosa occupa spazio in /var/log", map[string]string{"path": "/var/log"}},
		{"sys.disk.top", "cosa occupa spazio in ~/Downloads", nil}, // recipes have no shell to expand it
		{"sys.svc.logs", "log del servizio nginx", nil},            // names are never guessed
		{"net.tls.expiry", "quando scade cert.pem", nil},           // a file, not a host
		{"app.rsync.dryrun", "cosa cambia in ./foto", nil},         // from there, or to there?
		{"docs.md.pdf", "converti note.md in ./out.pdf", map[string]string{"in": "note.md"}},
		// exiftool keeps "{in}_original": that does not make {in} a file to write.
		{"media.meta.strip", "remove the gps from photo.jpg", map[string]string{"in": "photo.jpg"}},

		// Two files joined by "and" come in the order they are said.
		{"docs.pdf.merge", "unisci b.pdf e a.pdf", map[string]string{"first": "b.pdf", "second": "a.pdf"}},
		{"docs.pdf.merge", "merge a.pdf, b.pdf", map[string]string{"first": "a.pdf", "second": "b.pdf"}},
		{"docs.pdf.merge", "unisci i due file a.pdf b.pdf", map[string]string{"first": "a.pdf", "second": "b.pdf"}},
		{"docs.pdf.merge", "append b.pdf to a.pdf", nil},
		{"docs.pdf.merge", "metti b.pdf dopo a.pdf", nil},
		{"docs.pdf.merge", "merge a.pdf with notes.md and b.pdf", nil},
		{"docs.pdf.merge", "merge a.pdf b.pdf c.pdf", nil}, // the third would be lost
		{"docs.pdf.merge", "unisci a.pdf", nil},
		// The type says which one is the key, whatever the order.
		{"sec.cert.match", "does site.key match site.crt", map[string]string{"cert": "site.crt", "key": "site.key"}},
		{"sec.cert.match", "does a.pem match b.pem", nil},
		{"sec.cert.match", "compare a.pem and b.pem", nil}, // in order, but either can be the key

		// A number is a value when its unit, or its place, says so.
		{"media.image.resize", "resize photo.jpg to 800", map[string]string{"in": "photo.jpg", "pixels": "800"}},
		{"media.image.resize", "ridimensiona foto.jpg a 800px", map[string]string{"in": "foto.jpg", "pixels": "800"}},
		{"media.image.resize", "foto.jpg larga 1024 pixel", map[string]string{"in": "foto.jpg", "pixels": "1024"}},
		{"media.image.resize", "resize to 800 photo.jpg", map[string]string{"in": "photo.jpg", "pixels": "800"}},
		{"media.image.resize", "resize photo.jpg to 800 KB", map[string]string{"in": "photo.jpg"}},
		{"media.image.resize", "resize photo.jpg to 50%", map[string]string{"in": "photo.jpg"}},
		{"media.image.resize", "resize photo.jpg to 99999", map[string]string{"in": "photo.jpg"}},
		{"media.image.resize", "resize 2 photos", nil},
		{"media.image.resize", "resize photo.jpg 3", map[string]string{"in": "photo.jpg"}}, // three times?
		{"media.image.resize", "resize photo.jpg to 800px or 900px", map[string]string{"in": "photo.jpg"}},
		{"media.video.compress", "shrink demo.mp4 to 25 MB", map[string]string{"in": "demo.mp4"}},
		{"media.video.compress", "shrink demo.mp4 to 25", map[string]string{"in": "demo.mp4"}}, // of what?
		{"media.video.compress", "comprimi demo.mp4 crf 23", map[string]string{"in": "demo.mp4", "quality": "23"}},
		{"docs.pdf.images", "converti doc.pdf in png a 300 dpi", map[string]string{"in": "doc.pdf", "dpi": "300"}},
		{"app.docker.logs", "ultime 200 righe di log del container", map[string]string{"lines": "200"}},
	} {
		if got := ParamsIn(st.Recipes[c.id], c.query); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s in %q: got %v, want %v", c.id, c.query, got, c.want)
		}
	}
}

// Every core recipe has to be reachable with the words people use for it.
func TestEveryRecipeIsFoundByItsOwnPhrases(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range st.Order {
		if len(st.Recipes[id].Ask) == 0 {
			t.Errorf("%s has no phrase", id)
		}
		for _, q := range st.Recipes[id].Ask {
			if m := st.Search(q, "", false, "linux", "", 1); len(m) == 0 || m[0].ID != id {
				t.Errorf("%q should find %s, got %+v", q, id, m)
			}
		}
	}
}

// A file named in a question is the value of the recipe that reads that type,
// and never of one that does not.
func TestFilesInAQuestion(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		query, id string
		want      map[string]string
	}{
		{"comprimi ferie.mp4", "media.video.compress", map[string]string{"in": "ferie.mp4"}},
		{"trasforma note.md in pdf", "docs.md.pdf", map[string]string{"in": "note.md"}},
		{"converti ./Foto/IMG_1.HEIC in jpg", "media.image.convert", map[string]string{"in": "./Foto/IMG_1.HEIC", "format": "jpg"}},
		{"quando scade cert.pem", "sec.cert.file", map[string]string{"in": "cert.pem"}},
		{"controlla deploy.sh", "dev.shell.lint", map[string]string{"in": "deploy.sh"}}, // "sh" says it
		// fly.sh is a site before it is a script.
		{"quando scade il certificato di fly.sh", "net.tls.expiry", map[string]string{"host": "fly.sh"}},
		// An address is about the recipe that takes one, not about this machine.
		{"quali porte sono aperte sul server 10.0.0.5", "net.host.scan", map[string]string{"host": "10.0.0.5"}},
		{"quali porte sono aperte", "net.port.listen", nil},
		{"scarica il file https://example.com/a.zip", "net.file.download", map[string]string{"url": "https://example.com/a.zip"}},
		{"unisci a.pdf e b.pdf", "docs.pdf.merge", map[string]string{"first": "a.pdf", "second": "b.pdf"}},
		{"remove the gps from photo.jpg", "media.meta.strip", map[string]string{"in": "photo.jpg"}},
		{"resize photo.jpg to 800px", "media.image.resize", map[string]string{"in": "photo.jpg", "pixels": "800"}},
		// A leading dash would be an option of the tool.
		{"comprimi il video -x.mp4", "media.video.compress", nil},
	} {
		m := st.Search(c.query, "", false, "darwin", t.TempDir(), 3)
		if len(m) == 0 || m[0].ID != c.id || !reflect.DeepEqual(m[0].Params, c.want) {
			t.Errorf("%q: got %+v, want %s %v", c.query, m, c.id, c.want)
		}
		for _, x := range m {
			if c.query == "trasforma note.md in pdf" && x.ID == "docs.pdf.images" {
				t.Errorf("%q: %s only reads PDF files", c.query, x.ID)
			}
		}
	}
}

// Every recipe that writes a file says which one, or fab cannot protect it.
func TestAFileOfAnotherTypeIsRefused(t *testing.T) {
	st, err := Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]bool{"convertire certificato.pfx in pem": false, "convertire certificato.der in pem": true} {
		m := st.Search(q, "", false, "darwin", t.TempDir(), 0)
		if slices.ContainsFunc(m, func(x SearchMatch) bool { return x.ID == "sec.cert.pem" }) != want {
			t.Errorf("%q: sec.cert.pem proposed = %v", q, !want)
		}
	}
}

func TestRecipesThatTakeAnOutputDeclareIt(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for id, r := range st.Recipes {
		if _, ok := r.Params["out"]; ok && (!r.creates("out") || r.Risk != "mut") {
			t.Errorf("%s writes a file: it needs creates and risk mut", id)
		}
	}
}

func TestPreviewKeepsWhatIsStillToChoose(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := st.Preview("docs.md.docx", nil, "linux", t.TempDir()), "pandoc '<in>' -o document.docx"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := st.Preview("docs.md.docx", map[string]string{"in": "a b.md"}, "linux", t.TempDir()), "pandoc 'a b.md' -o document.docx"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAgentRecipes(t *testing.T) {
	pack := func(body string) []byte {
		return []byte(`{"schema":"fab-recipes-v1","pack":"p","version":"1","recipes":[{"id":"mail.search","domain":"mail","title":"Search the mail","ask":["cerca una mail"],"risk":"ro","network":"optional",` + body + `}]}`)
	}
	for _, bad := range []string{
		`"agent":{"server":"x"}`,
		`"agent":{"say":"x"}`,
		`"agent":{"server":"x","say":"y"},"variants":[{"os":["any"],"requires":[],"stages":[["true"]]}]`,
		`"agent":{"server":"x","say":"y"},"params":{"a":{"type":"path"}}`,
		`"variants":[]`,
		`"variants":[{"os":["any"],"requires":[],"creates":"{out}","stages":[["true"]]}]`,
	} {
		if _, err := ParseAndValidatePack(pack(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "recipes.json"), pack(`"agent":{"server":"l0-mail","say":"cerca"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	m := st.Search("cerca una mail", "", false, "linux", "", 1)
	if len(m) != 1 || m[0].ID != "mail.search" || m[0].Agent == nil || m[0].Ready {
		t.Fatalf("got %+v", m)
	}
	res, err := st.Resolve("mail.search", nil, "linux", "")
	if err != nil || res.RenderedCommand != "" || res.Ready {
		t.Fatalf("an agent recipe has no command: %+v, %v", res, err)
	}
}

func TestOverwrites(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.pdf", "page-1.png"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for creates, want := range map[string]string{
		"": "", "b.pdf": "", "other-*.png": "", "a.pdf": "a.pdf", "page-*.png": "page-1.png",
	} {
		res := ResolvedRecipe{}
		if creates != "" {
			res.Creates = filepath.Join(dir, creates)
		}
		if got := res.Overwrites(); (want == "") != (got == "") || want != "" && filepath.Base(got) != want {
			t.Errorf("%q: got %q, want %q", creates, got, want)
		}
	}
}

// A number and its unit are a value: they do not make a question less about a recipe.
func TestAMeasureIsNotASubject(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	plain := st.Search("resize photo.jpg", "", false, "linux", "", 1)
	sized := st.Search("resize photo.jpg to 800px", "", false, "linux", "", 1)
	if len(plain) == 0 || len(sized) == 0 || sized[0].ID != plain[0].ID || sized[0].Coverage < plain[0].Coverage {
		t.Errorf("got %+v, want the coverage of %+v", sized, plain)
	}
	if got := withoutValues("best local model for 16GB of RAM"); got != "best local model for 16GB of RAM" {
		t.Errorf("the memory is a subject: got %q", got)
	}
}

// "make a logo with a rocket" is about the recipe that makes logos, when what
// comes after "with" can be one of its values.
func TestWhatAThingIsMadeWith(t *testing.T) {
	dir := t.TempDir()
	pack := `{"schema":"fab-recipes-v1","pack":"p","version":"1","recipes":[{"id":"x.logo","domain":"media","title":"Draw a logo",
"ask":["make a logo","crea un logo"],"risk":"mut","network":"offline",
"params":{"shape":{"type":"pattern","default":"atom"},"out":{"type":"path","default":"logo.svg"}},
"variants":[{"os":["any"],"requires":[],"creates":"{out}","stages":[["logos","{shape}","{out}"]]}]}]}`
	if err := os.WriteFile(filepath.Join(dir, "recipes.json"), []byte(pack), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]bool{
		"make a logo with a rocket":           true,
		"crea un logo con un razzo":           true,
		"make a logo with a rocket in blue":   true,
		"make a pdf with a rocket":            false, // that recipe has no value for a rocket
		"what is wrong with a logo":           false,
		"which wine goes with fish":           false,
		"print the logo on a wall with paint": false, // the logo is only a part of it
	} {
		m := st.Search(q, "", false, "linux", "", 1)
		if got := len(m) > 0 && m[0].ID == "x.logo" && m[0].Coverage >= 0.9; got != want {
			t.Errorf("%q: got %+v, want the logo recipe: %v", q, m, want)
		}
	}
	for _, q := range []string{
		"make a logo bigger with paint",  // only partly about making one
		"make a favicon with two colors", // all about a recipe that has no value for it
	} {
		if id := st.madeWith(q); id != "" {
			t.Errorf("%q: got %s, want nothing", q, id)
		}
	}
}

// A value is data: it cannot become an option of the tool, a format of the tool or
// a pattern, and what a recipe writes is the file that it says.
func TestAValueDoesNotChangeTheCommand(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id     string
		params map[string]string
		want   string // in the error, "" when it is fine
	}{
		{"app.rsync.dryrun", map[string]string{"src": "--rsh=./evil.sh", "dst": "x:y"}, "option"},
		{"app.rsync.dryrun", map[string]string{"src": "./-a", "dst": "host:/y"}, ""},
		{"sys.file.find", map[string]string{"path": "-delete", "name": "x"}, "option"},
		{"media.image.resize", map[string]string{"in": "a.jpg", "out": "jpg:precious.jpg"}, "other than a file"},
		{"media.image.resize", map[string]string{"in": "a.jpg", "out": "b%03d.jpg"}, "%"},
		{"media.image.resize", map[string]string{"in": "a.jpg", "out": "./c:d.jpg"}, ""},
	} {
		r, ok := st.Recipes[c.id]
		if !ok {
			t.Fatalf("no recipe %s", c.id)
		}
		for k := range c.params {
			if _, ok := r.Params[k]; !ok {
				t.Fatalf("%s has no parameter %s", c.id, k)
			}
		}
		_, err := st.Resolve(c.id, c.params, "darwin", "")
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %v: got %v, want %q", c.id, c.params, err, c.want)
		}
	}
}

func TestOverwritesTakesTheValueLiterally(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a[1]-1.png"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	params := map[string]string{"in": filepath.Join(dir, "x.pdf"), "out": filepath.Join(dir, "a[1]")}
	for k := range params {
		if _, ok := st.Recipes["docs.pdf.images"].Params[k]; !ok {
			t.Fatalf("docs.pdf.images has no parameter %s: %v", k, ParamNames(st.Recipes["docs.pdf.images"]))
		}
	}
	res, err := st.Resolve("docs.pdf.images", params, "darwin", "")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(res.Overwrites()) != "a[1]-1.png" {
		t.Errorf("creates %s: the file that is there is not seen", res.Creates)
	}
}

func TestTheNextCommandCanBePasted(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := st.Resolve("sec.def0.scan", map[string]string{"path": ".;id>pasted"}, "darwin", "")
	if err != nil || len(res.Next) == 0 {
		t.Fatalf("got %+v, %v", res, err)
	}
	seen := false
	for _, e := range res.Next {
		if strings.Contains(e.Command, ";") {
			seen = true
			if !strings.Contains(e.Command, "'path=.;id>pasted'") {
				t.Errorf("not quoted: %s", e.Command)
			}
		}
	}
	if !seen {
		t.Error("no next command carries the value, so this test proves nothing")
	}
}

func TestRecipeNamesAreNames(t *testing.T) {
	ok := Recipe{ID: "a.b", Domain: "sys", Title: "t", Risk: "ro", Network: "offline", Variants: []Variant{{OS: []string{"darwin"}, Stages: [][]string{{"ls"}}}}}
	if err := validateRecipe(ok); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Recipe){
		"id":        func(r *Recipe) { r.ID = "a b" },
		"domain":    func(r *Recipe) { r.Domain = "$(id)" },
		"alias":     func(r *Recipe) { r.Aliases = []string{"x)"} },
		"parameter": func(r *Recipe) { r.Params = map[string]ParamSpec{"a;b": {Type: "string"}} },
		"remote":    func(r *Recipe) { r.Params = map[string]ParamSpec{"a": {Type: "host", Remote: true}} },
	} {
		bad := ok
		change(&bad)
		if err := validateRecipe(bad); err == nil {
			t.Errorf("a bad %s was accepted", name)
		}
	}
}

func TestAnOptionalPortIsTakenWhenItIsNamed(t *testing.T) {
	r := Recipe{Params: map[string]ParamSpec{"port": {Type: "port", Default: "443"}}}
	for q, want := range map[string]string{
		"certificato sulla porta 8443": "8443",
		"certificate on port 8443":     "8443",
		"i 20 certificati":             "", // not a port
	} {
		if got := ParamsIn(r, q)["port"]; got != want {
			t.Errorf("%q: got %q, want %q", q, got, want)
		}
	}
}

func TestNumbersThatGoNowhereAreSaid(t *testing.T) {
	for _, c := range []struct {
		query string
		taken map[string]string
		want  []string
	}{
		{"riduci foto.jpg del 50%", map[string]string{"in": "foto.jpg"}, []string{"50%"}},
		{"comprimi video.mp4 a 25 MB", map[string]string{"in": "video.mp4"}, []string{"25 MB"}},
		{"riduci foto.jpg a 800px", map[string]string{"pixels": "800"}, nil},
		{"taglia a 10MB", map[string]string{"size": "10MB"}, nil},
		{"chi usa la porta 8006?", map[string]string{"port": "8006"}, nil},
		{"quanto spazio ho", nil, nil},
		{"tls 1.3 su example.com", nil, []string{"1.3"}},
	} {
		if got := unusedNumbers(c.taken, c.query); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.query, got, c.want)
		}
	}
}

func TestAPackCannotCarryControlCharacters(t *testing.T) {
	hostile := "T" + string(rune(0x1b)) + "[2J" + string(rune(0x202e))
	raw, err := json.Marshal(Pack{Schema: "fab-recipes-v1", Pack: "p", Version: "1", Recipes: []Recipe{{
		ID: "a.b", Domain: "a", Title: hostile, Ask: []string{hostile}, Risk: "ro", Network: "offline",
		Variants: []Variant{{OS: []string{"any"}, Stages: [][]string{{"true"}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseAndValidatePack(raw)
	if err != nil {
		t.Fatal(err)
	}
	if r := p.Recipes[0]; r.Title != "T[2J" || r.Ask[0] != "T[2J" {
		t.Errorf("left dirty: %q %q", r.Title, r.Ask)
	}
}
