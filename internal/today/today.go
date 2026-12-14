// Package today tells what is done, under way, blocked and waiting for the owner
// across all the repositories of a machine. It reads and never writes.
package today

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/output"
)

// Kinds of Item.
const (
	KindPullRequest = "pull-request"
	KindUnpushed    = "unpushed"    // commits that are only on this machine
	KindUncommitted = "uncommitted" // changed or new files
	KindBranch      = "branch"      // commits that are not in the default branch
	KindOperation   = "operation"   // a merge, rebase, ... left half way
	KindShip        = "ship"        // the last fab ship did not pass
	KindCommits     = "commits"     // commits that reached the default branch
)

// ownPullRequest is how long an open pull request of the owner stays in front of
// them when nothing happens on it.
const ownPullRequest = 14 * 24 * time.Hour

// Item is one thing to know about a repository.
type Item struct {
	Kind   string    `json:"kind"`
	Repo   string    `json:"repo"`
	Branch string    `json:"branch,omitempty"`
	Path   string    `json:"path,omitempty"`
	What   string    `json:"what"`
	Author string    `json:"author,omitempty"`
	Mine   bool      `json:"mine,omitempty"` // a pull request of the owner
	Number int       `json:"number,omitempty"`
	URL    string    `json:"url,omitempty"`
	When   time.Time `json:"when"` // last activity
}

// Report is the state of everything that was looked at.
type Report struct {
	Since        time.Time `json:"since"`
	Repositories int       `json:"repositories"`
	Retired      int       `json:"retired"` // decommissioned in git-infra, not looked at

	NeedsYou   []Item `json:"needs_you"`
	Blocked    []Item `json:"blocked"`
	InProgress []Item `json:"in_progress"`
	Done       []Item `json:"done"`
	LeftBehind []Item `json:"left_behind"` // unfinished, with no activity since Since

	Bots              []Item `json:"bots"` // open pull requests of bots
	PullRequestsAsked bool   `json:"pull_requests_asked"`
	// PullRequestsNotAsked says about which repositories no forge was asked.
	PullRequestsNotAsked []string `json:"pull_requests_not_asked"`
	OldBranchesRead      bool     `json:"old_branches_read"` // else left_behind says nothing about them
	// Problems says what could not be read. With any, the report is not complete.
	Problems []string `json:"problems"`
}

type Options struct {
	Dir    string // look here instead of asking git-infra
	BinDir string
	Window time.Duration
	Online bool // also ask the forges for the open pull requests
	All    bool // also judge the branches with no recent commit
	Now    time.Time
}

// Build looks at every repository.
func Build(ctx context.Context, opts Options) (*Report, error) {
	repos, retired, problems, err := discover(ctx, opts.BinDir, opts.Dir)
	if err != nil {
		return nil, err
	}
	if len(repos)+len(problems) == 0 {
		if opts.Dir != "" {
			return nil, fmt.Errorf("%w: there is none in %s", ErrNothing, output.Clean(opts.Dir))
		}
		return nil, fmt.Errorf("%w: git-infra lists none in use on this machine", ErrNothing)
	}
	rep := &Report{
		Since: opts.Now.Add(-opts.Window), Repositories: len(repos), Retired: retired,
		NeedsYou: []Item{}, Blocked: []Item{}, InProgress: []Item{}, Done: []Item{}, LeftBehind: []Item{},
		Bots: []Item{}, PullRequestsNotAsked: []string{}, Problems: append([]string{}, problems...), OldBranchesRead: opts.All,
	}

	scratch, err := os.MkdirTemp("", "fab-today-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	l := &looker{since: rep.Since, slots: make(chan struct{}, 2*runtime.NumCPU()), scratch: scratch, all: opts.All, online: opts.Online}
	found := make([]finding, len(repos))
	var wg sync.WaitGroup
	for i, r := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			found[i] = l.look(ctx, r)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("stopped before every repository was read: %w", err)
	}

	names := map[string]string{}   // host/project -> local name
	hosts := map[string][]string{} // host -> projects
	for i, f := range found {
		rep.Blocked = append(rep.Blocked, f.blocked...)
		rep.Done = append(rep.Done, f.done...)
		rep.NeedsYou = append(rep.NeedsYou, f.needsYou...)
		for _, it := range f.open {
			rep.sort(it)
		}
		for _, p := range f.problems {
			rep.Problems = append(rep.Problems, repos[i].name+": "+output.Clean(p))
		}
		for _, r := range f.remotes {
			if r.host == "" {
				continue // another directory of this machine
			}
			if key := r.host + "/" + strings.ToLower(r.project); names[key] == "" {
				names[key] = repos[i].name
				hosts[r.host] = append(hosts[r.host], r.project)
			}
		}
	}

	if opts.Online {
		rep.PullRequestsAsked = true
		rep.addPullRequests(ctx, opts, hosts, names)
	}
	for _, list := range [][]Item{rep.NeedsYou, rep.Blocked, rep.InProgress, rep.Done, rep.LeftBehind, rep.Bots} {
		sort.SliceStable(list, func(i, j int) bool { return list[i].When.After(list[j].When) })
	}
	sort.Strings(rep.Problems)
	return rep, nil
}

// sort files unfinished work by its last activity.
func (r *Report) sort(it Item) {
	if it.When.Before(r.Since) {
		r.LeftBehind = append(r.LeftBehind, it)
	} else {
		r.InProgress = append(r.InProgress, it)
	}
}

func (r *Report) addPullRequests(ctx context.Context, opts Options, hosts map[string][]string, names map[string]string) {
	prs, notAsked, problems := pullRequests(ctx, hosts)
	r.PullRequestsNotAsked = append(r.PullRequestsNotAsked, notAsked...)
	r.Problems = append(r.Problems, problems...)
	for _, pr := range prs {
		repo := names[pr.host+"/"+strings.ToLower(pr.project)]
		if repo == "" {
			repo = pr.project
		}
		it := Item{Kind: KindPullRequest, Repo: output.Clean(repo), What: output.Clean(pr.title), Author: output.Clean(pr.author), Mine: pr.mine, Number: pr.number, URL: output.Clean(pr.url), When: pr.updated}
		switch {
		case pr.bot:
			r.Bots = append(r.Bots, it)
		case pr.draft:
			it.What = "draft: " + it.What
			r.sort(it)
		case !pr.mine:
			r.NeedsYou = append(r.NeedsYou, it)
		case pr.conflicts:
			it.What = "has conflicts: " + it.What
			r.Blocked = append(r.Blocked, it)
		case opts.Now.Sub(pr.updated) > ownPullRequest:
			r.LeftBehind = append(r.LeftBehind, it)
		default:
			r.NeedsYou = append(r.NeedsYou, it)
		}
	}
}

// Count is n with its noun.
func Count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
