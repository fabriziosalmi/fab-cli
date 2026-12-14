package workflows

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComputeStableIDDeterministic(t *testing.T) {
	a := ComputeStableID("demo", "l0-git", "fail", "1 high finding")
	b := ComputeStableID("demo", "l0-git", "fail", "1 high finding")
	c := ComputeStableID("demo", "l0-git", "pass", "0 findings")

	if len(a) != 16 {
		t.Fatalf("expected 16 hex chars, got %q", a)
	}
	if a != b {
		t.Fatalf("expected deterministic stable_id, got %q vs %q", a, b)
	}
	if a == c {
		t.Fatalf("expected distinct stable_id for different status/detail")
	}
}

func TestRunGateCoveragePartialAndExporters(t *testing.T) {
	tmp := t.TempDir()
	// Empty PATH so all gate tools are missing -> nothing can run.
	t.Setenv("PATH", tmp)

	rep, err := RunGate(context.Background(), GateOptions{
		Repo:      "sample-repo",
		Dir:       tmp,
		BinDir:    tmp,
		ConfigDir: tmp,
	})
	if err != nil {
		t.Fatalf("RunGate: %v", err)
	}
	if rep.Passed || rep.Verdict != "not checked" {
		t.Fatalf("a gate that ran nothing must not pass, got passed=%v verdict=%q", rep.Passed, rep.Verdict)
	}
	if rep.Total != 4 || rep.Skipped != 4 || rep.Executed != 0 || rep.Coverage != "0/4" {
		t.Fatalf("unexpected coverage: executed=%d skipped=%d total=%d coverage=%q", rep.Executed, rep.Skipped, rep.Total, rep.Coverage)
	}
	for _, c := range rep.Checks {
		if len(c.StableID) != 16 {
			t.Fatalf("missing stable_id on check %s: %q", c.Tool, c.StableID)
		}
	}

	// One check that ran is enough for a partial verdict.
	gi := filepath.Join(tmp, "git-infra")
	if err := os.WriteFile(gi, []byte("#!/bin/sh\necho '{\"name\":\"sample-repo\",\"status\":1}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	some, err := RunGate(context.Background(), GateOptions{Repo: "sample-repo", Dir: tmp, BinDir: tmp, ConfigDir: tmp})
	if err != nil {
		t.Fatalf("RunGate: %v", err)
	}
	if !some.Passed || !some.Partial || some.Verdict != "partial" || some.Coverage != "1/4" {
		t.Fatalf("expected a partial pass with coverage 1/4, got %+v", some)
	}
	if err := os.Remove(gi); err != nil {
		t.Fatal(err)
	}

	// Strict mode must turn skipped checks into fail (verdict=fail), and they still
	// did not run.
	strictRep, err := RunGate(context.Background(), GateOptions{
		Repo:      "sample-repo",
		Dir:       tmp,
		BinDir:    tmp,
		ConfigDir: tmp,
		Strict:    true,
	})
	if err != nil {
		t.Fatalf("RunGate strict: %v", err)
	}
	if strictRep.Passed || strictRep.Verdict != "fail" {
		t.Fatalf("expected strict gate to fail, got passed=%v verdict=%q", strictRep.Passed, strictRep.Verdict)
	}
	if strictRep.Coverage != "0/4" || strictRep.Executed != 0 || strictRep.Skipped != 4 {
		t.Fatalf("checks that did not run count as run: %+v", strictRep)
	}

	// Export GitLab Code Quality JSON and JUnit XML.
	glPath := filepath.Join(tmp, "out", "gl-codequality.json")
	if err := WriteGitLabCodeQuality(glPath, strictRep); err != nil {
		t.Fatalf("WriteGitLabCodeQuality: %v", err)
	}
	glBytes, err := os.ReadFile(glPath)
	if err != nil {
		t.Fatalf("read gl-codequality: %v", err)
	}
	var issues []GitLabCodeQualityIssue
	if err := json.Unmarshal(glBytes, &issues); err != nil {
		t.Fatalf("unmarshal gl-codequality: %v", err)
	}
	if len(issues) != 4 {
		t.Fatalf("expected 4 issues in strict mode, got %d", len(issues))
	}
	if issues[0].Fingerprint != strictRep.Checks[0].StableID {
		t.Fatalf("fingerprint mismatch: %q vs %q", issues[0].Fingerprint, strictRep.Checks[0].StableID)
	}

	junitPath := filepath.Join(tmp, "out", "junit.xml")
	if err := WriteJUnitXML(junitPath, rep); err != nil {
		t.Fatalf("WriteJUnitXML: %v", err)
	}
	junitBytes, err := os.ReadFile(junitPath)
	if err != nil {
		t.Fatalf("read junit.xml: %v", err)
	}
	var suites junitTestSuites
	if err := xml.Unmarshal(junitBytes, &suites); err != nil {
		t.Fatalf("unmarshal junit.xml: %v", err)
	}
	if len(suites.Suites) != 1 || suites.Suites[0].Skipped != 4 || suites.Suites[0].Tests != 4 {
		t.Fatalf("unexpected junit suite: %+v", suites)
	}
	if !strings.Contains(string(junitBytes), "<skipped") {
		t.Fatalf("expected <skipped> tag in junit xml:\n%s", string(junitBytes))
	}
}
