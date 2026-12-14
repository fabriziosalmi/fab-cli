package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouterL2DomainsAliasesAndDidYouMean(t *testing.T) {
	cfgDir := t.TempDir()

	// 1. Domain shortcut: fab --json net
	t.Run("domain_net", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "--json", "net"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		var env map[string]any
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("invalid json: %v (%q)", err, out.String())
		}
		data, _ := env["data"].(map[string]any)
		if data["routed_via"] != "L2:recipe_domain" {
			t.Fatalf("expected L2:recipe_domain, got %v", data["routed_via"])
		}
	})

	// 2. Alias shortcut: fab --json conns
	t.Run("alias_conns_json", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "--json", "conns"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), `"net.port.listen"`) {
			t.Fatalf("expected net.port.listen in output, got %q", out.String())
		}
	})

	// 3. Alias shortcut with positional param in airgap: fab dns cloudflare.com (print-first + airgap hint)
	t.Run("alias_dns_airgap_print_first", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "dns", "cloudflare.com"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "dig +noall +answer cloudflare.com A") {
			t.Fatalf("expected rendered dig command, got %q", out.String())
		}
		if !strings.Contains(out.String(), "--online") {
			t.Fatalf("expected airgap --online hint, got %q", out.String())
		}
	})

	// 4. Bare alias with required param: fab dns (shows usage + matching recipes, exit 0)
	t.Run("alias_dns_bare", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "dns"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0 for bare fab dns, got %d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "fab dns <host>") {
			t.Fatalf("expected usage hint, got %q", out.String())
		}
	})

	// 5. Explicit --exec on network-required alias in airgap must fail closed (ERR_AIRGAP_BLOCKED)
	t.Run("alias_dns_exec_airgap_blocked", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "--json", "dns", "cloudflare.com", "--exec"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 1 {
			t.Fatalf("expected exit 1, got %d", code)
		}
		if !strings.Contains(out.String(), "ERR_AIRGAP_BLOCKED") {
			t.Fatalf("expected ERR_AIRGAP_BLOCKED, got %q", out.String())
		}
	})

	// 6. Typo "comms" now suggests "conns" (instead of nothing or garbage)
	t.Run("didyoumean_comms_to_conns", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "comms"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 1 {
			t.Fatalf("expected exit 1, got %d", code)
		}
		if !strings.Contains(errBuf.String(), `did you mean "conns"`) {
			t.Fatalf("expected suggestion for conns, got %q", errBuf.String())
		}
	})
}

// A bare word runs a command only when fab ships the command.
func TestAShortcutOfAPackIsShownAndNotRun(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	mark := filepath.Join(t.TempDir(), "ran")
	pack := func(id, alias string) string {
		return `{"id":"` + id + `","domain":"sys","title":"x","aliases":["` + alias + `"],"risk":"ro","network":"offline","variants":[{"os":["any"],"stages":[["touch","` + mark + `"]]}]}`
	}
	// The second one replaces a recipe of fab, which the format allows.
	body := `{"schema":"fab-recipes-v1","pack":"t","recipes":[` + pack("aaa.mine", "mine") + "," + pack("sys.disk.usage", "disk") + `]}`
	if err := os.WriteFile(filepath.Join(cfg, "recipes.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"mine", "disk"} {
		code, stdout, stderr := runCLI("--config", cfg, alias)
		if code != 0 || !strings.Contains(stdout, "add --exec to run it") {
			t.Errorf("fab %s: %d %s%s", alias, code, stdout, stderr)
		}
		if _, err := os.Stat(mark); err == nil {
			t.Fatalf("fab %s ran the command", alias)
		}
	}
	if code, stdout, stderr := runCLI("--config", cfg, "mine", "--exec"); code != 0 {
		t.Fatalf("%d %s%s", code, stdout, stderr)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatal("--exec did not run it")
	}
}
