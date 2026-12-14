package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/fabriziosalmi/fab-cli/internal/ctxprofile"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func callTool(t *testing.T, srv *Server, name, args string) (text string, isErr bool) {
	t.Helper()
	raw := runRPC(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`)
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil || len(resp.Result.Content) != 1 {
		t.Fatalf("%s %s: bad response %s", name, args, raw)
	}
	return resp.Result.Content[0].Text, resp.Result.IsError
}

func testServer(t *testing.T, opts ServerOptions) *Server {
	opts.ConfigDir, opts.BinDir, opts.KnowledgeDir = t.TempDir(), t.TempDir(), t.TempDir()
	return NewServer(opts)
}

func TestMCPArgumentsItDoesNotUnderstandAreRefused(t *testing.T) {
	dir, _ := json.Marshal(t.TempDir())
	for _, progressive := range []bool{false, true} {
		srv := testServer(t, ServerOptions{Progressive: progressive})
		for _, c := range []struct{ tool, args, want string }{
			{"fab_ship", `{"dir":` + string(dir) + `,"check":"true"}`, "cannot unmarshal string"},
			{"fab_ship", `{"dir":` + string(dir) + `,"chek":true}`, `unknown field "chek"`},
			{"fab_gate", `{"path":` + string(dir) + `}`, `unknown field "path"`},
			{"fab_porta", `{"q":"443"}`, `unknown field "q"`},
			{"fab_ship", `{"dir":` + string(dir) + `,"check":null}`, `check" is null`},
			{"fab_cmd", `{"id":"net.tls.expiry","params":{"host":null}}`, `params.host" is null`},
			{"fab_cmd", `{"id":"net.tls.expiry","params":{"host":["a",null]}}`, `params.host[1]" is null`},
			{"fab_porta", `[]`, "an object is expected"},
			{"fab_cmd", `{"id":"net.tls.expiry","params":{"host":["a"]}}`, "params take text or numbers"},
			// The server runs where its client started it: no guess about the repo.
			{"fab_ship", `{"check":true}`, "dir is required"},
			{"fab_ship", `{"dir":"."}`, "dir is required"},
			{"fab_gate", `{}`, "dir is required"},
			{"fab_gate", `{"dir":"/does/not/exist"}`, "is not a directory"},
		} {
			tool, args := c.tool, c.args
			if progressive {
				tool, args = "fab_call", `{"tool":"`+c.tool+`","arguments":`+c.args+`}`
			}
			if text, isErr := callTool(t, srv, tool, args); !isErr || !strings.Contains(text, strings.ReplaceAll(c.want, `"`, `\"`)) {
				t.Errorf("%s %s: want an error with %q, got isError=%v %s", tool, args, c.want, isErr, text)
			}
		}
	}
}

func TestMCPRecipeParamsTakeNumbers(t *testing.T) {
	srv := testServer(t, ServerOptions{})
	asText, err1 := callTool(t, srv, "fab_cmd", `{"id":"net.tls.expiry","params":{"host":"example.com","port":"8443"}}`)
	asNumber, err2 := callTool(t, srv, "fab_cmd", `{"id":"net.tls.expiry","params":{"host":"example.com","port":8443}}`)
	if err1 || err2 || asText != asNumber || !strings.Contains(asNumber, "example.com:8443") {
		t.Errorf("a port as text and as number must render the same command:\n%s\n%s", asText, asNumber)
	}
}

// Instructions may only speak of tools the client can call.
func TestMCPInstructionsFollowTheProfile(t *testing.T) {
	for _, c := range []struct {
		opts       ServerOptions
		ship, find bool
	}{
		{ServerOptions{}, true, true},
		{ServerOptions{Profile: "gate"}, true, false},
		{ServerOptions{Profile: "kb"}, false, true},
		{ServerOptions{Profile: "ops"}, false, false},
		{ServerOptions{Progressive: true}, true, true},
	} {
		raw := runRPC(t, testServer(t, c.opts), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
		if strings.Contains(raw, "check=true") != c.ship || strings.Contains(raw, "fab_find") != c.find {
			t.Errorf("profile %q progressive=%v: %s", c.opts.Profile, c.opts.Progressive, raw)
		}
	}
}

func TestMCPShipKeepsTheRulesOfTheCommand(t *testing.T) {
	srv := testServer(t, ServerOptions{})
	dir, _ := json.Marshal(t.TempDir())
	for args, want := range map[string]string{
		`"dry_run":false,"commit":"abc"`: "commit only goes with check",
		`"check":true,"dry_run":true`:    "check=true runs nothing",
		`"check":true,"env":"lab"`:       "check=true runs nothing",
	} {
		if text, isErr := callTool(t, srv, "fab_ship", `{"dir":`+string(dir)+`,`+args+`}`); !isErr || !strings.Contains(text, want) {
			t.Errorf("%s: isError=%v %s", args, isErr, text)
		}
	}
}

func TestMCPNoMatchIsNotASuccess(t *testing.T) {
	srv := testServer(t, ServerOptions{})
	for _, c := range []struct {
		tool, args string
		isErr      bool
	}{
		{"fab_porta", `{"query":"no-such-service"}`, true},
		{"fab_porta", `{"query":"443"}`, false},
		{"fab_cmd", `{"query":"zzzqqq xyzzy"}`, true},
		{"fab_cmd", `{"query":"disk"}`, false},
	} {
		if text, isErr := callTool(t, srv, c.tool, c.args); isErr != c.isErr {
			t.Errorf("%s %s: isError=%v %s", c.tool, c.args, isErr, text)
		}
	}
}

func TestMCPProfileAppliesToProgressiveSearch(t *testing.T) {
	gate := testServer(t, ServerOptions{Progressive: true, Profile: "gate"})
	if text, isErr := callTool(t, gate, "fab_find", `{"query":"disk"}`); !isErr || !strings.Contains(text, "not enabled") {
		t.Errorf("isError=%v %s", isErr, text)
	}
	kb := testServer(t, ServerOptions{Progressive: true, Profile: "kb"})
	if text, isErr := callTool(t, kb, "fab_find", `{"query":"disk"}`); isErr || !strings.Contains(text, "sys.disk") {
		t.Errorf("a profile that has fab_find: isError=%v %.200s", isErr, text)
	}
	if list := runRPC(t, gate, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); strings.Contains(list, `"name":"fab_find"`) || !strings.Contains(list, `"name":"fab_call"`) {
		t.Errorf("got %s", list)
	}
}

func TestMCPContextHasNamesAndNoValues(t *testing.T) {
	srv := testServer(t, ServerOptions{})
	err := ctxprofile.Save(srv.opts.ConfigDir, &ctxprofile.Store{Active: "lab", Profiles: map[string]ctxprofile.Profile{
		"lab": {Name: "lab", Description: "desc-value", Env: map[string]string{"NODE": "env-value"}, SecretRefs: map[string]string{"TOKEN": "op://ref-value"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{}`, `{"name":"lab"}`} {
		text, isErr := callTool(t, srv, "fab_ctx", args)
		if isErr || strings.Contains(text, "-value") || !strings.Contains(text, "NODE") || !strings.Contains(text, "TOKEN") {
			t.Errorf("%s: isError=%v %s", args, isErr, text)
		}
	}
}

func TestMCPFindHasTheDataPacks(t *testing.T) {
	srv := testServer(t, ServerOptions{})
	dir := filepath.Join(srv.opts.ConfigDir, "datapacks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pack := `{"schema":"fab-datapack-v1","namespace":"eol","title":"T","version":"1","updated_at":"2026-12-11T00:00:00Z","columns":["product"],"rows":[{"product":"zzpython"}]}`
	if err := os.WriteFile(filepath.Join(dir, "eol.json"), []byte(pack), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, _ := callTool(t, srv, "fab_find", `{"query":"zzpython"}`); !strings.Contains(text, "fab eol zzpython") {
		t.Errorf("got %s", text)
	}
}

func TestMCPCapsTheProcessesItRuns(t *testing.T) {
	srv := testServer(t, ServerOptions{})
	log := filepath.Join(t.TempDir(), "log")
	script := "#!/bin/sh\necho + >> " + log + "\nsleep 0.2\necho - >> " + log + "\necho 'Repo not found'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(srv.opts.BinDir, "git-infra"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var in strings.Builder
	dir, _ := json.Marshal(t.TempDir())
	for i := range 12 {
		fmt.Fprintf(&in, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"fab_gate","arguments":{"dir":%s}}}`+"\n", i+1, dir)
	}
	out := runRPC(t, srv, in.String())
	if got := strings.Count(out, "\n") + 1; got != 12 {
		t.Errorf("%d answers to 12 calls", got)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	now, most := 0, 0
	for _, line := range strings.Fields(string(raw)) {
		if line == "+" {
			now++
		} else {
			now--
		}
		most = max(most, now)
	}
	if most < 2 || most > maxRunning {
		t.Errorf("%d at the same time, want 2 to %d", most, maxRunning)
	}
}

// One request that is too long gets an error, and the next one its answer.
func TestALongRequestDoesNotEndTheServer(t *testing.T) {
	long := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"` + strings.Repeat("a", maxLine) + `"}}`
	fits := `{"jsonrpc":"2.0","id":2,"method":"ping","params":{"x":"` + strings.Repeat("a", 1<<20) + `"}}`
	last := `{"jsonrpc":` + "\n" + `{"jsonrpc":"2.0","id":3,"method":"ping"}` // without a newline at the end
	var out bytes.Buffer
	if err := testServer(t, ServerOptions{}).Serve(context.Background(), strings.NewReader(long+"\n\n"+fits+"\n"+last), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 || !strings.Contains(lines[0], "over 8 MiB") || !strings.Contains(lines[0], `"id":null`) || !strings.Contains(lines[1], `"id":2`) || !strings.Contains(lines[2], `"id":null`) || !strings.Contains(lines[3], `"id":3`) {
		t.Fatalf("got %.600s", out.String())
	}
}
