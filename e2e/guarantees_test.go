//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Each test here tries to break one promise fab makes to its user. They drive
// the binary from outside, so FAB_E2E_BIN can point them at any build.

func (s *sandbox) runIn(dir string, args ...string) (int, string, string) {
	s.t.Helper()
	cmd := exec.Command(s.bin, args...)
	cmd.Env = s.env()
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	err := cmd.Run()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		s.t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), outBuf.String(), errBuf.String()
}

func (s *sandbox) writeConfig(name, content string) {
	s.t.Helper()
	if err := os.MkdirAll(s.configDir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.configDir, name), []byte(content), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func requireSeatbelt(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" || exec.Command("/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)", "/usr/bin/true").Run() != nil {
		t.Skip("needs macOS Seatbelt")
	}
}

func TestGuaranteeVerifyLockDetectsATamperedBinary(t *testing.T) {
	sb := newSandbox(t)
	if err := os.MkdirAll(sb.binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	original := []byte("#!/bin/sh\necho lmget v1\n")
	sum := sha256.Sum256(original)
	bin := filepath.Join(sb.binDir, "lmget")
	lock := func(digest string) string {
		return fmt.Sprintf(`{"schema":"fab-lock-v1","entries":{"lmget":{"name":"lmget","method":"binary","version":"v1","bin_sha256":%q,"binary_path":%q,"installed_at":"x"}}}`, digest, bin)
	}
	status := func() (string, string) {
		_, stdout, _ := sb.run("", nil, "--json", "doctor", "--fast", "--verify-lock")
		var env struct {
			Data struct {
				Checks []struct{ Name, Status, Detail string } `json:"checks"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("doctor json: %v\n%s", err, stdout)
		}
		for _, c := range env.Data.Checks {
			if c.Name == "lock:lmget" {
				return c.Status, c.Detail
			}
		}
		t.Fatalf("no lock check in %s", stdout)
		return "", ""
	}

	sb.writeConfig("lock.json", lock(hex.EncodeToString(sum[:])))
	if err := os.WriteFile(bin, original, 0o755); err != nil {
		t.Fatal(err)
	}
	if st, detail := status(); st != "ok" {
		t.Fatalf("untouched binary: want ok, got %s (%s)", st, detail)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho owned\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if st, detail := status(); st != "error" || !strings.Contains(detail, "MODIFIED") {
		t.Errorf("tampered binary: want error, got %s (%s)", st, detail)
	}
	sb.writeConfig("lock.json", strings.Replace(lock(hex.EncodeToString(sum[:])), bin, "", 1))
	if st, detail := status(); st != "error" || !strings.Contains(detail, "does not say where") {
		t.Errorf("an entry without a path: want error, got %s (%s)", st, detail)
	}
	sb.writeConfig("lock.json", lock(""))
	if st, detail := status(); st != "error" {
		t.Errorf("a lock without digest proves nothing: want error, got %s (%s)", st, detail)
	}
}

func TestGuaranteeJailCoversEveryPipelineStage(t *testing.T) {
	requireSeatbelt(t)
	sb := newSandbox(t)
	work := t.TempDir()
	escape := filepath.Join(sb.home, "escaped.txt")
	inside := filepath.Join(work, "inside.txt")
	pack := `{"schema":"fab-recipes-v1","pack":"t","version":"1","recipes":[`
	for i, target := range []string{escape, inside} {
		if i > 0 {
			pack += ","
		}
		pack += fmt.Sprintf(`{"id":"t.pipe%d","domain":"tt","title":"x","risk":"ro","network":"offline","variants":[{"os":["any"],"requires":["echo","tee"],"stages":[["echo","x"],["tee",%q]]}]}`, i, target)
	}
	sb.writeConfig("recipes.json", pack+`]}`)

	if code, _, _ := sb.runIn(work, "--jail", "cmd", "t.pipe0", "--exec"); code == 0 {
		t.Error("a pipeline stage wrote outside the jail and fab returned 0")
	}
	if _, err := os.Stat(escape); err == nil {
		t.Errorf("--jail let a pipeline stage write %s", escape)
	}
	if code, _, stderr := sb.runIn(work, "--jail", "cmd", "t.pipe1", "--exec"); code != 0 {
		t.Errorf("writing inside the workspace must work, got %d: %s", code, stderr)
	}
}

func TestGuaranteeJailNeverOpensCredentialStores(t *testing.T) {
	requireSeatbelt(t)
	sb := newSandbox(t)
	project := filepath.Join(sb.home, "Documents", "project")
	for _, d := range []string{filepath.Join(sb.home, ".ssh"), filepath.Join(sb.home, ".config", "gh"), project} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{".ssh/id", ".config/gh/hosts.yml", "Documents/private.txt", "Documents/project/code.txt"} {
		if err := os.WriteFile(filepath.Join(sb.home, f), []byte("canary"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sb.writeExecutable("fab-reader", "#!/bin/sh\ncat \"$1\"\n")
	read := func(dir, rel string) bool {
		_, stdout, _ := sb.runIn(dir, "--jail", "reader", filepath.Join(sb.home, rel))
		return strings.Contains(stdout, "canary")
	}

	for _, dir := range []string{sb.home, filepath.Dir(sb.home), filepath.Join(sb.home, ".ssh"), filepath.Join(sb.home, ".config"), project} {
		for _, secret := range []string{".ssh/id", ".config/gh/hosts.yml"} {
			if read(dir, secret) {
				t.Errorf("fab --jail from %s can read ~/%s", dir, secret)
			}
		}
	}
	if read(project, "Documents/private.txt") {
		t.Error("the jail reads personal files outside the workspace")
	}
	if !read(project, "Documents/project/code.txt") {
		t.Error("the jail must read its own workspace, even under ~/Documents")
	}
}

func TestGuaranteeAirgapIsEnforcedOnTools(t *testing.T) {
	requireSeatbelt(t)
	sb := newSandbox(t)
	// 192.0.2.1 is a documentation address: blocked means curl exits 7 at once,
	// not blocked means the attempt hangs until the timeout (28).
	sb.writeExecutable("nettool", "#!/bin/sh\ncurl -s -m 2 http://192.0.2.1/\n")
	sb.writeLocalRegistry(`{"schema":"fab-registry-v1","tools":[
		{"name":"maybe-net","binary":"nettool","layer":"infra","visibility":"private","description":"x","network":"optional","install":{"method":"path"}},
		{"name":"says-offline","binary":"nettool","layer":"infra","visibility":"private","description":"x","network":"offline","install":{"method":"path"}}]}`)
	for _, tool := range []string{"maybe-net", "says-offline"} {
		if code, _, _ := sb.run("", nil, tool); code != 7 {
			t.Errorf("%s in airgap: want curl blocked (7), got %d", tool, code)
		}
	}
	if _, _, stderr := sb.run("", nil, "maybe-net"); !strings.Contains(stderr, "fab --online maybe-net") {
		t.Errorf("a tool starved by the airgap must say how to go online, got %q", stderr)
	}
	_, stdout, _ := sb.run("", nil, "--json", "posture")
	if !strings.Contains(stdout, `"level": "kernel"`) {
		t.Errorf("posture must report who enforces the airgap: %s", stdout)
	}
}

func TestGuaranteeShipNeverReportsReadyWithoutRunningTests(t *testing.T) {
	sb := newSandbox(t)
	repo := t.TempDir()
	marker := filepath.Join(repo, "tests-ran")
	sb.writeExecutable("git-infra", fmt.Sprintf(`#!/bin/sh
echo '{"name":"demo","status":1,"targets":[{"env":"local","test":"touch %s"}]}'
`, marker))
	type report struct {
		Data struct {
			Ready   bool   `json:"ready"`
			Verdict string `json:"verdict"`
		} `json:"data"`
	}
	ship := func(args ...string) (int, report) {
		code, stdout, _ := sb.run("", nil, append([]string{"--json", "ship", "--repo", "demo", "--dir", repo}, args...)...)
		var r report
		if err := json.Unmarshal([]byte(stdout), &r); err != nil {
			t.Fatalf("ship json: %v\n%s", err, stdout)
		}
		return code, r
	}

	code, dry := ship("--dry-run")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("dry-run executed the tests")
	}
	if code != 0 || dry.Data.Ready || dry.Data.Verdict != "dry-run" {
		t.Errorf("dry-run ran nothing: want exit 0, ready=false, verdict=dry-run; got %d %+v", code, dry.Data)
	}
	if _, human, _ := sb.run("", nil, "ship", "--repo", "demo", "--dir", repo, "--dry-run"); strings.Contains(human, "GREEN") {
		t.Errorf("dry-run prints GREEN: %s", human)
	}

	// The gate tools are not installed here: passing tests are not a full green.
	_, real := ship()
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("ship did not run the registered tests")
	}
	if !real.Data.Ready || real.Data.Verdict != "partial" {
		t.Errorf("want ready with verdict=partial, got %+v", real.Data)
	}
}

func TestGuaranteeSignalsStopCommandsWaitingOnStdin(t *testing.T) {
	sb := newSandbox(t)
	for _, name := range []string{"mcp", "explain"} {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			cmd := exec.Command(sb.bin, name)
			cmd.Env = sb.env()
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(300 * time.Millisecond)
			_ = cmd.Process.Signal(sig)
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			select {
			case <-done:
				if code := cmd.ProcessState.ExitCode(); code != 130 {
					t.Errorf("fab %s after %v: want exit 130, got %d", name, sig, code)
				}
			case <-time.After(3 * time.Second):
				t.Errorf("fab %s ignores %v", name, sig)
				_ = cmd.Process.Kill()
				<-done
			}
			_ = stdin.Close()
		}
	}
}

func TestGuaranteeInvalidCronIsNotExplained(t *testing.T) {
	sb := newSandbox(t)
	for _, expr := range []string{"99 99 * * *", "*/0 * * * *", "5-1 * * * *", "* * 0 * *", "1,,2 * * * *"} {
		if code, stdout, stderr := sb.run("", nil, expr); code == 0 || !strings.Contains(stderr, "invalid cron expression") {
			t.Errorf("%q is not a valid cron expression, fab said: %s%s", expr, stdout, stderr)
		}
	}
	for _, expr := range []string{"*/5 * * * *", "0 9 * * 1-5", "0,30 8-18/2 1 1,6 7"} {
		if code, _, stderr := sb.run("", nil, expr); code != 0 {
			t.Errorf("%q is valid, fab refused it: %s", expr, stderr)
		}
	}
}
