package installer

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
)

const maxDownloadBytes = 256 << 20 // 256 MiB safety cap

type Options struct {
	Version         string
	SHA256          string
	PublicKey       string
	DryRun          bool
	Upgrade         bool
	ConfigDir       string
	BinDir          string
	HTTPClient      *http.Client
	APIBaseOverride string // for local httptest servers
	Stdout          io.Writer
	Stderr          io.Writer
}

type Result struct {
	Tool       string `json:"tool"`
	Method     string `json:"method"`
	Version    string `json:"version"`
	SHA256     string `json:"sha256,omitempty"`
	Verified   bool   `json:"ed25519_verified,omitempty"`
	BinaryPath string `json:"binary_path"`
	SourceURL  string `json:"source_url,omitempty"`
	DryRun     bool   `json:"dry_run"`
}

func Install(ctx context.Context, tool registry.Tool, opts Options) (*Result, error) {
	if opts.ConfigDir == "" {
		opts.ConfigDir = registry.DefaultConfigDir()
	}
	if opts.BinDir == "" {
		opts.BinDir = DefaultBinDir()
	}
	opts.HTTPClient = SecureClient(opts.HTTPClient, 60*time.Second)

	switch tool.Install.Method {
	case "binary":
		return installBinary(ctx, tool, opts)
	case "uv":
		return installUV(ctx, tool, opts)
	case "path":
		if src := tool.Install.Source(); src != "" {
			return nil, fmt.Errorf("%s has no release that fab can install: follow %s, and fab finds %q on your PATH", tool.Name, src, tool.Binary)
		}
		return nil, fmt.Errorf("fab has no install source for %s: put %q on your PATH", tool.Name, tool.Binary)
	default:
		return nil, fmt.Errorf("tool %q has unsupported install method %q", tool.Name, tool.Install.Method)
	}
}

type releaseAsset struct {
	Name string
	URL  string
}

type releaseInfo struct {
	Tag    string
	Assets []releaseAsset
}

func installBinary(ctx context.Context, tool registry.Tool, opts Options) (*Result, error) {
	rel, err := fetchRelease(ctx, tool, opts)
	if err != nil {
		return nil, err
	}

	asset, ok := selectAsset(rel.Assets, runtime.GOOS, runtime.GOARCH)
	if !ok {
		if asset.Name != "" {
			return nil, fmt.Errorf("%s (%s) has %s for this machine, a format that fab does not open: only .tar.gz, .zip and plain binaries", tool.Name, rel.Tag, output.Clean(asset.Name))
		}
		return nil, fmt.Errorf("no release asset for %s/%s found in %s (%s)", runtime.GOOS, runtime.GOARCH, tool.Name, rel.Tag)
	}

	var pub ed25519.PublicKey
	var sigAsset releaseAsset
	if strings.TrimSpace(opts.PublicKey) != "" {
		if pub, err = ParseEd25519PublicKey(opts.PublicKey); err != nil {
			return nil, fmt.Errorf("parse --pubkey: %w", err)
		}
		if sigAsset, ok = findSignatureAsset(rel.Assets, asset.Name); !ok {
			return nil, fmt.Errorf("refusing unverified install: no .sig/.ed25519 asset found for %s", asset.Name)
		}
	}

	expectedSHA := strings.ToLower(strings.TrimSpace(opts.SHA256))
	if expectedSHA != "" && !isHexSHA256(expectedSHA) {
		return nil, fmt.Errorf("--sha256 wants the 64 hexadecimal characters of a digest")
	}
	if expectedSHA == "" {
		sha, err := resolveAssetChecksum(ctx, opts.HTTPClient, rel.Assets, asset.Name)
		if err != nil {
			return nil, fmt.Errorf("refusing unverified binary install for %s (%s): %w", tool.Name, asset.Name, err)
		}
		expectedSHA = sha
	}

	targetPath := filepath.Join(opts.BinDir, tool.Binary)
	res := &Result{
		Tool:       tool.Name,
		Method:     "binary",
		Version:    rel.Tag,
		SHA256:     expectedSHA,
		BinaryPath: targetPath,
		SourceURL:  asset.URL,
		DryRun:     opts.DryRun,
	}
	if opts.DryRun {
		return res, nil
	}

	payload, actualSHA, err := downloadAndHash(ctx, opts.HTTPClient, asset.URL)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", asset.URL, err)
	}
	if actualSHA != expectedSHA {
		return nil, fmt.Errorf("sha256 mismatch for %s: expected %s, got %s", asset.Name, expectedSHA, actualSHA)
	}

	if pub != nil {
		sigRaw, _, err := downloadAndHash(ctx, opts.HTTPClient, sigAsset.URL)
		if err != nil {
			return nil, fmt.Errorf("download signature %s: %w", sigAsset.Name, err)
		}
		sigBytes, err := ParseEd25519SignatureBytes(sigRaw)
		if err != nil {
			return nil, fmt.Errorf("parse signature %s: %w", sigAsset.Name, err)
		}
		if !VerifyBytesEd25519(payload, sigBytes, pub) {
			return nil, fmt.Errorf("Ed25519 signature verification FAILED for %s", asset.Name)
		}
		res.Verified = true
	}

	binBytes, err := extractBinary(asset.Name, tool.Binary, payload)
	if err != nil {
		return nil, fmt.Errorf("extract %s: %w", asset.Name, err)
	}
	if !startsAsProgram(binBytes, runtime.GOOS, runtime.GOARCH) {
		return nil, fmt.Errorf("%s of %s is not a program for %s: nothing was installed", tool.Binary, asset.Name, runtime.GOOS)
	}

	binSum := sha256.Sum256(binBytes)

	if err := os.MkdirAll(opts.BinDir, 0o750); err != nil {
		return nil, err
	}
	if err := replaceFile(targetPath, binBytes, 0o750); err != nil {
		return nil, err
	}

	err = recordInstall(opts.ConfigDir, LockEntry{
		Name:        tool.Name,
		Method:      "binary",
		Version:     rel.Tag,
		SHA256:      actualSHA,
		BinSHA256:   hex.EncodeToString(binSum[:]),
		BinaryPath:  targetPath,
		SourceURL:   asset.URL,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return nil, err
	}

	return res, nil
}

func fetchRelease(ctx context.Context, tool registry.Tool, opts Options) (*releaseInfo, error) {
	forge := strings.ToLower(strings.TrimSpace(tool.Install.Forge))
	if forge == "" || forge == "github" || forge == "github.com" {
		return fetchGitHubRelease(ctx, tool, opts)
	}
	return fetchGitLabRelease(ctx, forge, tool, opts)
}

func fetchGitHubRelease(ctx context.Context, tool registry.Tool, opts Options) (*releaseInfo, error) {
	base := "https://api.github.com"
	if opts.APIBaseOverride != "" {
		base = strings.TrimRight(opts.APIBaseOverride, "/")
	}
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", base, tool.Install.Repo)
	if opts.Version != "" {
		endpoint = fmt.Sprintf("%s/repos/%s/releases/tags/%s", base, tool.Install.Repo, url.PathEscape(opts.Version))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "fab-cli")

	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release lookup %s returned HTTP %d", endpoint, resp.StatusCode)
	}

	var raw struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&raw); err != nil {
		return nil, err
	}
	rel := &releaseInfo{Tag: output.Clean(raw.TagName)}
	for _, a := range raw.Assets {
		rel.Assets = append(rel.Assets, releaseAsset{Name: a.Name, URL: a.BrowserDownloadURL})
	}
	return rel, nil
}

func fetchGitLabRelease(ctx context.Context, forge string, tool registry.Tool, opts Options) (*releaseInfo, error) {
	base := "https://" + forge
	if opts.APIBaseOverride != "" {
		base = strings.TrimRight(opts.APIBaseOverride, "/")
	}
	proj := url.PathEscape(tool.Install.Repo)
	endpoint := fmt.Sprintf("%s/api/v4/projects/%s/releases", base, proj)
	if opts.Version != "" {
		endpoint = fmt.Sprintf("%s/api/v4/projects/%s/releases/%s", base, proj, url.PathEscape(opts.Version))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "fab-cli")

	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gitlab release lookup %s returned HTTP %d", endpoint, resp.StatusCode)
	}

	type glRelease struct {
		TagName string `json:"tag_name"`
		Assets  struct {
			Links []struct {
				Name           string `json:"name"`
				DirectAssetURL string `json:"direct_asset_url"`
				URL            string `json:"url"`
			} `json:"links"`
		} `json:"assets"`
	}

	var picked glRelease
	body := io.LimitReader(resp.Body, 4<<20)
	if opts.Version != "" {
		if err := json.NewDecoder(body).Decode(&picked); err != nil {
			return nil, err
		}
	} else {
		var list []glRelease
		if err := json.NewDecoder(body).Decode(&list); err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("no releases found on %s for %s", forge, tool.Install.Repo)
		}
		picked = list[0]
	}

	rel := &releaseInfo{Tag: output.Clean(picked.TagName)}
	for _, l := range picked.Assets.Links {
		u := l.DirectAssetURL
		if u == "" {
			u = l.URL
		}
		rel.Assets = append(rel.Assets, releaseAsset{Name: l.Name, URL: u})
	}
	return rel, nil
}

// The numbers of the processors in the header of a program.
var (
	elfMachine = map[string]uint16{"386": 3, "arm": 40, "amd64": 62, "arm64": 183, "riscv64": 243}
	machoCPU   = map[string]uint32{"amd64": 0x01000007, "arm64": 0x0100000c}
)

// startsAsProgram reports whether data begins as a file that this kind of machine
// can run: a script, or a binary of its system and processor. An archive that fab
// did not open, or an error page, does not. Of a processor that fab does not know,
// only the system is checked.
func startsAsProgram(data []byte, goos, goarch string) bool {
	is := func(magic string) bool { return bytes.HasPrefix(data, []byte(magic)) }
	if is("#!") {
		return true
	}
	if len(data) < 20 {
		return false
	}
	if goos != "darwin" {
		var order binary.ByteOrder = binary.LittleEndian
		if data[5] == 2 {
			order = binary.BigEndian
		}
		want, known := elfMachine[goarch]
		return is("\x7fELF") && (!known || order.Uint16(data[18:]) == want)
	}
	want, known := machoCPU[goarch]
	if is("\xcf\xfa\xed\xfe") {
		return !known || binary.LittleEndian.Uint32(data[4:]) == want
	}
	// One file with the program of several processors.
	var entry int
	switch {
	case is("\xca\xfe\xba\xbe"):
		entry = 20
	case is("\xca\xfe\xba\xbf"):
		entry = 32
	default:
		return false
	}
	n := int(min(binary.BigEndian.Uint32(data[4:]), 16))
	for at := 8; n > 0 && at+entry <= len(data); n, at = n-1, at+entry {
		if !known || binary.BigEndian.Uint32(data[at:]) == want {
			return true
		}
	}
	return false
}

// arm32 finds 32-bit ARM in the name of an asset: "arm" is also in the 64-bit
// names and in words such as "charm".
var arm32 = regexp.MustCompile(`(^|[^a-z0-9]|linux)arm(v?[5-7]([^0-9]|$)|hf|el|32|[^a-z0-9]|$)`)

// selectAsset returns the asset for a machine. When the only ones are in a format
// that fab does not open, it returns one of them and false.
func selectAsset(assets []releaseAsset, goos, goarch string) (releaseAsset, bool) {
	osTokens := []string{goos}
	if goos == "darwin" {
		osTokens = append(osTokens, "macos", "apple-darwin")
	}
	archTokens := []string{goarch}
	switch goarch {
	case "arm64":
		archTokens = append(archTokens, "aarch64")
	case "amd64":
		archTokens = append(archTokens, "x86_64", "x64")
	}

	var fallback, closed *releaseAsset
	for i := range assets {
		a := assets[i]
		low := strings.ToLower(a.Name)
		if isChecksumAsset(low) || isNonBinaryPackage(low) {
			continue
		}
		forArch := matchesAny(low, archTokens)
		if goarch == "arm" {
			forArch = arm32.MatchString(low)
		}
		if matchesAny(low, osTokens) && forArch {
			if strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz") || strings.HasSuffix(low, ".zip") {
				return a, true
			}
			if isClosedArchive(low) {
				closed = &a
				continue
			}
			if fallback == nil {
				fallback = &a
			}
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	if closed != nil {
		return *closed, false
	}
	return releaseAsset{}, false
}

func isClosedArchive(lowerName string) bool {
	for _, ext := range []string{".xz", ".txz", ".bz2", ".tbz", ".tbz2", ".zst", ".tzst", ".lz4", ".br", ".gz", ".tar", ".7z", ".rar", ".exe"} {
		if strings.HasSuffix(lowerName, ext) {
			return true
		}
	}
	return false
}

func isNonBinaryPackage(lowerName string) bool {
	for _, ext := range []string{".whl", ".deb", ".rpm", ".apk", ".dmg", ".pkg", ".msi", ".sig", ".ed25519", ".sbom", ".json", ".asc", ".pem", ".pub", ".txt", ".md", ".sha512", ".sha512sum", ".sha1", ".md5", ".minisig", ".crt", ".cert", ".bundle", ".sigstore", ".jsonl", ".spdx", ".cdx"} {
		if strings.HasSuffix(lowerName, ext) {
			return true
		}
	}
	return false
}

func findSignatureAsset(assets []releaseAsset, assetName string) (releaseAsset, bool) {
	wantSig := assetName + ".sig"
	wantEd := assetName + ".ed25519"
	for _, a := range assets {
		if a.Name == wantSig || a.Name == wantEd {
			return a, true
		}
	}
	return releaseAsset{}, false
}

func isChecksumAsset(lowerName string) bool {
	return strings.Contains(lowerName, "checksum") ||
		strings.Contains(lowerName, "sha256") ||
		strings.HasSuffix(lowerName, ".sha256") ||
		strings.HasSuffix(lowerName, ".sha256sum")
}

func matchesAny(s string, tokens []string) bool {
	for _, tok := range tokens {
		if strings.Contains(s, tok) {
			return true
		}
	}
	return false
}

func resolveAssetChecksum(ctx context.Context, client *http.Client, assets []releaseAsset, assetName string) (string, error) {
	var candidates []releaseAsset
	for _, a := range assets {
		if isChecksumAsset(strings.ToLower(a.Name)) {
			candidates = append(candidates, a)
		}
	}
	if len(candidates) == 0 {
		return "", errors.New("no matching SHA256 checksum found in release assets (pass --sha256 to pin explicitly)")
	}

	results := make([][]string, len(candidates))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, a := range candidates {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, asset releaseAsset) {
			defer wg.Done()
			defer func() { <-sem }()
			data, _, err := downloadAndHash(ctx, client, asset.URL)
			if err != nil {
				return
			}
			// A digest without a name is about the file that the checksum is named after.
			own := strings.EqualFold(asset.Name, assetName+".sha256") || strings.EqualFold(asset.Name, assetName+".sha256sum")
			results[idx] = parseChecksumFile(string(data), assetName, own)
		}(i, a)
	}
	wg.Wait()

	found := ""
	for _, sha := range slices.Concat(results...) {
		if found != "" && sha != found {
			return "", fmt.Errorf("the release has two different SHA256 for %s", assetName)
		}
		found = sha
	}
	if found != "" {
		return found, nil
	}
	return "", errors.New("no matching SHA256 checksum found in release assets (pass --sha256 to pin explicitly)")
}

// parseChecksumFile finds the digests of assetName, one for each line about it. own says that the file is about
// that asset alone, so that a digest without a name counts.
func parseChecksumFile(content, assetName string, own bool) (found []string) {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		cand := strings.ToLower(fields[0])
		if !isHexSHA256(cand) {
			continue
		}
		if own && len(fields) == 1 && len(lines) == 1 {
			return []string{cand}
		}
		if len(fields) >= 2 {
			name := strings.TrimPrefix(fields[1], "*")
			name = filepath.Base(name)
			if name == assetName {
				found = append(found, cand)
			}
		}
	}
	return found
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func downloadAndHash(ctx context.Context, client *http.Client, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "fab-cli")

	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	h := sha256.New()
	var buf bytes.Buffer
	limited := io.LimitReader(resp.Body, maxDownloadBytes+1)
	n, err := io.Copy(io.MultiWriter(&buf, h), limited)
	if err != nil {
		return nil, "", err
	}
	if n > maxDownloadBytes {
		return nil, "", fmt.Errorf("download exceeded %d bytes cap", maxDownloadBytes)
	}
	return buf.Bytes(), hex.EncodeToString(h.Sum(nil)), nil
}

// extractBinary takes the binary out of a release asset. In an archive it has
// its own name, or the name of the archive (lgit-darwin-arm64 in
// lgit-darwin-arm64.tar.gz).
func extractBinary(assetName, binaryName string, data []byte) ([]byte, error) {
	low := strings.ToLower(assetName)
	stem := assetName
	for _, ext := range []string{".tar.gz", ".tgz", ".zip"} {
		if strings.HasSuffix(low, ext) {
			stem = assetName[:len(assetName)-len(ext)]
		}
	}
	switch {
	case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
		return extractFromTarGz(binaryName, stem, data)
	case strings.HasSuffix(low, ".zip"):
		return extractFromZip(binaryName, stem, data)
	default:
		return data, nil
	}
}

// readCapped reads a file of an archive. One that is over the cap is an error: the
// beginning of a binary is not a binary.
func readCapped(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		return nil, fmt.Errorf("the binary is over the cap of %d bytes", limit)
	}
	return b, err
}

func extractFromTarGz(binaryName, stem string, data []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if name := filepath.Base(hdr.Name); name == binaryName || name == stem {
			return readCapped(tr, maxDownloadBytes)
		}
	}
	return nil, fmt.Errorf("binary %q not found inside tar.gz archive", binaryName)
}

func extractFromZip(binaryName, stem string, data []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if name := filepath.Base(f.Name); name == binaryName || name == stem {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			b, readErr := readCapped(rc, maxDownloadBytes)
			_ = rc.Close()
			return b, readErr
		}
	}
	return nil, fmt.Errorf("binary %q not found inside zip archive", binaryName)
}

func installUV(ctx context.Context, tool registry.Tool, opts Options) (*Result, error) {
	// uv checks neither, and a check that is asked for and not made is worse than
	// an error.
	if opts.SHA256 != "" || opts.PublicKey != "" {
		return nil, fmt.Errorf("%s is installed by uv, which cannot check --sha256 or --pubkey", tool.Name)
	}
	if opts.Version != "" && tool.Install.Path != "" {
		return nil, fmt.Errorf("%s is installed from %s as it is there: --version does not apply", tool.Name, tool.Install.Path)
	}
	uvPath, err := exec.LookPath("uv")
	if err != nil {
		return nil, fmt.Errorf("%s is a Python tool that fab installs with uv, and uv is not on PATH: get it from https://docs.astral.sh/uv/ and run this again", tool.Name)
	}

	spec := tool.Install.Path
	sourceURL := spec
	switch {
	case spec != "":
	case tool.Install.Package != "":
		spec = tool.Install.Package
		if opts.Version != "" {
			spec += "==" + strings.TrimPrefix(opts.Version, "v")
		}
		sourceURL = "https://pypi.org/project/" + tool.Install.Package + "/"
	default:
		spec = "git+" + tool.Install.Source() + ".git"
		if opts.Version != "" {
			spec += "@" + opts.Version
		}
		sourceURL = spec
	}

	args := []string{"tool", "install"}
	if opts.Upgrade {
		args = append(args, "--force")
	}
	args = append(args, spec)

	ver := opts.Version
	if ver == "" {
		ver = "latest"
	}

	res := &Result{
		Tool:      tool.Name,
		Method:    "uv",
		Version:   ver,
		SourceURL: sourceURL,
		DryRun:    opts.DryRun,
	}
	if opts.DryRun {
		return res, nil
	}

	cmd := exec.CommandContext(ctx, uvPath, args...)
	cmd.Stdout = opts.Stdout
	cmd.Stderr = opts.Stderr
	cmd.WaitDelay = 2 * time.Second                                         // what uv started may outlive it and hold the output
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) { // uv itself went well
		return nil, fmt.Errorf("uv %s failed: %w", strings.Join(args, " "), err)
	}

	if res.BinaryPath = uvBinary(ctx, uvPath, opts.BinDir, tool.Binary); res.BinaryPath == "" {
		return nil, fmt.Errorf("uv installed %s, and there is no program %q: the package does not have it", spec, tool.Binary)
	}

	err = recordInstall(opts.ConfigDir, LockEntry{
		Name:        tool.Name,
		Method:      "uv",
		Version:     ver,
		BinaryPath:  res.BinaryPath,
		SourceURL:   sourceURL,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return nil, err
	}

	return res, nil
}

// uvBinary returns where uv put a program, "" when it did not. A program of the
// same name that was there before does not count, unless uv cannot say where it
// puts its own.
func uvBinary(ctx context.Context, uvPath, binDir, name string) string {
	cmd := exec.CommandContext(ctx, uvPath, "tool", "dir", "--bin")
	cmd.WaitDelay = 2 * time.Second
	if out, err := cmd.Output(); err == nil {
		if dir := strings.TrimSpace(string(out)); filepath.IsAbs(dir) {
			if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.IsDir() {
				return ""
			}
			return filepath.Join(dir, name)
		}
	}
	path, err := LookBinary(binDir, name)
	if err != nil {
		return ""
	}
	return path
}
