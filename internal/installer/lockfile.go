package installer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const LockSchemaVersion = "fab-lock-v1"

type LockEntry struct {
	Name        string `json:"name"`
	Method      string `json:"method"`
	Version     string `json:"version"`
	SHA256      string `json:"sha256,omitempty"`     // downloaded release asset, usually an archive
	BinSHA256   string `json:"bin_sha256,omitempty"` // file installed at BinaryPath
	BinaryPath  string `json:"binary_path"`
	SourceURL   string `json:"source_url,omitempty"`
	InstalledAt string `json:"installed_at"`
}

type Lockfile struct {
	Schema  string               `json:"schema"`
	Entries map[string]LockEntry `json:"entries"`
}

func DefaultDataDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "fab")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".fab-data"
	}
	return filepath.Join(home, ".local", "share", "fab")
}

func DefaultBinDir() string {
	return filepath.Join(DefaultDataDir(), "bin")
}

// LookBinary checks fab's managed bin directory first, then falls back to PATH.
func LookBinary(managedBinDir, binaryName string) (string, error) {
	if managedBinDir != "" && binaryName != "" && !strings.ContainsRune(binaryName, filepath.Separator) {
		candidate := filepath.Join(managedBinDir, binaryName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return exec.LookPath(binaryName)
}

func LoadLockfile(configDir string) (*Lockfile, error) {
	lf := &Lockfile{
		Schema:  LockSchemaVersion,
		Entries: make(map[string]LockEntry),
	}
	root, err := os.OpenRoot(configDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return lf, nil
		}
		return nil, err
	}
	defer root.Close()

	data, err := root.ReadFile("lock.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return lf, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, lf); err != nil {
		return nil, fmt.Errorf("parse lock.json: %w", err)
	}
	if lf.Schema != LockSchemaVersion {
		return nil, fmt.Errorf("unsupported lock.json schema %q", lf.Schema)
	}
	if lf.Entries == nil {
		lf.Entries = make(map[string]LockEntry)
	}
	return lf, nil
}

func SaveLockfile(configDir string, lf *Lockfile) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return err
	}
	lf.Schema = LockSchemaVersion
	data, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	return replaceFile(filepath.Join(configDir, "lock.json"), data, 0o600)
}

// replaceFile writes path in one step, through a file of its own: two installs at
// the same time do not write in the same one.
func replaceFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// recordInstall adds an entry to lock.json. The file is read and written under a
// lock, so that two installs at the same time both end up in it.
func recordInstall(configDir string, entry LockEntry) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return err
	}
	dir, err := os.Open(configDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", configDir, err)
	}
	lf, err := LoadLockfile(configDir)
	if err != nil {
		return err
	}
	lf.Entries[entry.Name] = entry
	return SaveLockfile(configDir, lf)
}
