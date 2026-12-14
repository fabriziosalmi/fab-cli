package workflows

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
)

type EUCheckOptions struct {
	Target string
	Strict bool
	BinDir string
}

type EUCheckReport struct {
	Target string `json:"target"`
	Domain string `json:"domain"`
	URL    string `json:"url"`
	Passed bool   `json:"passed"`
	// Partial is true when at least one tool could not check the target.
	Partial  bool              `json:"partial"`
	Coverage string            `json:"coverage"`
	Checks   []GateCheckResult `json:"checks"`
}

// The three tools use a non-zero exit both for "this site is not conformant"
// and for "I could not check": only the first one is a fail.

func judgeScanprivacy(exitCode int, out string) (string, string) {
	verdict := lineWith(out, "**A", "**B", "**C", "**D", "**E", "**F", "**INCONCLUSIVE")
	verdict = strings.ReplaceAll(verdict, "**", "")
	switch {
	case exitCode == 0:
		return "pass", orFirstLine(verdict, out)
	case exitCode == 1 && !strings.Contains(out, "**INCONCLUSIVE**"):
		return "fail", orFirstLine(verdict, out)
	case strings.Contains(out, "scanprivacy install-browser"):
		return "skipped", "could not check: its browser is not installed (run 'scanprivacy install-browser')"
	default:
		return "skipped", "could not check: " + orFirstLine(lineWith(out, "The site was not loaded"), out)
	}
}

// agssh: 0 conformant, 1 not conformant, 2 usage error, 3 unscannable.
func judgeAgssh(exitCode int, out string) (string, string) {
	detail := orFirstLine(lineWith(out, "Verdict:"), out)
	switch exitCode {
	case 0:
		return "pass", detail
	case 1:
		return "fail", detail
	default:
		return "skipped", "could not check: " + detail
	}
}

// certmate answers from a CertMate server, which may not exist or may not
// manage this domain. Neither says anything about the site.
func judgeCertmate(exitCode int, out string) (string, string) {
	if exitCode == 0 {
		return "pass", firstLine(out)
	}
	detail := firstLine(out)
	if strings.Contains(detail, "cannot reach server") {
		detail, _, _ = strings.Cut(detail, ": [") // the error of the system, cut at the width of a terminal
		detail += " (it asks your CertMate server: set CERTMATE_URL and CERTMATE_TOKEN)"
	}
	return "skipped", "could not check: " + detail
}

func lineWith(out string, prefixes ...string) string {
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		for _, p := range prefixes {
			if strings.HasPrefix(line, p) {
				return line
			}
		}
	}
	return ""
}

func orFirstLine(line, out string) string {
	if line != "" {
		return line
	}
	return firstLine(out)
}

func normalizeTarget(raw string) (domain, targetURL string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("target domain or URL is required")
	}
	if !strings.Contains(raw, "://") {
		targetURL = "https://" + raw
	} else {
		targetURL = raw
	}
	u, parseErr := url.Parse(targetURL)
	if parseErr != nil || u.Hostname() == "" {
		return "", "", fmt.Errorf("invalid target %q", raw)
	}
	return u.Hostname(), targetURL, nil
}

// RunEUCheck combines scanprivacy (GDPR/ePrivacy/AI Act), agssh (headers/CSP/egress),
// and certmate (TLS posture) against a target domain/URL.
func RunEUCheck(ctx context.Context, opts EUCheckOptions) (*EUCheckReport, error) {
	domain, targetURL, err := normalizeTarget(opts.Target)
	if err != nil {
		return nil, err
	}
	if opts.BinDir == "" {
		opts.BinDir = installer.DefaultBinDir()
	}

	rep := &EUCheckReport{
		Target: opts.Target,
		Domain: domain,
		URL:    targetURL,
		Passed: true,
	}

	specs := []gateToolSpec{
		{name: "scanprivacy", binary: "scanprivacy", args: []string{"scan", targetURL}, judge: judgeScanprivacy},
		{name: "agssh", binary: "agssh", args: []string{"scan", targetURL}, judge: judgeAgssh},
		{name: "certmate", binary: "certmate", args: []string{"cert", "info", domain}, judge: judgeCertmate},
	}

	results := make([]GateCheckResult, len(specs))
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	for i, spec := range specs {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, s gateToolSpec) {
			defer wg.Done()
			defer func() { <-sem }()
			results[idx] = runGateTool(ctx, opts.BinDir, "", opts.Strict, true, s, nil)
		}(i, spec)
	}
	wg.Wait()

	checked := 0
	for _, res := range results {
		if res.Status == "fail" {
			rep.Passed = false
		}
		if !res.NotRun {
			checked++
		}
		rep.Checks = append(rep.Checks, res)
	}
	rep.Coverage = fmt.Sprintf("%d/%d", checked, len(specs))
	rep.Partial = checked < len(specs)
	if checked == 0 {
		rep.Passed = false
	}

	return rep, nil
}
