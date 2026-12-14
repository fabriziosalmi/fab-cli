package cli

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// copyToClipboard copies text to the system clipboard using standard OS tools
// (pbcopy on macOS; wl-copy, xclip, or xsel on Linux).
func copyToClipboard(text string) error {
	var candidates [][]string
	if runtime.GOOS == "darwin" {
		candidates = [][]string{{"pbcopy"}}
	} else {
		candidates = [][]string{
			{"wl-copy"},
			{"xclip", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--input"},
			{"pbcopy"},
		}
	}

	var bin string
	var args []string
	var name string
	for _, c := range candidates {
		if p, err := exec.LookPath(c[0]); err == nil {
			bin = p
			args = c[1:]
			name = c[0]
			break
		}
	}
	if bin == "" {
		return fmt.Errorf("no clipboard utility found on PATH (expected pbcopy, wl-copy, xclip, or xsel)")
	}

	cmd := exec.Command(bin, args...)
	cmd.Stdin = strings.NewReader(text)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("clipboard (%s): %w", name, err)
	}
	return nil
}
