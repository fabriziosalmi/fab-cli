package today

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/git"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/receipt"
)

type looker struct {
	since   time.Time
	slots   chan struct{} // bounds the git processes
	scratch string        // takes the objects that a trial merge writes
	all     bool          // judge the old branches too, which is slow
	online  bool          // the remotes are needed to match the pull requests
}

type remote struct{ host, project string }

type finding struct {
	needsYou, blocked, done []Item
	open                    []Item // unfinished work: its date decides where it goes
	remotes                 []remote
	problems                []string
}

func (l *looker) git(ctx context.Context, dir string, args ...string) (string, error) {
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-l.slots }()
	// No optional locks: an agent may be committing there right now.
	return git.Run(ctx, dir, []string{"GIT_OPTIONAL_LOCKS=0"}, nil, args...)
}

type branch struct {
	name     string
	commit   string
	upstream string // full name of the branch it is pushed to
	tip      time.Time
}

// layout is what the refs of a repository say.
type layout struct {
	branches []branch
	head     string            // branch of the main work tree, empty when detached
	remotes  map[string]string // remote branch, full name -> commit
	main     mainBranch
}

func (l *looker) look(ctx context.Context, r repository) (f finding) {
	fail := func(err error) finding {
		f.problems = append(f.problems, err.Error())
		return f
	}
	if l.online {
		var err error
		if f.remotes, err = l.remotes(ctx, r.path); err != nil {
			return fail(err)
		}
	}
	lay, err := l.layout(ctx, r.path)
	if err != nil {
		return fail(err)
	}
	trees, err := l.worktrees(ctx, r.path, lay.head)
	if err != nil {
		return fail(err)
	}
	if f.done, err = l.done(ctx, r, lay.main); err != nil {
		return fail(err)
	}

	states := make([]treeState, len(trees))
	errs := make([]error, len(trees))
	var wg sync.WaitGroup
	for i, t := range trees {
		wg.Add(1)
		go func() {
			defer wg.Done()
			states[i], errs[i] = l.state(ctx, t)
		}()
	}
	wg.Wait()
	paths := map[string]string{} // where a branch is checked out
	for i, t := range trees {
		if errs[i] != nil {
			f.problems = append(f.problems, t.path+": "+errs[i].Error())
			continue
		}
		f.addTree(r, t, states[i], l.since)
		paths[t.branch] = t.path
	}

	for _, b := range lay.branches {
		it := Item{Repo: output.Clean(r.name), Branch: output.Clean(b.name), Path: paths[b.name], When: b.tip}
		if err := l.addBranch(ctx, &f, r.path, it, b, lay); err != nil {
			return fail(err)
		}
	}
	return f
}

func (f *finding) addTree(r repository, t worktree, s treeState, since time.Time) {
	it := Item{Repo: output.Clean(r.name), Branch: output.Clean(t.branch), Path: t.path}
	if s.operation != "" || s.conflicts > 0 {
		op := it
		op.Kind, op.When, op.What = KindOperation, s.newest, s.operation+" not finished"
		if s.operation == "" {
			op.What = "conflicts not resolved"
		}
		if s.conflicts > 0 {
			op.What += ", " + Count(s.conflicts, "file", "files") + " in conflict"
		}
		f.blocked = append(f.blocked, op)
	}
	if rc := s.receipt; rc != nil && !rc.Ready && (!rc.StartedAt.Before(since) || !s.newest.Before(since)) {
		ship := it
		ship.Kind, ship.When, ship.What = KindShip, rc.StartedAt, "fab ship did not pass: "+output.Clean(rc.Reason)
		f.blocked = append(f.blocked, ship)
	}
	if s.changed > 0 {
		it.Kind, it.When, it.What = KindUncommitted, s.newest, Count(s.changed, "file", "files")+" not committed"
		f.open = append(f.open, it)
	}
}

// addBranch reports the commits of b that are not where they have to go.
func (l *looker) addBranch(ctx context.Context, f *finding, dir string, it Item, b branch, lay layout) error {
	old := b.tip.Before(l.since)
	ref := "refs/heads/" + b.name
	pushed, exists := lay.remotes[b.upstream]
	ahead := 0
	var err error
	if b.name == lay.main.local {
		// Without an upstream, what no remote has is what is not pushed.
		where, note := b.upstream, ""
		if !exists {
			where, note = "--remotes", ", and the branch has no remote copy to follow"
		}
		if len(lay.remotes) == 0 || pushed == b.commit {
			return nil
		}
		if ahead, err = l.count(ctx, dir, ref, "--not", where); err != nil || ahead == 0 {
			return err
		}
		it.Kind, it.What = KindUnpushed, Count(ahead, "commit", "commits")+" not pushed"+note
		if old {
			f.open = append(f.open, it)
		} else {
			f.needsYou = append(f.needsYou, it)
		}
		return nil
	}

	if old && !l.all {
		return nil
	}
	// A branch whose remote copy was deleted went through its pull request.
	base := lay.main.ref()
	if base == "" || (b.upstream != "" && !exists) || l.nothingLeft(ctx, dir, base, ref) {
		return nil
	}
	args := []string{"--no-merges", "--right-only", base + "..." + ref}
	if !old {
		// Leaves out what was rebased into the default branch. It compares every
		// commit since the two parted, too slow for the old branches.
		args = append([]string{"--cherry-pick"}, args...)
	}
	n, err := l.count(ctx, dir, args...)
	if err != nil || n == 0 {
		return err
	}
	it.Kind, it.What = KindBranch, Count(n, "commit", "commits")+" not in "+lay.main.name()
	switch {
	case len(lay.remotes) == 0:
	case b.upstream == "":
		it.What += ", branch never pushed"
	case pushed != b.commit:
		if ahead, err = l.count(ctx, dir, ref, "--not", b.upstream); err != nil {
			return err
		}
		if ahead > 0 {
			it.What += fmt.Sprintf(", %d not pushed", ahead)
		}
	}
	f.open = append(f.open, it)
	return nil
}

func (l *looker) count(ctx context.Context, dir string, args ...string) (int, error) {
	out, err := l.git(ctx, dir, append([]string{"rev-list", "--count"}, args...)...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// nothingLeft is true when merging ref into base would change nothing: it is in
// there already, squashed for example. The trial merge stays out of the repository.
func (l *looker) nothingLeft(ctx context.Context, dir, base, ref string) bool {
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-l.slots }()
	gitDir, err := gitDirOf(dir)
	if err != nil {
		return false
	}
	env := []string{"GIT_OBJECT_DIRECTORY=" + l.scratch, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(gitDir, "objects")}
	// It fails on a conflict, and then there is something left.
	merged, err := git.Run(ctx, dir, env, nil, "merge-tree", "--write-tree", base, ref)
	if err != nil {
		return false
	}
	tree, err := git.Run(ctx, dir, nil, nil, "rev-parse", "--verify", "-q", base+"^{tree}")
	return err == nil && strings.TrimSpace(merged) == strings.TrimSpace(tree)
}

type mainBranch struct {
	local  string // name of the local branch, if there is one
	remote string // full name of the remote one, if there is one
	last   time.Time
}

func (m mainBranch) ref() string {
	if m.remote != "" {
		return m.remote
	}
	if m.local != "" {
		return "refs/heads/" + m.local
	}
	return ""
}

func (m mainBranch) name() string {
	if m.local != "" {
		return m.local
	}
	return strings.TrimPrefix(m.remote, remotePrefix)
}

const remotePrefix = "refs/remotes/origin/"

func (l *looker) layout(ctx context.Context, dir string) (layout, error) {
	lay := layout{remotes: map[string]string{}}
	out, err := l.git(ctx, dir, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(committerdate:unix)%00%(upstream)%00%(symref)%00%(HEAD)",
		"refs/heads", "refs/remotes")
	if err != nil {
		return lay, err
	}
	tips := map[string]time.Time{}
	origin := ""
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		v := strings.Split(line, "\x00")
		if len(v) != 6 {
			continue
		}
		if v[4] != "" {
			if v[0] == remotePrefix+"HEAD" {
				origin = v[4]
			}
			continue
		}
		tips[v[0]] = unix(v[2])
		name, local := strings.CutPrefix(v[0], "refs/heads/")
		if !local {
			lay.remotes[v[0]] = v[1]
			continue
		}
		upstream := v[3]
		if !strings.HasPrefix(upstream, "refs/remotes/") {
			upstream = "" // it follows a branch of this repository: it is pushed nowhere
		}
		lay.branches = append(lay.branches, branch{name: name, commit: v[1], upstream: upstream, tip: unix(v[2])})
		if v[5] == "*" {
			lay.head = name
		}
	}

	has := func(ref string) bool { _, ok := tips[ref]; return ok }
	m := &lay.main
	for _, ref := range []string{origin, remotePrefix + "main", remotePrefix + "master"} {
		if m.remote == "" && has(ref) {
			m.remote = ref
		}
	}
	candidates := []string{"main", "master", lay.head} // the last one: a single branch with a name of its own
	if m.remote != "" {
		candidates = []string{strings.TrimPrefix(m.remote, remotePrefix)}
	}
	for _, name := range candidates {
		if m.local == "" && name != "" && has("refs/heads/"+name) {
			m.local = name
		}
	}
	m.last = tips["refs/heads/"+m.local]
	if t := tips[m.remote]; t.After(m.last) {
		m.last = t
	}
	return lay, nil
}

// done reports the commits that reached the default branch, here or on the remote
// as of the last fetch.
func (l *looker) done(ctx context.Context, r repository, main mainBranch) ([]Item, error) {
	if main.last.Before(l.since) {
		return nil, nil
	}
	args := []string{"log", "--no-merges", "--since=" + strconv.FormatInt(l.since.Unix(), 10), "--format=%ct%x00%an%x00%s"}
	if main.local != "" {
		args = append(args, "refs/heads/"+main.local)
	}
	if main.remote != "" {
		args = append(args, main.remote)
	}
	out, err := l.git(ctx, r.path, append(args, "--")...)
	if err != nil {
		return nil, err
	}
	people, bots := 0, 0
	var it Item
	for _, line := range strings.Split(out, "\n") {
		v := strings.SplitN(line, "\x00", 3)
		if len(v) != 3 {
			continue
		}
		if isBot(v[1]) {
			bots++
			continue
		}
		if people++; people == 1 {
			it = Item{Kind: KindCommits, Repo: output.Clean(r.name), Branch: output.Clean(main.name()), What: output.Clean(v[2]), When: unix(v[0])}
		}
	}
	if people == 0 {
		return nil, nil // what only bots did is not news
	}
	it.What = Count(people, "commit", "commits") + ": " + it.What
	if bots > 0 {
		it.What += fmt.Sprintf(" (and %d by bots)", bots)
	}
	return []Item{it}, nil
}

type worktree struct {
	path   string
	branch string // empty when detached
}

func (l *looker) worktrees(ctx context.Context, dir, head string) ([]worktree, error) {
	gitDir, err := gitDirOf(dir)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(gitDir, "worktrees")); errors.Is(err, fs.ErrNotExist) {
		return []worktree{{path: dir, branch: head}}, nil
	}
	out, err := l.git(ctx, dir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var list []worktree
	for _, entry := range strings.Split(out, "\x00\x00") {
		var t worktree
		bare := false
		for _, line := range strings.Split(entry, "\x00") {
			key, value, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				t.path = value
			case "branch":
				t.branch = strings.TrimPrefix(value, "refs/heads/")
			case "bare":
				bare = true
			}
		}
		if t.path == "" || bare {
			continue
		}
		if _, err := os.Stat(filepath.Join(t.path, ".git")); errors.Is(err, fs.ErrNotExist) {
			continue // deleted by hand, git still lists it
		}
		list = append(list, t)
	}
	return list, nil
}

type treeState struct {
	changed   int
	conflicts int
	newest    time.Time // last change to a file that is not committed
	operation string
	receipt   *receipt.Receipt
}

var operations = []struct{ file, name string }{
	{"rebase-merge", "rebase"},
	{"rebase-apply", "rebase"},
	{"MERGE_HEAD", "merge"},
	{"CHERRY_PICK_HEAD", "cherry-pick"},
	{"REVERT_HEAD", "revert"},
}

func (l *looker) state(ctx context.Context, t worktree) (s treeState, err error) {
	gitDir, err := gitDirOf(t.path)
	if err != nil {
		return s, err
	}
	out, err := l.git(ctx, t.path, "status", "--porcelain=v2", "-z", "--no-renames", "--untracked-files=normal")
	if err != nil {
		return s, err
	}
	for _, entry := range strings.Split(out, "\x00") {
		fields := map[byte]int{'1': 9, 'u': 11, '?': 2}
		if entry == "" || fields[entry[0]] == 0 {
			continue
		}
		v := strings.SplitN(entry, " ", fields[entry[0]])
		s.changed++
		if entry[0] == 'u' {
			s.conflicts++
		}
		if st, err := os.Lstat(filepath.Join(t.path, v[len(v)-1])); err == nil && st.ModTime().After(s.newest) {
			s.newest = st.ModTime()
		}
	}
	for _, op := range operations {
		if st, err := os.Stat(filepath.Join(gitDir, op.file)); err == nil {
			s.operation = op.name
			if st.ModTime().After(s.newest) {
				s.newest = st.ModTime()
			}
			break
		}
	}
	// Only deletions: the index is the closest thing to a date.
	if s.changed > 0 && s.newest.IsZero() {
		if st, err := os.Stat(filepath.Join(gitDir, "index")); err == nil {
			s.newest = st.ModTime()
		}
	}
	r, err := receipt.Read(filepath.Join(gitDir, "fab"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	s.receipt = r
	return s, nil
}

// gitDirOf follows the .git file of a linked work tree. A bare repository is its
// own git directory.
func gitDirOf(tree string) (string, error) {
	path := filepath.Join(tree, ".git")
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) && isBare(tree) {
		return tree, nil
	}
	if err != nil || st.IsDir() {
		return path, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimRight(string(raw), "\n"), "gitdir: ")
	if !ok {
		return "", fmt.Errorf("%s does not name a git directory", path)
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(tree, dir)
	}
	return dir, nil
}

func isBare(dir string) bool {
	for _, name := range []string{"HEAD", "objects", "refs"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}

func (l *looker) remotes(ctx context.Context, dir string) ([]remote, error) {
	out, err := l.git(ctx, dir, "config", "--list", "-z")
	if err != nil {
		return nil, err
	}
	var list []remote
	for _, entry := range strings.Split(out, "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		if strings.HasPrefix(key, "remote.") && strings.HasSuffix(key, ".url") {
			host, project := splitRemote(value)
			list = append(list, remote{host, project})
		}
	}
	return list, nil
}

// splitRemote takes the host and the project out of a remote URL. Whatever else
// is in there, a token for one, is dropped.
func splitRemote(raw string) (host, project string) {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		host, project = u.Hostname(), u.Path
	} else if before, after, ok := strings.Cut(raw, ":"); ok && !strings.Contains(before, "/") {
		host, project = before[strings.LastIndex(before, "@")+1:], after
	}
	return strings.ToLower(host), strings.TrimSuffix(strings.Trim(project, "/"), ".git")
}

func unix(s string) time.Time {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(n, 0)
}
