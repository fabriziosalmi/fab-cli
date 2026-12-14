package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
)

// "None is needed", says the README about the catalog. The exit code has to agree,
// or --verify-lock says the same of a binary that was replaced.
func TestDoctorFailsOnlyForWhatIsMissed(t *testing.T) {
	setup := func(t *testing.T) (cfg string, run func(args ...string) (int, string)) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		t.Setenv("PATH", t.TempDir())
		cfg = filepath.Join(t.TempDir(), "fab")
		if err := os.Mkdir(cfg, 0o700); err != nil {
			t.Fatal(err)
		}
		return cfg, func(args ...string) (int, string) {
			code, stdout, stderr := runCLI(append([]string{"--config", cfg, "doctor"}, args...)...)
			return code, stdout + stderr
		}
	}
	write := func(t *testing.T, path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("nothing installed", func(t *testing.T) {
		_, run := setup(t)
		for _, args := range [][]string{nil, {"--fast"}, {"--verify-lock"}, {"--audit-env"}} {
			if code, out := run(args...); code != 0 || !strings.Contains(out, "[missing] def0") || !strings.Contains(out, "none is needed") {
				t.Errorf("%v: exit %d\n%s", args, code, out)
			}
		}
	})
	t.Run("one that fab installed is gone", func(t *testing.T) {
		cfg, run := setup(t)
		lock, err := installer.LoadLockfile(cfg)
		if err != nil {
			t.Fatal(err)
		}
		lock.Entries["def0"] = installer.LockEntry{Name: "def0", Method: "binary", BinaryPath: "/nowhere/def0"}
		if err := installer.SaveLockfile(cfg, lock); err != nil {
			t.Fatal(err)
		}
		if code, out := run(); code != 1 {
			t.Errorf("exit %d\n%s", code, out)
		}
	})
	t.Run("one of the user is missing", func(t *testing.T) {
		cfg, run := setup(t)
		write(t, filepath.Join(cfg, "registry.json"), `{"schema":"fab-registry-v1","tools":[{"name":"mine","binary":"mine","layer":"infra","visibility":"private","description":"x","network":"offline","install":{"method":"path"}}]}`, 0o600)
		if code, out := run(); code != 1 || !strings.Contains(out, "[missing] mine") {
			t.Errorf("exit %d\n%s", code, out)
		}
	})
	t.Run("one of the catalog does not start", func(t *testing.T) {
		_, run := setup(t)
		write(t, filepath.Join(os.Getenv("PATH"), "def0"), "#!/bin/sh\nexit 3\n", 0o755)
		if code, out := run(); code != 1 || !strings.Contains(out, "[error]") {
			t.Errorf("exit %d\n%s", code, out)
		}
	})
}
