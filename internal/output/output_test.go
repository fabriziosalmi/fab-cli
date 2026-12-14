package output

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/posture"
)

func TestWriteJSONEnvelope(t *testing.T) {
	var buf bytes.Buffer
	err := WriteJSON(&buf, Envelope{
		Command: "status",
		OK:      true,
		Posture: posture.Airgap,
		Data:    map[string]int{"tools": 18},
	})
	if err != nil {
		t.Fatalf("WriteJSON failed: %v", err)
	}
	var got Envelope
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if got.Schema != SchemaVersion || !got.OK || got.Posture != posture.Airgap || got.Command != "status" {
		t.Fatalf("unexpected envelope: %+v", got)
	}
}

// The invisible characters are written by number: a file with them in it looks
// the same as one without.
var hostile = "a" + string(rune(0x1b)) + "[31m" + string(rune(0x202e)) + string(rune(0x200b)) + string(rune(0x9b)) + string(rune(0xe0041)) + "b"

func TestCleanAllReachesEveryString(t *testing.T) {
	type inner struct {
		S string
		L []string
		M map[string]string
	}
	type named string
	v := struct {
		In   inner
		P    *inner
		Any  any
		Name named
		hid  string
		N    int
		ByN  map[int]string
	}{
		In:  inner{S: hostile + "\n\tc", L: []string{hostile}, M: map[string]string{hostile: hostile}},
		P:   &inner{S: hostile},
		Any: map[string]any{"k": []any{hostile, 1.5, nil}}, Name: named(hostile), hid: "x", N: 3, ByN: map[int]string{7: hostile},
	}
	CleanAll(&v)
	const want = "a[31mb"
	if v.In.S != want+"\n\tc" || v.In.L[0] != want || v.In.M[want] != want || len(v.In.M) != 1 || v.P.S != want || v.Name != want || v.ByN[7] != want {
		t.Errorf("left dirty: %q", []any{v.In, v.P, v.Name})
	}
	if got := v.Any.(map[string]any)["k"].([]any); got[0] != want || got[1] != 1.5 || got[2] != nil {
		t.Errorf("inside an any: %q", got)
	}
	if v.N != 3 || v.hid != "x" {
		t.Error("something that is not text changed")
	}
}

func TestANegativeAnswerHasAnError(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteJSON(&buf, Envelope{Command: "gate", Data: map[string]int{"failed": 1}}); err != nil {
		t.Fatal(err)
	}
	var got Envelope
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil || got.Error == nil || got.Error.Code != ErrVerdict {
		t.Fatalf("got %s, %v", buf.String(), err)
	}
}
