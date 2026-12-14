//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestRecipesSpeakTheLanguageOfTheirTools runs every core recipe against the
// tools installed on this machine: a recipe whose arguments the tool does not
// know fails here. It uses the network (example.com) and depends on what is
// installed, so it only runs on request: make test-recipes.
func TestRecipesSpeakTheLanguageOfTheirTools(t *testing.T) {
	if os.Getenv("FAB_REAL_TOOLS") == "" {
		t.Skip("set FAB_REAL_TOOLS=1 (make test-recipes)")
	}
	bin, err := exec.LookPath("../bin/fab")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../internal/recipes/core.json")
	if err != nil {
		t.Fatal(err)
	}
	var pack struct {
		Recipes []struct {
			ID     string `json:"id"`
			Risk   string `json:"risk"`
			Params map[string]struct {
				Type     string   `json:"type"`
				Required bool     `json:"required"`
				Ext      []string `json:"ext"`
			} `json:"params"`
		} `json:"recipes"`
	}
	if err := json.Unmarshal(raw, &pack); err != nil {
		t.Fatal(err)
	}
	if bin, err = filepath.Abs(bin); err != nil {
		t.Fatal(err)
	}
	lab := makeLab(t)
	values := map[string]string{"host": "example.com", "port": "9", "pid": "1", "path": "..", "service": "fab-no-such-service", "int": "5",
		"url": "https://raw.githubusercontent.com/github/gitignore/main/LICENSE", "pattern": "fab"}
	// A public address is not ours to scan, and Tesseract always has English.
	special := map[string][]string{"net.host.scan": {"host=127.0.0.1"}, "net.host.ping": {"host=127.0.0.1"}, "docs.pdf.ocr": {"in=x.pdf", "lang=eng"},
		"net.ip.owner": {"ip=1.1.1.1"}, "sec.cert.match": {"cert=x.pem", "key=x.key"}}
	refused := regexp.MustCompile(`(?i)(unrecognized|unknown|invalid|no such) (sub)?(command|option|argument|flag)|unexpected argument|^usage:|while sandboxed|only valid|illegal option`)

	for _, r := range pack.Recipes {
		t.Run(r.ID, func(t *testing.T) {
			switch r.ID {
			case "pve.cockpit":
				t.Skip("interactive")
			case "sec.repo.gate":
				t.Skip("runs fab itself on this repository")
			case "net.copy.remote", "app.hf.download":
				t.Skip("writes to another machine, or downloads a model")
			}
			args := []string{"cmd", r.ID}
			readsFile := false // the file is there and is a good one: nothing but success will do
			for name, p := range r.Params {
				switch {
				case len(special[r.ID]) > 0 || !p.Required:
				case len(p.Ext) > 0:
					readsFile = true
					args = append(args, name+"=x."+p.Ext[0])
				default:
					args = append(args, name+"="+values[p.Type])
				}
			}
			args = append(args, special[r.ID]...)
			out, err := exec.Command(bin, append([]string{"--json"}, args...)...).Output()
			if err != nil {
				t.Fatalf("does not render: %v %s", err, out)
			}
			var env struct {
				Data struct {
					Resolved struct {
						Ready   bool       `json:"ready"`
						Stages  [][]string `json:"stages"`
						Creates string     `json:"creates"`
						Recipe  struct {
							Network string `json:"network"`
						} `json:"recipe"`
					} `json:"resolved"`
				} `json:"data"`
			}
			if err := json.Unmarshal(out, &env); err != nil {
				t.Fatal(err)
			}
			if !env.Data.Resolved.Ready {
				t.Skip("tool not installed")
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			flags := []string{}
			if env.Data.Resolved.Recipe.Network == "required" {
				flags = append(flags, "--online")
			}
			cmd := exec.CommandContext(ctx, bin, append(append(flags, args...), "--exec", "--yes")...)
			cmd.Dir = lab
			cmd.Env = append(os.Environ(), "GH_REPO=cli/cli")
			b, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatal("timed out")
			}
			for line := range strings.Lines(string(b)) {
				if err != nil && refused.MatchString(strings.TrimSpace(line)) {
					t.Fatalf("the tool refused the recipe: %s", line)
				}
			}
			if err != nil && (readsFile || len(special[r.ID]) > 0) {
				t.Fatalf("%v\n%s", err, b)
			}
			if creates := env.Data.Resolved.Creates; creates != "" {
				if found, _ := filepath.Glob(filepath.Join(lab, creates)); err != nil || len(found) == 0 {
					t.Fatalf("did not write %s: %v\n%s", creates, err, b)
				}
				// The second time the file is there, and fab must leave it alone.
				again := exec.Command(bin, append(append(flags, args...), "--exec", "--yes")...)
				again.Dir = lab
				if b, err := again.CombinedOutput(); err == nil || !strings.Contains(string(b), "already there") {
					t.Fatalf("wrote over %s: %v\n%s", creates, err, b)
				}
			}
		})
	}
}

// makeLab is a folder with one real file of each type that the recipes read.
func makeLab(t *testing.T) string {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("x.md", "# fab\n\nhello\n")
	write("x.json", `{"fab":1}`)
	write("x.txt", "fab\n")
	write("x.sh", "#!/bin/sh\necho fab\n")
	for _, line := range []string{
		"ffmpeg -v error -f lavfi -i testsrc=d=1:s=320x240 -f lavfi -i sine=d=1 -shortest x.mp4",
		"magick -size 2000x1000 gradient: x.jpg",
		"pandoc x.md -o x.pdf --pdf-engine=typst",
		"openssl req -x509 -newkey rsa:2048 -nodes -keyout x.key -out x.pem -days 2 -subj /CN=lab.test -addext subjectAltName=DNS:lab.test",
		"openssl x509 -in x.pem -outform DER -out x.der",
		"magick x.jpg x.png",
		"git init -q", "git add x.md", "git -c user.name=t -c user.email=t@example.com commit -qm x",
	} {
		argv := strings.Fields(line)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("%s: %v %s", line, err, out)
		}
	}
	cmd := exec.Command("sqlite3", "x.db", "create table fab(x)")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("sqlite3: %v %s", err, out)
	}
	return dir
}
