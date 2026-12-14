package knowledge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"strings"
)

type Finding struct {
	RuleID   string `json:"rule_id"`
	Severity string `json:"severity,omitempty"`
	Message  string `json:"message"`
	File     string `json:"file,omitempty"`
}

type Explanation struct {
	Finding Finding `json:"finding"`
	Matches []Match `json:"matches"`
}

// ErrNoInput means that there was nothing to read: a report without findings is
// something else, and it is good news.
var ErrNoInput = errors.New("no findings provided")

// ParseFindings extracts normalized findings from SARIF 2.1.0, from the JSON of
// gitleaks and semgrep, from generic JSON arrays and objects, or from plain text,
// one per line. A report that says there is nothing gives none. JSON that it does
// not know is an error: its lines are not findings.
func ParseFindings(raw []byte) ([]Finding, error) {
	raw = bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	if len(raw) == 0 {
		return nil, ErrNoInput
	}
	if !looksLikeJSON(raw) {
		var out []Finding
		for line := range strings.Lines(string(raw)) {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, Finding{Message: line})
			}
		}
		output.CleanAll(&out)
		return out, nil
	}
	if raw[0] == '[' {
		return parseList(raw)
	}

	var report struct {
		Runs     json.RawMessage `json:"runs"`
		Findings json.RawMessage `json:"findings"`
		Issues   json.RawMessage `json:"issues"`
		Results  json.RawMessage `json:"results"`
		Errors   json.RawMessage `json:"errors"`
		Error    json.RawMessage `json:"error"`
		Rules    json.RawMessage `json:"skipped_rules"`
		Paths    json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		return nil, fmt.Errorf("the report is not complete JSON: %w", err)
	}
	if report.Runs != nil {
		return parseSARIF(report.Runs)
	}
	if report.Findings == nil && report.Issues == nil && report.Results == nil {
		return nil, errors.New("the report is JSON without runs (SARIF), findings, issues or results")
	}
	var out []Finding
	var problem error
	for _, list := range []json.RawMessage{report.Findings, report.Issues, report.Results} {
		if list == nil {
			continue
		}
		found, err := parseList(list)
		if err != nil && problem == nil {
			problem = err
		}
		out = append(out, found...)
	}
	if problem != nil && len(out) == 0 {
		return nil, problem
	}
	if len(out) == 0 {
		if said := cmp.Or(firstError(report.Errors), firstError(report.Error), notRead(report.Paths), firstError(report.Rules)); said != "" {
			return nil, fmt.Errorf("the report has no findings, and the tool did not see everything: %s", said)
		}
	}
	return out, nil
}

// skippedFile is a file that semgrep --verbose says it did not look at.
type skippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// notRead returns the first file that semgrep meant to look at and did not, "" when
// there is none. The others are out of the scan because somebody said so, or
// because no rule is for them.
func notRead(paths json.RawMessage) string {
	var semgrep struct {
		Skipped []skippedFile `json:"skipped"`
	}
	if json.Unmarshal(paths, &semgrep) != nil {
		return "" // the paths of another tool
	}
	for _, s := range semgrep.Skipped {
		switch reason := strings.ToLower(s.Reason); reason {
		case "always_skipped", "excluded_by_config", "wrong_language", "irrelevant_rule", "dotfile", "binary",
			"semgrepignore_patterns_match", "gitignore_patterns_match", "cli_include_flags_do_not_match", "cli_exclude_flags_match":
		default:
			return output.Clean("it skipped " + s.Path + " (" + reason + ")")
		}
	}
	return ""
}

// firstError returns what the first entry of a list of errors says, "" when there
// is none. Semgrep writes there the files that it could not read.
func firstError(raw json.RawMessage) string {
	var list []json.RawMessage
	switch string(raw) {
	case "", "null", `""`, "false", "0", "{}":
		return ""
	}
	if json.Unmarshal(raw, &list) != nil {
		return output.Clean(string(raw)) // not a list: whatever it is, it is not "none"
	}
	if len(list) == 0 {
		return ""
	}
	var entry struct {
		Message string `json:"message"`
	}
	var text string
	if json.Unmarshal(list[0], &entry) == nil && entry.Message != "" {
		text = entry.Message
	} else if json.Unmarshal(list[0], &text) != nil || text == "" {
		text = string(list[0])
	}
	return output.Clean(text)
}

// looksLikeJSON tells a JSON document from text that begins with a bracket, such
// as "[high] SQL injection in login.php".
func looksLikeJSON(raw []byte) bool {
	if raw[0] == '{' {
		return true
	}
	rest := bytes.TrimSpace(raw[1:])
	return raw[0] == '[' && (len(rest) == 0 || bytes.IndexByte([]byte(`{[]"`), rest[0]) >= 0)
}

func parseSARIF(raw json.RawMessage) ([]Finding, error) {
	type notification struct {
		Level   string `json:"level"`
		Message struct {
			Text string `json:"text"`
		} `json:"message"`
	}
	var runs []struct {
		Invocations []struct {
			Successful    *bool          `json:"executionSuccessful"`
			Notifications []notification `json:"toolExecutionNotifications"`
			Configuration []notification `json:"toolConfigurationNotifications"`
		} `json:"invocations"`
		Results []struct {
			RuleID  string `json:"ruleId"`
			Level   string `json:"level"`
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
			Locations []struct {
				PhysicalLocation struct {
					ArtifactLocation struct {
						URI string `json:"uri"`
					} `json:"artifactLocation"`
				} `json:"physicalLocation"`
			} `json:"locations"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &runs); err != nil {
		return nil, fmt.Errorf("not valid SARIF: %w", err)
	}
	if len(runs) == 0 {
		return nil, errors.New("the report has no run in it: no tool looked at anything")
	}
	var out []Finding
	problem := ""
	for _, run := range runs {
		if run.Results == nil { // SARIF says so of a run that did not look
			problem = cmp.Or(problem, "a run has no list of results")
		}
		for _, inv := range run.Invocations {
			for _, n := range append(inv.Notifications, inv.Configuration...) {
				if n.Level == "error" {
					problem = cmp.Or(problem, n.Message.Text, "the tool reports an error")
				}
			}
			if inv.Successful != nil && !*inv.Successful {
				problem = cmp.Or(problem, "its run did not succeed")
			}
		}
		for _, r := range run.Results {
			f := Finding{RuleID: r.RuleID, Severity: r.Level, Message: r.Message.Text}
			if len(r.Locations) > 0 {
				f.File = r.Locations[0].PhysicalLocation.ArtifactLocation.URI
			}
			out = append(out, f)
		}
	}
	if len(out) == 0 && problem != "" {
		return nil, fmt.Errorf("the report has no findings, and the tool did not see everything: %s", output.Clean(problem))
	}
	output.CleanAll(&out)
	return out, nil
}

// parseList reads a list of findings, with the names that gitleaks (RuleID,
// Description) and semgrep (check_id, path, extra) give to the same things.
func parseList(raw json.RawMessage) ([]Finding, error) {
	var items []struct {
		Finding
		RuleIDCompact string `json:"ruleid"`
		CheckID       string `json:"check_id"`
		Description   string `json:"description"`
		Path          string `json:"path"`
		Extra         struct {
			Message  string `json:"message"`
			Severity string `json:"severity"`
		} `json:"extra"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("not a list of findings: %w", err)
	}
	out := make([]Finding, 0, len(items))
	for i, it := range items {
		f := Finding{
			RuleID:   cmp.Or(it.RuleID, it.RuleIDCompact, it.CheckID),
			Severity: cmp.Or(it.Severity, it.Extra.Severity),
			Message:  cmp.Or(it.Message, it.Extra.Message, it.Description),
			File:     cmp.Or(it.File, it.Path),
		}
		if f.RuleID == "" && f.Message == "" {
			return nil, fmt.Errorf("finding %d has neither a rule nor a message that fab can read", i+1)
		}
		out = append(out, f)
	}
	output.CleanAll(&out)
	return out, nil
}

// ExplainFindings maps each finding to offline knowledge matches and snippets.
func (s *Store) ExplainFindings(findings []Finding, limitPerFinding int) []Explanation {
	if limitPerFinding <= 0 {
		limitPerFinding = 2
	}
	out := make([]Explanation, 0, len(findings))
	for _, f := range findings {
		query := buildFindingQuery(f)
		matches := s.Search(query, false, limitPerFinding)
		if len(matches) == 0 && f.RuleID != "" {
			matches = s.Search(f.RuleID, false, limitPerFinding)
		}
		if len(matches) == 0 && f.Message != "" {
			// Try individual high-signal security terms from message.
			for _, kw := range extractSecurityKeywords(f.RuleID + " " + f.Message) {
				if m := s.Search(kw, false, limitPerFinding); len(m) > 0 {
					matches = m
					break
				}
			}
		}
		out = append(out, Explanation{
			Finding: f,
			Matches: matches,
		})
	}
	return out
}

func buildFindingQuery(f Finding) string {
	parts := []string{}
	if f.RuleID != "" {
		parts = append(parts, f.RuleID)
	}
	if f.Message != "" {
		parts = append(parts, f.Message)
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

var knownSecurityKeywords = []string{
	"sql injection", "sqli", "xss", "csp", "security headers", "hsts",
	"hardening ssh", "ssh", "waf", "ddos", "tls", "acme", "certificato",
	"mixed content", "zero trust", "mfa", "nis2", "gdpr", "supply chain",
	"rate limit", "fail2ban", "owasp", "firewall", "reverse proxy", "502", "429",
}

func extractSecurityKeywords(text string) []string {
	low := strings.ToLower(strings.NewReplacer("-", " ", "_", " ", ".", " ").Replace(text))
	var found []string
	for _, kw := range knownSecurityKeywords {
		if strings.Contains(low, kw) {
			if kw == "sqli" {
				found = append(found, "sql injection")
			} else if kw == "csp" || kw == "hsts" {
				found = append(found, "security headers")
			} else {
				found = append(found, kw)
			}
		}
	}
	return found
}
