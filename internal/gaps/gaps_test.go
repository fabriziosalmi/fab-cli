package gaps

import (
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func record(t *testing.T, dir string, questions ...string) {
	t.Helper()
	for i, q := range questions {
		if err := Record(dir, Entry{At: time.Unix(int64(1000+i), 0), Question: q}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNeedsGroupTheSameNeed(t *testing.T) {
	dir := t.TempDir()
	record(t, dir, "ordina una pizza", "togli lo sfondo da una foto", "Come tolgo lo sfondo dalla foto?", "togliere lo sfondo da foto", "crea un codice qr")
	entries, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	needs := Needs(entries)
	if len(needs) != 3 || needs[0].Times != 3 || needs[0].Question != "togliere lo sfondo da foto" || len(needs[0].Others) != 2 {
		t.Fatalf("got %+v", needs)
	}
	if needs[1].Question != "crea un codice qr" {
		t.Errorf("as many times asked: the last one comes first, got %q", needs[1].Question)
	}
	if err := Forget(dir, &needs[0]); err != nil {
		t.Fatal(err)
	}
	if left, _ := Load(dir); len(left) != 2 {
		t.Fatalf("got %+v", left)
	}
	if err := Forget(dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Errorf("an empty list leaves no file: %v", err)
	}
	if err := Forget(dir, nil); err != nil {
		t.Errorf("clearing an empty list: %v", err)
	}
}

func TestAWrongAnswerIsItsOwnNeed(t *testing.T) {
	n := Needs([]Entry{{Question: "visite del sito"}, {Question: "visite del sito", Wrong: true}})
	if len(n) != 2 {
		t.Fatalf("got %+v", n)
	}
}

func TestWhatIsWritten(t *testing.T) {
	dir := t.TempDir()
	record(t, dir, "usa password=hunter2 per entrare", "cos è ghp_abcdefghij0123456789KLMN", "due\nrighe \x1b[31mrosse", strings.Repeat("parola ", 100), " \n ")
	raw, err := os.ReadFile(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"hunter2", "ghp_", "\x1b", "\\u001b"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("%q is in the file", secret)
		}
	}
	entries, err := Load(dir)
	if err != nil || len(entries) != 4 {
		t.Fatalf("got %+v, %v", entries, err)
	}
	if n := len([]rune(entries[3].Question)); n > maxQuestion {
		t.Errorf("%d characters", n)
	}
	info, err := os.Stat(Path(dir))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
	// A long ordinary word is not a secret.
	record(t, dir, "precipitevolissimevolmente-lunghissimo")
	if entries, _ = Load(dir); strings.Contains(entries[4].Question, Hidden) {
		t.Errorf("got %q", entries[4].Question)
	}
}

func TestADamagedLineIsSkipped(t *testing.T) {
	dir := t.TempDir()
	record(t, dir, "uno")
	f, err := os.OpenFile(Path(dir), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{half\n")
	f.Close()
	record(t, dir, "due")
	if e, err := Load(dir); err != nil || len(e) != 2 {
		t.Fatalf("got %+v, %v", e, err)
	}
}

func TestTheListDoesNotGrowForever(t *testing.T) {
	dir := t.TempDir()
	record(t, dir, "vecchia")
	line := `{"at":"2026-01-01T00:00:00Z","question":"` + strings.Repeat("x ", 90) + `"}` + "\n"
	if err := os.WriteFile(Path(dir), []byte(strings.Repeat(line, maxSize/len(line)+2)), 0o600); err != nil {
		t.Fatal(err)
	}
	record(t, dir, "nuova")
	info, err := os.Stat(Path(dir))
	if err != nil || info.Size() > maxSize*2/3 {
		t.Fatalf("size %d, %v", info.Size(), err)
	}
	e, err := Load(dir)
	if err != nil || e[len(e)-1].Question != "nuova" {
		t.Fatalf("the new question is lost: %v", err)
	}
}

func TestTwoFabAtOnce(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if err := Record(dir, Entry{Question: "insieme"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if e, err := Load(dir); err != nil || len(e) != 50 {
		t.Fatalf("%d lines, %v", len(e), err)
	}
}

func TestHideSecrets(t *testing.T) {
	for q, want := range map[string]string{
		"connect to postgres://app:s3cret@db.example.com/x": "connect to postgres://[hidden]@db.example.com/x",
		"clone https://me:p@ss@git.example.com/a/b":         "clone https://[hidden]@git.example.com/a/b",
		"ssh root:hunter2@10.0.0.1":                         "ssh [hidden]@10.0.0.1",
		"curl -u admin:hunter2 http://x":                    "curl -u [hidden] http://x", // gitleaks:allow (an example)
		"the password is hunter2, why is it refused":        "the password is [hidden] why is it refused",
		"la password è pippo99 e non entra":                 "la password è [hidden] e non entra",
		"my password is: hunter2 and it fails":              "my password is: [hidden] and it fails",
		"la password è: correcthorse":                       "la password è: [hidden]",
		"curl -uadmin:s3cret http://x":                      "curl -u[hidden] http://x",
		"curl -su admin:hunter http://x":                    "curl -su [hidden] http://x",
		"curl -u 'admin:pa ss' http://x":                    "curl -u [hidden] http://x",
		"curl -su \"admin:pa ss\" http://x":                 "curl -su [hidden] http://x",
		"curl --user=admin:pass http://x":                   "curl --user=[hidden] http://x",
		"journalctl -fu nginx shows nothing":                "journalctl -fu nginx shows nothing",
		"journalctl -u nginx since 10:30":                   "journalctl -u nginx since 10:30",
		"git push -u origin main is refused":                "git push -u origin main is refused",
		"rsync -avu host:/data /backup":                     "rsync -avu host:/data /backup",
		"az vm list -output:json":                           "az vm list -output:json",
		"curl -u :tok3n http://x":                           "curl -u [hidden] http://x",
		"find / -user fab -name a":                          "find / -user fab -name a",
		"the password is wrong, what now":                   "the password is wrong, what now",
		"copy a file with scp to user@example.com":          "copy a file with scp to user@example.com",
		"what is on http://localhost:8080/a":                "what is on http://localhost:8080/a",
		"scp host:/tmp/a user@other:/tmp/b":                 "scp host:/tmp/a user@other:/tmp/b",
		"cron at 10:30 sends mail to a@example.com":         "cron at 10:30 sends mail to a@example.com",
	} {
		if got := hideSecrets(q); got != want {
			t.Errorf("%q became %q, want %q", q, got, want)
		}
	}
}
