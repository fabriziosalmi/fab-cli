package installer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/registry"
)

func TestCheckURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://example.com/x": true, "http://127.0.0.1:8080/x": true, "http://[::1]/x": true, "http://localhost/x": true,
		"http://example.com/x": false, "http://localhost.example.com/x": false, "http://10.0.0.1/x": false, "ftp://127.0.0.1/x": false, "file:///etc/passwd": false, "https:///x": false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckURL(u); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// roundTrip answers without a network.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestARedirectToPlainHTTPIsNotFollowed(t *testing.T) {
	var plain int
	client := SecureClient(&http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if r.URL.Scheme == "http" {
			plain++
		} else {
			http.Redirect(rec, r, "http://example.com/x", http.StatusFound)
		}
		return rec.Result(), nil
	})}, time.Second)
	_, _, err := downloadAndHash(context.Background(), client, "https://example.com/x")
	if err == nil || !strings.Contains(err.Error(), "only https") || plain != 0 {
		t.Errorf("got %v after %d plain requests", err, plain)
	}
}

// release serves one asset for this machine, with what the case puts next to it.
func release(t *testing.T, archive []byte, extra map[string]string) (registry.Tool, Options) {
	t.Helper()
	asset := fmt.Sprintf("demo_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/dl/")
		switch body, ok := extra[name]; {
		case strings.HasPrefix(r.URL.Path, "/repos/"):
			assets := []map[string]string{{"name": asset, "browser_download_url": srv.URL + "/dl/" + asset}}
			for n := range extra {
				assets = append(assets, map[string]string{"name": n, "browser_download_url": srv.URL + "/dl/" + n})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1", "assets": assets})
		case name == asset:
			_, _ = w.Write(archive)
		case ok:
			_, _ = io.WriteString(w, body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return registry.Tool{Name: "demo", Binary: "demo", Install: registry.InstallSpec{Method: "binary", Repo: "o/demo"}},
		Options{ConfigDir: t.TempDir(), BinDir: t.TempDir(), APIBaseOverride: srv.URL}
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func TestInstallChecksTheSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	other, _, _ := ed25519.GenerateKey(nil)
	archive := makeTarGz(t, "demo", []byte("#!bin"))
	asset := fmt.Sprintf("demo_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	sums := sum(archive) + "  " + asset + "\n"
	signed := map[string]string{"checksums.txt": sums, asset + ".sig": hex.EncodeToString(ed25519.Sign(priv, archive))}

	for _, c := range []struct {
		name  string
		extra map[string]string
		key   ed25519.PublicKey
		want  string
	}{
		{"right key", signed, pub, ""},
		{"another key", signed, other, "verification FAILED"},
		{"no signature", map[string]string{"checksums.txt": sums}, pub, "no .sig"},
	} {
		tool, opts := release(t, archive, c.extra)
		opts.PublicKey = hex.EncodeToString(c.key)
		res, err := Install(context.Background(), tool, opts)
		_, statErr := os.Stat(filepath.Join(opts.BinDir, "demo"))
		if c.want == "" {
			if err != nil || !res.Verified || statErr != nil {
				t.Errorf("%s: %+v, %v, %v", c.name, res, err, statErr)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) || !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s: got %v, want %q and no file (%v)", c.name, err, c.want, statErr)
		}
	}
}

func TestInstallRefusesWhatItCannotCheck(t *testing.T) {
	archive := makeTarGz(t, "demo", []byte("#!bin"))
	asset := fmt.Sprintf("demo_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	for name, c := range map[string]struct {
		extra map[string]string
		sha   string
		want  string
	}{
		"pin that is not a digest":       {nil, "0000", "64 hexadecimal"},
		"pin of something else":          {nil, strings.Repeat("a", 64), "sha256 mismatch"},
		"checksums without the asset":    {map[string]string{"checksums.txt": sum(archive) + "  other.tar.gz\n"}, "", "no matching SHA256"},
		"checksums that are not digests": {map[string]string{"checksums.txt": "zz  " + asset + "\n"}, "", "no matching SHA256"},
	} {
		tool, opts := release(t, archive, c.extra)
		opts.SHA256 = c.sha
		_, err := Install(context.Background(), tool, opts)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
		if left, _ := os.ReadDir(opts.BinDir); len(left) != 0 {
			t.Errorf("%s: left %v behind", name, left)
		}
	}
}

// The name in the archive only says which entry to take: the file goes where fab
// decides, under the name of the tool.
func TestAnArchiveDoesNotChooseWhereItsFilesGo(t *testing.T) {
	for _, entry := range []string{"../../demo", "/tmp/demo", "a/../../demo"} {
		archive := makeTarGz(t, entry, []byte("#!bin"))
		tool, opts := release(t, archive, nil)
		opts.SHA256 = sum(archive)
		res, err := Install(context.Background(), tool, opts)
		if err != nil || res.BinaryPath != filepath.Join(opts.BinDir, "demo") {
			t.Errorf("%s: %+v, %v", entry, res, err)
		}
		if b, err := os.ReadFile(filepath.Join(opts.BinDir, "demo")); err != nil || !bytes.Equal(b, []byte("#!bin")) {
			t.Errorf("%s: %q, %v", entry, b, err)
		}
	}
}

// fakeUV puts on PATH a uv that runs script to install, and that has programs in
// its own directory, which is not on PATH.
func fakeUV(t *testing.T, script string, programs ...string) (dir string) {
	t.Helper()
	bin, dir := t.TempDir(), t.TempDir()
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bin, "uv"), `[ "$*" = "tool dir --bin" ] && { echo "`+dir+`"; exit; }`+"\n"+script)
	for _, p := range programs {
		write(filepath.Join(dir, p), "true")
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return dir
}

func TestUVInstallsAPackageByItsName(t *testing.T) {
	tool := registry.Tool{Name: "cert", Binary: "cert", Install: registry.InstallSpec{Method: "uv", Package: "cert-cli"}}
	for version, want := range map[string]string{"": "cert-cli", "v0.1.7": "cert-cli==0.1.7"} {
		fakeUV(t, `echo "$*"`, "cert")
		var out strings.Builder
		res, err := Install(context.Background(), tool, Options{Version: version, ConfigDir: t.TempDir(), BinDir: t.TempDir(), Stdout: &out, Stderr: &out})
		if err != nil || out.String() != "tool install "+want+"\n" || res.SourceURL != "https://pypi.org/project/cert-cli/" {
			t.Errorf("%q: ran %q, %+v, %v", version, out.String(), res, err)
		}
	}
}

// A tool without a release is in the catalog, and fab says where to get it.
func TestAToolWithoutAReleaseNamesItsRepository(t *testing.T) {
	tool := registry.Tool{Name: "g", Binary: "g", Install: registry.InstallSpec{Method: "path", Forge: "github", Repo: "o/g"}}
	if _, err := Install(context.Background(), tool, Options{ConfigDir: t.TempDir(), BinDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "https://github.com/o/g") {
		t.Errorf("got %v", err)
	}
}

func TestUVRefusesTheChecksItDoesNotMake(t *testing.T) {
	remote := registry.Tool{Name: "lws", Binary: "lws", Install: registry.InstallSpec{Method: "uv", Repo: "o/lws"}}
	local := registry.Tool{Name: "lws", Binary: "lws", Install: registry.InstallSpec{Method: "uv", Path: "/src/lws"}}
	for name, c := range map[string]struct {
		tool registry.Tool
		opts Options
	}{
		"sha256":                  {remote, Options{SHA256: strings.Repeat("0", 64)}},
		"pubkey":                  {remote, Options{PublicKey: "deadbeef"}},
		"version of a local path": {local, Options{Version: "v9.9"}},
	} {
		c.opts.ConfigDir, c.opts.BinDir, c.opts.DryRun = t.TempDir(), t.TempDir(), true
		if res, err := Install(context.Background(), c.tool, c.opts); err == nil {
			t.Errorf("%s was dropped: %+v", name, res)
		}
	}
}

func TestVerifyReadsOnlyRegularFilesAndDoesNotRepeatAKeyFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	key := []byte("FAKE-WIREGUARD-PRIVATE-KEY-00032")
	keyFile, file, sig := write("wg.key", key), write("f", []byte("x")), hex.EncodeToString(make([]byte, 64))
	res, err := VerifyFileEd25519(file, sig, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(res)
	if strings.Contains(string(out), hex.EncodeToString(key)) || res.PublicKeySHA256 != sum(key) {
		t.Errorf("the content of the key file came out: %s", out)
	}
	if res, err := VerifyFileEd25519(file, sig, hex.EncodeToString(key)); err != nil || res.PublicKeyHex != hex.EncodeToString(key) {
		t.Errorf("a key that was typed is shown: %+v, %v", res, err)
	}

	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 3)
	go func() {
		for _, args := range [][3]string{{fifo, sig, keyFile}, {file, fifo, keyFile}, {file, sig, fifo}} {
			_, err := VerifyFileEd25519(args[0], args[1], args[2])
			done <- err
		}
	}()
	for range 3 {
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "not a regular file") {
				t.Errorf("a pipe: got %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a pipe keeps verify waiting")
		}
	}
	if _, err := readFileConfined(write("big", make([]byte, 100)), 99); err == nil {
		t.Error("a file over the limit was read")
	}
}

func TestABinaryOverTheCapIsNotCut(t *testing.T) {
	if b, err := readCapped(strings.NewReader("12345"), 5); err != nil || string(b) != "12345" {
		t.Errorf("at the cap: %q, %v", b, err)
	}
	if b, err := readCapped(strings.NewReader("123456"), 5); err == nil {
		t.Errorf("over the cap: %q", b)
	}
}

// uv can start something that keeps the output open after it is done.
func TestInstallDoesNotWaitForWhatUVLeavesRunning(t *testing.T) {
	fakeUV(t, "sleep 20 &", "lws")
	tool := registry.Tool{Name: "lws", Binary: "lws", Install: registry.InstallSpec{Method: "uv", Repo: "o/lws"}}
	start := time.Now()
	var out bytes.Buffer
	if _, err := Install(context.Background(), tool, Options{ConfigDir: t.TempDir(), Stdout: &out, Stderr: &out}); err != nil {
		t.Errorf("uv went well and the install did not: %v", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("it waited %s", d)
	}
}

// What uv installed must be there to run, and an older program of the same name
// somewhere else is not it.
func TestUVWithoutTheProgramIsAnError(t *testing.T) {
	tool := registry.Tool{Name: "lws", Binary: "lws", Install: registry.InstallSpec{Method: "uv", Package: "lws"}}
	opts := Options{ConfigDir: t.TempDir(), BinDir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(opts.BinDir, "lws"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeUV(t, "true", "other")
	if res, err := Install(context.Background(), tool, opts); err == nil || !strings.Contains(err.Error(), `no program "lws"`) {
		t.Errorf("got %+v, %v", res, err)
	}
	if lf, err := LoadLockfile(opts.ConfigDir); err != nil || len(lf.Entries) != 0 {
		t.Errorf("the lock has %v, %v", lf.Entries, err)
	}
	dir := fakeUV(t, "true", "lws")
	if res, err := Install(context.Background(), tool, opts); err != nil || res.BinaryPath != filepath.Join(dir, "lws") {
		t.Errorf("got %+v, %v", res, err)
	}
}

func TestWhatIsNotAProgramIsNotInstalled(t *testing.T) {
	for _, body := range []string{"", "<html>not found</html>", "\x1f\x8b\x08gzip", "\xfd7zXZ\x00"} {
		archive := makeTarGz(t, "demo", []byte(body))
		tool, opts := release(t, archive, nil)
		opts.SHA256 = sum(archive)
		if _, err := Install(context.Background(), tool, opts); err == nil || !strings.Contains(err.Error(), "is not a program") {
			t.Errorf("%q: got %v", body, err)
		}
		if left, _ := os.ReadDir(opts.BinDir); len(left) != 0 {
			t.Errorf("%q: left %v behind", body, left)
		}
	}
}

// The label of a release can be wrong: the header of the program says what it is for.
func TestAProgramOfAnotherMachineIsNotOne(t *testing.T) {
	elf := func(machine byte) string {
		return "\x7fELF\x02\x01\x01" + strings.Repeat("\x00", 11) + string([]byte{machine, 0})
	}
	macho := func(cpu byte) string {
		return "\xcf\xfa\xed\xfe" + string([]byte{cpu, 0, 0, 1}) + strings.Repeat("\x00", 24)
	}
	fat := func(magic string, size int, cpus ...byte) string {
		out := magic + string([]byte{0, 0, 0, byte(len(cpus))})
		for _, c := range cpus {
			out += string([]byte{1, 0, 0, c}) + strings.Repeat("\x00", size-4)
		}
		return out
	}
	both := fat("\xca\xfe\xba\xbe", 20, 7, 12)
	for _, c := range []struct {
		name, data string
		runsOn     []string
	}{
		{"ELF amd64", elf(62), []string{"linux/amd64", "linux/mips"}},
		{"ELF arm64", elf(183), []string{"linux/arm64", "linux/mips"}},
		{"ELF arm", elf(40), []string{"linux/arm", "linux/mips"}},
		{"Mach-O arm64", macho(12), []string{"darwin/arm64"}},
		{"Mach-O amd64", macho(7), []string{"darwin/amd64"}},
		{"Mach-O of both", both, []string{"darwin/amd64", "darwin/arm64"}},
		{"Mach-O of both, 64-bit table", fat("\xca\xfe\xba\xbf", 32, 7, 12), []string{"darwin/amd64", "darwin/arm64"}},
		{"Mach-O that is cut", both[:33], []string{"darwin/amd64"}},
		{"a Java class", "\xca\xfe\xba\xbe\x00\x00\x00\x34" + strings.Repeat("\x07", 40), nil},
		{"only the first bytes", "\x7fELF", nil},
		{"a script", "#!/bin/sh\n", []string{"linux/amd64", "linux/arm64", "linux/arm", "linux/mips", "darwin/amd64", "darwin/arm64"}},
	} {
		for _, machine := range []string{"linux/amd64", "linux/arm64", "linux/arm", "linux/mips", "darwin/amd64", "darwin/arm64"} {
			goos, goarch, _ := strings.Cut(machine, "/")
			if got, want := startsAsProgram([]byte(c.data), goos, goarch), slices.Contains(c.runsOn, machine); got != want {
				t.Errorf("%s on %s: %v", c.name, machine, got)
			}
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(self); err != nil || !startsAsProgram(data, runtime.GOOS, runtime.GOARCH) {
		t.Errorf("this test is a program of this machine, %v", err)
	}
}

func TestSelectAsset(t *testing.T) {
	for _, c := range []struct {
		name, goos, arch string
		assets           []string
		want             string
		ok               bool
	}{
		{"an archive before a plain binary", "darwin", "arm64", []string{"x-darwin-arm64", "x-darwin-arm64.tar.gz"}, "x-darwin-arm64.tar.gz", true},
		{"a plain binary before what fab cannot open", "linux", "amd64", []string{"x-linux-amd64.tar.xz", "x-linux-amd64.gz", "x-linux-amd64"}, "x-linux-amd64", true},
		{"only what fab cannot open", "linux", "amd64", []string{"x-linux-amd64.tar.xz"}, "x-linux-amd64.tar.xz", false},
		{"not the digest", "linux", "amd64", []string{"x-linux-amd64.sha512", "x-linux-amd64.minisig", "x-linux-amd64"}, "x-linux-amd64", true},
		{"32-bit ARM is not 64", "linux", "arm", []string{"x-linux-arm64", "x-linux-aarch64.tar.gz", "x-linux-armv7"}, "x-linux-armv7", true},
		{"arm inside a word", "linux", "arm", []string{"charm-linux-386", "charm-linux-amd64", "charm-linux-arm.tar.gz"}, "charm-linux-arm.tar.gz", true},
		{"only arm inside a word", "linux", "arm", []string{"charm-linux-386", "alarm_linux_riscv64"}, "", false},
		{"arm with its ABI", "linux", "arm", []string{"x-aarch64-linux-musl", "x-armv8-linux", "x-arm-unknown-linux-gnueabihf"}, "x-arm-unknown-linux-gnueabihf", true},
		{"arm6", "linux", "arm", []string{"x-linux-arm64", "x-linux-arm6"}, "x-linux-arm6", true},
		{"linuxarm", "linux", "arm", []string{"x-linuxarm64", "x-linuxarm"}, "x-linuxarm", true},
		{"armhf", "linux", "arm", []string{"x_linux_arm64", "x_linux_armhf"}, "x_linux_armhf", true},
		{"nothing for this machine", "linux", "arm", []string{"x-linux-arm64"}, "", false},
	} {
		var assets []releaseAsset
		for _, n := range c.assets {
			assets = append(assets, releaseAsset{Name: n})
		}
		if got, ok := selectAsset(assets, c.goos, c.arch); got.Name != c.want || ok != c.ok {
			t.Errorf("%s: got %q %v, want %q %v", c.name, got.Name, ok, c.want, c.ok)
		}
	}
}

// A digest without a name is about the file that the checksum is named after.
func TestABareDigestCountsOnlyForItsAsset(t *testing.T) {
	asset := fmt.Sprintf("demo_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	archive := makeTarGz(t, "demo", []byte("#!bin"))
	good, other := sum(archive), strings.Repeat("a", 64)
	for _, c := range []struct {
		name  string
		extra map[string]string
		want  string
	}{
		{"its own", map[string]string{asset + ".sha256": good + "\n"}, ""},
		{"of another asset", map[string]string{"demo_plan9_mips.tar.gz.sha256": good + "\n"}, "no matching SHA256"},
		{"of nobody", map[string]string{"sha256.txt": good}, "no matching SHA256"},
		{"two that disagree", map[string]string{asset + ".sha256": good, "checksums.txt": other + "  " + asset + "\n"}, "two different SHA256"},
		{"two in one file", map[string]string{"checksums.txt": good + "  " + asset + "\n" + other + "  " + asset + "\n"}, "two different SHA256"},
		{"twice the same", map[string]string{"checksums.txt": good + "  " + asset + "\n" + good + " *./" + asset + "\n"}, ""},
	} {
		tool, opts := release(t, archive, c.extra)
		_, err := Install(context.Background(), tool, opts)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
}

func TestInstallsAtTheSameTimeAllEndUpInTheLock(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := recordInstall(dir, LockEntry{Name: fmt.Sprint("tool", i)}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	lf, err := LoadLockfile(dir)
	if err != nil || len(lf.Entries) != 20 {
		t.Errorf("%d entries, %v", len(lf.Entries), err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*")); len(left) != 0 {
		t.Errorf("left %v behind", left)
	}
}
