package smart

import (
	"strings"
	"testing"
)

func TestDetectPortCIDRAndCron(t *testing.T) {
	rPort, ok := Detect("8006")
	if !ok || rPort.Kind != "port" || len(rPort.Ports) == 0 || rPort.Ports[0].Service != "Proxmox VE" {
		t.Fatalf("unexpected port detect: %+v ok=%v", rPort, ok)
	}

	rCIDR, ok := Detect("10.0.0.5/24")
	if !ok || rCIDR.Kind != "cidr" || rCIDR.CIDR.Network != "10.0.0.0" || rCIDR.CIDR.Broadcast != "10.0.0.255" || rCIDR.CIDR.UsableHosts != 254 {
		t.Fatalf("unexpected CIDR detect: %+v ok=%v", rCIDR, ok)
	}

	rCron, ok := Detect("*/5 * * * *")
	if !ok || rCron.Kind != "cron" || !strings.Contains(rCron.Cron.Summary, "every 5 minutes") {
		t.Fatalf("unexpected cron detect: %+v ok=%v", rCron, ok)
	}

	if _, ok := Detect("proxxx"); ok {
		t.Fatal("expected normal tool name not to trigger smart dispatch")
	}
}

func TestCronSaysWhatCronDoes(t *testing.T) {
	for expr, want := range map[string]string{
		"*/15 * * * *":    "every 15 minutes",
		"*/15,3 * * * *":  "at minute */15,3", // not "every 15,3 minutes"
		"0 3 */2 * *":     "every 2 days of the month",
		"0 9 1 * MON":     "at day of month 1 or at day of week MON (either one is enough)",
		"0 9 * jan-mar 1": "at month jan-mar",
		"0 9 */2 * 1":     "every 2 days of the month, every month, at day of week 1", // a star keeps the "and"
		"*/1 * * * *":     "Runs every minute,",
		"0 9 1,15 * *":    "at day of month 1,15",
		"0 0 * * sun,wed": "at day of week sun,wed",
	} {
		r, ok := Detect(expr)
		if !ok || r.Cron == nil || !strings.Contains(r.Cron.Summary, want) {
			t.Errorf("%q: got %+v, want %q", expr, r, want)
		}
	}
	for _, expr := range []string{"0 9 * * 1mon", "0 9 * 1jan *", "mon 9 * * *", "0 9 * * foo", "0 9 * 13 *"} {
		if r, ok := Detect(expr); ok {
			t.Errorf("%q was read as %+v", expr, r.Cron)
		}
	}
	if p := CronProblem("0 9 32 * MON"); !strings.Contains(p, `"32"`) {
		t.Errorf("a name in another field hides the problem: %q", p)
	}
}

func TestIPv6RangeIsTheRealOne(t *testing.T) {
	for in, want := range map[string][3]string{
		"2001:db8::/32":   {"2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff", "2^96"},
		"2001:db8::/120":  {"2001:db8::", "2001:db8::ff", "2^8"},
		"2001:db8::1/128": {"2001:db8::1", "2001:db8::1", "2^0"},
		"::/0":            {"::", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "2^128"},
		"10.0.0.0/24":     {"10.0.0.1", "10.0.0.254", "256"},
	} {
		r, ok := Detect(in)
		if !ok || r.CIDR == nil {
			t.Fatalf("%q not read", in)
		}
		if small := r.CIDR.PrefixBits > 64 || r.CIDR.Version == 4; small != (r.CIDR.TotalAddrs != 0) || small != (r.CIDR.UsableHosts != 0) {
			t.Errorf("%q: total_addrs is %d", in, r.CIDR.TotalAddrs)
		}
		if got := [3]string{r.CIDR.FirstHost, r.CIDR.LastHost, r.CIDR.Total}; got != want {
			t.Errorf("%q: got %v, want %v", in, got, want)
		}
	}
}
