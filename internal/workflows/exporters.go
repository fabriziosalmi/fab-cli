package workflows

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
)

// GitLabCodeQualityIssue matches the GitLab CI Code Quality report schema.
type GitLabCodeQualityIssue struct {
	Description string                    `json:"description"`
	CheckName   string                    `json:"check_name"`
	Fingerprint string                    `json:"fingerprint"`
	Severity    string                    `json:"severity"`
	Location    GitLabCodeQualityLocation `json:"location"`
}

type GitLabCodeQualityLocation struct {
	Path  string                 `json:"path"`
	Lines GitLabCodeQualityLines `json:"lines"`
}

type GitLabCodeQualityLines struct {
	Begin int `json:"begin"`
}

// WriteGitLabCodeQuality writes a GitLab Code Quality JSON report derived from a GateReport.
func WriteGitLabCodeQuality(outPath string, rep *GateReport) error {
	issues := make([]GitLabCodeQualityIssue, 0)
	for _, c := range rep.Checks {
		if c.Status != "fail" && c.Status != "warn" {
			continue
		}
		sev := "minor"
		if c.Status == "fail" {
			sev = "major"
		}
		desc := c.Detail
		if desc == "" {
			desc = fmt.Sprintf("%s exited with code %d", c.Tool, c.ExitCode)
		}
		issues = append(issues, GitLabCodeQualityIssue{
			Description: fmt.Sprintf("[%s] %s", c.Tool, desc),
			CheckName:   "fab-gate/" + c.Tool,
			Fingerprint: c.StableID,
			Severity:    sev,
			Location: GitLabCodeQualityLocation{
				Path:  ".",
				Lines: GitLabCodeQualityLines{Begin: 1},
			},
		})
	}
	data, err := json.MarshalIndent(issues, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
		return err
	}
	return os.WriteFile(outPath, data, 0o600)
}

type junitTestSuites struct {
	XMLName xml.Name         `xml:"testsuites"`
	Suites  []junitTestSuite `xml:"testsuite"`
}

type junitTestSuite struct {
	Name     string          `xml:"name,attr"`
	Tests    int             `xml:"tests,attr"`
	Failures int             `xml:"failures,attr"`
	Skipped  int             `xml:"skipped,attr"`
	Time     string          `xml:"time,attr"`
	Cases    []junitTestCase `xml:"testcase"`
}

type junitTestCase struct {
	Classname string        `xml:"classname,attr"`
	Name      string        `xml:"name,attr"`
	Time      string        `xml:"time,attr"`
	Failure   *junitFailure `xml:"failure,omitempty"`
	Skipped   *junitSkipped `xml:"skipped,omitempty"`
	SystemOut string        `xml:"system-out,omitempty"`
}

type junitFailure struct {
	Message string `xml:"message,attr"`
	Type    string `xml:"type,attr"`
	Body    string `xml:",chardata"`
}

type junitSkipped struct {
	Message string `xml:"message,attr,omitempty"`
}

// WriteJUnitXML writes a JUnit XML report derived from a GateReport.
func WriteJUnitXML(outPath string, rep *GateReport) error {
	suite := junitTestSuite{
		Name:  "fab-gate:" + rep.Repo,
		Tests: len(rep.Checks),
	}
	var totalMs int64
	for _, c := range rep.Checks {
		totalMs += c.DurationMs
		tc := junitTestCase{
			Classname: "fab.gate." + rep.Repo,
			Name:      c.Tool,
			Time:      fmt.Sprintf("%.3f", float64(c.DurationMs)/1000.0),
		}
		switch c.Status {
		case "fail":
			suite.Failures++
			tc.Failure = &junitFailure{
				Message: c.Detail,
				Type:    fmt.Sprintf("exit_code_%d", c.ExitCode),
				Body:    fmt.Sprintf("stable_id=%s detail=%s", c.StableID, c.Detail),
			}
		case "skipped":
			suite.Skipped++
			tc.Skipped = &junitSkipped{Message: c.Detail}
		case "warn":
			tc.SystemOut = c.Detail
		}
		suite.Cases = append(suite.Cases, tc)
	}
	suite.Time = fmt.Sprintf("%.3f", float64(totalMs)/1000.0)

	doc := junitTestSuites{Suites: []junitTestSuite{suite}}
	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	out := append([]byte(xml.Header), body...)
	out = append(out, '\n')
	if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
		return err
	}
	return os.WriteFile(outPath, out, 0o600)
}
