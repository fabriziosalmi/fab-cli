package chatbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/dispatch"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
)

const mockToolsJS = `
module.exports = {
  detect(q) {
    if (q.startsWith('chmod ')) {
      return { kind: 'chmod', label: 'Permessi ' + q.slice(6), answer: '**chmod** ok' + String.fromCharCode(27) + '[2J' + String.fromCharCode(0x202e), suggest: [] };
    }
    return null;
  },
  connectors: {
    list: () => [],
    catalog: () => [{ id: 'weather', group: 'x', title: 'Meteo' + String.fromCharCode(27) + '[2J', example: 'meteo roma' }],
    match(q) {
      if (q.startsWith('meteo ')) {
        return {
          id: 'weather',
          label: 'Meteo: ' + q.slice(6),
          params: { city: q.slice(6) },
          origins: ['https://api.open-meteo.com'],
          dataSent: 'city'
        };
      }
      return null;
    },
    async execute(hit, opts) {
      return { label: hit.label, answer: '22C sereno', meta: { oneShot: !!(opts && opts.oneShot) } };
    }
  }
};
`

func TestBridgeOfflineToolAndAirgapGate(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available on PATH")
	}
	t.Setenv("FAB_CHAT_TOOLS_JS", "")

	dir := t.TempDir()
	toolsPath := filepath.Join(dir, "tools.js")
	if err := os.WriteFile(toolsPath, []byte(mockToolsJS), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(mockToolsJS))
	m := knowledge.Manifest{
		Schema: knowledge.ManifestSchema,
		Files:  map[string]string{"tools.js": hex.EncodeToString(sum[:])},
	}
	mb, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Offline tool matches in airgap mode
	res, matched, err := Query(context.Background(), dir, posture.Airgap, dispatch.ExecOptions{}, "chmod 640")
	if err != nil || !matched {
		t.Fatalf("expected offline match, matched=%v err=%v", matched, err)
	}
	if res.Kind != "offline_tool" || res.ID != "chmod" || res.Answer != "**chmod** ok[2J" {
		t.Fatalf("unexpected result: %+v", res)
	}

	if items, err := Catalog(context.Background(), dir); err != nil || len(items) != 1 || items[0].Title != "Meteo[2J" {
		t.Fatalf("catalog: %+v, %v", items, err)
	}

	// 2. Live connector is blocked in airgap mode with exact origins
	res, matched, err = Query(context.Background(), dir, posture.Airgap, dispatch.ExecOptions{}, "meteo roma")
	if err != nil || !matched {
		t.Fatalf("expected connector match in airgap, matched=%v err=%v", matched, err)
	}
	if res.Kind != "connector_blocked" || res.ID != "weather" || len(res.Origins) != 1 {
		t.Fatalf("expected connector_blocked with origin, got %+v", res)
	}

	// 3. Live connector runs in online mode
	res, matched, err = Query(context.Background(), dir, posture.Online, dispatch.ExecOptions{}, "meteo roma")
	if err != nil || !matched {
		t.Fatalf("expected connector live in online, matched=%v err=%v", matched, err)
	}
	if res.Kind != "connector_live" || !strings.Contains(res.Answer, "22C") {
		t.Fatalf("unexpected live result: %+v", res)
	}

	// 4. Tampered tools.js fails closed against manifest SHA256
	if err := os.WriteFile(toolsPath, []byte(mockToolsJS+"\n// tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Query(context.Background(), dir, posture.Airgap, dispatch.ExecOptions{}, "chmod 640"); err == nil || !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("expected SHA256 mismatch error, got %v", err)
	}
}

func writeBundle(t *testing.T, js string, listed bool) string {
	t.Helper()
	t.Setenv("FAB_CHAT_TOOLS_JS", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tools.js"), []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	m := knowledge.Manifest{Schema: knowledge.ManifestSchema, Files: map[string]string{}}
	if listed {
		sum := sha256.Sum256([]byte(js))
		m.Files["tools.js"] = hex.EncodeToString(sum[:])
	}
	mb, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestBundleMissingFromManifestDoesNotRun(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available on PATH")
	}
	_, matched, err := Query(context.Background(), writeBundle(t, mockToolsJS, false), posture.Airgap, dispatch.ExecOptions{}, "chmod 640")
	if matched || err == nil || !strings.Contains(err.Error(), "not listed") {
		t.Fatalf("an unlisted bundle must not run, matched=%v err=%v", matched, err)
	}
}

func TestBundleRunsWithoutNetworkAndWithoutSecrets(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available on PATH")
	}
	t.Setenv("CANARY_API_TOKEN", "canary-value")
	// The probe bypasses fetch on purpose: the limit must hold for any JS.
	js := `const cp = require('child_process');
module.exports = { detect() {
  const probe = "const s=require('net').connect(9,'192.0.2.1');s.setTimeout(1500,()=>{console.log('TIMEOUT');process.exit()});s.on('error',e=>{console.log(e.code);process.exit()})";
  const net = cp.spawnSync(process.execPath, ['-e', probe], { encoding: 'utf8' }).stdout.trim();
  return { kind: 'probe', label: 'probe', answer: 'net=' + net + ' token=' + (process.env.CANARY_API_TOKEN || 'absent') };
} };`
	res, matched, err := Query(context.Background(), writeBundle(t, js, true), posture.Airgap, dispatch.ExecOptions{}, "probe")
	if err != nil || !matched {
		t.Fatalf("matched=%v err=%v", matched, err)
	}
	if !strings.Contains(res.Answer, "token=absent") {
		t.Errorf("the bundle sees caller credentials: %s", res.Answer)
	}
	if netguard.Status().Enforced() && !strings.Contains(res.Answer, "net=EPERM") {
		t.Errorf("the bundle reached the network in airgap: %s", res.Answer)
	}
}

// A limit that is asked for and not applied is worse than an error.
func TestBundleRunsUnderTheLimitsThatAreAskedFor(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not available on PATH")
	}
	js := `const fs = require('fs');
module.exports = { detect() {
  let out = 'written';
  try { fs.writeFileSync(process.env.HOME + '/escaped', 'x'); } catch (e) { out = e.code; }
  return { kind: 'probe', label: 'probe', answer: 'file=' + out + ' proxy=' + (process.env.HTTPS_PROXY || 'absent') };
} };`
	dir := writeBundle(t, js, true)
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	ask := func(limits dispatch.ExecOptions) string {
		t.Helper()
		res, matched, err := Query(context.Background(), dir, posture.Airgap, limits, "probe")
		if err != nil || !matched {
			t.Fatalf("matched=%v err=%v", matched, err)
		}
		return res.Answer
	}
	if got := ask(dispatch.ExecOptions{}); got != "file=written proxy=absent" {
		t.Fatalf("without limits: %s", got)
	}
	if got := ask(dispatch.ExecOptions{AirgapStrict: true}); !strings.Contains(got, "proxy=http://127.0.0.1:0") {
		t.Errorf("--airgap-strict: %s", got)
	}
	if runtime.GOOS != "darwin" {
		if _, _, err := Query(context.Background(), dir, posture.Airgap, dispatch.ExecOptions{Jail: true}, "probe"); err == nil {
			t.Error("a jail that is not there must be an error")
		}
		return
	}
	if got := ask(dispatch.ExecOptions{Jail: true}); !strings.Contains(got, "file=EPERM") {
		t.Errorf("--jail: %s", got)
	}
}
