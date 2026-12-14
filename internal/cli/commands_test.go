package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
)

func TestConfirmTakesOnlyAYes(t *testing.T) {
	for in, want := range map[string]bool{"y\n": true, "YES\n": true, "s\n": true, "sì\n": true, "\n": false, "": false, "n\n": false, "yep\n": false, "1\n": false} {
		var errOut strings.Builder
		if got := confirm(context.Background(), IO{Stdin: strings.NewReader(in), Stderr: &errOut}, "Sure?"); got != want {
			t.Errorf("confirm(%q) = %v, want %v", in, got, want)
		}
	}
}

// A line that "fab net" or "fab sys" shows must run the recipe it stands for.
func TestListedCommandsRunTheirRecipe(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	store, err := recipes.Load(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	values := strings.NewReplacer("<host>", "example.com", "<port>", "443", "<pid>", "1", "<service>", "web", "<path>", "x.log", "<src>", "a", "<dst>", "b",
		"<in>", "x.pdf", "<first>", "a.pdf", "<second>", "b.pdf", "<text>", "x", "<name>", "x", "<folder>", "x",
		"<url>", "https://example.com/x", "<repo>", "org/name", "<from>", "x", "<to>", "me@example.com:/x",
		"<ip>", "192.0.2.1", "<cert>", "x.pem", "<key>", "x.key")
	aliases := 0
	for id, r := range store.Recipes {
		line := values.Replace(shortCommand(reg, store, recipes.SearchMatch{ID: id, Network: r.Network}))
		if strings.Contains(line, "<") {
			t.Errorf("%s: no test value for %q", id, line)
			continue
		}
		if !strings.Contains(line, " cmd ") {
			aliases++
			line += " --print"
		}
		var out, errOut bytes.Buffer
		args := strings.Fields(strings.TrimSuffix(line, " --exec"))[1:]
		code := Run(append([]string{"--config", cfg}, args...), IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut})
		if code != 0 || !strings.Contains(out.String(), id+" ") {
			t.Errorf("%q does not lead to %s: exit %d\n%s%s", line, id, code, out.String(), errOut.String())
		}
	}
	if aliases < 8 {
		t.Errorf("only %d recipes are shown by their alias", aliases)
	}
}

func TestShortCommandSkipsATakenAlias(t *testing.T) {
	cfg := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg, "registry.json"), []byte(`{"schema":"fab-registry-v1","tools":[{"name":"iptool","aliases":["ip"],"layer":"ops","language":"go","binary":"iptool","network":"offline","description":"x"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store, err := recipes.Load(cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := shortCommand(reg, store, recipes.SearchMatch{ID: "net.iface.addrs"}); got != "fab ifaces" {
		t.Errorf("got %q: ip is a tool here", got)
	}
}

// The address recipe on what ifconfig prints: no loopback, no link-local, no
// interface without an address.
func TestAddressesOfThisMachine(t *testing.T) {
	const ifconfig = "lo0: flags=8049<UP> mtu 16384\n\tinet 127.0.0.1 netmask 0xff000000\n\tinet6 ::1 prefixlen 128 \n" +
		"anpi0: flags=8863<UP> mtu 1500\n\tether 00:00:00:00:00:00\n\tstatus: inactive\n" +
		"en0: flags=8863<UP> mtu 1500\n\tinet6 fe80::1%en0 prefixlen 64\n\tinet 192.0.2.7 netmask 0xffffff00 broadcast 192.0.2.255\n\tinet6 2001:db8::7 prefixlen 64\n"
	store, err := recipes.Load(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range store.Recipes["net.iface.addrs"].Variants {
		if v.Requires[0] != "ifconfig" {
			continue
		}
		awk := exec.Command(v.Stages[1][0], v.Stages[1][1:]...)
		awk.Stdin = strings.NewReader(ifconfig)
		out, err := awk.CombinedOutput()
		if want := "en0          192.0.2.7\nen0          2001:db8::7\n"; err != nil || string(out) != want {
			t.Errorf("got %q (%v), want %q", out, err, want)
		}
		return
	}
	t.Fatal("no variant with ifconfig")
}
