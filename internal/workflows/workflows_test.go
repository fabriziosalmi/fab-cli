package workflows

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFakeBin(t *testing.T, dir, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestRunGateBlocksDecommissionedRepo(t *testing.T) {
	binDir := t.TempDir()
	writeFakeBin(t, binDir, "git-infra", `#!/bin/sh
echo '{"name":"old-repo","status":0,"decommissioned":{"at":"2026-12-14T11:33:39.983Z","note":"replaced"},"missing":[]}'
`)
	rep, err := RunGate(context.Background(), GateOptions{
		Repo:   "old-repo",
		Dir:    t.TempDir(),
		BinDir: binDir,
	})
	if err != nil {
		t.Fatalf("RunGate error: %v", err)
	}
	if rep.Passed {
		t.Fatal("expected gate to fail for decommissioned repo")
	}
}

func TestRunGateRunsInstalledCheckersAndFailsOnFinding(t *testing.T) {
	binDir := t.TempDir()
	writeFakeBin(t, binDir, "git-infra", `#!/bin/sh
echo '{"name":"demo","status":1,"missing":[]}'
`)
	writeFakeBin(t, binDir, "def0", `#!/bin/sh
echo "HIGH finding detected"
exit 1
`)
	// Ensure PATH only sees our fake binDir.
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	rep, err := RunGate(context.Background(), GateOptions{
		Repo:   "demo",
		Dir:    t.TempDir(),
		BinDir: binDir,
	})
	if err != nil {
		t.Fatalf("RunGate error: %v", err)
	}
	if rep.Passed {
		t.Fatal("expected gate to fail when def0 exits 1")
	}
}

func TestRunShipBlocksStatusZeroAndRunsStatusOne(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	// Status 0 must be blocked.
	writeFakeBin(t, binDir, "git-infra", `#!/bin/sh
echo '{"name":"demo","status":0,"targets":[]}'
`)
	rep0, err := RunShip(context.Background(), ShipOptions{
		Repo:   "demo",
		Dir:    t.TempDir(),
		BinDir: binDir,
	})
	if err != nil {
		t.Fatalf("RunShip status 0 error: %v", err)
	}
	if rep0.Ready {
		t.Fatal("expected ship to block status 0 repo")
	}

	// Status 1 with passing test command must succeed.
	writeFakeBin(t, binDir, "git-infra", `#!/bin/sh
if [ "$1" = "test" ]; then
  echo '{"name":"demo","status":1,"targets":[{"env":"mac-locale","test":"echo test-green"}]}'
else
  echo '{"name":"demo","status":1}'
fi
`)
	rep1, err := RunShip(context.Background(), ShipOptions{
		Repo:   "demo",
		Dir:    t.TempDir(),
		BinDir: binDir,
	})
	if err != nil {
		t.Fatalf("RunShip status 1 error: %v", err)
	}
	if !rep1.Ready || !rep1.TestPassed {
		t.Fatalf("expected ship to succeed for status 1 repo, got %+v", rep1)
	}
}

func TestDef0JudgesTrackedFilesOnlyWhenItCan(t *testing.T) {
	const withOption = "#!/bin/sh\n[ \"$2\" = --help ] && { echo '  --tracked-only'; exit 0; }\necho \"$*\"\n"
	const withoutOption = "#!/bin/sh\n[ \"$2\" = --help ] && { echo '  --format'; exit 0; }\necho \"$*\"\n"
	cases := []struct {
		name, script string
		git          bool
		want         string
	}{
		{"new def0 in a work tree", withOption, true, "scan . --tracked-only"},
		{"new def0 outside git", withOption, false, "scan ."},
		{"old def0 scans everything", withoutOption, true, "scan ."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bin, dir := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "def0"), []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.git {
				if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			spec := gateToolSpec{name: "def0", binary: "def0", args: []string{"scan", "."}}
			got := runGateTool(context.Background(), bin, dir, true, false, spec, nil)
			if got.Status != "pass" || got.Detail != tc.want {
				t.Fatalf("got status=%s detail=%q, want pass %q", got.Status, got.Detail, tc.want)
			}
		})
	}
}

// What git-infra 0.1.2 and 0.2.0 print: "test" says that a repository is retired
// only in words, "status" has the field, and it is an object.
const retiredGitInfra = `#!/bin/sh
echo "a warning that is not part of the answer" >&2
if [ "$1" = "test" ]; then
  echo '{"name":"old","status":0,"answer":"Repo decommissioned: it must not be tested or released.","targets":[],"missing":[]}'
else
  echo '{"name":"old","status":0,"decommissioned":{"at":"2026-12-14T11:33:39.983Z"},"missing":[]}'
fi
`

func TestShipSaysThatARepositoryIsRetired(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	writeFakeBin(t, binDir, "git-infra", retiredGitInfra)
	rep, err := RunShip(context.Background(), ShipOptions{Repo: "old", Dir: t.TempDir(), BinDir: binDir})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Ready || rep.PreflightOK || !strings.Contains(rep.Reason, "is decommissioned") {
		t.Fatalf("a retired repository must be blocked as such, got %+v", rep)
	}
}

func TestShipSaysHowToRegisterARepository(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	for script, want := range map[string]string{
		"echo 'Repo not found.' >&2; exit 1":  `repo "new" is not registered in git-infra (run 'git-infra scan')`,
		"echo 'Repo not found.' >&2; exit 70": "git-infra test new: Repo not found.",
		"exit 3":                              "git-infra test new: exit status 3",
	} {
		writeFakeBin(t, binDir, "git-infra", "#!/bin/sh\n"+script+"\n")
		rep, err := RunShip(context.Background(), ShipOptions{Repo: "new", Dir: t.TempDir(), BinDir: binDir})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Ready || rep.Reason != want {
			t.Errorf("%s: ready=%v, reason %q, want %q", script, rep.Ready, rep.Reason, want)
		}
	}
}

func TestGateFailsOnAnAnswerItCannotRead(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	for name, c := range map[string]struct{ script, want string }{
		"a new shape of the field": {`echo '{"name":"x","status":1,"decommissioned":"since May"}'`, "fail"},
		"not JSON":                 {`echo 'hello'`, "fail"},
		"nothing at all":           {`:`, "fail"},
		// Not in the registry is an answer that fab understands.
		"unknown repository":                 {`echo 'Repo not found.' >&2; exit 1`, "warn"},
		"a good answer and a note on stderr": {`echo note >&2; echo '{"name":"x","status":1}'`, "pass"},
	} {
		t.Run(name, func(t *testing.T) {
			writeFakeBin(t, binDir, "git-infra", "#!/bin/sh\n"+c.script+"\n")
			rep, err := RunGate(context.Background(), GateOptions{Repo: "x", Dir: t.TempDir(), BinDir: binDir})
			if err != nil {
				t.Fatal(err)
			}
			if got := rep.Checks[0]; got.Tool != "git-infra" || got.Status != c.want {
				t.Fatalf("got %+v, want %s", got, c.want)
			}
			if c.want == "fail" && rep.Passed {
				t.Fatal("the gate passed")
			}
		})
	}
}
