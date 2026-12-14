package netguard

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary re-executes itself as the guarded child.
func TestMain(m *testing.M) {
	switch os.Getenv("NETGUARD_PROBE") {
	case "":
		os.Exit(m.Run())
	case "tcp", "udp":
		d := net.Dialer{Timeout: 2 * time.Second}
		c, err := d.Dial(os.Getenv("NETGUARD_PROBE"), os.Getenv("NETGUARD_ADDR"))
		if errors.Is(err, syscall.EPERM) {
			os.Exit(77)
		}
		if err != nil {
			os.Exit(1)
		}
		_ = c.Close()
		os.Exit(0)
	}
}

func runProbe(t *testing.T, guarded bool, network, addr string) int {
	t.Helper()
	bin, args := os.Args[0], []string{}
	if guarded {
		bin, args = Wrap(bin, args)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "NETGUARD_PROBE="+network, "NETGUARD_ADDR="+addr)
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		return ee.ExitCode()
	}
	return 0
}

func requireKernel(t *testing.T) {
	t.Helper()
	if Status().Level != Kernel {
		t.Skipf("kernel enforcement not available: %s", Status().Detail)
	}
}

func TestGuardedChildCannotReachTheNetwork(t *testing.T) {
	requireKernel(t)
	// UDP connect sends no packet, so the unguarded control stays silent too.
	for _, addr := range []string{"192.0.2.1:9", "[2001:db8::1]:9"} {
		if code := runProbe(t, true, "udp", addr); code != 77 {
			t.Errorf("guarded udp to %s: want EPERM (77), got exit %d", addr, code)
		}
	}
	if code := runProbe(t, true, "tcp", "192.0.2.1:9"); code != 77 {
		t.Errorf("guarded tcp: want EPERM (77), got exit %d", code)
	}
	if code := runProbe(t, false, "udp", "192.0.2.1:9"); code == 77 {
		t.Error("control: the unguarded child was denied too, so this test proves nothing")
	}
}

func TestGuardedChildKeepsLoopback(t *testing.T) {
	requireKernel(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if code := runProbe(t, true, "tcp", l.Addr().String()); code != 0 {
		t.Fatalf("loopback must stay reachable, got exit %d", code)
	}
}

func TestGuardedSetuidPsStillRuns(t *testing.T) {
	requireKernel(t)
	bin, args := Wrap("/bin/ps", []string{"-p", "1"})
	if out, err := exec.Command(bin, args...).CombinedOutput(); err != nil {
		t.Fatalf("ps under the guard: %v\n%s", err, out)
	}
}

func TestStatusNeverClaimsWhatItCannotEnforce(t *testing.T) {
	st := Status()
	if runtime.GOOS != "darwin" && st.Level == Kernel {
		t.Fatalf("kernel level claimed on %s", runtime.GOOS)
	}
	if st.Level == Declared && st.Enforced() {
		t.Fatal("a declared airgap must not report as enforced")
	}
	if strings.TrimSpace(st.Detail) == "" {
		t.Fatal("the enforcement level needs an explanation")
	}
}

// launchctl could start a job outside the airgap: only its listing is let out.
func TestOnlyTheJobListingSkipsTheSandbox(t *testing.T) {
	if !isJobListing("/bin/launchctl", []string{"list"}) {
		t.Fatal("launchctl list is not recognised")
	}
	for _, c := range [][]string{{"/bin/launchctl"}, {"/bin/launchctl", "list", "x"}, {"/bin/launchctl", "submit"}, {"/tmp/launchctl", "list"}, {"launchctl", "list"}} {
		if isJobListing(c[0], c[1:]) {
			t.Errorf("%v skips the sandbox", c)
		}
	}
}

// LaunchServices starts an app outside the sandbox of who asks, and that app has
// the network. The bundle is empty, so nothing opens even without the rule: what
// changes is who says no.
func TestGuardedChildCannotHandOffToAnApp(t *testing.T) {
	requireKernel(t)
	bundle := filepath.Join(t.TempDir(), "Empty.app")
	if err := os.MkdirAll(filepath.Join(bundle, "Contents"), 0o755); err != nil {
		t.Fatal(err)
	}
	const reached = "executable is missing"
	control, _ := exec.Command("/usr/bin/open", bundle).CombinedOutput()
	if !strings.Contains(string(control), reached) {
		t.Skipf("LaunchServices answers something else here: %s", control)
	}
	bin, args := Wrap("/usr/bin/open", []string{bundle})
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err == nil || strings.Contains(string(out), reached) {
		t.Fatalf("open reached LaunchServices from the airgap: %v\n%s", err, out)
	}
}

// nsurlsessiond downloads for whoever asks it, outside the profile of the asker.
// The probe above opens sockets itself, so it would not notice.
func TestTheDownloadDaemonIsOutOfReach(t *testing.T) {
	for _, allowLocal := range []bool{true, false} {
		rules := Rules(allowLocal)
		for _, service := range []string{"com.apple.nsurlsessiond", "com.apple.dnssd.service"} {
			if !regexp.MustCompile(`(?m)^\(deny mach-lookup .*\(global-name "` + regexp.QuoteMeta(service) + `"\)`).MatchString(rules) {
				t.Errorf("allowLocal=%v: the profile does not deny %s:\n%s", allowLocal, service, rules)
			}
		}
	}
}
