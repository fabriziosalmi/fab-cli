package workflows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeLgitConfig finds a secret in .env unless its configuration turns
// secrets_scan off. It reads LGIT_CONFIG, or the .l0git.json of the project,
// and says which file it read, as l0-git 0.4.3 does.
const fakeLgitConfig = `#!/bin/sh
cfg="${LGIT_CONFIG:-./.l0git.json}"
[ -n "$OLD" ] && cfg=./.l0git.json
read=""; [ -f "$cfg" ] && read="$cfg"
[ -n "$OLD" ] && read=""
if [ -n "$read" ] && grep -q secrets_scan "$cfg"; then
  echo "{\"gates_run\":[\"readme_present\"],\"gates_ignored\":[\"secrets_scan\"],\"findings\":[],\"config_file\":\"$read\"}"
else
  echo "{\"gates_run\":[\"readme_present\",\"secrets_scan\"],\"findings\":[{\"gate_id\":\"secrets_scan\",\"severity\":\"error\",\"file_path\":\".env:1\"}],\"config_file\":\"$read\"}"
fi
`

// fakeOldLgit reads only the .l0git.json of the project, as l0-git 0.4.2 does.
var fakeOldLgit = "#!/bin/sh\nOLD=1\n" + fakeLgitConfig[len("#!/bin/sh\n"):]

const turnsSecretsOff = `{"ignore":["secrets_scan"]}`

func TestGateJudgesL0GitWithTheConfigurationOfTheBase(t *testing.T) {
	cases := []struct {
		name           string
		onBase, inTree string // .l0git.json, "" for none
		lgit           string
		status, detail string
	}{
		{"a branch cannot turn the secrets scan off", "", turnsSecretsOff, fakeLgitConfig, "fail",
			"secrets_scan .env:1; the .l0git.json of this tree counts once it is on the main branch"},
		{"what the main branch turns off stays off", turnsSecretsOff, turnsSecretsOff, fakeLgitConfig, "pass", "0 errors"},
		{"a branch that turns it back on waits for the main branch too", turnsSecretsOff, "{}", fakeLgitConfig, "pass",
			"the .l0git.json of this tree counts once it is on the main branch"},
		{"an lgit that cannot read it does not judge", "", "", fakeOldLgit, "fail", "does not read LGIT_CONFIG"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := pushedRepo(t, map[string]string{"a.txt": "fine\n"})
			if tc.onBase != "" {
				writeFiles(t, dir, map[string]string{l0gitConfigFile: tc.onBase})
				commitAll(t, dir)
				gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
			}
			if tc.inTree != "" {
				writeFiles(t, dir, map[string]string{l0gitConfigFile: tc.inTree})
			}
			rep, got := gateWith(t, GateOptions{Dir: dir}, "lgit", tc.lgit)
			if got.Tool != "l0-git" || got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("got %s %s %q, want %s %q", got.Tool, got.Status, got.Detail, tc.status, tc.detail)
			}
			if rep.Passed != (tc.status != "fail") {
				t.Fatalf("passed=%v with a check that is %s", rep.Passed, got.Status)
			}
		})
	}

	t.Run("a link on the base is not read", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n", "other.json": turnsSecretsOff})
		if err := os.Symlink("other.json", filepath.Join(dir, l0gitConfigFile)); err != nil {
			t.Fatal(err)
		}
		commitAll(t, dir)
		gitIn(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		_, got := gateWith(t, GateOptions{Dir: dir}, "lgit", fakeLgitConfig)
		if got.Status != "fail" || !strings.Contains(got.Detail, "cannot be read") {
			t.Fatalf("got %s %q", got.Status, got.Detail)
		}
	})

	t.Run("without a base the work tree has the say", func(t *testing.T) {
		dir := pushedRepo(t, map[string]string{"a.txt": "fine\n", l0gitConfigFile: turnsSecretsOff})
		gitIn(t, dir, "update-ref", "-d", "refs/remotes/origin/main")
		_, got := gateWith(t, GateOptions{Dir: dir}, "lgit", fakeLgitConfig)
		if got.Status != "pass" || strings.Contains(got.Detail, "main branch") {
			t.Fatalf("got %s %q", got.Status, got.Detail)
		}
	})
}
