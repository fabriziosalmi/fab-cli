//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeDef0 fails with a SARIF finding for every file called *.bad.
const fakeDef0 = `#!/bin/sh
[ "$2" = --help ] && exit 0
r=
for f in *.bad; do [ -e "$f" ] && r="$r${r:+,}{\"ruleId\":\"D0\",\"level\":\"error\",\"message\":{\"text\":\"bad file\"},\"locations\":[{\"physicalLocation\":{\"artifactLocation\":{\"uri\":\"$f\"}}}]}"; done
echo "{\"version\":\"2.1.0\",\"runs\":[{\"results\":[$r]}]}"
[ -z "$r" ]
`

func TestGateAndShipStopOnlyWhatIsNew(t *testing.T) {
	r := newShipRepo(t)
	r.writeExecutable("def0", fakeDef0)
	r.write("old.bad", "x\n")
	r.git("add", "-A")
	r.git("commit", "-qm", "old finding")
	r.git("update-ref", "refs/remotes/origin/main", "HEAD")

	gate := func(args ...string) (int, string) {
		code, stdout, stderr := r.run("", nil, append([]string{"gate", "--repo", "demo", "--dir", r.dir}, args...)...)
		return code, stdout + stderr
	}
	if code, out := gate(); code != 0 || !strings.Contains(out, "nothing new, 1 old finding") || !strings.Contains(out, "does not block; --all counts everything") {
		t.Errorf("an old finding must not block: %d %s", code, out)
	}
	if code, out := gate("--all"); code != 1 || !strings.Contains(out, "1 finding: D0 old.bad") {
		t.Errorf("--all must block on it: %d %s", code, out)
	}
	r.mustShip()
	var rec struct {
		GateBase string `json:"gate_base"`
	}
	raw, err := os.ReadFile(filepath.Join(r.dir, ".git", "fab", "ship.json"))
	if err != nil || json.Unmarshal(raw, &rec) != nil || len(rec.GateBase) < 40 {
		t.Errorf("the receipt must record the base: %v %s", err, raw)
	}

	r.write("new.bad", "x\n")
	r.write("new2.bad", "x\n")
	if code, out := gate(); code != 1 || !strings.Contains(out, "2 new findings, 1 old") || !strings.Contains(out, "D0 new2.bad: bad file") {
		t.Errorf("a new finding must block and be listed: %d %s", code, out)
	}
	if code, d := r.ship(nil); code == 0 || d.Ready {
		t.Errorf("ship must stop on a new finding: %d %+v", code, d)
	}
	for _, args := range [][]string{{"--base"}, {"--base", ""}, {"--all", "--base", "HEAD"}} {
		if code, out := gate(args...); code != 1 || !strings.Contains(out, "ERR_USAGE") {
			t.Errorf("%v must be a usage error: %d %s", args, code, out)
		}
	}
	if code, out := gate("--base", "nope"); code != 1 || !strings.Contains(out, `no commit "nope"`) {
		t.Errorf("an unknown base must be an error: %d %s", code, out)
	}
}

func TestGateThatIsStoppedExits130WithoutAReport(t *testing.T) {
	r := newShipRepo(t)
	started := filepath.Join(r.home, "started")
	r.writeExecutable("def0", "#!/bin/sh\n[ \"$2\" = --help ] && exit 0\ntouch '"+started+"'\nexec sleep 30\n")

	var stdout, stderr strings.Builder
	cmd := exec.Command(r.bin, "gate", "--repo", "demo", "--dir", r.dir)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = r.env(), r.dir, &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(started); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 130 {
		t.Fatalf("err = %v, want exit 130; stderr %q", err, stderr.String())
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it took %s to stop", took)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "no verdict") {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}

func TestGateFromTheHomeRefusesAtOnce(t *testing.T) {
	sb := newSandbox(t)
	code, stdout, stderr := sb.runIn(sb.home, "gate")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "holds your whole home") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
