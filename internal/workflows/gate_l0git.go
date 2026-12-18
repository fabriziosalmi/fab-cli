package workflows

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// l0gitConfigFile is where l0-git reads what a repository turns off.
const l0gitConfigFile = ".l0git.json"

// l0gitConfig writes the .l0git.json of the base where lgit reads it through
// LGIT_CONFIG, "{}" when the base has none: what a branch turns off counts once
// it is on the main branch, as with .fab/accepted.json. differs says that the
// copy of the work tree is not the one of the base.
func (b *gateBase) l0gitConfig(ctx context.Context) (path string, differs bool, err error) {
	b.l0gitOnce.Do(func() {
		raw, there, err := baseFile(ctx, b, l0gitConfigFile)
		if err != nil {
			b.l0gitErr = err
			return
		}
		if !there {
			raw = []byte("{}")
		}
		tree, err := os.ReadFile(filepath.Join(b.dir, l0gitConfigFile))
		switch {
		case errors.Is(err, os.ErrNotExist):
			b.l0gitDiffers = there
		case err != nil:
			b.l0gitDiffers = true
		default:
			b.l0gitDiffers = !there || !bytes.Equal(tree, raw)
		}
		dir, err := os.MkdirTemp("", "fab-gate-l0git-*")
		if err != nil {
			b.l0gitErr = err
			return
		}
		b.l0gitDir = dir
		b.l0gitPath = filepath.Join(dir, "l0git.json")
		b.l0gitErr = os.WriteFile(b.l0gitPath, raw, 0o600)
	})
	if b.l0gitErr != nil {
		return "", false, fmt.Errorf("the %s of the base cannot be read: %w", l0gitConfigFile, b.l0gitErr)
	}
	return b.l0gitPath, b.l0gitDiffers, nil
}
