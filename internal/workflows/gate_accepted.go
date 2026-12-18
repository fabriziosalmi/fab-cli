package workflows

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/git"
)

// AcceptedFile is where a repository accepts findings that the gate would
// block. Only the copy on the base counts: what a branch adds to it counts once
// it has reached the main branch, so a change cannot let itself through.
const AcceptedFile = ".fab/accepted.json"

// maxAcceptDays is how far ahead an acceptance may end.
const maxAcceptDays = 90

// Acceptance lets one finding through the gate: the same tool, rule, file and
// text that the gate compares, until the end of the day it names.
type Acceptance struct {
	Tool   string `json:"tool"`
	Rule   string `json:"rule"`
	File   string `json:"file"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
	Until  string `json:"until"`
}

// GateAccepted says in the report what the acceptances did.
type GateAccepted struct {
	File string `json:"file"`
	// OnBase is true when the base has the file.
	OnBase bool `json:"on_base"`
	// Counted is the number of acceptances of the base that are in force.
	Counted int `json:"counted"`
	// Used is the number of findings they let through.
	Used int `json:"used"`
	// Expired, Unused and BranchOnly name acceptances as "tool rule file".
	Expired []string `json:"expired,omitempty"`
	Unused  []string `json:"unused,omitempty"`
	// BranchOnly are in the work tree and not on the base: they count once
	// they are on the main branch.
	BranchOnly []string `json:"branch_only,omitempty"`
	// Error is why the copy of the base cannot be read: then none counts.
	Error string `json:"error,omitempty"`
	// TreeError is why the copy of the work tree is not valid: the gate fails,
	// so that it does not reach the main branch like that.
	TreeError string `json:"tree_error,omitempty"`
}

// gateToday is the day acceptances are judged on.
var gateToday = time.Now

func (a Acceptance) key() string {
	return a.Tool + "\x00" + a.Rule + "\x00" + a.File + "\x00" + a.Text
}

func (a Acceptance) name() string {
	return strings.TrimSpace(a.Tool + " " + a.Rule + " " + a.File)
}

// acceptanceFor is the entry that would accept f, for the one who wants to.
func acceptanceFor(tool string, f finding) Acceptance {
	return Acceptance{Tool: tool, Rule: f.rule, File: f.file, Text: f.text}
}

// acceptable returns the tools whose findings may be accepted: those judged by
// what is new in their SARIF report. l0-git is not one: it finds secrets, and
// its own configuration is where its findings are ignored.
func acceptable(tools []gateToolSpec) map[string]bool {
	ok := map[string]bool{}
	for _, t := range tools {
		if t.judge == nil && t.judgeRun == nil {
			ok[t.name] = true
		}
	}
	return ok
}

// parseAccepted reads the file and checks every entry. Expired entries are
// valid, and returned apart.
func parseAccepted(raw []byte, tools map[string]bool, today time.Time) (live, expired []Acceptance, err error) {
	var doc struct {
		Version  int          `json:"version"`
		Accepted []Acceptance `json:"accepted"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, nil, fmt.Errorf("not valid JSON for it: %w", err)
	}
	if dec.More() {
		return nil, nil, errors.New("more than one JSON value")
	}
	if doc.Version != 1 {
		return nil, nil, fmt.Errorf("version %d: fab knows version 1", doc.Version)
	}
	day := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	for i, a := range doc.Accepted {
		at := fmt.Sprintf("entry %d", i+1)
		switch {
		case a.Tool == "":
			return nil, nil, errors.New(at + " names no tool")
		case !tools[a.Tool]:
			return nil, nil, fmt.Errorf("%s: the findings of %q cannot be accepted here; only those of %s", at, a.Tool, strings.Join(sortedKeys(tools), ", "))
		case a.Rule == "":
			return nil, nil, errors.New(at + " names no rule")
		case a.File != "" && !filepath.IsLocal(a.File):
			return nil, nil, fmt.Errorf("%s: %q is not a file of the repository", at, a.File)
		case strings.TrimSpace(a.Reason) == "":
			return nil, nil, errors.New(at + " gives no reason")
		}
		until, err := time.Parse("2006-01-02", a.Until)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: until %q is not a day such as 2027-03-31", at, a.Until)
		}
		if until.After(day.AddDate(0, 0, maxAcceptDays)) {
			return nil, nil, fmt.Errorf("%s: until %s is more than %d days ahead", at, a.Until, maxAcceptDays)
		}
		if until.Before(day) {
			expired = append(expired, a)
		} else {
			live = append(live, a)
		}
	}
	return live, expired, nil
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// acceptSet holds the acceptances in force for one gate.
type acceptSet struct {
	mu      sync.Mutex
	live    map[string]Acceptance
	expired map[string]Acceptance
	used    map[string]int
}

// take returns the findings that no acceptance lets through, how many it let
// through, and for each finding kept the day an acceptance of it ended.
func (s *acceptSet) take(tool string, fresh []finding) (kept []finding, used int, ended map[int]string) {
	if s == nil {
		return fresh, 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range fresh {
		k := acceptanceFor(tool, f).key()
		if _, ok := s.live[k]; ok && !f.unread {
			s.used[k]++
			used++
			continue
		}
		if a, ok := s.expired[k]; ok {
			if ended == nil {
				ended = map[int]string{}
			}
			ended[len(kept)] = a.Until
		}
		kept = append(kept, f)
	}
	return kept, used, ended
}

// loadAccepted reads the acceptances of the base and checks those of the work
// tree. It returns nil when neither has the file.
func loadAccepted(ctx context.Context, base *gateBase, dir string, tools map[string]bool) (*acceptSet, *GateAccepted) {
	today := gateToday()
	rep := &GateAccepted{File: AcceptedFile}
	found := false

	var baseKeys map[string]bool
	if base != nil {
		raw, there, err := baseFile(ctx, base, AcceptedFile)
		switch {
		case err != nil:
			found, rep.Error = true, err.Error()
		case there:
			found, rep.OnBase = true, true
			baseKeys = map[string]bool{}
			if live, expired, err := parseAccepted(raw, tools, today); err != nil {
				rep.Error = err.Error()
			} else {
				set := &acceptSet{live: map[string]Acceptance{}, expired: map[string]Acceptance{}, used: map[string]int{}}
				for _, a := range live {
					set.live[a.key()] = a
					baseKeys[a.key()] = true
				}
				for _, a := range expired {
					set.expired[a.key()] = a
					baseKeys[a.key()] = true
					rep.Expired = append(rep.Expired, a.name()+" (until "+a.Until+")")
				}
				rep.Counted = len(set.live)
				base.accepted = set
			}
		}
	}

	path := filepath.Join(dir, AcceptedFile)
	if info, err := os.Lstat(path); err == nil {
		found = true
		if !info.Mode().IsRegular() {
			rep.TreeError = AcceptedFile + " is not a regular file"
		} else if raw, err := os.ReadFile(path); err != nil {
			rep.TreeError = err.Error()
		} else if live, expired, err := parseAccepted(raw, tools, today); err != nil {
			rep.TreeError = err.Error()
		} else {
			for _, a := range append(live, expired...) {
				if !baseKeys[a.key()] {
					rep.BranchOnly = append(rep.BranchOnly, a.name())
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		found, rep.TreeError = true, err.Error()
	}
	if !found {
		return nil, nil
	}
	return base.acceptedOrNil(), rep
}

func (b *gateBase) acceptedOrNil() *acceptSet {
	if b == nil {
		return nil
	}
	return b.accepted
}

// baseFile returns a file as the base commit has it, and whether it is there.
// Only a regular file counts: a link or a submodule is an error.
func baseFile(ctx context.Context, base *gateBase, name string) ([]byte, bool, error) {
	out, err := git.Run(ctx, base.dir, nil, nil, "ls-tree", base.commit, "--", name)
	if err != nil {
		return nil, false, fmt.Errorf("the base %s cannot be read: %v", base.commit, err)
	}
	if out = strings.TrimSpace(out); out == "" {
		return nil, false, nil
	}
	fields := strings.Fields(out) // mode, type, object, name
	if len(fields) < 4 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") {
		return nil, true, fmt.Errorf("%s on the base is not a regular file", name)
	}
	raw, err := git.Run(ctx, base.dir, nil, nil, "cat-file", "blob", fields[2])
	if err != nil {
		return nil, true, err
	}
	return []byte(raw), true, nil
}

// finishAccepted names the acceptances in force that let nothing through.
func finishAccepted(set *acceptSet, rep *GateAccepted) {
	if set == nil || rep == nil {
		return
	}
	set.mu.Lock()
	defer set.mu.Unlock()
	for k, a := range set.live {
		if set.used[k] == 0 {
			rep.Unused = append(rep.Unused, a.name())
		}
		rep.Used += set.used[k]
	}
	sort.Strings(rep.Unused)
}
