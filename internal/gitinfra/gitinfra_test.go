package gitinfra

import (
	"encoding/json"
	"testing"
)

func TestDecommissioned(t *testing.T) {
	for in, want := range map[string]bool{
		`{}`:                       false,
		`{"decommissioned":null}`:  false,
		`{"decommissioned":false}`: false,
		`{"decommissioned":true}`:  true,
		`{"decommissioned":{}}`:    true,
		`{"decommissioned": {"at":"2026-12-14T11:33:39.983Z","note":"replaced"}}`: true,
	} {
		var v struct {
			Decommissioned Decommissioned `json:"decommissioned"`
		}
		if err := json.Unmarshal([]byte(in), &v); err != nil || bool(v.Decommissioned) != want {
			t.Errorf("%s: got %v, %v", in, v.Decommissioned, err)
		}
	}
	for _, in := range []string{`"yes"`, `1`, `[]`} {
		var d Decommissioned
		if err := json.Unmarshal([]byte(in), &d); err == nil {
			t.Errorf("%s was read as %v", in, d)
		}
	}
}
