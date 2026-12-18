package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/output"
)

// withKnowledge gives the test its own small knowledge base and returns its
// directory.
func withKnowledge(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	src := t.TempDir()
	for name, content := range map[string]string{
		"airlock/snapshot-v1.json": `{"schema":"fabgpt-airlock-v1","generated_at":"2026-12-01T00:00:00Z"}`,
		"chunks/faq-security.json": `{
			"certificato-scaduto":["Rinnova con certbot, vedi [come](q/come/).\n\n` + "```bash\\ncertbot renew\\n```" + `"],
			"storage-pieno":["Cancella gli snapshot vecchi."],
				"compressione-video":["Un codec toglie quello che non si vede."],
			"docker-non-parte":["Guarda i log del demone."]}`,
		"faq-index.json": `{
			"lexicon":{"en_to_it":{"expired":"scaduto","certificate":"certificato"}},
			"entries":[
				{"id":"certificato-scaduto","question":"Certificato TLS scaduto: come evitarlo?","keywords":["rinnovo certificato"]},
				{"id":"storage-pieno","question":"Spazio su disco pieno: come liberarlo?","keywords":["spazio disco"]},
				{"id":"compressione-video","question":"Come funziona la compressione video?","keywords":["codec"]},
				{"id":"docker-non-parte","question":"Docker non parte: perché?","keywords":["docker permission denied"]}]}`,
		"commands.json": `{"cards":[
			{"id":"caa_dig","q":"Come leggo il record CAA?","keywords":["leggere record caa"],"cmd":"dig CAA example.com","note":""}]}`,
	} {
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := knowledge.SyncFromLocal(src, knowledge.DefaultDir()); err != nil {
		t.Fatal(err)
	}
	return knowledge.DefaultDir()
}

func TestAnyQuestionGetsAnAnswerOrAnHonestNo(t *testing.T) {
	withKnowledge(t)
	cfg := t.TempDir()
	for _, c := range []struct {
		args   string
		code   int
		stdout string
		stderr string
	}{
		{"come rinnovo il certificato", 0, "certbot renew", ""},
		{"my certificate expired", 0, "certbot renew", ""},
		{"docker non parte permission denied", 0, "Guarda i log del demone", ""}, // "docker" alone is a command
		{"chi usa la porta 8006", 0, "fab cmd net.port.owner port=8006 --exec", ""},
		{"resize photo.jpg to 800", 0, "fab cmd media.image.resize in=photo.jpg pixels=800 --exec --yes", ""},
		{"resize photo.jpg to 800", 0, "\n  optional: out=resized.jpg\n", ""}, // not pixels, the question has it
		{"resize photo.jpg", 0, "\n  optional: out=resized.jpg pixels=1280\n", ""},
		{"che mx ha example.com", 0, "fab --online cmd net.dns.records host=example.com type=MX --exec", ""},
		{"quanto spazio libero ho sul disco", 0, "fab cmd sys.disk.usage --exec", ""},
		{"ricetta della carbonara", 1, "", "no offline answer"},
		{"statsu", 1, "", `did you mean "status"`},
		{"instal lmget", 1, "", "fab install lmget"},
		{"gate --stict", 1, "", "did you mean --strict?"},
		{"--strict gate", 1, "", "try: fab gate --strict"},
		{"install lmgt", 1, "", "lmget"},
		{"tasks - spazio disco pieno", 0, "Cancella gli snapshot vecchi", ""}, // "tasks" is close to "ask", "-" is not a flag
		{"mcp server non compare", 1, "", "goes to fab ask"},
		{"come rinnovouncertificato", 0, "certbot renew", ""},
		{"come leggo un record CAA", 0, "net.dns.records", ""},
		{"open port 8080 firewall", 1, "", "fab cmd net.port.listen"}, // close, but it only looks
		{"certificate problem", 1, "", "fab ask certificato-scaduto"}, // not a reason to open certmate
		{"who is listening on my machine", 0, "fab cmd net.port.listen", ""},
		{"che cos'è un record CAA", 1, "", "fab ask cmd/caa_dig"},                       // a command does not explain
		{"media exercises to improve a photo for studying", 1, "", "no offline answer"}, // not "fab media"
		{"shrink a video", 0, "fab cmd media.video.compress", ""},
		{"cerca timeout dentro i file", 0, "fab cmd sys.file.grep text=timeout --exec", ""},
	} {
		code, stdout, stderr := runCLI(append([]string{"--config", cfg}, strings.Fields(c.args)...)...)
		if c.args == "--strict gate" {
			code, stdout, stderr = runCLI("--strict", "gate")
		}
		if code != c.code || !strings.Contains(stdout, c.stdout) || !strings.Contains(stderr, c.stderr) {
			t.Errorf("fab %s: exit %d\nstdout: %s\nstderr: %s", c.args, code, stdout, stderr)
		}
		if c.code == 1 && stdout != "" {
			t.Errorf("fab %s: failed and wrote to stdout: %s", c.args, stdout)
		}
	}
}

// A question never runs or copies a command. An option that would do it is not
// dropped in silence: the card is still shown, fab says what it did not do, gives
// the line that does it by id, and exits as a refusal.
func TestAQuestionSaysItDoesNotRunWhatItShows(t *testing.T) {
	withKnowledge(t)
	cfg := t.TempDir()
	for _, c := range []struct{ args, stdout, stderr string }{
		{"chi usa la porta 8006 --exec", "fab cmd net.port.owner port=8006 --exec", "  try: fab cmd net.port.owner port=8006 --exec\n"},
		{"chi usa --exec la porta 8006", "fab cmd net.port.owner port=8006 --exec", "  try: fab cmd net.port.owner port=8006 --exec\n"},
		{"--online chi usa la porta 8006 --exec", "fab cmd net.port.owner port=8006 --exec", "so --exec did nothing"},
		{"che mx ha example.com --exec", "fab --online cmd net.dns.records", "try: fab --online cmd net.dns.records host=example.com type=MX --exec\n"},
		{"resize photo.jpg to 800 --yes", "media.image.resize", "so --yes did nothing"},
		{"resize photo.jpg to 800 --exec --yes", "media.image.resize", "try: fab cmd media.image.resize in=photo.jpg pixels=800 --exec --yes\n"},
		{"chi usa la porta 8006 --copy", "fab cmd net.port.owner port=8006 --exec", "try: fab cmd net.port.owner port=8006 --copy\n"},
		{"certificato scaduto --exec", "certbot renew", "try: fab --online cmd net.tls.expiry host=<host> --exec\n"},
		{"ricetta della carbonara --exec", "", "try: fab cmd ricetta della carbonara\n"},
	} {
		code, stdout, stderr := runCLI(append([]string{"--config", cfg}, strings.Fields(c.args)...)...)
		said := strings.Contains(stderr, "ERR_USAGE: a question never") && strings.Contains(stderr, c.stderr)
		if code != 1 || !strings.Contains(stdout, c.stdout) || !said {
			t.Errorf("fab %s: exit %d\nstdout: %s\nstderr: %s", c.args, code, stdout, stderr)
		}
	}

	var env output.Envelope
	code, stdout, _ := runCLI("--json", "--config", cfg, "chi", "usa", "la", "porta", "8006", "--exec")
	if err := json.Unmarshal([]byte(stdout), &env); err != nil || code != 1 || env.OK || env.Error == nil ||
		env.Error.Code != output.ErrUsage || env.Error.Hint != "fab cmd net.port.owner port=8006 --exec" {
		t.Fatalf("exit %d, %v: %s", code, err, stdout)
	}
	if rep, _ := env.Data.(map[string]any)["report"].(map[string]any); rep["answered"] != true || rep["query"] != "chi usa la porta 8006" {
		t.Fatalf("the card is not in the envelope, or the flag is in its query: %s", stdout)
	}
}

// Who asks how something works gets the article, without a command next to it.
func TestAnExplanationComesWithoutACommand(t *testing.T) {
	withKnowledge(t)
	code, stdout, stderr := runCLI("--config", t.TempDir(), "come funziona la compressione video")
	if code != 0 || !strings.Contains(stdout, "Un codec toglie") || strings.Contains(stdout, "fab cmd") {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
}

// A link that only works on the site is noise in a terminal.
func TestAnExplanationNamesOnlyTheToolItIsAbout(t *testing.T) {
	withKnowledge(t)
	cfg := t.TempDir()
	reg := `{"schema":"fab-registry-v1","tools":[{"name":"vidpress","binary":"vidpress","layer":"infra","visibility":"private","description":"compressione video","install":{"method":"path"},"network":"offline"}]}`
	if err := os.WriteFile(filepath.Join(cfg, "registry.json"), []byte(reg), 0o600); err != nil {
		t.Fatal(err)
	}
	// Two words of its description are a hint, its name or more of it an answer.
	for q, want := range map[string]int{"exports yaml": 1, "exports yaml settings": 0, "open settingsctl": 0} {
		reg := strings.ReplaceAll(strings.ReplaceAll(reg, "vidpress", "settingsctl"), "compressione video", "exports yaml settings of a zone")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "registry.json"), []byte(reg), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, stdout, stderr := runCLI("--config", dir, q); code != want {
			t.Errorf("%q: exit %d, want %d\n%s%s", q, code, want, stdout, stderr)
		}
	}
	for q, want := range map[string]bool{"come funziona la compressione video": false, "compressione video": true} {
		if _, stdout, stderr := runCLI("--config", cfg, q); strings.Contains(stdout, "fab vidpress") != want {
			t.Errorf("%q: tool named = %v\n%s%s", q, !want, stdout, stderr)
		}
	}
}

func TestAnswerDropsSiteLinks(t *testing.T) {
	withKnowledge(t)
	_, stdout, _ := runCLI("--config", t.TempDir(), "certificato", "scaduto")
	if strings.Contains(stdout, "](q/") || !strings.Contains(stdout, "vedi come.") {
		t.Fatalf("site link left in the answer: %s", stdout)
	}
}

func TestAnswerJSON(t *testing.T) {
	withKnowledge(t)
	var env output.Envelope
	code, stdout, _ := runCLI("--json", "--config", t.TempDir(), "come", "rinnovo", "il", "certificato")
	if err := json.Unmarshal([]byte(stdout), &env); err != nil || code != 0 || !env.OK || env.Error != nil {
		t.Fatalf("exit %d, %v: %s", code, err, stdout)
	}
	code, stdout, _ = runCLI("--json", "--config", t.TempDir(), "ricetta", "della", "carbonara")
	env = output.Envelope{}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil || code != 1 || env.OK || env.Error == nil || env.Error.Code != output.ErrUsage {
		t.Fatalf("exit %d, %v: %s", code, err, stdout)
	}
}

// "No match" because a source is broken is not a "no match".
func TestBrokenKnowledgeIsReported(t *testing.T) {
	dir := withKnowledge(t)
	if err := os.WriteFile(filepath.Join(dir, "chunks", "faq-security.json"), []byte(`{"x":["altered"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"find", "certificato"}, {"certificato", "scaduto"}} {
		_, _, stderr := runCLI(append([]string{"--config", t.TempDir()}, args...)...)
		if !strings.Contains(stderr, "SHA256 mismatch") {
			t.Errorf("fab %v hid the altered knowledge base: %s", args, stderr)
		}
	}
}

func TestUnsyncedKnowledgeSaysHowToGetIt(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	_, _, stderr := runCLI("--config", t.TempDir(), "come", "rinnovo", "letsencrypt")
	if !strings.Contains(stderr, "fab --online airlock") {
		t.Fatalf("no hint on a fresh machine: %s", stderr)
	}
}
