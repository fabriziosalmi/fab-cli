package installer

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/registry"
)

func makeTarGz(t *testing.T, filename string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name: filename,
		Mode: 0o755,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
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

func TestInstallBinaryVerifiesSHA256AndLockfile(t *testing.T) {
	binContent := []byte("#!/bin/sh\necho installed-ok\n")
	archive := makeTarGz(t, "demo-cli", binContent)
	sum := sha256.Sum256(archive)
	shaHex := hex.EncodeToString(sum[:])

	assetName := fmt.Sprintf("demo-cli_1.2.3_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fabriziosalmi/demo-cli/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.2.3",
				"assets": []map[string]string{
					{"name": fmt.Sprintf("demo-cli-1.2.3-py3-none-macosx_12_0_%s.whl", runtime.GOARCH), "browser_download_url": srv.URL + "/dl/wrong.whl"},
					{"name": assetName, "browser_download_url": srv.URL + "/dl/" + assetName},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(archive)
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", shaHex, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgDir := t.TempDir()
	binDir := t.TempDir()

	tool := registry.Tool{
		Name:   "demo-cli",
		Binary: "demo-cli",
		Install: registry.InstallSpec{
			Method: "binary",
			Forge:  "github",
			Repo:   "fabriziosalmi/demo-cli",
		},
	}

	res, err := Install(context.Background(), tool, Options{
		ConfigDir:       cfgDir,
		BinDir:          binDir,
		APIBaseOverride: srv.URL,
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if res.Version != "v1.2.3" || res.SHA256 != shaHex {
		t.Fatalf("unexpected result: %+v", res)
	}

	found, err := LookBinary(binDir, "demo-cli")
	if err != nil || found != filepath.Join(binDir, "demo-cli") {
		t.Fatalf("LookBinary failed: found=%q err=%v", found, err)
	}

	lf, err := LoadLockfile(cfgDir)
	if err != nil {
		t.Fatalf("LoadLockfile failed: %v", err)
	}
	entry, ok := lf.Entries["demo-cli"]
	if !ok || entry.SHA256 != shaHex || entry.Version != "v1.2.3" {
		t.Fatalf("unexpected lockfile entry: %+v, ok=%v", entry, ok)
	}
	// doctor --verify-lock compares this digest with the file on disk.
	onDisk, err := os.ReadFile(found)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(onDisk); entry.BinSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("lock must record the digest of the installed file, got %q", entry.BinSHA256)
	}
}

func TestInstallBinaryFailsClosedOnSHA256Mismatch(t *testing.T) {
	archive := makeTarGz(t, "demo-cli", []byte("legit"))
	assetName := fmt.Sprintf("demo-cli_1.0.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	wrongSHA := strings.Repeat("a", 64)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/fabriziosalmi/demo-cli/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.0.0",
				"assets": []map[string]string{
					{"name": assetName, "browser_download_url": srv.URL + "/dl/" + assetName},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(archive)
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", wrongSHA, assetName)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfgDir := t.TempDir()
	binDir := t.TempDir()

	tool := registry.Tool{
		Name:   "demo-cli",
		Binary: "demo-cli",
		Install: registry.InstallSpec{
			Method: "binary",
			Forge:  "github",
			Repo:   "fabriziosalmi/demo-cli",
		},
	}

	if _, err := Install(context.Background(), tool, Options{
		ConfigDir:       cfgDir,
		BinDir:          binDir,
		APIBaseOverride: srv.URL,
		HTTPClient:      srv.Client(),
	}); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}

	if _, err := os.Stat(filepath.Join(binDir, "demo-cli")); !os.IsNotExist(err) {
		t.Fatal("binary must not exist in binDir after sha256 mismatch")
	}
}

func TestInstallBinaryFailsClosedWithoutChecksum(t *testing.T) {
	assetName := fmt.Sprintf("demo-cli_1.0.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v1.0.0",
			"assets": []map[string]string{
				{"name": assetName, "browser_download_url": srv.URL + "/dl/" + assetName},
			},
		})
	}))
	defer srv.Close()

	tool := registry.Tool{
		Name:   "demo-cli",
		Binary: "demo-cli",
		Install: registry.InstallSpec{
			Method: "binary",
			Forge:  "github",
			Repo:   "fabriziosalmi/demo-cli",
		},
	}

	if _, err := Install(context.Background(), tool, Options{
		ConfigDir:       t.TempDir(),
		BinDir:          t.TempDir(),
		APIBaseOverride: srv.URL,
		HTTPClient:      srv.Client(),
	}); err == nil {
		t.Fatal("expected error when release has no checksum asset")
	}
}

func TestInstallUVDelegation(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "uv.log")
	fakeUV(t, fmt.Sprintf(`echo "$*" > %q`, logFile), "lws")

	tool := registry.Tool{
		Name:   "lws",
		Binary: "lws",
		Install: registry.InstallSpec{
			Method: "uv",
			Forge:  "github",
			Repo:   "fabriziosalmi/lws",
		},
	}

	cfgDir := t.TempDir()
	_, err := Install(context.Background(), tool, Options{
		ConfigDir: cfgDir,
		Upgrade:   true,
	})
	if err != nil {
		t.Fatalf("Install UV failed: %v", err)
	}
	got, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "tool install --force git+https://github.com/fabriziosalmi/lws.git"
	if strings.TrimSpace(string(got)) != want {
		t.Fatalf("uv args = %q, want %q", strings.TrimSpace(string(got)), want)
	}
}

func TestExtractBinaryByItsNameOrTheNameOfTheArchive(t *testing.T) {
	zipOf := func(name string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("bin")); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	for _, tc := range []struct {
		entry string
		found bool
	}{{"lgit", true}, {"dir/lgit", true}, {"lgit-darwin-arm64", true}, {"lgit-linux-amd64", false}, {"lgit.1", false}, {"README", false}} {
		for asset, data := range map[string][]byte{"lgit-darwin-arm64.tar.gz": makeTarGz(t, tc.entry, []byte("bin")), "lgit-darwin-arm64.zip": zipOf(tc.entry)} {
			got, err := extractBinary(asset, "lgit", data)
			if (err == nil) != tc.found || tc.found && string(got) != "bin" {
				t.Errorf("%s with %s: got %q, %v", asset, tc.entry, got, err)
			}
		}
	}
}
