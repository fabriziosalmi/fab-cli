// Package receipt records what a release check ran, on which exact content, and
// tells later whether that still holds.
//
// A receipt lives in the git directory of the work tree (.git/fab/ship.json), so
// it is never part of the code it talks about. It protects from forgetting and
// from mistakes. It is not a signature: whoever can write to .git can forge it.
package receipt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const schema = "fab-receipt-v1"

// ErrBusy means that another run is writing the receipt of this work tree.
var ErrBusy = errors.New("another fab ship is running on this work tree")

// Check is one gate check as it ended.
type Check struct {
	Tool   string `json:"tool"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// Receipt is the record of one run of the registered tests and of the gate.
type Receipt struct {
	Schema     string    `json:"schema"`
	Repo       string    `json:"repo"`
	Commit     string    `json:"commit"` // HEAD when the run started; empty before the first commit
	Tree       string    `json:"tree"`   // git tree id of the content that was tested
	Dirty      bool      `json:"dirty"`  // the content was not all committed
	Env        string    `json:"env"`
	Command    string    `json:"command"`
	ExitCode   int       `json:"exit_code"`
	StartedAt  time.Time `json:"started_at"`
	DurationMs int64     `json:"duration_ms"`
	LogSHA256  string    `json:"log_sha256"`
	Verdict    string    `json:"verdict"`
	Ready      bool      `json:"ready"`
	Reason     string    `json:"reason,omitempty"`
	Gate       []Check   `json:"gate,omitempty"`
	GateBase   string    `json:"gate_base,omitempty"` // findings already in this commit did not block
	Fab        string    `json:"fab"`
	Platform   string    `json:"platform"`
}

// Store is the receipt of one work tree.
type Store struct {
	root string // top of the work tree
	dir  string // <git dir>/fab
	git  gitDirs
}

// Open finds the work tree that contains dir.
func Open(ctx context.Context, dir string) (*Store, error) {
	root, dirs, err := locate(ctx, dir)
	if err != nil {
		return nil, err
	}
	return &Store{root: root, dir: dirs.fab, git: dirs}, nil
}

// Others returns the stores of the other work trees of the repository that have
// a receipt. They can only judge commits: their files are not the ones of s.
func (s *Store) Others() []*Store {
	dirs := []string{filepath.Join(s.git.common, "fab")}
	linked, _ := os.ReadDir(filepath.Join(s.git.common, "worktrees")) // not there without linked work trees
	for _, d := range linked {
		dirs = append(dirs, filepath.Join(s.git.common, "worktrees", d.Name(), "fab"))
	}
	var out []*Store
	for _, dir := range dirs {
		if _, err := os.Stat(filepath.Join(dir, "ship.json")); err == nil && dir != s.dir {
			out = append(out, &Store{root: s.root, dir: dir, git: s.git})
		}
	}
	return out
}

func (s *Store) Path() string    { return filepath.Join(s.dir, "ship.json") }
func (s *Store) LogPath() string { return filepath.Join(s.dir, "ship.log") }

// Begin takes the work tree for one run and drops the previous receipt, so that
// a run that dies leaves none. The caller releases it with the returned func.
func (s *Store) Begin() (release func(), err error) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, err
	}
	release = func() { _ = lock.Close() } // closing releases the lock
	for _, p := range []string{s.Path(), s.LogPath(), s.objects()} {
		if err := os.RemoveAll(p); err != nil {
			release()
			return nil, fmt.Errorf("drop the previous receipt: %w", err)
		}
	}
	return release, nil
}

// Save writes the receipt. The log must be complete: its digest goes in.
func (s *Store) Save(r Receipt) (*Receipt, error) {
	r.Schema = schema
	sum, err := fileSHA256(s.LogPath())
	if err != nil {
		return nil, err
	}
	r.LogSHA256 = sum
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	tmp := s.Path() + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, s.Path()); err != nil {
		return nil, err
	}
	return &r, nil
}

// Load returns the receipt, or an error that matches fs.ErrNotExist when the
// work tree has none.
func (s *Store) Load() (*Receipt, error) { return Read(s.dir) }

// Read returns the receipt kept in dir, the fab directory of a git directory.
func Read(dir string) (*Receipt, error) {
	path := filepath.Join(dir, "ship.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Receipt
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s is not readable: %w", path, err)
	}
	if r.Schema != schema {
		return nil, fmt.Errorf("%s has schema %q, expected %q", path, r.Schema, schema)
	}
	return &r, nil
}

// CheckLog reports whether the log is still the one the receipt was written for.
func (s *Store) CheckLog(r *Receipt) error {
	sum, err := fileSHA256(s.LogPath())
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("the test log is gone")
	}
	if err != nil {
		return err
	}
	if sum != r.LogSHA256 {
		return errors.New("the test log was altered after the run")
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
