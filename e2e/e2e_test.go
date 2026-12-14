//go:build e2e

package e2e

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

type sandbox struct {
	t         *testing.T
	bin       string
	home      string
	configDir string
	dataDir   string
	binDir    string
	extraPath string
}

type envelope struct {
	Schema  string          `json:"schema"`
	Command string          `json:"command"`
	OK      bool            `json:"ok"`
	Posture string          `json:"posture"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	fabBin := os.Getenv("FAB_E2E_BIN")
	if fabBin == "" {
		fabBin = filepath.Join("..", "bin", "fab")
	}
	absBin, err := filepath.Abs(fabBin)
	if err != nil {
		t.Fatalf("resolve fab binary: %v", err)
	}
	if _, err := os.Stat(absBin); err != nil {
		t.Fatalf("fab binary not found at %s (run 'make build' first): %v", absBin, err)
	}

	root := t.TempDir()
	home := filepath.Join(root, "home")
	xdgCfg := filepath.Join(root, "xdg-config")
	xdgData := filepath.Join(root, "xdg-data")
	extraPath := filepath.Join(root, "path-bin")
	for _, d := range []string{home, xdgCfg, xdgData, extraPath} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	return &sandbox{
		t:         t,
		bin:       absBin,
		home:      home,
		configDir: filepath.Join(xdgCfg, "fab"),
		dataDir:   filepath.Join(xdgData, "fab"),
		binDir:    filepath.Join(xdgData, "fab", "bin"),
		extraPath: extraPath,
	}
}

func (s *sandbox) env(extra ...string) []string {
	// Strictly isolated environment: fake HOME, XDG dirs, controlled PATH.
	base := []string{
		"HOME=" + s.home,
		"XDG_CONFIG_HOME=" + filepath.Dir(s.configDir),
		"XDG_DATA_HOME=" + filepath.Dir(s.dataDir),
		"PATH=" + s.extraPath + ":/usr/bin:/bin",
	}
	return append(base, extra...)
}

func (s *sandbox) writeLocalRegistry(jsonContent string) {
	s.t.Helper()
	if err := os.MkdirAll(s.configDir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.configDir, "registry.json"), []byte(jsonContent), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sandbox) writeExecutable(name, script string) string {
	s.t.Helper()
	p := filepath.Join(s.extraPath, name)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		s.t.Fatal(err)
	}
	return p
}

func (s *sandbox) run(stdin string, extraEnv []string, args ...string) (int, string, string) {
	s.t.Helper()
	cmd := exec.Command(s.bin, args...)
	cmd.Env = s.env(extraEnv...)
	cmd.Stdin = strings.NewReader(stdin)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			s.t.Fatalf("exec failed: %v", err)
		}
	}
	return code, outBuf.String(), errBuf.String()
}

func makeTarGz(t *testing.T, filename string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: filename,
		Mode: 0o755,
		Size: int64(len(content)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func snapshotDir(dir string) map[string]string {
	snap := make(map[string]string)
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		snap[p] = fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
		return nil
	})
	return snap
}

func TestE2EAirgapEnforcement(t *testing.T) {
	sb := newSandbox(t)
	sb.writeExecutable("netonly", "#!/bin/sh\necho online-reached\n")
	sb.writeLocalRegistry(`{
  "schema": "fab-registry-v1",
  "tools": [{
    "name": "netonly",
    "aliases": ["no"],
    "binary": "netonly",
    "layer": "infra",
    "visibility": "private",
    "description": "Network required tool",
    "install": {"method": "path"},
    "network": "required"
  }]
}`)

	// 1. Default airgap blocks network=required tool and install/upgrade.
	for _, args := range [][]string{
		{"--json", "no"},
		{"--json", "install", "scanprivacy"},
		{"--json", "upgrade", "scanprivacy"},
	} {
		code, stdout, _ := sb.run("", nil, args...)
		if code != 1 {
			t.Fatalf("args %v: expected exit 1, got %d", args, code)
		}
		var env envelope
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("args %v: invalid json: %v\n%s", args, err, stdout)
		}
		if env.OK || env.Error == nil || env.Error.Code != "ERR_AIRGAP_BLOCKED" || env.Posture != "airgap" {
			t.Fatalf("args %v: expected ERR_AIRGAP_BLOCKED in airgap, got %+v", args, env)
		}
	}

	// 2. Explicit --online and FAB_ONLINE=1 allow dispatch.
	code, stdout, _ := sb.run("", nil, "--online", "no")
	if code != 0 || strings.TrimSpace(stdout) != "online-reached" {
		t.Fatalf("--online failed: code=%d stdout=%q", code, stdout)
	}
	code, stdout, _ = sb.run("", []string{"FAB_ONLINE=1"}, "no")
	if code != 0 || strings.TrimSpace(stdout) != "online-reached" {
		t.Fatalf("FAB_ONLINE=1 failed: code=%d stdout=%q", code, stdout)
	}

	// 3. Break-test: non-loopback FAB_TEST_API_BASE must be rejected fail-closed.
	code, stdout, _ = sb.run("", []string{"FAB_TEST_API_BASE=https://evil.example.com"}, "--json", "--online", "install", "proxxx")
	if code != 1 {
		t.Fatalf("non-loopback override expected exit 1, got %d", code)
	}
	var env envelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if env.Error == nil || env.Error.Code != "ERR_USAGE" {
		t.Fatalf("expected ERR_USAGE for non-loopback override, got %+v", env)
	}
}

func TestE2EPassThroughSignalsAndPlugins(t *testing.T) {
	sb := newSandbox(t)
	sb.writeExecutable("streamtool", `#!/bin/sh
read line
echo "out:$line|args:$*"
echo "err-stream" >&2
exit 42
`)
	sb.writeLocalRegistry(`{
  "schema": "fab-registry-v1",
  "tools": [{
    "name": "streamtool",
    "aliases": ["st"],
    "binary": "streamtool",
    "layer": "infra",
    "visibility": "private",
    "description": "Stdio and exit code tester",
    "install": {"method": "path"},
    "network": "offline"
  }]
}`)

	// 1. Stdin/stdout/stderr, untouched sub-tool flags (--json, --online, --bogus), exact exit code 42.
	code, stdout, stderr := sb.run("payload-123\n", nil, "st", "--json", "--online", "--bogus")
	if code != 42 {
		t.Fatalf("expected exit 42, got %d", code)
	}
	if strings.TrimSpace(stdout) != "out:payload-123|args:--json --online --bogus" {
		t.Fatalf("unexpected stdout: %q", stdout)
	}
	if strings.TrimSpace(stderr) != "err-stream" {
		t.Fatalf("unexpected stderr: %q", stderr)
	}

	// 2. PATH plugin discovery (fab-<name>).
	sb.writeExecutable("fab-ping", "#!/bin/sh\necho \"pong:$*\"\nexit 9\n")
	code, stdout, _ = sb.run("", nil, "ping", "alpha", "beta")
	if code != 9 || strings.TrimSpace(stdout) != "pong:alpha beta" {
		t.Fatalf("plugin discovery failed: code=%d stdout=%q", code, stdout)
	}

	// 3. SIGINT forwarding -> exit 130 (resetting SIGINT to SIG_DFL inside the
	// child so the test works even when run under a non-interactive runner that
	// inherits SIG_IGN for SIGINT).
	sb.writeExecutable("fab-sleeper", `#!/usr/bin/env python3
import signal, time
signal.signal(signal.SIGINT, signal.SIG_DFL)
print("READY", flush=True)
time.sleep(10)
`)
	cmd := exec.Command(sb.bin, "sleeper")
	cmd.Env = sb.env()
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	scanner := bufio.NewScanner(stdoutPipe)
	if !scanner.Scan() || scanner.Text() != "READY" {
		t.Fatalf("sleeper did not emit READY (err=%v)", scanner.Err())
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("send SIGINT: %v", err)
	}
	err = cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 130 {
		t.Fatalf("expected exit code 130 after SIGINT, got err=%v", err)
	}
}

func TestE2EBinaryInstallAndSHA256BreakTests(t *testing.T) {
	sb := newSandbox(t)

	goodBin := []byte("#!/bin/sh\necho \"hello-from-installed-tool:$*\"\n")
	goodArchive := makeTarGz(t, "ghdemo", goodBin)
	goodSum := sha256.Sum256(goodArchive)
	goodHex := hex.EncodeToString(goodSum[:])

	tamperedArchive := append([]byte(nil), goodArchive...)
	tamperedArchive[len(tamperedArchive)-1] ^= 0xff // flip 1 byte

	glBin := []byte("#!/bin/sh\necho \"hello-from-gitlab-tool\"\n")
	glArchive := makeTarGz(t, "gldemo", glBin)
	glSum := sha256.Sum256(glArchive)
	glHex := hex.EncodeToString(glSum[:])

	assetGH := fmt.Sprintf("ghdemo_1.0.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	assetGL := fmt.Sprintf("gldemo_2.0.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fabriziosalmi/ghdemo/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.0.0",
				"assets": []map[string]string{
					{"name": assetGH, "browser_download_url": srv.URL + "/dl/" + assetGH},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/repos/fabriziosalmi/badsum/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.0.0",
				"assets": []map[string]string{
					{"name": assetGH, "browser_download_url": srv.URL + "/dl/tampered.tar.gz"},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/repos/fabriziosalmi/nosum/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.0.0",
				"assets": []map[string]string{
					{"name": assetGH, "browser_download_url": srv.URL + "/dl/" + assetGH},
				},
			})
		case "/api/v4/projects/fab/gldemo/releases":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"tag_name": "v2.0.0",
				"assets": map[string]any{
					"links": []map[string]string{
						{"name": assetGL, "direct_asset_url": srv.URL + "/dl/" + assetGL},
						{"name": "SHA256SUMS", "direct_asset_url": srv.URL + "/dl/gl-sums.txt"},
					},
				},
			}})
		case "/dl/" + assetGH:
			_, _ = w.Write(goodArchive)
		case "/dl/tampered.tar.gz":
			_, _ = w.Write(tamperedArchive)
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", goodHex, assetGH)
		case "/dl/" + assetGL:
			_, _ = w.Write(glArchive)
		case "/dl/gl-sums.txt":
			fmt.Fprintf(w, "%s  %s\n", glHex, assetGL)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sb.writeLocalRegistry(`{
  "schema": "fab-registry-v1",
  "tools": [
    {
      "name": "ghdemo", "aliases": ["ghd"], "binary": "ghdemo", "layer": "infra", "visibility": "private",
      "description": "Good GitHub binary", "install": {"method": "binary", "forge": "github", "repo": "fabriziosalmi/ghdemo"}, "network": "offline"
    },
    {
      "name": "badsum", "aliases": [], "binary": "badsum", "layer": "infra", "visibility": "private",
      "description": "Tampered binary", "install": {"method": "binary", "forge": "github", "repo": "fabriziosalmi/badsum"}, "network": "offline"
    },
    {
      "name": "nosum", "aliases": [], "binary": "nosum", "layer": "infra", "visibility": "private",
      "description": "No checksum binary", "install": {"method": "binary", "forge": "github", "repo": "fabriziosalmi/nosum"}, "network": "offline"
    },
    {
      "name": "gldemo", "aliases": ["gld"], "binary": "gldemo", "layer": "infra", "visibility": "private",
      "description": "Good GitLab binary", "install": {"method": "binary", "forge": "gitlab.example.com", "repo": "fab/gldemo"}, "network": "offline"
    }
  ]
}`)

	apiEnv := []string{"FAB_TEST_API_BASE=" + srv.URL}

	// 1. Valid GitHub install + immediate dispatch via alias.
	code, stdout, stderr := sb.run("", apiEnv, "--json", "--online", "install", "ghd")
	if code != 0 {
		t.Fatalf("ghdemo install failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	code, stdout, _ = sb.run("", nil, "ghd", "arg1")
	if code != 0 || strings.TrimSpace(stdout) != "hello-from-installed-tool:arg1" {
		t.Fatalf("dispatch after install failed: code=%d stdout=%q", code, stdout)
	}

	// 2. Break-test: 1-byte tampered archive MUST fail closed and leave no binary.
	code, _, _ = sb.run("", apiEnv, "--json", "--online", "install", "badsum")
	if code != 1 {
		t.Fatalf("tampered archive expected exit 1, got %d", code)
	}
	if _, err := os.Stat(filepath.Join(sb.binDir, "badsum")); !os.IsNotExist(err) {
		t.Fatal("tampered binary must not exist in managed bin dir")
	}

	// 3. Break-test: missing checksum MUST fail closed.
	code, _, _ = sb.run("", apiEnv, "--json", "--online", "install", "nosum")
	if code != 1 {
		t.Fatalf("missing checksum expected exit 1, got %d", code)
	}
	if _, err := os.Stat(filepath.Join(sb.binDir, "nosum")); !os.IsNotExist(err) {
		t.Fatal("unverified binary must not exist in managed bin dir")
	}

	// 4. Valid self-hosted GitLab release install + dispatch.
	code, stdout, stderr = sb.run("", apiEnv, "--json", "--online", "install", "gld")
	if code != 0 {
		t.Fatalf("gldemo install failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	code, stdout, _ = sb.run("", nil, "gld")
	if code != 0 || strings.TrimSpace(stdout) != "hello-from-gitlab-tool" {
		t.Fatalf("gitlab tool dispatch failed: code=%d stdout=%q", code, stdout)
	}
}

func TestE2EUVDelegationIsolated(t *testing.T) {
	sb := newSandbox(t)
	logFile := filepath.Join(sb.home, "uv-calls.log")
	// Like uv: it says where it puts the programs, and puts one there.
	uvBin := filepath.Join(sb.home, "uv-bin")
	sb.writeExecutable("uv", fmt.Sprintf("#!/bin/sh\nif [ \"$2\" = dir ]; then echo %q; exit; fi\necho \"$*\" >> %q\nmkdir -p %q\nprintf '#!/bin/sh\\n' > %q/scanprivacy\nchmod +x %q/scanprivacy\n", uvBin, logFile, uvBin, uvBin, uvBin))

	code, stdout, stderr := sb.run("", nil, "--json", "--online", "install", "scanprivacy")
	if code != 0 {
		t.Fatalf("uv install failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	code, stdout, stderr = sb.run("", nil, "--json", "--online", "upgrade", "scanprivacy")
	if code != 0 {
		t.Fatalf("uv upgrade failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	linesBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read uv log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(linesBytes)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 uv calls, got %d: %v", len(lines), lines)
	}
	if lines[0] != "tool install git+https://github.com/fabriziosalmi/scanprivacy.git" {
		t.Fatalf("unexpected install call: %q", lines[0])
	}
	if lines[1] != "tool install --force git+https://github.com/fabriziosalmi/scanprivacy.git" {
		t.Fatalf("unexpected upgrade call: %q", lines[1])
	}
}

func TestE2ERegistryBreakTestsAndZeroHostContamination(t *testing.T) {
	realHome, _ := os.UserHomeDir()
	beforeCfg := snapshotDir(filepath.Join(realHome, ".config", "fab"))
	beforeData := snapshotDir(filepath.Join(realHome, ".local", "share", "fab"))

	sb := newSandbox(t)

	// 1. Duplicate alias break-test.
	sb.writeLocalRegistry(`{
  "schema": "fab-registry-v1",
  "tools": [{
    "name": "dup", "aliases": ["pve"], "binary": "dup", "layer": "infra", "visibility": "private",
    "description": "dup", "install": {"method": "path"}, "network": "offline"
  }]
}`)
	code, stdout, _ := sb.run("", nil, "--json", "list")
	if code != 1 {
		t.Fatalf("duplicate alias expected exit 1, got %d", code)
	}
	var env envelope
	_ = json.Unmarshal([]byte(stdout), &env)
	if env.Error == nil || env.Error.Code != "ERR_REGISTRY_INVALID" {
		t.Fatalf("expected ERR_REGISTRY_INVALID, got %+v", env)
	}

	// 2. Reserved native command collision break-test.
	sb.writeLocalRegistry(`{
  "schema": "fab-registry-v1",
  "tools": [{
    "name": "hijack", "aliases": ["doctor"], "binary": "hijack", "layer": "infra", "visibility": "private",
    "description": "hijack", "install": {"method": "path"}, "network": "offline"
  }]
}`)
	code, stdout, _ = sb.run("", nil, "--json", "list")
	if code != 1 {
		t.Fatalf("reserved collision expected exit 1, got %d", code)
	}
	_ = json.Unmarshal([]byte(stdout), &env)
	if env.Error == nil || env.Error.Code != "ERR_REGISTRY_INVALID" {
		t.Fatalf("expected ERR_REGISTRY_INVALID, got %+v", env)
	}

	// 3. Zero contamination check on real host config/data dirs.
	afterCfg := snapshotDir(filepath.Join(realHome, ".config", "fab"))
	afterData := snapshotDir(filepath.Join(realHome, ".local", "share", "fab"))
	if fmt.Sprint(beforeCfg) != fmt.Sprint(afterCfg) {
		t.Fatalf("real ~/.config/fab was modified during isolated E2E test")
	}
	if fmt.Sprint(beforeData) != fmt.Sprint(afterData) {
		t.Fatalf("real ~/.local/share/fab was modified during isolated E2E test")
	}
}

func TestE2EStartupBenchmark(t *testing.T) {
	// Prediction: median startup latency of compiled Go binary bin/fab version < 25ms on darwin/arm64.
	sb := newSandbox(t)
	const runs = 20
	durations := make([]time.Duration, 0, runs)

	for i := 0; i < runs; i++ {
		start := time.Now()
		code, _, _ := sb.run("", nil, "version")
		elapsed := time.Since(start)
		if code != 0 {
			t.Fatalf("run %d failed with code %d", i, code)
		}
		durations = append(durations, elapsed)
	}

	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	median := durations[runs/2]
	p95 := durations[(runs*95)/100]
	t.Logf("bin/fab version startup (%d runs): min=%v median=%v p95=%v max=%v",
		runs, durations[0], median, p95, durations[runs-1])

	if median > 50*time.Millisecond {
		t.Fatalf("startup overhead too high: median=%v (limit 50ms)", median)
	}
}

func TestE2ECompactMiddleware(t *testing.T) {
	sb := newSandbox(t)
	sb.writeExecutable("fab-noisy", "#!/bin/sh\necho noisy-output\n")

	// Break-test: without l0-compressor, --compact must fail closed (ERR_TOOL_MISSING).
	code, stdout, _ := sb.run("", nil, "--json", "--compact", "noisy")
	if code != 1 {
		t.Fatalf("expected exit 1 without l0-compressor, got %d", code)
	}
	var env envelope
	_ = json.Unmarshal([]byte(stdout), &env)
	if env.Error == nil || env.Error.Code != "ERR_TOOL_MISSING" {
		t.Fatalf("expected ERR_TOOL_MISSING, got %+v", env)
	}

	// With mock l0-compressor on isolated PATH, --compact wraps command cleanly.
	sb.writeExecutable("l0-compressor", "#!/bin/sh\necho \"COMPRESSED:$*\"\nexit 7\n")
	code, stdout, _ = sb.run("", nil, "--compact", "noisy", "--flag")
	if code != 7 {
		t.Fatalf("expected compressed exit code 7, got %d", code)
	}
	if !strings.HasPrefix(strings.TrimSpace(stdout), "COMPRESSED:-- ") || !strings.HasSuffix(strings.TrimSpace(stdout), "fab-noisy --flag") {
		t.Fatalf("unexpected l0-compressor invocation: %q", stdout)
	}
}

func TestE2EGateAndShipGuardrails(t *testing.T) {
	sb := newSandbox(t)
	repoDir := filepath.Join(sb.home, "sample-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Decommissioned repo -> both gate and ship must refuse.
	sb.writeExecutable("git-infra", `#!/bin/sh
echo '{"name":"sample-repo","status":0,"decommissioned":{"at":"2026-12-14T11:33:39.983Z"}}'
`)
	code, _, _ := sb.run("", nil, "--json", "gate", "--repo", "sample-repo", "--dir", repoDir)
	if code != 1 {
		t.Fatalf("expected gate exit 1 for decommissioned repo, got %d", code)
	}
	code, _, _ = sb.run("", nil, "--json", "ship", "--repo", "sample-repo", "--dir", repoDir)
	if code != 1 {
		t.Fatalf("expected ship exit 1 for decommissioned repo, got %d", code)
	}

	// 2. Status 1 repo with passing registered test command -> ship passes.
	sb.writeExecutable("git-infra", `#!/bin/sh
if [ "$1" = "test" ]; then
  echo '{"name":"sample-repo","status":1,"targets":[{"env":"mac-locale","test":"echo ship-ok"}]}'
else
  echo '{"name":"sample-repo","status":1}'
fi
`)
	code, stdout, stderr := sb.run("", nil, "--json", "ship", "--repo", "sample-repo", "--dir", repoDir)
	if code != 0 {
		t.Fatalf("expected ship exit 0 for status 1 repo, got %d stdout=%s stderr=%s", code, stdout, stderr)
	}
	var env envelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil || !env.OK {
		t.Fatalf("unexpected ship json: %s (err=%v)", stdout, err)
	}
}

func TestE2EAirlockAndOfflineKnowledge(t *testing.T) {
	sb := newSandbox(t)

	// 1. Remote airlock without --online must be blocked by airgap.
	code, stdout, _ := sb.run("", nil, "--json", "airlock")
	if code != 1 {
		t.Fatalf("expected airlock remote blocked in airgap, got %d", code)
	}
	var env envelope
	_ = json.Unmarshal([]byte(stdout), &env)
	if env.Error == nil || env.Error.Code != "ERR_AIRGAP_BLOCKED" {
		t.Fatalf("expected ERR_AIRGAP_BLOCKED, got %+v", env)
	}

	// 2. Local airlock --source works 100% offline in airgap posture.
	src := filepath.Join(sb.home, "faq-src")
	if err := os.MkdirAll(filepath.Join(src, "airlock"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "chunks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "airlock", "snapshot-v1.json"),
		[]byte(`{"schema":"fabgpt-airlock-v1","generated_at":"2026-11-29T00:00:00Z","tables":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	chunk := "{\"cos-e-un-waf\":[\"Un WAF ispeziona traffico L7.\\n\\n```bash\\ncurl -I https://example.com\\n```\"]}"
	if err := os.WriteFile(filepath.Join(src, "chunks", "faq-security.json"), []byte(chunk), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := sb.run("", nil, "--json", "airlock", "--source", src)
	if code != 0 {
		t.Fatalf("airlock --source failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// 3. Offline ask, code, and porta in default airgap mode.
	code, stdout, _ = sb.run("", nil, "--json", "ask", "waf")
	if code != 0 || !strings.Contains(stdout, "cos-e-un-waf") {
		t.Fatalf("fab ask failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "--json", "code", "waf")
	if code != 0 || !strings.Contains(stdout, "curl -I https://example.com") {
		t.Fatalf("fab code failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "--json", "porta", "8006")
	if code != 0 || !strings.Contains(stdout, "Proxmox VE") {
		t.Fatalf("fab porta failed: code=%d stdout=%s", code, stdout)
	}
}

func TestE2EExplainAndMCPServer(t *testing.T) {
	sb := newSandbox(t)

	// Seed offline knowledge via airlock --source.
	src := filepath.Join(sb.home, "faq-src")
	_ = os.MkdirAll(filepath.Join(src, "airlock"), 0o755)
	_ = os.MkdirAll(filepath.Join(src, "chunks"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "airlock", "snapshot-v1.json"),
		[]byte(`{"schema":"fabgpt-airlock-v1","generated_at":"2026-11-29T00:00:00Z","tables":{}}`), 0o644)
	_ = os.WriteFile(filepath.Join(src, "chunks", "faq-security.json"),
		[]byte("{\"sql-injection\":[\"Usa query parametrizzate.\\n\\n```python\\ncur.execute(sql, (val,))\\n```\"]}"), 0o644)

	code, _, stderr := sb.run("", nil, "airlock", "--source", src)
	if code != 0 {
		t.Fatalf("airlock seed failed: code=%d stderr=%s", code, stderr)
	}

	// 1. Pipe SARIF 2.1.0 into fab explain (0 bytes network).
	sarif := `{"version":"2.1.0","runs":[{"results":[{"ruleId":"SQLI-01","level":"error","message":{"text":"SQL injection detected"}}]}]}`
	code, stdout, stderr := sb.run(sarif, nil, "--json", "explain")
	if code != 0 || !strings.Contains(stdout, "sql-injection") || !strings.Contains(stdout, "cur.execute") {
		t.Fatalf("fab explain failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// 2. Drive compiled bin/fab mcp over real stdio JSON-RPC 2.0.
	rpcInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fab_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fab_explain","arguments":{"payload":"SQL injection detected"}}}`,
	}, "\n") + "\n"

	code, stdout, stderr = sb.run(rpcInput, nil, "mcp", "--compact")
	if code != 0 {
		t.Fatalf("fab mcp failed: code=%d stderr=%s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 MCP responses, got %d:\n%s", len(lines), stdout)
	}
	if !strings.Contains(lines[0], `"protocolVersion":"2024-11-05"`) {
		t.Fatalf("unexpected MCP initialize response: %s", lines[0])
	}
	if !strings.Contains(lines[2], `"posture": "airgap"`) && !strings.Contains(lines[2], `\"posture\": \"airgap\"`) {
		t.Fatalf("unexpected MCP fab_status response: %s", lines[2])
	}
	if !strings.Contains(lines[3], "sql-injection") {
		t.Fatalf("unexpected MCP fab_explain response: %s", lines[3])
	}
}

func TestE2EEUCheckStrictWithoutTools(t *testing.T) {
	sb := newSandbox(t)
	for _, c := range []struct{ flag, verdict string }{{"", "NOT CHECKED  coverage=0/3"}, {"--strict", "FAIL  coverage=0/3"}} {
		args := []string{"--online", "eu-check", "example.eu"}
		if c.flag != "" {
			args = append(args, c.flag)
		}
		if code, stdout, stderr := sb.run("", nil, args...); code != 1 || !strings.Contains(stdout, c.verdict) {
			t.Errorf("eu-check %s: exit %d, want %q in\n%s%s", c.flag, code, c.verdict, stdout, stderr)
		}
	}
}

func TestE2EEUCheckAndCtxProfiles(t *testing.T) {
	sb := newSandbox(t)

	// 1. eu-check must be blocked in default airgap posture.
	code, stdout, _ := sb.run("", nil, "--json", "eu-check", "example.eu")
	if code != 1 {
		t.Fatalf("eu-check expected exit 1 in airgap, got %d", code)
	}
	var env envelope
	_ = json.Unmarshal([]byte(stdout), &env)
	if env.Error == nil || env.Error.Code != "ERR_AIRGAP_BLOCKED" {
		t.Fatalf("expected ERR_AIRGAP_BLOCKED, got %+v", env)
	}

	// 2. eu-check with --online runs scanprivacy + agssh + certmate.
	sb.writeExecutable("scanprivacy", "#!/bin/sh\necho \"privacy-pass:$*\"\nexit 0\n")
	sb.writeExecutable("agssh", "#!/bin/sh\necho \"agssh-pass:$*\"\nexit 0\n")
	sb.writeExecutable("certmate", "#!/bin/sh\necho \"certmate-pass:url=$CERTMATE_URL args=$*\"\nexit 0\n")

	code, stdout, stderr := sb.run("", nil, "--json", "--online", "eu-check", "example.eu")
	if code != 0 || !strings.Contains(stdout, "privacy-pass") || !strings.Contains(stdout, "agssh-pass") || !strings.Contains(stdout, "certmate-pass") {
		t.Fatalf("eu-check --online failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// 3. ctx secret guard break-test: plaintext secret key in --env must be rejected.
	code, stdout, _ = sb.run("", nil, "--json", "ctx", "set", "prod", "--env", "CERTMATE_TOKEN=plaintext-secret")
	if code != 1 {
		t.Fatalf("expected plaintext secret rejection, got code %d", code)
	}
	_ = json.Unmarshal([]byte(stdout), &env)
	if env.Error == nil || env.Error.Code != "ERR_USAGE" {
		t.Fatalf("expected ERR_USAGE for plaintext secret, got %+v", env)
	}

	// 4. ctx set + use injects matching env_prefix into dispatched tool.
	code, _, stderr = sb.run("", nil, "ctx", "set", "prod",
		"--desc", "Production profile",
		"--env", "CERTMATE_URL=https://certmate.prod.local",
		"--secret-ref", "CERTMATE_TOKEN=infisical://prod/certmate/token")
	if code != 0 {
		t.Fatalf("ctx set failed: code=%d stderr=%s", code, stderr)
	}
	code, _, stderr = sb.run("", nil, "ctx", "use", "prod")
	if code != 0 {
		t.Fatalf("ctx use failed: code=%d stderr=%s", code, stderr)
	}

	code, stdout, stderr = sb.run("", nil, "certmate", "health")
	if code != 0 || !strings.Contains(stdout, "url=https://certmate.prod.local") {
		t.Fatalf("active ctx env not injected into dispatched tool: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestE2EEd25519VerifyAndBreakTests(t *testing.T) {
	sb := newSandbox(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub2, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	artifact := filepath.Join(sb.home, "bundle.tar.gz")
	sigFile := filepath.Join(sb.home, "bundle.tar.gz.sig")
	payload := []byte("signed-release-artifact-v1")
	sig := ed25519.Sign(priv, payload)
	_ = os.WriteFile(artifact, payload, 0o600)
	_ = os.WriteFile(sigFile, []byte(hex.EncodeToString(sig)+"\n"), 0o600)

	// 1. Valid offline Ed25519 verification in default airgap posture.
	code, stdout, stderr := sb.run("", nil, "--json", "verify", artifact, "--sig", sigFile, "--pubkey", hex.EncodeToString(pub))
	if code != 0 || !strings.Contains(stdout, `"status": "VALID"`) {
		t.Fatalf("fab verify valid failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// 2. Break-test: wrong public key must fail closed with exit 1.
	code, stdout, _ = sb.run("", nil, "--json", "verify", artifact, "--sig", sigFile, "--pubkey", hex.EncodeToString(pub2))
	if code != 1 || !strings.Contains(stdout, `"status": "FAILED"`) {
		t.Fatalf("fab verify wrong key expected exit 1 FAILED, got code=%d stdout=%s", code, stdout)
	}

	// 3. Break-test: 1-byte tampered artifact must fail closed with exit 1.
	payload[len(payload)-1] ^= 0xff
	_ = os.WriteFile(artifact, payload, 0o600)
	code, stdout, _ = sb.run("", nil, "--json", "verify", artifact, "--sig", sigFile, "--pubkey", hex.EncodeToString(pub))
	if code != 1 || !strings.Contains(stdout, `"status": "FAILED"`) {
		t.Fatalf("fab verify tampered expected exit 1 FAILED, got code=%d stdout=%s", code, stdout)
	}
}

func TestE2ERepoDocsAirlockAndMCP(t *testing.T) {
	sb := newSandbox(t)
	src := filepath.Join(sb.home, "repodocs-src")
	_ = os.MkdirAll(filepath.Join(src, "certmate"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "certmate", "certmate-512.md"), []byte("CertMate compact summary 512"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "certmate", "certmate-1024.md"), []byte("CertMate detailed summary 1024"), 0o644)

	// 1. Offline airlock --repodocs in airgap posture.
	code, stdout, stderr := sb.run("", nil, "--json", "airlock", "--repodocs", src)
	if code != 0 || !strings.Contains(stdout, `"total_files": 2`) {
		t.Fatalf("airlock --repodocs failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// 2. CLI fab repo --list and fab repo certmate --tokens 512.
	code, stdout, _ = sb.run("", nil, "--json", "repo", "--list")
	if code != 0 || !strings.Contains(stdout, `"certmate"`) {
		t.Fatalf("fab repo --list failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "--json", "repo", "certmate", "--tokens", "512")
	if code != 0 || !strings.Contains(stdout, "CertMate compact summary 512") {
		t.Fatalf("fab repo certmate --tokens 512 failed: code=%d stdout=%s", code, stdout)
	}

	// 3. MCP fab_repo tool over stdio.
	rpc := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fab_repo","arguments":{"repo":"certmate","tokens":1024}}}` + "\n"
	code, stdout, stderr = sb.run(rpc, nil, "mcp")
	if code != 0 || !strings.Contains(stdout, "CertMate detailed summary 1024") {
		t.Fatalf("fab mcp fab_repo failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

func TestE2ESmallWorldsSmartDispatchAndIsolation(t *testing.T) {
	sb := newSandbox(t)

	// 1. Seed small-worlds with verified dataset_sha256.
	swSrc := filepath.Join(sb.home, "sw-src")
	_ = os.MkdirAll(filepath.Join(swSrc, "data", "full"), 0o755)
	jsonl := `{"id":"AST-001","slug":"big-bang","year_display":"~13.8B","era":"origins","category":"AST","discipline":"cosmology","concept":"Big Bang","question":"Cos'è?","answer":"Origine cosmologica dell'universo.","prerequisites":[],"level":1,"tags":["cosmologia"]}` + "\n"
	sum := sha256.Sum256([]byte(jsonl))
	meta := fmt.Sprintf(`{"version":"1.0.0","dataset_sha256":%q,"total_definitions":1}`, hex.EncodeToString(sum[:]))
	_ = os.WriteFile(filepath.Join(swSrc, "metadata.json"), []byte(meta), 0o644)
	_ = os.WriteFile(filepath.Join(swSrc, "data", "full", "all_definitions.jsonl"), []byte(jsonl), 0o644)

	code, stdout, stderr := sb.run("", nil, "--json", "airlock", "--small-worlds", swSrc)
	if code != 0 || !strings.Contains(stdout, `"total_files": 2`) {
		t.Fatalf("airlock --small-worlds failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// 2. fab define + unified fab find.
	code, stdout, _ = sb.run("", nil, "--json", "define", "ast-001")
	if code != 0 || !strings.Contains(stdout, "big-bang") {
		t.Fatalf("fab define failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "--json", "find", "Big Bang")
	if code != 0 || !strings.Contains(stdout, "AST-001") {
		t.Fatalf("fab find failed: code=%d stdout=%s", code, stdout)
	}

	// 3. Inline smart dispatch: port, CIDR, cron.
	code, stdout, _ = sb.run("", nil, "--json", "8006")
	if code != 0 || !strings.Contains(stdout, "Proxmox VE") {
		t.Fatalf("smart port failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "--json", "10.0.0.5/24")
	if code != 0 || !strings.Contains(stdout, `"usable_hosts": 254`) {
		t.Fatalf("smart CIDR failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "--json", "*/5 * * * *")
	if code != 0 || !strings.Contains(stdout, "every 5 minutes") {
		t.Fatalf("smart cron failed: code=%d stdout=%s", code, stdout)
	}

	// 4. Did-you-mean suggestion, per-command --help, and completion.
	code, stdout, _ = sb.run("", nil, "--json", "verfy")
	if code != 1 || !strings.Contains(stdout, `did you mean`) {
		t.Fatalf("did-you-mean failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "gate", "--help")
	if code != 0 || !strings.Contains(stdout, "fab gate") {
		t.Fatalf("per-command help failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "completion", "zsh")
	if code != 0 || !strings.Contains(stdout, "#compdef fab") {
		t.Fatalf("completion zsh failed: code=%d stdout=%s", code, stdout)
	}

	// 5. Extreme isolation: --sandbox scrubs leaked env vars, --airgap-strict injects blackhole proxy.
	sb.writeExecutable("fab-envcheck", "#!/bin/sh\necho \"LEAK=$LEAKED_TOKEN|PROXY=$HTTP_PROXY\"\n")
	code, stdout, stderr = sb.run("", []string{"LEAKED_TOKEN=super-secret"}, "--sandbox", "--airgap-strict", "envcheck")
	if code != 0 {
		t.Fatalf("sandbox envcheck failed: code=%d stderr=%s", code, stderr)
	}
	if strings.TrimSpace(stdout) != "LEAK=|PROXY=http://127.0.0.1:0" {
		t.Fatalf("isolation failed, got %q", stdout)
	}

	// 6. fab doctor --fast --verify-lock.
	code, stdout, _ = sb.run("", nil, "--json", "doctor", "--fast", "--verify-lock")
	if !strings.Contains(stdout, `"verify_lock": true`) {
		t.Fatalf("doctor --fast --verify-lock unexpected output (code=%d): %s", code, stdout)
	}
}

func TestE2EHardeningAndCI(t *testing.T) {
	sb := newSandbox(t)

	// 0. A gate that could not run any check is not a pass.
	repoDir := filepath.Join(sb.home, "demo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := sb.run("", nil, "--json", "gate", "--repo", "demo", "--dir", repoDir); code != 1 || !strings.Contains(stdout, `"verdict": "not checked"`) {
		t.Fatalf("a gate that ran nothing must exit 1 as not checked: code=%d %s", code, stdout)
	}
	sb.writeExecutable("git-infra", "#!/bin/sh\necho '{\"name\":\"demo\",\"status\":1}'\n")

	// 1. fab gate emits coverage, partial verdict, stable_id, GitLab CodeQuality JSON, and JUnit XML.
	glOut := filepath.Join(sb.home, "gl-codequality.json")
	junitOut := filepath.Join(sb.home, "junit.xml")
	code, stdout, stderr := sb.run("", nil, "--json", "gate", "--repo", "demo", "--dir", repoDir,
		"--gitlab-codequality", glOut, "--junit-out", junitOut)
	if code != 0 {
		t.Fatalf("fab gate failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	for _, want := range []string{`"verdict": "partial"`, `"partial": true`, `"stable_id":`, `"coverage":`} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %s in gate JSON, got:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(glOut); err != nil {
		t.Fatalf("gl-codequality.json not written: %v", err)
	}
	if junitData, err := os.ReadFile(junitOut); err != nil || !strings.Contains(string(junitData), "<skipped") {
		t.Fatalf("junit.xml missing <skipped>: err=%v data=%s", err, string(junitData))
	}

	// 2. Break-test: fab doctor --fast --audit-env catches weak-mode (0644) file:// secret_ref without reading it.
	secretPath := filepath.Join(sb.home, "demo.env")
	_ = os.WriteFile(secretPath, []byte("NEVER_READ_THIS=1\n"), 0o644)
	_ = os.Chmod(sb.configDir, 0o700)
	code, _, stderr = sb.run("", nil, "ctx", "set", "prod", "--secret-ref", "API_ENV=file://"+secretPath)
	if code != 0 {
		t.Fatalf("ctx set failed: code=%d stderr=%s", code, stderr)
	}

	code, stdout, _ = sb.run("", nil, "--json", "doctor", "--fast", "--audit-env")
	if !strings.Contains(stdout, `"audit_env": true`) || !strings.Contains(stdout, "weak-mode") {
		t.Fatalf("expected weak-mode finding for 0644 secret_ref (code=%d): %s", code, stdout)
	}
	if strings.Contains(stdout, "NEVER_READ_THIS") {
		t.Fatalf("metadata-only invariant violated: secret file content appeared in output")
	}

	// Fix permissions to 0600 -> weak-mode disappears and metadata-only mode=0600 is reported.
	_ = os.Chmod(secretPath, 0o600)
	code, stdout, _ = sb.run("", nil, "--json", "doctor", "--fast", "--audit-env")
	if strings.Contains(stdout, "weak-mode") || !strings.Contains(stdout, "metadata-only mode=0600") {
		t.Fatalf("expected clean metadata-only audit after chmod 0600 (code=%d): %s", code, stdout)
	}
}

func TestE2ERecipesCmdGraphAirlockAndGuardrails(t *testing.T) {
	sb := newSandbox(t)

	// 1. Render core recipe with bound parameters and bound next edges.
	code, stdout, stderr := sb.run("", nil, "--json", "cmd", "net.tls.expiry", "host=example.com")
	if code != 0 {
		t.Fatalf("fab cmd render failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	for _, want := range []string{"openssl", "example.com:443", "fab cmd net.dns.trace host=example.com"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("expected %q in fab cmd render output:\n%s", want, stdout)
		}
	}

	// 2. Break-test: shell injection payload in host param must fail closed (ERR_USAGE).
	code, stdout, _ = sb.run("", nil, "--json", "cmd", "net.tls.expiry", "host=example.com;id")
	if code != 1 || !strings.Contains(stdout, "ERR_USAGE") {
		t.Fatalf("expected ERR_USAGE on injection payload, got code=%d stdout=%s", code, stdout)
	}

	// 3. Break-test: --exec on network=required recipe must be blocked in default airgap posture.
	code, stdout, _ = sb.run("", nil, "--json", "cmd", "net.tls.expiry", "host=example.com", "--exec")
	if code != 1 || !strings.Contains(stdout, "ERR_AIRGAP_BLOCKED") {
		t.Fatalf("expected ERR_AIRGAP_BLOCKED on --exec in airgap, got code=%d stdout=%s", code, stdout)
	}

	// 4. Airlock --recipes injection with both ro and mut recipes.
	packDir := filepath.Join(sb.home, "recipes-src")
	_ = os.MkdirAll(packDir, 0o750)
	pack := `{
  "schema": "fab-recipes-v1",
  "pack": "custom",
  "version": "1.0.0",
  "recipes": [
    {
      "id": "custom.mut.touch",
      "domain": "sys",
      "title": "Mutating echo test",
      "risk": "mut",
      "network": "offline",
      "params": {},
      "variants": [{"os": ["any"], "requires": ["echo"], "stages": [["echo", "MUT_EXECUTED"]]}]
    }
  ]
}`
	_ = os.WriteFile(filepath.Join(packDir, "custom.json"), []byte(pack), 0o600)

	code, stdout, stderr = sb.run("", nil, "--json", "airlock", "--recipes", packDir)
	if code != 0 || !strings.Contains(stdout, `"total_files": 1`) {
		t.Fatalf("airlock --recipes failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// Break-test: mutating recipe refused without --yes.
	code, stdout, _ = sb.run("", nil, "--json", "cmd", "custom.mut.touch", "--exec")
	if code != 1 || !strings.Contains(stdout, "--exec --yes") {
		t.Fatalf("expected mut recipe to require --yes, got code=%d stdout=%s", code, stdout)
	}

	// With --exec --yes it executes cleanly.
	code, stdout, stderr = sb.run("", nil, "cmd", "custom.mut.touch", "--exec", "--yes")
	if code != 0 || strings.TrimSpace(stdout) != "MUT_EXECUTED" {
		t.Fatalf("expected MUT_EXECUTED with --exec --yes, got code=%d stdout=%q stderr=%s", code, stdout, stderr)
	}

	// 5. Graph traversal + MCP fab_cmd (read-only).
	code, stdout, _ = sb.run("", nil, "--json", "cmd", "--graph", "net.tls.expiry", "host=example.com")
	if code != 0 || !strings.Contains(stdout, `"mode": "graph"`) || !strings.Contains(stdout, "net.dns.trace") {
		t.Fatalf("fab cmd --graph failed: code=%d stdout=%s", code, stdout)
	}
	rpc := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"fab_cmd","arguments":{"id":"net.tls.expiry","params":{"host":"example.com"}}}}` + "\n"
	code, stdout, stderr = sb.run(rpc, nil, "mcp")
	if code != 0 || !strings.Contains(stdout, "example.com:443") {
		t.Fatalf("fab mcp fab_cmd failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
}

func TestE2EDailyUX(t *testing.T) {
	sb := newSandbox(t)

	// 1. Bare 'fab' prints compact live mini-dashboard (not full wall of help).
	code, stdout, stderr := sb.run("", nil)
	if code != 0 || !strings.Contains(stdout, "fab gate") || !strings.Contains(stdout, "recipes=78") {
		t.Fatalf("bare fab mini-dashboard failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}

	// 2. 'fab --help' prints the help grouped by what people want to do.
	code, stdout, _ = sb.run("", nil, "--help")
	for _, want := range []string{"Ask (offline)", "Check", "Tools", "fab itself", "--online"} {
		if code != 0 || !strings.Contains(stdout, want) {
			t.Fatalf("fab --help missing %q (code=%d):\n%s", want, code, stdout)
		}
	}

	// 3. 100% per-command --help with examples (including previously missing ask/status).
	for _, cmd := range []string{"ask", "status", "cmd", "doctor", "porta"} {
		code, stdout, _ = sb.run("", nil, cmd, "--help")
		if code != 0 || !strings.Contains(stdout, "Examples:") {
			t.Fatalf("fab %s --help missing Examples (code=%d): %s", cmd, code, stdout)
		}
	}

	// 4. Trailing --json and zsh-safe native aliases (ls, tools, f, search, st, v).
	code, stdout, _ = sb.run("", nil, "st", "--json")
	if code != 0 || !strings.Contains(stdout, `"schema": "fab-cli-v1"`) || !strings.Contains(stdout, `"command": "status"`) {
		t.Fatalf("trailing --json on native alias st failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "ls", "--json")
	if code != 0 || !strings.Contains(stdout, `"command": "list"`) || !strings.Contains(stdout, `"l0-graph"`) {
		t.Fatalf("fab ls --json failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "tools", "--json")
	if code != 0 || !strings.Contains(stdout, `"command": "list"`) {
		t.Fatalf("fab tools --json failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "f", "certmate", "--json")
	if code != 0 || !strings.Contains(stdout, `"command": "find"`) || !strings.Contains(stdout, "certmate") {
		t.Fatalf("fab f shortcut failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "cmd", "hard", "--json")
	if code != 0 || !strings.Contains(stdout, "sec.agssh.check") {
		t.Fatalf("fab cmd hard failed to match sec.agssh.check: code=%d stdout=%s", code, stdout)
	}

	// 5. 2nd-level shell completion includes recipe IDs and sub-flags.
	code, stdout, _ = sb.run("", nil, "completion", "zsh")
	if code != 0 || !strings.Contains(stdout, "net.tls.expiry") || !strings.Contains(stdout, "--audit-env") {
		t.Fatalf("2nd-level zsh completion missing expected tokens: code=%d stdout=%s", code, stdout)
	}

	// 6. --copy writes exact rendered command to clipboard (hermetic fake pbcopy/wl-copy on PATH).
	clipOut := filepath.Join(sb.home, "clipboard.txt")
	clipScript := fmt.Sprintf("#!/bin/sh\ncat > %q\n", clipOut)
	sb.writeExecutable("pbcopy", clipScript)
	sb.writeExecutable("wl-copy", clipScript)
	code, stdout, stderr = sb.run("", nil, "cmd", "net.tls.expiry", "host=example.com", "--copy", "--json")
	if code != 0 || !strings.Contains(stdout, `"copied": true`) {
		t.Fatalf("fab cmd --copy failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	clipBytes, err := os.ReadFile(clipOut)
	if err != nil || !strings.Contains(string(clipBytes), "openssl s_client -servername example.com -connect example.com:443") {
		t.Fatalf("clipboard content mismatch: err=%v content=%q", err, string(clipBytes))
	}

	// 7. Positional 'fab <cmd> help' works on every native command.
	code, stdout, _ = sb.run("", nil, "posture", "help")
	if code != 0 || !strings.Contains(stdout, "Examples:") || !strings.Contains(stdout, "fab posture") {
		t.Fatalf("fab posture help failed: code=%d stdout=%s", code, stdout)
	}

	// 8. Rich human-readable posture & status views work without breaking --json.
	code, stdout, _ = sb.run("", nil, "posture")
	if code != 0 || !strings.Contains(stdout, "AIRGAP") || !strings.Contains(stdout, "allowed:") {
		t.Fatalf("fab posture rich view unexpected: code=%d stdout=%s", code, stdout)
	}

	// 9. fab register adds a custom CLI to local registry (0600), rejects alias collisions, and removes cleanly.
	code, stdout, stderr = sb.run("", nil, "register", "mytool", "--bin", "mytool", "--alias", "mt", "--layer", "gate", "--desc", "My custom CLI", "--gate-args", "check", "--json")
	if code != 0 || !strings.Contains(stdout, `"action": "registered"`) {
		t.Fatalf("fab register failed: code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	code, stdout, _ = sb.run("", nil, "ls", "--json")
	if code != 0 || !strings.Contains(stdout, `"mytool"`) {
		t.Fatalf("registered tool missing from fab ls: code=%d stdout=%s", code, stdout)
	}
	// Break-test: duplicate alias collision must fail closed.
	code, stdout, _ = sb.run("", nil, "register", "othertool", "--alias", "mt", "--json")
	if code != 1 || !strings.Contains(stdout, "ERR_REGISTRY_INVALID") {
		t.Fatalf("expected ERR_REGISTRY_INVALID on duplicate alias, got code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = sb.run("", nil, "register", "--remove", "mytool", "--json")
	if code != 0 || !strings.Contains(stdout, `"action": "removed"`) {
		t.Fatalf("fab register --remove failed: code=%d stdout=%s", code, stdout)
	}
}

// Who starts from nothing is told what to type next, and the first questions that
// fab proposes have an answer without any knowledge.
func TestAnEmptyHomeHasNoDeadEnds(t *testing.T) {
	sb := newSandbox(t)
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	noTools := []string{"PATH=/usr/bin:/bin"}
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"gate", "--dir", repo}, 1, "fab --online install def0"},
		{[]string{"--foo"}, 1, "try: fab --help"},
		{[]string{"--jsn", "list"}, 1, "try: fab --json list"},
		{[]string{"gaps", "clear", "9"}, 1, "the list is empty"},
		{[]string{"dns", "mx", "example.com", "--print"}, 0, "example.com"},
		{[]string{"0", "5", "*", "*", "1"}, 0, "CRON: 0 5 * * 1"},
		{[]string{"who", "uses", "port", "8006"}, 0, "net.port.owner"},
		{[]string{"shrink", "holiday.mp4"}, 0, "holiday.mp4"},
		{[]string{"status"}, 0, "recipes="},
	} {
		code, stdout, stderr := sb.run("", noTools, c.args...)
		if code != c.code || !strings.Contains(stdout+stderr, c.want) {
			t.Errorf("fab %s: exit %d, want %d and %q\n%s%s", strings.Join(c.args, " "), code, c.code, c.want, stdout, stderr)
		}
	}
	if _, stdout, _ := sb.run("", noTools, "status"); strings.Contains(stdout, "missing") {
		t.Errorf("status calls missing what nobody needs:\n%s", stdout)
	}
}

// "make install" on a machine that never had the directory.
func TestMakeInstallInANewHome(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not available")
	}
	home := t.TempDir()
	cmd := exec.Command("make", "install", "HOME="+home, "BUILD_DIR="+filepath.Join(home, "build"))
	cmd.Dir = ".."
	cmd.Env = os.Environ()
	for _, v := range []string{"GOCACHE", "GOMODCACHE"} { // they follow HOME: keep what is already built
		if dir, err := exec.Command("go", "env", v).Output(); err == nil {
			cmd.Env = append(cmd.Env, v+"="+strings.TrimSpace(string(dir)))
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "is not on your PATH") {
		t.Fatalf("%v\n%s", err, out)
	}
	if info, err := os.Stat(filepath.Join(home, ".local", "bin", "fab")); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("%v, %v", info, err)
	}
}
