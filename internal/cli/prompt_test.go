package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChoose(t *testing.T) {
	for in, want := range map[string]int{"2\n": 2, " 3 \n": 3, "\n": 0, "0\n": 0, "4\n": 0, "-1\n": 0, "no\n": 0, "": 0} {
		var errOut strings.Builder
		if got := choose(context.Background(), IO{Stdin: strings.NewReader(in), Stderr: &errOut}, 3); got != want {
			t.Errorf("choose(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestPromptEndsWithTheContext(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close(); _ = r.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := readLine(ctx, r); err == nil {
		t.Error("readLine ignores the end of the context")
	}
}

// Scripts and agents must never meet a prompt.
func TestNoPromptWithoutATerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	if isTerminal(null) || isTerminal(strings.NewReader("")) {
		t.Error("/dev/null or a reader taken for a terminal")
	}
}

func TestZshHookKeepsQuestionsAsTyped(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ab"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for line, want := range map[string]string{
		`fab come rinnovo un certificato ?`: `fab come rinnovo un certificato `,
		`fab come rinnovo un certificato?`:  `fab come rinnovo un certificato`,
		`fab cos'è un WAF?`:                 `fab cos\'è un WAF`,
		`fab cos'è l'ACME`:                  `fab cos\'è l\'ACME`,
		`fab verify a?`:                     `fab verify a?`, // a file matches
		`fab x='a b'`:                       `fab x='a b'`,
		`fab ask "why?"`:                    `fab ask "why?"`,
		`fab gate; ls zz?`:                  `fab gate; ls zz?`,
		`ls zz?`:                            `ls zz?`,
	} {
		cmd := exec.Command(zsh, "-f", "-c", questionZsh+"\nBUFFER=$1; _fab_question_line; print -rn -- \"$BUFFER\"", "zsh", line)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8")
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != want {
			t.Errorf("%s\n got: %s (%v)\nwant: %s", line, out, err, want)
		}
	}
}
