//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type gapsReport struct {
	Data struct {
		Questions int `json:"questions"`
		Shown     []struct {
			Question string `json:"question"`
			Times    int    `json:"times"`
			Wrong    bool   `json:"wrong"`
			Answered bool   `json:"answered"`
		} `json:"shown"`
	} `json:"data"`
}

func (s *sandbox) gaps() gapsReport {
	s.t.Helper()
	code, out, errOut := s.run("", nil, "--json", "gaps")
	var r gapsReport
	if err := json.Unmarshal([]byte(out), &r); err != nil || code != 0 {
		s.t.Fatalf("fab gaps: exit %d, %v\n%s%s", code, err, out, errOut)
	}
	return r
}

func TestANeedLeadsToItsTool(t *testing.T) {
	s := newSandbox(t)
	code, out, _ := s.run("", nil, "comprimi", "ferie.mp4")
	for _, want := range []string{"fab cmd media.video.compress in=ferie.mp4 --exec --yes", "ffmpeg ", " -i ferie.mp4 ", "missing on this machine: ffmpeg"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("exit %d, no %q in\n%s", code, want, out)
		}
	}
	if n := s.gaps().Data.Questions; n != 0 {
		t.Errorf("an answered question is not a gap: %d noted", n)
	}
}

// Half of the question is not enough: the other half may be the point.
func TestARecipeAboutSomethingElseIsNotAnAnswer(t *testing.T) {
	s := newSandbox(t)
	for _, q := range []string{"togli lo sfondo da una foto", "remove the background from a photo"} {
		if code, out, _ := s.run("", nil, q); code != 1 || out != "" {
			t.Errorf("%q: exit %d\n%s", q, code, out)
		}
	}
}

func TestARecipeDoesNotWriteOverAFile(t *testing.T) {
	s := newSandbox(t)
	s.writeExecutable("pandoc", "#!/bin/sh\necho written > \"$3\"\n")
	out := filepath.Join(t.TempDir(), "mine.docx")
	run := func() (int, string) {
		code, _, errOut := s.run("", nil, "cmd", "docs.md.docx", "in=x.md", "out="+out, "--exec", "--yes")
		return code, errOut
	}
	if code, errOut := run(); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if err := os.WriteFile(out, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, errOut := run()
	if b, _ := os.ReadFile(out); code != 1 || string(b) != "mine" || !strings.Contains(errOut, "already there") {
		t.Fatalf("exit %d, the file holds %q: %s", code, b, errOut)
	}
}

func TestAToolWithoutACommandIsForAnAgent(t *testing.T) {
	s := newSandbox(t)
	if err := os.MkdirAll(s.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pack := `{"schema":"fab-recipes-v1","pack":"local","version":"1","recipes":[{"id":"mail.search","domain":"mail","title":"Search the mail","ask":["cerca una mail"],"risk":"ro","network":"optional","agent":{"server":"l0-mail","tool":"search_threads","say":"cerca la mail di Rossi"}}]}`
	if err := os.WriteFile(filepath.Join(s.configDir, "recipes.json"), []byte(pack), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"cerca", "una", "mail"}, {"cmd", "mail.search"}} {
		code, out, _ := s.run("", nil, args...)
		if code != 0 || !strings.Contains(out, "l0-mail (search_threads)") || !strings.Contains(out, "cerca la mail di Rossi") || strings.Contains(out, "missing") {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
	if code, _, errOut := s.run("", nil, "cmd", "mail.search", "--exec"); code != 1 || !strings.Contains(errOut, "ERR_USAGE") || !strings.Contains(errOut, "l0-mail") {
		t.Errorf("--exec: exit %d, %s", code, errOut)
	}
}

func TestQuestionsWithoutAnAnswerAreNoted(t *testing.T) {
	s := newSandbox(t)
	for range 2 {
		if code, _, errOut := s.run("", nil, "ordina", "una", "pizza"); code != 1 || !strings.Contains(errOut, "fab gaps") {
			t.Fatalf("exit %d: the person is told that the question is noted: %s", code, errOut)
		}
	}
	s.run("", nil, "--json", "prenota un volo")
	if code, _, errOut := s.run("", []string{"FAB_NO_GAPS=1"}, "cucina", "una", "torta"); code != 1 || strings.Contains(errOut, "Noted") {
		t.Errorf("exit %d: %s", code, errOut)
	}
	s.run("", nil, "gaps", "add", "comprimi un video")
	s.run("", nil, "lsit") // a mistyped command is not a need

	r := s.gaps()
	if r.Data.Questions != 4 || len(r.Data.Shown) != 3 || r.Data.Shown[0].Question != "ordina una pizza" || r.Data.Shown[0].Times != 2 {
		t.Fatalf("got %+v", r)
	}
	for _, n := range r.Data.Shown {
		if n.Wrong != (n.Question == "comprimi un video") || n.Answered {
			t.Errorf("got %+v", n)
		}
	}

	// A recipe that comes later closes the need.
	if err := os.MkdirAll(s.configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pack := `{"schema":"fab-recipes-v1","pack":"local","version":"1","recipes":[{"id":"food.pizza","domain":"food","title":"Order a pizza","ask":["ordina una pizza"],"risk":"ro","network":"optional","agent":{"server":"pizza","say":"una margherita"}}]}`
	if err := os.WriteFile(filepath.Join(s.configDir, "recipes.json"), []byte(pack), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := s.gaps().Data.Shown[0]; !n.Answered {
		t.Errorf("it has an answer now: %+v", n)
	}

	if code, _, _ := s.run("", nil, "gaps", "clear", "9"); code != 1 {
		t.Errorf("there is no need 9: exit %d", code)
	}
	if code, out, _ := s.run("", nil, "gaps", "clear", "1"); code != 0 || !strings.Contains(out, "ordina una pizza") {
		t.Errorf("exit %d: %s", code, out)
	}
	if r := s.gaps(); r.Data.Questions != 2 {
		t.Errorf("got %+v", r)
	}
	if code, _, _ := s.run("", nil, "gaps", "clear"); code != 0 || s.gaps().Data.Questions != 0 {
		t.Errorf("the list is still there, exit %d", code)
	}
}
