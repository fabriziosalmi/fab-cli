package knowledge

import "testing"

func TestParseFindingsSARIFAndExplain(t *testing.T) {
	src := seedSourceDir(t)
	dst := t.TempDir()
	if _, err := SyncFromLocal(src, dst); err != nil {
		t.Fatal(err)
	}
	store, err := LoadStore(dst)
	if err != nil {
		t.Fatal(err)
	}

	sarifPayload := []byte(`{
  "version": "2.1.0",
  "runs": [{
    "results": [{
      "ruleId": "SEC-SQLI-001",
      "level": "error",
      "message": {"text": "Possible SQL injection via string concatenation"},
      "locations": [{"physicalLocation": {"artifactLocation": {"uri": "app/db.py"}}}]
    }]
  }]
}`)

	findings, err := ParseFindings(sarifPayload)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || findings[0].RuleID != "SEC-SQLI-001" || findings[0].File != "app/db.py" {
		t.Fatalf("unexpected SARIF findings: %+v", findings)
	}

	explanations := store.ExplainFindings(findings, 2)
	if len(explanations) != 1 || len(explanations[0].Matches) == 0 {
		t.Fatalf("expected offline explanation match, got %+v", explanations)
	}
	if explanations[0].Matches[0].Slug != "sql-injection" {
		t.Fatalf("expected sql-injection match, got %q", explanations[0].Matches[0].Slug)
	}
	if len(explanations[0].Matches[0].Snippets) == 0 {
		t.Fatal("expected remediation snippet attached to match")
	}
}

func TestAReportIsReadOrRefusedNeverGuessed(t *testing.T) {
	for name, c := range map[string]struct {
		raw   string
		count int
		rule  string
		bad   bool
	}{
		"clean SARIF":                   {"{\n  \"version\": \"2.1.0\",\n  \"runs\": [\n    {\n      \"results\": []\n    }\n  ]\n}", 0, "", false},
		"empty list":                    {"[]", 0, "", false},
		"empty findings":                {`{"findings":[]}`, 0, "", false},
		"null findings":                 {`{"findings":null}`, 0, "", false},
		"gitleaks":                      {`[{"RuleID":"aws-key","Description":"AWS key","File":"a.env","Secret":"x"}]`, 1, "aws-key", false},
		"semgrep":                       {`{"results":[{"check_id":"py.sqli","path":"a.py","extra":{"message":"SQL","severity":"ERROR"}}]}`, 1, "py.sqli", false},
		"own format":                    {`{"issues":[{"rule_id":"r","message":"m"}]}`, 1, "r", false},
		"byte order mark":               {"\xef\xbb\xbf" + `[{"rule_id":"r","message":"m"}]`, 1, "r", false},
		"two lists, one empty":          {`{"findings":[],"issues":[{"rule_id":"r","message":"m"}]}`, 1, "r", false},
		"a list and a count":            {`{"findings":[{"rule_id":"r","message":"m"}],"results":{"total":1}}`, 1, "r", false},
		"nothing and a count":           {`{"findings":[],"results":{"total":1}}`, 0, "", true},
		"SARIF that succeeded":          {`{"runs":[{"invocations":[{"executionSuccessful":true}],"results":[]}]}`, 0, "", false},
		"SARIF of a failure":            {`{"runs":[{"invocations":[{"executionSuccessful":false}],"results":[]}]}`, 0, "", true},
		"SARIF with an error":           {`{"runs":[{"invocations":[{"toolExecutionNotifications":[{"level":"error","message":{"text":"x"}}]}],"results":[]}]}`, 0, "", true},
		"failure with results":          {`{"runs":[{"invocations":[{"executionSuccessful":false}],"results":[{"ruleId":"a"}]}]}`, 1, "a", false},
		"SARIF without a run":           {`{"version":"2.1.0","runs":[]}`, 0, "", true},
		"semgrep clean":                 {`{"errors":[],"results":[]}`, 0, "", false},
		"semgrep with errors":           {`{"errors":[{"level":"error","message":"cannot parse a.py"}],"results":[]}`, 0, "", true},
		"SARIF, a null run":             {`{"runs":[null]}`, 0, "", true},
		"SARIF, null results":           {`{"runs":[{"results":null}]}`, 0, "", true},
		"SARIF, no results":             {`{"runs":[{"tool":{}},{"results":[]}]}`, 0, "", true},
		"one run looked":                {`{"runs":[{"results":[{"ruleId":"a"}]},{}]}`, 1, "a", false},
		"one error":                     {`{"results":[],"error":"boom"}`, 0, "", true},
		"one error, an object":          {`{"results":[],"error":{"message":"boom"}}`, 0, "", true},
		"no error":                      {`{"results":[],"error":null,"errors":null}`, 0, "", false},
		"error false or empty":          {`{"results":[],"error":false,"errors":""}`, 0, "", false},
		"a count of errors, 0":          {`{"issues":[],"error":0,"skipped_rules":0}`, 0, "", false},
		"a count of errors, 2":          {`{"issues":[],"errors":2}`, 0, "", true},
		"a list of paths":               {`{"findings":[],"paths":["src","lib"]}`, 0, "", false},
		"a list of paths and a finding": {`{"findings":[{"rule_id":"r","message":"m"}],"paths":["src"]}`, 1, "r", false},
		"semgrep left one out":          {`{"results":[],"paths":{"scanned":[],"skipped":[{"path":".git","reason":"always_skipped"},{"path":"a.js","reason":"too_big"}]}}`, 0, "", true},
		"semgrep was told to":           {`{"results":[],"paths":{"scanned":["b.js"],"skipped":[{"path":"a.js","reason":"Gitignore_patterns_match"}]}}`, 0, "", false},
		"semgrep, one rule":             {`{"results":[],"skipped_rules":[{"rule_id":"r","details":"needs a newer version"}]}`, 0, "", true},
		"errors as text":                {`{"errors":["boom"],"results":[]}`, 0, "", true},
		"cut SARIF":                     {`{"runs":[{"results":[{"ruleId":"a"`, 0, "", true},
		"cut list":                      {`[{"rule_id":"a"`, 0, "", true},
		"other JSON":                    {`{"a":1}`, 0, "", true},
		"list of other things":          {`[{"a":1}]`, 0, "", true},
		"nothing":                       {" \n", 0, "", true},
		"text":                          {"SQL injection in a.php\n\nXSS in b.php\n", 2, "", false},
		"text with a bracket":           {"[high] SQL injection in a.php", 1, "", false},
	} {
		got, err := ParseFindings([]byte(c.raw))
		if (err != nil) != c.bad || len(got) != c.count || c.rule != "" && got[0].RuleID != c.rule {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
}
