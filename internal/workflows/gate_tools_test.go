package workflows

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
)

// The fakes refuse what the real tools refuse. Fakes that took any argument let
// the gate call l0-git by a name and with arguments it never had.
const fakeLgit = `#!/bin/sh
[ "$#" -eq 2 ] && [ "$1" = check ] && [ -d "$2" ] || { echo "error: usage: lgit check <project_root> [gate_id]" >&2; exit 1; }
[ -n "$LGIT_DB" ] && [ ! -e "$LGIT_DB" ] || { echo "error: not an empty database of its own: $LGIT_DB" >&2; exit 1; }
echo state > "$LGIT_DB"
echo "$LGIT_DB" > db-path
cat report
`

const fakeSlopless = `#!/bin/sh
json= pattern=
for a in "$@"; do case "$a" in json) json=1 ;; '**/*') pattern=1 ;; .) echo '[]'; echo 'Checked 1 file of 139 rules: .(no extension) 2 rules.' >&2; exit 0 ;; esac; done
[ -n "$json" ] && [ -n "$pattern" ] || { echo "error: want a JSON report on a pattern: $*" >&2; exit 2; }
[ -f report ] && cat report
[ -f stderr ] && cat stderr >&2
exit "$(cat code)"
`

func gateSpec(t *testing.T, name string) gateToolSpec {
	t.Helper()
	for _, s := range defaultGateTools {
		if s.name == name {
			return s
		}
	}
	t.Fatalf("%s is not a default gate tool", name)
	return gateToolSpec{}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGateReadsTheReportOfL0Git(t *testing.T) {
	cases := []struct {
		name, report, status, detail string
	}{
		{"an error fails although lgit exits 0",
			`{"gates_run":["a","b"],"findings":[{"gate_id":"x","severity":"info"},{"gate_id":"secrets_scan","severity":"error","file_path":".env:1"}]}`,
			"fail", "1 error, 0 warnings, 1 info (2 checks): secrets_scan .env:1"},
		{"warnings are counted",
			`{"gates_run":["a"],"findings":[{"gate_id":"x","severity":"warning"},{"gate_id":"y","severity":"warning"}]}`,
			"pass", "0 errors, 2 warnings, 0 info (1 check)"},
		{"a broken configuration is reported",
			`{"gates_run":["a"],"findings":[],"config_error":"bad json"}`,
			"warn", "0 errors, 0 warnings, 0 info (1 check); configuration ignored: bad json"},
		{"every check off is not a pass", `{"gates_run":[],"gates_ignored":["a"],"findings":[]}`, "skipped", "turns every check off"},
		{"an answer that is not a report fails", `hygiene ok`, "fail", "no readable report"},
		{"a report that names no check fails", `{"findings":[]}`, "fail", "which checks ran"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, dir := t.TempDir(), t.TempDir()
			writeFakeBin(t, bin, "lgit", fakeLgit)
			writeFiles(t, dir, map[string]string{"report": tc.report})
			got := runGateTool(context.Background(), bin, dir, false, false, gateSpec(t, "l0-git"), nil)
			if got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("got %s %q, want %s %q", got.Status, got.Detail, tc.status, tc.detail)
			}
			db, err := os.ReadFile(filepath.Join(dir, "db-path"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Dir(strings.TrimSpace(string(db)))); !os.IsNotExist(err) {
				t.Fatalf("the scratch directory is still there: %v", err)
			}
		})
	}
}

func TestGateTakesSloplessAsAdvice(t *testing.T) {
	const covered = "Checked 3 files of 40 rules: .js 9 rules, .go nothing applies.\n"
	const finding = `[{"ruleId":"VBC-070","severity":"error","file":"app.js","line":12},{"ruleId":"VBC-070","severity":"error","file":"built.js","line":1}]`
	crash := "/x/index.js:22\n" + strings.Repeat("x", 100_000) + "\n\nRangeError: Maximum call stack size exceeded\n    at f (/x/index.js:22:1)\n"
	cases := []struct {
		name, report, stderr, code, status, detail string
	}{
		{"errors in tracked files warn", finding, covered, "1", "warn", "1 error, advice only: VBC-070 app.js:12"},
		{"no error is a pass", "[]", covered, "0", "pass", "0 errors in 3 files"},
		{"a pattern without files is not a pass", "", "", "0", "skipped", "no file here is covered"},
		{"files that no rule covers are not a pass", "[]", "Checked 3 files of 40 rules: .go nothing applies.\n", "0", "skipped", "no file here is covered"},
		{"a crash says why", "", crash, "1", "skipped", "could not check: RangeError: Maximum call stack size exceeded"},
		{"a cut report is not a pass", `[{"ruleId":`, covered, "1", "skipped", "no readable report"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, dir := t.TempDir(), t.TempDir()
			writeFakeBin(t, bin, "slopless", fakeSlopless)
			writeFiles(t, dir, map[string]string{"report": tc.report, "stderr": tc.stderr, "code": tc.code, "app.js": "", "built.js": ""})
			for _, args := range [][]string{{"init", "-q"}, {"add", "app.js"}} {
				if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			spec := gateSpec(t, "slopless")
			got := runGateTool(context.Background(), bin, dir, false, false, spec, nil)
			if got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("got %s %q, want %s %q", got.Status, got.Detail, tc.status, tc.detail)
			}
			if got = runGateTool(context.Background(), bin, dir, true, false, spec, nil); (got.Status == "fail") != (tc.status == "skipped") {
				t.Fatalf("with --strict got %s, want a failure only for a check that did not run", got.Status)
			}
		})
	}
}

// The real tools, where they are installed: the fakes above are only as good as
// what they copy.
func TestGateSpeaksToTheRealTools(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.txt": "<<<<<<< HEAD\na\n=======\nb\n>>>>>>> x\n", "app.js": "const a = 1;\n"})
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	for name, want := range map[string]string{"l0-git": "fail", "slopless": "pass"} {
		t.Run(name, func(t *testing.T) {
			spec := gateSpec(t, name)
			if _, err := installer.LookBinary(installer.DefaultBinDir(), spec.binary); err != nil {
				t.Skipf("%s is not installed", spec.binary)
			}
			got := runGateTool(context.Background(), installer.DefaultBinDir(), dir, false, false, spec, nil)
			if got.Status != want || (want == "fail" && !strings.Contains(got.Detail, "merge_conflict_markers")) {
				t.Fatalf("got %s %q, want %s", got.Status, got.Detail, want)
			}
		})
	}
}
