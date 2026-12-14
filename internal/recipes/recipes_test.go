package recipes

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/dispatch"
)

func TestCoreCatalogIntegrity(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatalf("Load core: %v", err)
	}
	if len(st.Recipes) != 78 {
		t.Fatalf("expected 78 core seed recipes, got %d", len(st.Recipes))
	}
	for id, r := range st.Recipes {
		for _, edge := range r.Next {
			if _, ok := st.Recipes[edge.ID]; !ok {
				t.Errorf("recipe %q references unknown next edge %q", id, edge.ID)
			}
		}
	}
}

// The catalog in the spec is the one in the binary.
func TestSpecListsTheCoreCatalog(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := os.ReadFile("../../docs/RECIPES_SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	_, catalog, ok := strings.Cut(string(spec), "\n## 6. ")
	if !ok {
		t.Fatal("docs/RECIPES_SPEC.md has no section 6")
	}
	if got := strings.Count(catalog, "\n| `"); got != len(st.Recipes) {
		t.Errorf("the spec lists %d recipes, the catalog has %d", got, len(st.Recipes))
	}
	for id, r := range st.Recipes {
		if !strings.Contains(catalog, fmt.Sprintf("\n| `%s` | %s |", id, r.Title)) {
			t.Errorf("the spec does not list %s with title %q", id, r.Title)
		}
	}
}

func TestParamValidatorsRejectInjection(t *testing.T) {
	badCases := []struct {
		typ string
		val string
	}{
		{"host", "example.com; rm -rf /"},
		{"host", "$(whoami).evil.com"},
		{"host", "foo bar"},
		{"port", "0"},
		{"port", "65536"},
		{"port", "443|id"},
		{"cidr", "999.0.0.0/24"},
		{"pid", "-1"},
		{"pid", "12;id"},
		{"iface", "eth0;id"},
		{"service", "nginx && id"},
		{"path", "/tmp/bad\x00path"},
		{"int", "abc"},
	}
	for _, tc := range badCases {
		if err := ValidateParamValue("p", ParamSpec{Type: tc.typ}, tc.val); err == nil {
			t.Errorf("expected type %q to reject %q", tc.typ, tc.val)
		}
	}

	goodCases := []struct {
		typ string
		val string
	}{
		{"host", "example.com"},
		{"host", "10.0.0.1"},
		{"port", "443"},
		{"cidr", "10.0.0.0/24"},
		{"pid", "1234"},
		{"iface", "en0"},
		{"service", "fabgpt-dev.service"},
		{"path", "/var/log/syslog"},
		{"pattern", "ERROR"},
		{"int", "50"},
	}
	for _, tc := range goodCases {
		if err := ValidateParamValue("p", ParamSpec{Type: tc.typ}, tc.val); err != nil {
			t.Errorf("expected type %q to accept %q, got %v", tc.typ, tc.val, err)
		}
	}
}

func TestOSAwareResolveAndGraphCycleSafety(t *testing.T) {
	st, err := Load("", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Resolve net.port.owner on darwin vs linux with empty binDir.
	resDarwin, err := st.Resolve("net.port.owner", map[string]string{"port": "8006"}, "darwin", t.TempDir())
	if err != nil {
		t.Fatalf("Resolve darwin: %v", err)
	}
	if !strings.Contains(resDarwin.RenderedCommand, "lsof") || !strings.Contains(resDarwin.RenderedCommand, "8006") {
		t.Fatalf("expected darwin lsof command, got %q", resDarwin.RenderedCommand)
	}

	resLinux, err := st.Resolve("net.port.owner", map[string]string{"port": "8006"}, "linux", t.TempDir())
	if err != nil {
		t.Fatalf("Resolve linux: %v", err)
	}
	if !strings.Contains(resLinux.RenderedCommand, "ss") || !strings.Contains(resLinux.RenderedCommand, "8006") {
		t.Fatalf("expected linux ss command, got %q", resLinux.RenderedCommand)
	}

	// Graph traversal from net.tls.expiry -> net.dns.trace -> net.tls.expiry must terminate cleanly with Cycle=true.
	g, err := st.BuildGraph("net.tls.expiry", map[string]string{"host": "example.com"}, 3)
	if err != nil {
		t.Fatalf("BuildGraph: %v", err)
	}
	if g.ID != "net.tls.expiry" || len(g.Children) == 0 {
		t.Fatalf("unexpected graph root: %+v", g)
	}
	foundCycle := false
	var walk func(n GraphNode)
	walk = func(n GraphNode) {
		if n.Cycle {
			foundCycle = true
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(*g)
	if !foundCycle {
		t.Fatalf("expected cycle detection in operational graph")
	}
}

func TestExecStagesMultiStagePipeShellFree(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code, err := ExecStages(
		context.Background(),
		"",
		[][]string{
			{"printf", "hello-fab\n"},
			{"tr", "a-z", "A-Z"},
		},
		nil,
		dispatch.ExecOptions{ScrubEnv: true},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
	if err != nil || code != 0 {
		t.Fatalf("ExecStages multi-stage failed: code=%d err=%v stderr=%s", code, err, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "HELLO-FAB" {
		t.Fatalf("expected HELLO-FAB, got %q", stdout.String())
	}
}

func TestThreeLayerMergeAndAirlockSync(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	airlockDir := filepath.Join(tmp, "airlock")
	cfgDir := filepath.Join(tmp, "cfg")
	_ = os.MkdirAll(srcDir, 0o750)
	_ = os.MkdirAll(cfgDir, 0o750)

	packJSON := `{
  "schema": "fab-recipes-v1",
  "pack": "homelab",
  "version": "1.0.0",
  "recipes": [
    {
      "id": "homelab.ping",
      "domain": "net",
      "title": "Custom homelab echo",
      "risk": "ro",
      "network": "offline",
      "params": {},
      "variants": [{"os": ["any"], "requires": ["echo"], "stages": [["echo", "homelab-ok"]]}]
    }
  ]
}`
	_ = os.WriteFile(filepath.Join(srcDir, "homelab.json"), []byte(packJSON), 0o600)

	rep, err := SyncFromLocal(srcDir, airlockDir)
	if err != nil {
		t.Fatalf("SyncFromLocal: %v", err)
	}
	if rep.TotalFiles != 1 || len(rep.Added) != 1 {
		t.Fatalf("unexpected sync report: %+v", rep)
	}

	st, err := Load(cfgDir, airlockDir)
	if err != nil {
		t.Fatalf("Load with airlock: %v", err)
	}
	r, ok := st.Recipes["homelab.ping"]
	if !ok || r.Source != "airlock:homelab" {
		t.Fatalf("expected airlock recipe homelab.ping, got ok=%v source=%q", ok, r.Source)
	}
}

func TestAirlockPacksNeedARecordedDigest(t *testing.T) {
	pack := func(id string) []byte {
		return []byte(`{"schema":"fab-recipes-v1","pack":"p","version":"1","recipes":[{"id":"` + id + `","domain":"x","title":"x","risk":"ro","network":"offline","variants":[{"os":["any"],"requires":["echo"],"stages":[["echo","x"]]}]}]}`)
	}
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "good.json"), pack("x.good"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncFromLocal(src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", dst); err != nil {
		t.Fatalf("a synced pack must load: %v", err)
	}

	planted := filepath.Join(dst, "planted.json")
	if err := os.WriteFile(planted, pack("x.planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", dst); err == nil || !strings.Contains(err.Error(), "not listed") {
		t.Fatalf("a planted pack holds runnable commands and must be refused, got %v", err)
	}
	// The next sync clears it.
	if _, err := SyncFromLocal(src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := Load("", dst); err != nil {
		t.Fatalf("sync must restore a clean state: %v", err)
	}
}

func TestPipelineExitCodes(t *testing.T) {
	run := func(stages ...[]string) int {
		code, err := ExecStages(context.Background(), "", stages, nil, dispatch.ExecOptions{}, strings.NewReader(""), io.Discard, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	if code := run([]string{"yes"}, []string{"head", "-1"}); code != 0 {
		t.Errorf("head closing the pipe early is not a failure, got %d", code)
	}
	if code := run([]string{"sh", "-c", "exit 3"}, []string{"cat"}); code != 3 {
		t.Errorf("an upstream failure must surface, got %d", code)
	}
}

// The stages of a pipeline run at the same time, one process each, so the
// number of stages is the number of processes a recipe can start at once.
func TestPipelineStagesAreCapped(t *testing.T) {
	run := func(n int) (string, error) {
		stages := make([][]string, n)
		for i := range stages {
			stages[i] = []string{"cat"}
		}
		var out bytes.Buffer
		_, err := ExecStages(context.Background(), "", stages, nil, dispatch.ExecOptions{}, strings.NewReader("ok"), &out, io.Discard)
		return out.String(), err
	}
	if out, err := run(maxPipelineStages); err != nil || out != "ok" {
		t.Fatalf("%d stages: output %q, error %v", maxPipelineStages, out, err)
	}
	if out, err := run(maxPipelineStages + 1); err == nil || out != "" {
		t.Fatalf("%d stages ran: output %q", maxPipelineStages+1, out)
	}
}

// Every recipe only looks at a machine: one that shares words with a request to
// change something, or with a complaint, is not the answer to it.
func TestAsideRecipesAreNotTheAnswer(t *testing.T) {
	store, err := Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		query, id string
		aside     bool
	}{
		{"open port 8080 firewall", "net.port.listen", true},
		{"which ports are open", "net.port.listen", false},
		{"who is listening on my machine", "net.port.listen", false},
		{"who uses port 8080", "net.port.owner", false},
		{"open proxmox cockpit", "pve.cockpit", false}, // it does open it
		{"docker non funziona", "app.docker.logs", true},
		{"my disk is full", "sys.disk.usage", false},
		{"container uses too much memory", "app.docker.stats", false},
		{"registra il dominio example.it", "net.domain.owner", true},
		{"who registered example.com", "net.domain.owner", false},
		{"renew the tls certificate of example.com", "net.tls.expiry", true},
		{"cambia formato a una foto", "media.image.convert", false}, // it does change it
		{"fai la favicon.ico dal logo.png", "media.image.favicon", false},
		{"why is my docker image so big", "media.image.resize", true},
		{"sign a pdf", "sec.cert.csr", true},
		{"vedere i record mx di example.com", "net.dns.records", false},
		{"le cartelle che mangiano spazio in /var", "sys.disk.top", false},
		{"how big is my usb drive", "sys.disk.top", true}, // no recipe is about usb, and it is a name
		{"zip a folder with a password", "sys.file.archive", true},
		{"zip a folder of this project", "sys.file.archive", false}, // where it is changes nothing
		{"zip a folder quickly", "sys.file.archive", false},         // no other recipe is about it
		{"docker occupa 60 giga, libera spazio", "sys.disk.usage", true},
		{"controllare se la porta 443 risponde su 10.0.0.5", "net.host.ping", true}, // neither the number nor the port
		{"estrarre le pagine da 3 a 7 di contratto.pdf", "docs.pdf.info", true},
		{"riduci foto.jpg del 50%", "media.image.resize", false}, // said to be left out, and still the command
		{"converti video.mov in mp4", "media.video.info", true},
		{"find large files on my mac", "sys.file.find", true},
		{"show my archives", "sys.file.archive", true}, // it writes one
		{"trova i file più grandi", "sys.file.find", true},
		{"trova un file sul mio pc", "sys.file.find", false},
	} {
		m := store.Search(c.query, "", false, "linux", t.TempDir(), 1)
		if len(m) != 1 || m[0].ID != c.id || m[0].Aside != c.aside || !c.aside && m[0].Coverage < 0.5 {
			t.Errorf("%q: %+v, want %s, aside %v", c.query, m, c.id, c.aside)
		}
	}
}

// A filter at the end of a pipeline must not turn "could not find out" into an
// answer.
func TestFiltersDoNotHideAFailure(t *testing.T) {
	store, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, in, want string
		code         int
	}{
		{"net.mail.auth", ";; ->>HEADER<<- opcode: QUERY, status: NOERROR, id: 1\nx.test. 300 IN TXT \"v=spf1 -all\"\n;; ->>HEADER<<- opcode: QUERY, status: NXDOMAIN, id: 2\n",
			"x.test. 300 IN TXT \"v=spf1 -all\"\nno DMARC record\n", 0},
		{"net.mail.auth", ";; ->>HEADER<<- opcode: QUERY, status: SERVFAIL, id: 1\n", ";; ->>HEADER<<- opcode: QUERY, status: SERVFAIL, id: 1\n", 1},
		{"net.mail.auth", ";; connection timed out; no servers could be reached\n", ";; connection timed out; no servers could be reached\n", 1},
		{"sec.cert.match", "    localKeyID: 52 ED\nsubject=CN=x.test\nsubject=CN=the CA\n", "the key belongs to this certificate: subject=CN=x.test\n", 0},
		{"sec.cert.match", "subject=CN=x.test\n", "", 1},
		{"sec.cert.match", "", "", 1},
	} {
		stages := store.Recipes[c.id].Variants[0].Stages
		var out bytes.Buffer
		code, err := ExecStages(context.Background(), "", stages[len(stages)-1:], &c.in, dispatch.ExecOptions{}, nil, &out, io.Discard)
		if err != nil || code != c.code || out.String() != c.want {
			t.Errorf("%s on %q: exit %d, %q, %v; want %d, %q", c.id, c.in, code, out.String(), err, c.code, c.want)
		}
	}
}

// A recipe with a name for its output says so in creates, or fab would let the
// tool write over a file. A request is two files, and the key has no copy.
func TestOutputsAreDeclared(t *testing.T) {
	store, err := Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	for id, r := range store.Recipes {
		if _, ok := r.Params["out"]; ok && !r.creates("out") {
			t.Errorf("%s writes {out} and does not declare it", id)
		}
	}
	for _, ext := range []string{".key", ".csr"} {
		out := filepath.Join(t.TempDir(), "request")
		res, err := store.Resolve("sec.cert.csr", map[string]string{"host": "x.test", "out": out}, "linux", "")
		if err != nil {
			t.Fatal(err)
		}
		if found := res.Overwrites(); found != "" {
			t.Errorf("nothing is there, got %q", found)
		}
		if err := os.WriteFile(out+ext, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if found := res.Overwrites(); found != out+ext {
			t.Errorf("%s is there, got %q", ext, found)
		}
	}
}

func packWith(id, alias, next string) string {
	edge := ""
	if next != "" {
		edge = `,"next":[{"id":"` + next + `"}]`
	}
	return `{"schema":"fab-recipes-v1","pack":"t","recipes":[{"id":"` + id + `","domain":"sys","title":"x","aliases":["` + alias + `"],"risk":"ro","network":"offline","variants":[{"os":["any"],"stages":[["echo","` + id + `"]]}]` + edge + `}]}`
}

// A shortcut that fab ships is not for a pack to take, whatever its ids sort like.
func TestAPackCannotTakeAShortcut(t *testing.T) {
	load := func(airlock, local string) *Store {
		t.Helper()
		st, err := Load("", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []struct{ pack, source string }{{airlock, "airlock:t"}, {local, SourceLocal}} {
			if p.pack == "" {
				continue
			}
			if err := st.mergePackBytes([]byte(p.pack), p.source); err != nil {
				t.Fatal(err)
			}
		}
		st.rebuildOrder()
		return st
	}
	for _, c := range []struct{ name, airlock, local, alias, want string }{
		{"one of fab", packWith("aaa.first", "disk", ""), packWith("aab.local", "DISK", ""), "disk", "sys.disk.usage"},
		{"one of the user", packWith("aaa.first", "mine", ""), packWith("zzz.local", "mine", ""), "mine", "zzz.local"},
		{"a new one", packWith("aaa.first", "mine", ""), "", "mine", "aaa.first"},
	} {
		if r, ok := load(c.airlock, c.local).LookupAlias(c.alias); !ok || r.ID != c.want {
			t.Errorf("%s: %q is %q, want %q", c.name, c.alias, r.ID, c.want)
		}
	}
}

// The command behind an id of fab is the one of fab, unless the user says otherwise.
func TestAPackCannotReplaceARecipe(t *testing.T) {
	const id = "sys.disk.usage"
	pack := []byte(packWith(id, "mine", ""))
	load := func(sources ...string) string {
		t.Helper()
		st, err := Load("", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range sources {
			if err := st.mergePackBytes(pack, source); err != nil {
				t.Fatal(err)
			}
		}
		return st.Recipes[id].Source
	}
	if got := load("airlock:t"); got != SourceCore {
		t.Errorf("after a pack it comes from %q", got)
	}
	if got := load("airlock:t", SourceLocal); got != SourceLocal {
		t.Errorf("after recipes.json it comes from %q", got)
	}

	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "packs")
	if err := os.WriteFile(filepath.Join(src, "p.json"), pack, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncFromLocal(src, dst); err == nil || !strings.Contains(err.Error(), id) {
		t.Errorf("sync: %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Error("the refused sync left something behind")
	}
}

// fab prints the next recipe as a line to paste in a shell.
func TestTheNextRecipeIsAName(t *testing.T) {
	if _, err := ParseAndValidatePack([]byte(packWith("a.b", "x", "c.d"))); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"c.d; rm -rf ~", "$(id)", "--exec"} {
		if _, err := ParseAndValidatePack([]byte(packWith("a.b", "x", bad))); err == nil || !strings.Contains(err.Error(), "next recipe of") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	passing := strings.Replace(packWith("a.b", "x", "c.d"), `{"id":"c.d"}`, `{"id":"c.d","pass":{"a; id":"1"}}`, 1)
	if _, err := ParseAndValidatePack([]byte(passing)); err == nil || !strings.Contains(err.Error(), "passes on") {
		t.Errorf("a parameter name: %v", err)
	}
}
