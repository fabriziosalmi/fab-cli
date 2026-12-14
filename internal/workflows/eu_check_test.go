package workflows

import (
	"context"
	"testing"
)

func TestRunEUCheckAggregatesThreeTools(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	writeFakeBin(t, binDir, "scanprivacy", "#!/bin/sh\necho \"privacy-ok:$*\"\nexit 0\n")
	writeFakeBin(t, binDir, "agssh", "#!/bin/sh\necho \"agssh-ok:$*\"\nexit 0\n")
	writeFakeBin(t, binDir, "certmate", "#!/bin/sh\necho \"tls-ok:$*\"\nexit 0\n")

	rep, err := RunEUCheck(context.Background(), EUCheckOptions{
		Target: "example.eu",
		BinDir: binDir,
	})
	if err != nil {
		t.Fatalf("RunEUCheck failed: %v", err)
	}
	if !rep.Passed || rep.Domain != "example.eu" || rep.URL != "https://example.eu" {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if len(rep.Checks) != 3 {
		t.Fatalf("expected 3 checks, got %d", len(rep.Checks))
	}
}

func TestRunEUCheckFailsWhenAnyToolFails(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+":/usr/bin:/bin")

	writeFakeBin(t, binDir, "scanprivacy", "#!/bin/sh\necho \"tracker found\"\nexit 1\n")
	writeFakeBin(t, binDir, "agssh", "#!/bin/sh\necho \"ok\"\nexit 0\n")
	writeFakeBin(t, binDir, "certmate", "#!/bin/sh\necho \"ok\"\nexit 0\n")

	rep, err := RunEUCheck(context.Background(), EUCheckOptions{
		Target: "https://example.eu",
		BinDir: binDir,
	})
	if err != nil {
		t.Fatalf("RunEUCheck failed: %v", err)
	}
	if rep.Passed {
		t.Fatal("expected eu-check to fail when scanprivacy exits 1")
	}
}

// Not being able to check a site says nothing about the site.
func TestRunEUCheckTellsNotCheckedFromFailed(t *testing.T) {
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	run := func(strict bool) *EUCheckReport {
		t.Helper()
		rep, err := RunEUCheck(context.Background(), EUCheckOptions{Target: "example.eu", BinDir: binDir, Strict: strict})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}

	writeFakeBin(t, binDir, "scanprivacy", "#!/bin/sh\necho '**A** conformant on the points observed'\nexit 0\n")
	writeFakeBin(t, binDir, "agssh", "#!/bin/sh\n[ \"$1\" = scan ] || exit 2\necho 'AGSSH-STD'\necho 'Verdict: CONFORMANT'\n")
	writeFakeBin(t, binDir, "certmate", "#!/bin/sh\necho 'error: cannot reach server'\nexit 1\n")
	rep := run(false)
	if !rep.Passed || !rep.Partial || rep.Coverage != "2/3" || rep.Checks[2].Status != "skipped" {
		t.Fatalf("a missing CertMate server must leave the check partial: %+v", rep)
	}
	if rep.Checks[1].Detail != "Verdict: CONFORMANT" {
		t.Fatalf("the detail must be the verdict: %+v", rep.Checks[1])
	}
	if rep := run(true); rep.Passed || rep.Coverage != "2/3" || rep.Checks[2].Status != "fail" {
		t.Fatalf("--strict must fail on a tool that could not check, and not count it as one that did: %+v", rep)
	}

	writeFakeBin(t, binDir, "scanprivacy", "#!/bin/sh\necho '**INCONCLUSIVE** not conformant'\necho 'The site was not loaded'\nexit 1\n")
	writeFakeBin(t, binDir, "agssh", "#!/bin/sh\necho 'unscannable'\nexit 3\n")
	if rep := run(false); rep.Passed || rep.Coverage != "0/3" {
		t.Fatalf("nothing was checked and it passed: %+v", rep)
	}
}

// What these two print when they are just installed: the reader needs the way
// out, not the first line of the error.
func TestEUCheckSaysWhatItsToolsNeed(t *testing.T) {
	status, detail := judgeScanprivacy(3, "scanprivacy: the Chromium build this engine drives is not installed.\n  scanprivacy install-browser\nInstalling the package installs the driver, not the browser.\n")
	if status != "skipped" || detail != "could not check: its browser is not installed (run 'scanprivacy install-browser')" {
		t.Errorf("scanprivacy without its browser: %s, %s", status, detail)
	}
	status, detail = judgeCertmate(1, "\nerror: cannot reach server at http://localhost:8000: [Errno 61] Connection \nrefused\n")
	if status != "skipped" || detail != "could not check: error: cannot reach server at http://localhost:8000 (it asks your CertMate server: set CERTMATE_URL and CERTMATE_TOKEN)" {
		t.Errorf("certmate without a server: %s, %s", status, detail)
	}
	if _, detail = judgeCertmate(1, "error: certificate not found"); detail != "could not check: error: certificate not found" {
		t.Errorf("a server that answers: %s", detail)
	}
}
