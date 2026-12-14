package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/mcp"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
)

func runCLI(args ...string) (int, string, string) {
	var outBuf, errBuf bytes.Buffer
	code := Run(args, IO{
		Stdin:  strings.NewReader(""),
		Stdout: &outBuf,
		Stderr: &errBuf,
	})
	return code, outBuf.String(), errBuf.String()
}

func TestJSONEnvelopeContract(t *testing.T) {
	t.Setenv("FAB_ONLINE", "")
	cfg := t.TempDir()

	for _, cmd := range []string{"version", "posture", "status", "list"} {
		code, stdout, stderr := runCLI("--json", "--config", cfg, cmd)
		if code != 0 {
			t.Fatalf("cmd %q failed with code %d, stderr=%q", cmd, code, stderr)
		}
		var env output.Envelope
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("cmd %q invalid json: %v\nstdout=%s", cmd, err, stdout)
		}
		if env.Schema != "fab-cli-v1" || !env.OK || env.Posture != "airgap" || env.Command != cmd {
			t.Fatalf("cmd %q unexpected envelope: %+v", cmd, env)
		}
	}
}

func TestAirgapBlocksNetworkRequiredTool(t *testing.T) {
	t.Setenv("FAB_ONLINE", "")
	cfg := t.TempDir()
	binDir := t.TempDir()

	script := filepath.Join(binDir, "net-tool")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho online-ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	regJSON := `{
  "schema": "fab-registry-v1",
  "tools": [
    {
      "name": "net-tool",
      "aliases": ["nt"],
      "binary": "net-tool",
      "layer": "infra",
      "visibility": "private",
      "description": "Requires network",
      "install": {"method": "path"},
      "network": "required"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(cfg, "registry.json"), []byte(regJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default airgap must block with exit 1 and ERR_AIRGAP_BLOCKED.
	code, stdout, _ := runCLI("--json", "--config", cfg, "nt")
	if code != 1 {
		t.Fatalf("expected exit 1 in airgap, got %d", code)
	}
	var env output.Envelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("invalid error json: %v", err)
	}
	if env.OK || env.Error == nil || env.Error.Code != output.ErrAirgapBlocked {
		t.Fatalf("expected ERR_AIRGAP_BLOCKED, got %+v", env)
	}

	// Explicit --online must succeed.
	code, stdout, stderr := runCLI("--online", "--config", cfg, "nt")
	if code != 0 || strings.TrimSpace(stdout) != "online-ok" {
		t.Fatalf("expected online success, code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestPassThroughExitCodeAndFlags(t *testing.T) {
	t.Setenv("FAB_ONLINE", "")
	cfg := t.TempDir()
	binDir := t.TempDir()

	script := filepath.Join(binDir, "echo-exit")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"args:$*\"\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	regJSON := `{
  "schema": "fab-registry-v1",
  "tools": [
    {
      "name": "echo-exit",
      "aliases": ["ee"],
      "binary": "echo-exit",
      "layer": "infra",
      "visibility": "private",
      "description": "Test exit code pass-through",
      "install": {"method": "path"},
      "network": "offline"
    }
  ]
}`
	if err := os.WriteFile(filepath.Join(cfg, "registry.json"), []byte(regJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// Flags after tool name (like --json, --unknown) must pass through untouched.
	code, stdout, _ := runCLI("--config", cfg, "ee", "--json", "--custom-flag")
	if code != 42 {
		t.Fatalf("expected exit code 42, got %d", code)
	}
	if strings.TrimSpace(stdout) != "args:--json --custom-flag" {
		t.Fatalf("unexpected forwarded args: %q", stdout)
	}
}

func TestPathPluginDiscovery(t *testing.T) {
	t.Setenv("FAB_ONLINE", "")
	cfg := t.TempDir()
	binDir := t.TempDir()

	plugin := filepath.Join(binDir, "fab-hello")
	if err := os.WriteFile(plugin, []byte("#!/bin/sh\necho \"hello:$1\"\nexit 7\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	code, stdout, _ := runCLI("--config", cfg, "hello", "world")
	if code != 7 {
		t.Fatalf("expected plugin exit code 7, got %d", code)
	}
	if strings.TrimSpace(stdout) != "hello:world" {
		t.Fatalf("unexpected plugin output: %q", stdout)
	}
}

func TestUnknownCommandJSONError(t *testing.T) {
	cfg := t.TempDir()
	code, stdout, _ := runCLI("--json", "--config", cfg, "definitely-nonexistent-cmd")
	if code != 1 {
		t.Fatalf("expected exit 1, got %d", code)
	}
	var env output.Envelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if env.OK || env.Error == nil || env.Error.Code != output.ErrUsage {
		t.Fatalf("expected ERR_USAGE, got %+v", env)
	}
}

func TestInstallAndUpgradeBlockedInAirgap(t *testing.T) {
	t.Setenv("FAB_ONLINE", "")
	cfg := t.TempDir()

	for _, cmd := range []string{"install", "upgrade"} {
		code, stdout, _ := runCLI("--json", "--config", cfg, cmd, "agssh")
		if code != 1 {
			t.Fatalf("%s expected exit 1 in airgap, got %d", cmd, code)
		}
		var env output.Envelope
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("%s invalid json: %v", cmd, err)
		}
		if env.OK || env.Error == nil || env.Error.Code != output.ErrAirgapBlocked {
			t.Fatalf("%s expected ERR_AIRGAP_BLOCKED, got %+v", cmd, env)
		}
	}
}

func TestParityMatrixCLIToMCP(t *testing.T) {
	mcpSet := make(map[string]bool)
	for _, name := range mcp.ToolNames() {
		mcpSet[name] = true
	}

	// 1. Every CLI entry in ParityMatrix must be reserved and exist in fab mcp.
	matrixMCP := make(map[string]bool)
	for cliCmd, mcpTool := range ParityMatrix {
		if !registry.ReservedNativeCommands[cliCmd] {
			t.Fatalf("ParityMatrix CLI command %q is not in registry.ReservedNativeCommands", cliCmd)
		}
		if !mcpSet[mcpTool] {
			t.Fatalf("ParityMatrix CLI command %q expects MCP tool %q which is not registered in fab mcp", cliCmd, mcpTool)
		}
		matrixMCP[mcpTool] = true
	}

	// 2. Every MCP tool must appear in ParityMatrix (no orphan MCP tools).
	for mcpTool := range mcpSet {
		if !matrixMCP[mcpTool] {
			t.Fatalf("MCP tool %q is missing from cli.ParityMatrix", mcpTool)
		}
	}
}

func TestCtxAndPortaAndHelpUnit(t *testing.T) {
	cfg := t.TempDir()

	code, stdout, _ := runCLI("--help")
	if code != 0 || !strings.Contains(stdout, "ask, check, ship") {
		t.Fatalf("--help failed: code=%d", code)
	}

	code, stdout, _ = runCLI("--json", "porta", "8006")
	if code != 0 || !strings.Contains(stdout, "Proxmox VE") {
		t.Fatalf("porta 8006 failed: code=%d stdout=%s", code, stdout)
	}

	code, _, _ = runCLI("--json", "--config", cfg, "ctx", "set", "lab", "--desc", "Lab", "--env", "PROXXX_NODE=node-1", "--secret-ref", "PROXXX_TOKEN=infisical://lab/pve")
	if code != 0 {
		t.Fatalf("ctx set failed: code=%d", code)
	}
	code, _, _ = runCLI("--json", "--config", cfg, "ctx", "use", "lab")
	if code != 0 {
		t.Fatalf("ctx use failed: code=%d", code)
	}
	code, stdout, _ = runCLI("--json", "--config", cfg, "ctx", "current")
	if code != 0 || !strings.Contains(stdout, `"active": "lab"`) {
		t.Fatalf("ctx current failed: code=%d stdout=%s", code, stdout)
	}
	code, stdout, _ = runCLI("--json", "--config", cfg, "ctx", "show")
	if code != 0 || !strings.Contains(stdout, "PROXXX_NODE") {
		t.Fatalf("ctx show failed: code=%d stdout=%s", code, stdout)
	}
	code, _, _ = runCLI("--json", "--config", cfg, "ctx", "unset")
	if code != 0 {
		t.Fatalf("ctx unset failed: code=%d", code)
	}
}

// A limit that is asked for and not applied is worse than an error.
func TestIsolationFlagsAreRefusedWhereTheyDoNothing(t *testing.T) {
	cfg := t.TempDir()
	for _, flag := range []string{"--jail", "--sandbox", "--airgap-strict"} {
		for _, target := range []string{"gate", "ship", "today", "version"} {
			code, _, stderr := runCLI("--config", cfg, flag, target)
			if code != 1 || !strings.Contains(stderr, flag+" confines") {
				t.Errorf("fab %s %s: exit %d, %s", flag, target, code, stderr)
			}
		}
		if _, _, stderr := runCLI("--config", cfg, flag, "cmd", "sys.disk.top"); strings.Contains(stderr, "confines") {
			t.Errorf("fab %s cmd is refused: %s", flag, stderr)
		}
	}
}

func TestAWordThatARecipeDoesNotTakeIsAnError(t *testing.T) {
	cfg := t.TempDir()
	code, stdout, stderr := runCLI("--config", cfg, "cmd", "sys.disk.top", "/var")
	if code != 0 || !strings.Contains(stdout, "/var") {
		t.Errorf("the only parameter takes the word: exit %d, %s%s", code, stdout, stderr)
	}
	for _, args := range [][]string{
		{"cmd", "sys.disk.top", "/var", "/etc"},
		{"cmd", "net.tls.expiry", "example.com", "8443"},
	} {
		code, _, stderr := runCLI(append([]string{"--config", cfg}, args...)...)
		if code != 1 || !strings.Contains(stderr, "does not take "+args[len(args)-1]) {
			t.Errorf("%v: exit %d, %s", args, code, stderr)
		}
	}
}

func TestJSONIsTheOnlyThingOnStdout(t *testing.T) {
	for _, args := range [][]string{
		{"--json"}, {"--json", "--help"}, {"--help", "--json"}, {"--json", "help", "gate"}, {"gate", "--help", "--json"},
		{"--json", "list", "--help"}, {"--json", "dns", "--help"}, {"--json", "completion", "zsh"}, {"--json", "completion", "tcsh"},
		{"--json", "cmd", "sys.disk.usage", "--exec"}, {"--json", "cmd", "zzzqqq"}, {"--json", "status", "x"},
	} {
		code, stdout, _ := runCLI(args...)
		var env struct {
			OK    bool              `json:"ok"`
			Error *output.ErrorInfo `json:"error"`
			Data  map[string]any    `json:"data"`
		}
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Errorf("fab %v: stdout is not one JSON object: %v", args, err)
			continue
		}
		if env.OK != (code == 0) || env.OK == (env.Error != nil) {
			t.Errorf("fab %v: exit %d, ok %v, error %v", args, code, env.OK, env.Error)
		}
	}
}

func TestExecPutsTheOutputInTheEnvelope(t *testing.T) {
	_, stdout, _ := runCLI("--json", "cmd", "sys.disk.usage", "--exec")
	var env struct {
		Data struct {
			Mode   string `json:"mode"`
			Stdout string `json:"stdout"`
			Code   *int   `json:"exit_code"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil || env.Data.Mode != "exec" || env.Data.Code == nil || env.Data.Stdout == "" {
		t.Fatalf("%v: %.300s", err, stdout)
	}
	var b cappedBuffer
	if n, err := io.Copy(&b, strings.NewReader(strings.Repeat("x", maxExecOutput+10))); err != nil || n != maxExecOutput+10 || b.buf.Len() != maxExecOutput || !b.cut {
		t.Errorf("the cap: copied %d, kept %d, cut %v, %v", n, b.buf.Len(), b.cut, err)
	}
}

func TestWordsThatACommandDoesNotTakeAreErrors(t *testing.T) {
	for _, args := range [][]string{{"status", "x"}, {"posture", "x"}, {"version", "x"}, {"list", "x"}, {"list", "--nope"}} {
		if code, stdout, stderr := runCLI(args...); code != 1 || stdout != "" || !strings.Contains(stderr, output.ErrUsage) {
			t.Errorf("fab %v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestCompletionIsStableAndHoldsOnlyNames(t *testing.T) {
	reg, err := registry.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(reg.Tools, func(a, b registry.Tool) int { return strings.Compare(a.Name, b.Name) }) {
		t.Error("the tools are not sorted")
	}
	reg.Tools = append(reg.Tools, registry.Tool{Name: "x$(touch pwned)", Binary: "x"})
	first := collectCompletionWords(reg, t.TempDir())
	if !slices.IsSorted(first) {
		t.Error("the words are not sorted")
	}
	for _, shell := range []string{"zsh", "bash", "fish"} {
		var out bytes.Buffer
		cmdCompletion(IO{Stdout: &out, Stderr: &out}, Options{}, posture.Airgap, reg, []string{shell})
		if strings.Contains(out.String(), "pwned") {
			t.Errorf("%s: a name that is not a name is in the script", shell)
		}
	}
	for _, ghost := range []string{"path", "deep-audit"} {
		if slices.Contains(first, ghost) {
			t.Errorf("%q is offered and is not a command", ghost)
		}
	}
}

// The profiles are shared by every tool: what the CLI does with them is checked
// on the file that it leaves.
func TestCtxThroughTheCLI(t *testing.T) {
	cfg := t.TempDir()
	file := filepath.Join(cfg, "contexts.json")
	run := func(args ...string) (int, string, string) {
		return runCLI(append([]string{"--config", cfg, "ctx"}, args...)...)
	}
	secret := "glpat-" + strings.Repeat("a1B2", 5) // not a real one

	if code, _, stderr := run("set", "lab", "--desc", "Lab", "--env", "NODE=one", "--secret-ref", "API_TOKEN=infisical://lab/api"); code != 0 {
		t.Fatal(stderr)
	}
	if code, _, stderr := run("set", "lab", "--env", "ZONE=two"); code != 0 {
		t.Fatal(stderr)
	}
	if _, stdout, _ := run("show", "lab"); !strings.HasPrefix(stdout, "profile: lab (Lab)") || !strings.Contains(stdout, "NODE=one") || !strings.Contains(stdout, "ZONE=two") {
		t.Errorf("a second set lost what the first one had: %s", stdout)
	}

	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"set", "lab", "--env", "NOTE=" + secret}, {"set", "lab", "--desc", secret}, {"set", "lab", "--secret-ref", "API_TOKEN=" + secret},
		{"set", "lab", "--env", secret}, {"set", "lab", "--secret-ref", secret}, {"set", "a b", "--env", "X=1"},
		{"use", "nope"}, {"list", "nope"}, {"set", "lab", "--nope"}, {"set", "lab", "--env", "GOOD=1", "--nope"}, {"set", "new", "--nope"},
	} {
		code, stdout, stderr := run(args...)
		if code != 1 || !strings.Contains(stderr, output.ErrUsage) {
			t.Errorf("ctx %v: exit %d, %s", args[:2], code, stderr)
		}
		if strings.Contains(stdout+stderr, secret) {
			t.Errorf("ctx %v repeats the secret", args[:2])
		}
	}
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
		t.Errorf("a refused command changed the file: %v", err)
	}

	if code, _, stderr := run("use", "lab"); code != 0 {
		t.Fatal(stderr)
	}
	if _, stdout, _ := run("current"); !strings.Contains(stdout, "lab") {
		t.Errorf("use did not make it active: %s", stdout)
	}
	if code, _, stderr := run("unset"); code != 0 {
		t.Fatal(stderr)
	}
	if _, stdout, _ := run("current"); strings.Contains(stdout, "lab") {
		t.Errorf("unset left it active: %s", stdout)
	}

	// One that an older version accepted.
	if err := os.WriteFile(file, bytes.Replace(before, []byte("one"), []byte(secret), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"show", "lab"}, {"list"}, {"set", "lab", "--env", "ZONE=three"}} {
		for _, format := range [][]string{nil, {"--json"}} {
			if _, stdout, stderr := runCLI(append(append(slices.Clone(format), "--config", cfg, "ctx"), args...)...); strings.Contains(stdout+stderr, secret) {
				t.Errorf("%v ctx %v shows a secret", format, args)
			}
		}
	}
}

func TestHelpIsTextUnlessJSONIsAsked(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"help"}, {"help", "gate"}, {"gate", "--help"}, {"list", "--help"}} {
		code, stdout, _ := runCLI(args...)
		if code != 0 || strings.HasPrefix(strings.TrimSpace(stdout), "{") {
			t.Errorf("fab %v: exit %d, %.60q", args, code, stdout)
		}
	}
	if _, stdout, _ := runCLI("help", "gate"); !strings.HasPrefix(stdout, "fab gate") {
		t.Errorf("fab help gate: %.60q", stdout)
	}
}

func TestIsolationFollowsWhatANameReallyRuns(t *testing.T) {
	opts := Options{ConfigDir: t.TempDir()}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if isolates(opts, "ls") {
		t.Error("ls is an alias of list, which starts nothing")
	}
	if !isolates(opts, "dns") || !isolates(opts, "cmd") {
		t.Error("a recipe can be confined")
	}
	if err := os.WriteFile(filepath.Join(bin, "fab-ls"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !isolates(opts, "ls") {
		t.Error("with a plugin called ls, ls runs the plugin")
	}
}

func TestAnInputOverTheLimitIsNotReadInPart(t *testing.T) {
	if b, err := readAllContext(t.Context(), strings.NewReader("12345"), 5); err != nil || string(b) != "12345" {
		t.Errorf("at the limit: %q, %v", b, err)
	}
	if b, err := readAllContext(t.Context(), strings.NewReader("123456"), 5); err == nil || !strings.Contains(err.Error(), "limit of 5") {
		t.Errorf("over the limit: %q, %v", b, err)
	}
}

func TestExplainSaysThatAReportIsClean(t *testing.T) {
	var out, errOut bytes.Buffer
	code := Run([]string{"explain"}, IO{Stdin: strings.NewReader(`{"version":"2.1.0","runs":[{"results":[]}]}`), Stdout: &out, Stderr: &errOut})
	if code != 0 || !strings.Contains(out.String(), "no findings") {
		t.Errorf("exit %d: %s%s", code, out.String(), errOut.String())
	}
}

func TestExecSaysWhatExitOneMeans(t *testing.T) {
	cfg := t.TempDir()
	pack := `{"schema":"fab-recipes-v1","pack":"t","version":"1","recipes":[{"id":"app.no","domain":"app","title":"No","ask":["no"],"risk":"ro","network":"offline","exit_1":"nothing there","variants":[{"os":["any"],"requires":[],"stages":[["false"]]}]}]}`
	if err := os.WriteFile(filepath.Join(cfg, "recipes.json"), []byte(pack), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runCLI("--json", "--config", cfg, "cmd", "app.no", "--exec")
	if code != 1 || !strings.Contains(stdout, `"message": "nothing there"`) {
		t.Errorf("exit %d: %s", code, stdout)
	}
	if _, stdout, _ := runCLI("--json", "--config", cfg, "cmd", "app.no", "extra"); !strings.Contains(stdout, "does not take extra") || strings.Contains(stdout, "parameters are") {
		t.Errorf("got %s", stdout)
	}
}

func TestWordsLeftOverAreSaid(t *testing.T) {
	if _, stdout, _ := runCLI("riduci", "foto.jpg", "del", "50%"); !strings.Contains(stdout, "not in the command: 50%") {
		t.Errorf("got %s", stdout)
	}
	if code, _, stderr := runCLI("cmd", "net.port.owner", "port=80", "443"); code != 1 || !strings.Contains(stderr, "does not take 443: its parameters are port") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if code, _, stderr := runCLI("dns", "example.com", "host=example.org", "extra"); code != 1 || !strings.Contains(stderr, "does not take extra") {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func TestFindSaysWhichDataPackItCouldNotRead(t *testing.T) {
	cfg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg, "datapacks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "datapacks", "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stdout, _ := runCLI("--json", "--config", cfg, "find", "disk"); !strings.Contains(stdout, "datapacks: ") || !strings.Contains(stdout, "broken.json") {
		t.Errorf("got %.400s", stdout)
	}
}

// A line that fab proposes is copied in a shell.
func TestProposedLinesAreQuoted(t *testing.T) {
	cfg := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg, "datapacks"), 0o700); err != nil {
		t.Fatal(err)
	}
	pack := `{"schema":"fab-datapack-v1","namespace":"eol","title":"T","version":"1","updated_at":"2026-12-11T00:00:00Z","columns":["product"],"rows":[{"product":"a;id"}]}`
	if err := os.WriteFile(filepath.Join(cfg, "datapacks", "eol.json"), []byte(pack), 0o600); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(collectCompletionWords(nil, cfg), "eol") {
		t.Error("the completion does not offer a data pack")
	}
	if _, stdout, _ := runCLI("--json", "--config", cfg, "find", "a;id"); !strings.Contains(stdout, `"fab eol 'a;id'"`) {
		t.Errorf("got %.600s", stdout)
	}
	reg := `{"schema":"fab-registry-v1","tools":[{"name":"mynet","binary":"mynet","layer":"gate","visibility":"private","network":"required","install":{"method":"path"}}]}`
	if err := os.WriteFile(filepath.Join(cfg, "registry.json"), []byte(reg), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, stderr := runCLI("--config", cfg, "mynet", "a b", "$(id)"); !strings.Contains(stderr, `fab --online mynet 'a b' '$(id)'`) {
		t.Errorf("got %s", stderr)
	}
}

// The content of a key file is not shown, and its digest says which key it was.
func TestVerifyNamesTheKeyFileByItsDigest(t *testing.T) {
	dir := t.TempDir()
	file, key := filepath.Join(dir, "f"), filepath.Join(dir, "key")
	raw := []byte("0123456789abcdef0123456789abcdef")
	for name, body := range map[string][]byte{file: []byte("x"), key: raw} {
		if err := os.WriteFile(name, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, stdout, stderr := runCLI("verify", file, "--sig", strings.Repeat("00", 64), "--pubkey", key)
	if want := fmt.Sprintf("pubkey: sha256:%x\n", sha256.Sum256(raw)); code != 1 || !strings.Contains(stdout, want) {
		t.Errorf("exit %d, got %s%s", code, stdout, stderr)
	}
}

func TestShipSaysWhatItsReceiptIsWorth(t *testing.T) {
	bin, dir := t.TempDir(), filepath.Join(t.TempDir(), "mine")
	script := "#!/bin/sh\necho '{\"name\":\"other\",\"status\":1,\"targets\":[{\"env\":\"local\",\"test\":\"true\"}]}'\n"
	if err := os.WriteFile(filepath.Join(bin, "git-infra"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "a"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	cfg := t.TempDir()
	const valid, note = "receipt: valid until", "the receipt counts only with --repo other"
	if code, stdout, stderr := runCLI("--config", cfg, "ship", "--dir", dir); code != 0 || !strings.Contains(stdout, valid) || strings.Contains(stdout, note) {
		t.Errorf("its own tests: exit %d\n%s%s", code, stdout, stderr)
	}
	if code, stdout, stderr := runCLI("--config", cfg, "ship", "--dir", dir, "--repo", "other"); code != 0 || !strings.Contains(stdout, note) {
		t.Errorf("the tests of another: exit %d\n%s%s", code, stdout, stderr)
	}
	if _, stdout, _ := runCLI("--config", cfg, "ship", "--dir", dir, "--dry-run"); strings.Contains(stdout, valid) {
		t.Errorf("a dry run has no receipt: %s", stdout)
	}
}
