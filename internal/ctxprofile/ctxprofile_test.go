package ctxprofile

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestStoreSaveLoadAndSecretGuard(t *testing.T) {
	cfg := t.TempDir()

	if err := ValidateNonSecretEnv("CERTMATE_TOKEN", "x"); err == nil {
		t.Fatal("expected ValidateNonSecretEnv to reject CERTMATE_TOKEN")
	}
	if err := ValidateNonSecretEnv("DB_PASSWORD", "x"); err == nil {
		t.Fatal("expected ValidateNonSecretEnv to reject DB_PASSWORD")
	}
	if err := ValidateNonSecretEnv("CERTMATE_URL", "https://certmate.local"); err != nil {
		t.Fatalf("unexpected error for non-secret key CERTMATE_URL: %v", err)
	}

	st, err := Load(cfg)
	if err != nil {
		t.Fatalf("Load empty failed: %v", err)
	}
	st.Profiles["homelab"] = Profile{
		Name:        "homelab",
		Description: "Local homelab cluster",
		Env: map[string]string{
			"CERTMATE_URL": "https://certmate.local",
			"PROXXX_NODE":  "node-1",
		},
		SecretRefs: map[string]string{
			"CERTMATE_TOKEN": "infisical://homelab/certmate/token",
		},
	}
	st.Active = "homelab"
	if err := Save(cfg, st); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	envForCert, err := ActiveEnvForTool(cfg, "CERTMATE_")
	if err != nil {
		t.Fatalf("ActiveEnvForTool failed: %v", err)
	}
	if len(envForCert) != 1 || envForCert[0] != "CERTMATE_URL=https://certmate.local" {
		t.Fatalf("unexpected filtered env: %v", envForCert)
	}
}

func TestWhatLooksLikeASecretIsRefusedAndNotRepeated(t *testing.T) {
	for _, c := range [][2]string{
		{"GITHUB_PAT", "x"}, {"DB_PASS", "hunter2"}, {"CERT_KEY", "x"}, {"DB_PWD", "x"}, {"X_AUTH", "x"}, {"SESSION_COOKIE", "x"},
		{"A", "ghp_FAKEFAKEFAKE"}, {"A", "sk-live-FAKEFAKE"}, {"A", "glpat-FAKEFAKEFAKE"}, {"A", "AKIAFAKEFAKEFAKE"},
		{"DATABASE_URL", "postgres://u:hunter2@db/x"}, {"A", "aB3dE5fG7hI9jK1lM3nO5pQ7rS9tU1vW"},
		{"bad key", "x"}, {"A;B", "x"}, {"", "x"},
	} {
		err := ValidateNonSecretEnv(c[0], c[1])
		if err == nil {
			t.Errorf("%s=%s was accepted", c[0], c[1])
		} else if len(c[1]) > 3 && strings.Contains(err.Error(), c[1]) {
			t.Errorf("the message repeats the value: %v", err)
		}
	}
	for _, c := range [][2]string{
		{"CERTMATE_URL", "https://certmate.local:8000/a"}, {"DATABASE_URL", "postgres://u@db/x"}, {"SSH_KEY_PATH", "~/.ssh/id"},
		{"IMAGE", "nginx@sha256:" + strings.Repeat("0a", 32)}, {"PATH", "/usr/bin"}, {"PWD", "/x"}, {"KEYBOARD", "it"}, {"MONKEY", "x"},
		{"DIR", "/Users/Me/Documents/Projects2026/something-Long-Enough"},
	} {
		if err := ValidateNonSecretEnv(c[0], c[1]); err != nil {
			t.Errorf("%s=%s: %v", c[0], c[1], err)
		}
	}
	for ref, ok := range map[string]bool{
		"infisical://prod/certmate/token": true, "file://~/x.env": true, "op://vault/item/field": true,
		"sk-live-FAKEFAKE": false, "hunter2": false, "https://u:hunter2@x/y": false, "vault://ghp_FAKEFAKEFAKE": false, "": false,
	} {
		if err := ValidateSecretRef("API_TOKEN", ref); (err == nil) != ok {
			t.Errorf("ref %q: %v", ref, err)
		}
	}
}

// A file written by an older version, or by hand, can hold anything.
func TestASecretThatIsInTheFileDoesNotComeOut(t *testing.T) {
	p := Profile{Name: "a", Description: "use ghp_FAKEFAKEFAKE", Env: map[string]string{"DB_PASS": "hunter2", "NODE": "n1"}, SecretRefs: map[string]string{"T": "hunter3", "U": "op://v/i"}}
	m := p.Masked()
	if m.Env["DB_PASS"] != Masked || m.SecretRefs["T"] != Masked || m.Description != Masked || m.Env["NODE"] != "n1" || m.SecretRefs["U"] != "op://v/i" {
		t.Errorf("got %+v", m)
	}
	if p.Env["DB_PASS"] != "hunter2" {
		t.Error("the profile itself was changed")
	}
}

func TestParallelChangesAreAllKept(t *testing.T) {
	cfg := t.TempDir()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			err := Update(cfg, func(st *Store) error {
				st.Profiles[fmt.Sprint("p", i)] = Profile{Name: fmt.Sprint("p", i)}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	st, err := Load(cfg)
	if err != nil || len(st.Profiles) != 20 {
		t.Fatalf("%d profiles of 20, %v", len(st.Profiles), err)
	}
}

func TestTheNameOfAVariableIsAName(t *testing.T) {
	for _, key := range []string{"", "a b", "1X", "X=Y", "X;id"} {
		if ValidateNonSecretEnv(key, "v") == nil {
			t.Errorf("env %q accepted", key)
		}
		if ValidateSecretRef(key, "op://v/i") == nil {
			t.Errorf("secret ref %q accepted", key)
		}
	}
}
