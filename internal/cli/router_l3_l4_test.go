package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// configWithPricePack returns a config dir holding the fictional price pack.
func configWithPricePack(t *testing.T) string {
	t.Helper()
	cfgDir := t.TempDir()
	data, err := os.ReadFile(filepath.Join("..", "datapack", "testdata", "price.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfgDir, "datapacks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "datapacks", "price.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgDir
}

func TestRouterL3Datapacks(t *testing.T) {
	cfgDir := configWithPricePack(t)

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"price_vps_acme", []string{"price", "vps", "acme"}, "acme"},
		{"price_vps_eu", []string{"price", "vps", "eu"}, "initech"},
		{"price_vps", []string{"price", "vps"}, "VPS-1"},
		{"price_gpu", []string{"price", "gpu"}, "GPU-24"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := Run(append([]string{"--config", cfgDir}, tc.args...), IO{Stdout: &out, Stderr: &errBuf})
			if code != 0 {
				t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("expected %q in output, got %q", tc.want, out.String())
			}
		})
	}

	t.Run("price_json_envelope", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "--json", "price", "gpu", "--max", "price_eur_month=600"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		var env map[string]any
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		data, _ := env["data"].(map[string]any)
		if data["routed_via"] != "L3:datapack" {
			t.Fatalf("expected L3:datapack, got %v", data["routed_via"])
		}
	})
}

func TestRouterL4ChatBridge(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available on PATH")
	}
	cfgDir := t.TempDir()
	mockPath := filepath.Join(t.TempDir(), "tools.js")
	mock := `module.exports = {
		detect(q) {
			if (q === 'chmod 640') return { kind: 'chmod', label: 'Permessi 640', answer: 'rw-r-----' };
			return null;
		},
		connectors: {
			match(q) {
				if (q.startsWith('immagine ')) return { id: 'commons', label: 'Commons', params: {}, origins: ['https://commons.wikimedia.org'], dataSent: 'term' };
				if (q.startsWith('meteo ')) return { id: 'weather', label: 'Meteo: ' + q.slice(6), params: { city: q.slice(6) }, origins: ['https://api.open-meteo.com'], dataSent: 'city' };
				return null;
			},
			async execute(hit) { return { label: hit.label, answer: '21C soleggiato', meta: { oneShot: true } }; }
		}
	};`
	if err := os.WriteFile(mockPath, []byte(mock), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAB_CHAT_TOOLS_JS", mockPath)

	// 0. A command that does it comes before a lookup that needs the network.
	t.Run("command_before_blocked_connector", func(t *testing.T) {
		for q, want := range map[string]int{"immagine da convertire in webp": 0, "immagine di un gatto": 1} {
			var out, errBuf bytes.Buffer
			if code := Run([]string{"--config", cfgDir, q}, IO{Stdout: &out, Stderr: &errBuf}); code != want || want == 0 && !strings.Contains(out.String(), "media.image.convert") {
				t.Errorf("%q: exit %d, %s%s", q, code, out.String(), errBuf.String())
			}
		}
	})

	// 1. Offline tool via L4 bridge
	t.Run("offline_chmod", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "chmod", "640"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "rw-r-----") {
			t.Fatalf("expected rw-r-----, got %q", out.String())
		}
	})

	// 2. Live connector in airgap mode -> ERR_AIRGAP_BLOCKED with --online hint
	t.Run("meteo_airgap_blocked", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "meteo", "roma"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 1 {
			t.Fatalf("expected exit 1, got %d", code)
		}
		if !strings.Contains(errBuf.String(), "ERR_AIRGAP_BLOCKED") || !strings.Contains(errBuf.String(), "fab --online meteo roma") {
			t.Fatalf("expected ERR_AIRGAP_BLOCKED with --online hint, got %q", errBuf.String())
		}
	})

	// 3. Live connector in online mode -> executes cleanly
	t.Run("meteo_online_exec", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "--online", "meteo", "roma"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "21C soleggiato") {
			t.Fatalf("expected weather answer, got %q", out.String())
		}
	})

	// 4. fab search "meteo roma" in airgap -> escalates to L4 bridge with ERR_AIRGAP_BLOCKED hint
	t.Run("search_meteo_airgap", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "search", "meteo roma"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 1 {
			t.Fatalf("expected exit 1, got %d", code)
		}
		if !strings.Contains(errBuf.String(), "ERR_AIRGAP_BLOCKED") {
			t.Fatalf("expected ERR_AIRGAP_BLOCKED, got %q", errBuf.String())
		}
	})

	// 5. Trailing --online works on L4 bridge (`fab meteo roma --online`)
	t.Run("meteo_trailing_online", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", cfgDir, "meteo", "roma", "--online"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "21C soleggiato") {
			t.Fatalf("expected weather answer, got %q", out.String())
		}
	})

	// 6. fab find acme discovers L3 datapacks
	t.Run("find_hits_l3_datapack", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := Run([]string{"--config", configWithPricePack(t), "find", "acme"}, IO{Stdout: &out, Stderr: &errBuf})
		if code != 0 {
			t.Fatalf("expected exit 0, got %d stderr=%q", code, errBuf.String())
		}
		if !strings.Contains(out.String(), "datapacks:") || !strings.Contains(out.String(), "fab price acme") {
			t.Fatalf("expected datapack hit in fab find, got %q", out.String())
		}
	})
}

func TestTheLimitsReachTheChatTools(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available on PATH")
	}
	tools := filepath.Join(t.TempDir(), "tools.js")
	js := `module.exports = { detect() { return { kind: 'probe', label: 'probe', answer: 'proxy=' + (process.env.HTTPS_PROXY || 'absent') + ' tmp=' + process.env.TMPDIR }; } };`
	if err := os.WriteFile(tools, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAB_CHAT_TOOLS_JS", tools)
	cfg := t.TempDir()
	t.Chdir(t.TempDir())
	if code, stdout, stderr := runCLI("--config", cfg, "--airgap-strict", "probe", "this"); code != 0 || !strings.Contains(stdout, "proxy=http://127.0.0.1:0") {
		t.Errorf("--airgap-strict: %d %s%s", code, stdout, stderr)
	}

	// node's fetch does not read the proxy variables: only staying offline stops it.
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	defer srv.Close()
	live := filepath.Join(t.TempDir(), "live.js")
	js = `module.exports = { connectors: {
  match: () => ({ id: 'live', label: 'live', origins: ['` + srv.URL + `'], dataSent: 'q' }),
  execute: async () => ({ answer: 'status=' + (await fetch('` + srv.URL + `')).status }) } };`
	if err := os.WriteFile(live, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAB_CHAT_TOOLS_JS", live)
	if code, stdout, stderr := runCLI("--config", cfg, "--online", "probe", "this"); code != 0 || !strings.Contains(stdout, "status=200") || asked.Load() != 1 {
		t.Fatalf("--online alone: %d %s%s, %d requests", code, stdout, stderr, asked.Load())
	}
	if code, stdout, stderr := runCLI("--config", cfg, "--online", "--airgap-strict", "probe", "this"); code == 0 || !strings.Contains(stderr, "--airgap-strict keeps") || asked.Load() != 1 {
		t.Errorf("--online --airgap-strict: %d %s%s, %d requests", code, stdout, stderr, asked.Load())
	}
	t.Setenv("FAB_CHAT_TOOLS_JS", tools)

	if runtime.GOOS != "darwin" {
		return
	}
	if code, stdout, stderr := runCLI("--config", cfg, "--jail", "probe", "this"); code != 0 || !strings.Contains(stdout, "fab-jail-") {
		t.Errorf("--jail: %d %s%s", code, stdout, stderr)
	}
}
