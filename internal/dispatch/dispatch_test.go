package dispatch

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindPluginAndExecWithEnv(t *testing.T) {
	dir := t.TempDir()
	plugin := filepath.Join(dir, "fab-demo")
	script := "#!/bin/sh\necho \"val=$DEMO_VAR args=$*\"\nexit 17\n"
	if err := os.WriteFile(plugin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	found, ok := FindPlugin("demo")
	if !ok || found != plugin {
		t.Fatalf("FindPlugin failed: found=%q ok=%v", found, ok)
	}
	if _, ok := FindPlugin("nonexistent-xyz-plugin"); ok {
		t.Fatal("expected nonexistent plugin to return false")
	}

	var stdout, stderr bytes.Buffer
	code, err := ExecWithEnv(plugin, []string{"a", "b"}, []string{"DEMO_VAR=hello"}, strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("ExecWithEnv error: %v", err)
	}
	if code != 17 {
		t.Fatalf("expected exit 17, got %d", code)
	}
	if strings.TrimSpace(stdout.String()) != "val=hello args=a b" {
		t.Fatalf("unexpected stdout: %q", stdout.String())
	}
}

func TestAValueWithASlashIsNotAPluginOfTheCurrentDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"10.0.0.0/24", "tcp/ip"} {
		p := filepath.Join(dir, "fab-"+name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho ran\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	for _, name := range []string{"10.0.0.0/24", "tcp/ip", "../x", "", "-x"} {
		if p, found := FindPlugin(name); found {
			t.Errorf("%q runs %s", name, p)
		}
	}
}
