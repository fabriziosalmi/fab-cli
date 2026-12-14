package cli

import (
	"os"
	"testing"
)

// The tests must not read the knowledge of whoever runs them.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fab-cli-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_DATA_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
