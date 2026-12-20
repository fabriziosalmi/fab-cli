package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The rules of a pull request to somebody else's repository, approved by Fab
// on 2026-12-19. docs/PR_GUARD.md explains them; keep the two in step.
const (
	MaxNewPRs       = 3                  // R1: new pull requests to other people's repositories...
	NewPRsWindow    = 7 * 24 * time.Hour // ...in this window
	MaxOpenPRsFirst = 1                  // R2: open pull requests in a repository with none merged yet
	IssueMinAge     = 7 * 24 * time.Hour // R3: an issue this old, or answered by a maintainer
	ledgerLag       = time.Hour          // R2: how long a pull request may take to appear in the search
	maxBodyFile     = 1 << 20
	maxIssueRefs    = 10
)

// HookInput is what Claude Code writes on the stdin of a PreToolUse hook.
type HookInput struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	Cwd string `json:"cwd"`
}

// ParseHookInput reads the JSON of a PreToolUse hook.
func ParseHookInput(raw []byte) (HookInput, error) {
	var in HookInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, fmt.Errorf("cannot read the hook input: %w", err)
	}
	return in, nil
}

var suspect = regexp.MustCompile(`\bgh\b[\s\S]*(\bcreate\b|/pulls\b|createPullRequest)`)

// MayOpenPR tells whether a text that could not be read might open a pull
// request. Such a text is stopped; anything else is let through.
func MayOpenPR(text string) bool { return suspect.MatchString(text) }

// PRCall is one gh command that opens, or may open, a pull request.
type PRCall struct {
	Dir      string // where it runs, "" when the command changes it to a place not known here
	Repo     string // --repo or GH_REPO, as given: [HOST/]OWNER/REPO
	Body     string
	BodyFile string // --body-file, resolved against Dir when it is relative
	HasBody  bool   // --body was given
	// Unjudgeable lists why fab cannot judge the call: a flag it does not
	// know, a target it cannot read. Such a call is stopped.
	Unjudgeable []string
	// BodyUnread lists why fab cannot read the body. The rules need the body
	// only on somebody else's repository, so such a call is stopped only there.
	BodyUnread []string
}

// Unreadable tells whether fab cannot read some part of the call.
func (c PRCall) Unreadable() bool { return len(c.Unjudgeable)+len(c.BodyUnread) > 0 }

// FindPRCalls returns the gh commands of a command line that open a pull
// request. A command line that cannot be read is an error only when it may
// open one.
func FindPRCalls(command, cwd, home string, env map[string]string) ([]PRCall, error) {
	if !strings.Contains(command, "gh") {
		return nil, nil
	}
	f := finder{home: home}
	calls, err := f.find(command, cwd, env, 0)
	if err != nil {
		if MayOpenPR(command) {
			return nil, err
		}
		return nil, nil
	}
	return calls, nil
}

type finder struct{ home string }

// wrappers run the command that follows them.
var wrappers = map[string]bool{"command": true, "exec": true, "nohup": true, "time": true, "builtin": true,
	"{": true, "!": true, "if": true, "then": true, "else": true, "elif": true, "do": true, "while": true, "until": true}

func (f finder) find(command, dir string, env map[string]string, depth int) ([]PRCall, error) {
	if depth > 4 {
		return nil, errUnreadable
	}
	cmds, err := parseShell(command)
	if err != nil {
		return nil, err
	}
	var steps []step
	if err := unroll(cmds, nil, false, &steps); err != nil {
		return nil, err
	}
	var out []PRCall
	for _, st := range steps {
		c := st.cmd
		found := len(out)
		words := c.words
		vars := map[string]string{}
		for k, v := range env {
			vars[k] = v
		}
		dynamicRepo := false
		for len(words) > 0 {
			w := words[0]
			name, value, isAssign := strings.Cut(w.text, "=")
			switch {
			case isAssign && isName(name) && !strings.HasPrefix(w.text, "="):
				vars[name] = value
				if name == "GH_REPO" && w.dynamic {
					dynamicRepo = true
				}
			case w.text == "env" || wrappers[w.text]:
			case strings.HasPrefix(w.text, "-") && len(words) > 1 && (words[1].text == "gh" || filepath.Base(words[1].text) == "gh"):
				// an option of a wrapper, as in "env -u X gh"
			default:
				goto program
			}
			words = words[1:]
		}
	program:
		if len(words) == 0 {
			continue
		}
		name := words[0]
		args := words[1:]
		switch {
		case name.text == "cd" || name.text == "pushd":
			dir = f.cd(dir, args)
		case (name.text == "sh" || name.text == "bash" || name.text == "zsh" || name.text == "dash") && len(args) >= 2 && strings.HasPrefix(args[0].text, "-") && strings.Contains(args[0].text, "c"):
			if args[1].dynamic {
				if MayOpenPR(args[1].text) || strings.Contains(args[1].text, "gh") {
					return nil, errUnreadable
				}
				continue
			}
			inner, err := f.find(args[1].text, dir, vars, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, inner...)
		case name.text == "eval":
			texts := make([]string, len(args))
			for i, a := range args {
				if a.dynamic {
					return nil, errUnreadable
				}
				texts[i] = a.text
			}
			inner, err := f.find(strings.Join(texts, " "), dir, vars, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, inner...)
		case filepath.Base(name.text) == "gh":
			if call, ok := ghCall(args, dir, vars, dynamicRepo); ok {
				out = append(out, call)
			}
		}
		if st.looped {
			for i := found; i < len(out); i++ {
				out[i].Unjudgeable = append(out[i].Unjudgeable,
					"it runs in a loop whose turns fab cannot count: write the loop as for NAME in WORDS..., or open the pull request outside it")
			}
		}
	}
	return out, nil
}

// A step is a command as it runs: the loops whose words are written are
// unrolled, their variable put in each turn; looped marks a command inside a
// loop whose turns are not known.
type step struct {
	cmd    simpleCmd
	looped bool
}

// maxSteps bounds an unrolled command line.
const maxSteps = 256

var loopKeywords = map[string]bool{"for": true, "while": true, "until": true, "select": true}

// leading are the reserved words that may come before a loop in a command.
var leading = map[string]bool{"{": true, "!": true, "then": true, "else": true, "elif": true, "do": true}

func plain(w word) bool { return !w.dynamic && !w.quoted }

// loopStart returns the keyword that opens a loop in c, and the words after it.
func loopStart(c simpleCmd) (string, []word) {
	words := c.words
	for len(words) > 0 && plain(words[0]) && leading[words[0].text] {
		words = words[1:]
	}
	if len(words) > 0 && plain(words[0]) && loopKeywords[words[0].text] {
		return words[0].text, words[1:]
	}
	return "", nil
}

func isDone(c simpleCmd) bool {
	return len(c.words) > 0 && plain(c.words[0]) && c.words[0].text == "done"
}

// forList reads "NAME in WORD..." when every word is one known value: no
// expansion, no space, no pattern.
func forList(rest []word) (string, []string, bool) {
	if len(rest) < 3 || !plain(rest[0]) || !isName(rest[0].text) || !plain(rest[1]) || rest[1].text != "in" {
		return "", nil, false
	}
	var values []string
	for _, w := range rest[2:] {
		if w.dynamic || w.text == "" || strings.ContainsAny(w.text, " \t\n*?[{~") {
			return "", nil, false
		}
		values = append(values, w.text)
	}
	return rest[0].text, values, true
}

// clobbers tells whether a command of body may change the variable name: an
// assignment, or the bare name as a word (read, unset, export, another for).
func clobbers(body []simpleCmd, name string) bool {
	for _, c := range body {
		for _, w := range c.words {
			if w.text == name || strings.HasPrefix(w.text, name+"=") || strings.HasPrefix(w.text, name+"+=") {
				return true
			}
		}
	}
	return false
}

func unroll(cmds []simpleCmd, bind map[string]string, looped bool, out *[]step) error {
	for i := 0; i < len(cmds); i++ {
		kw, rest := loopStart(cmds[i])
		if kw == "" {
			if len(*out) >= maxSteps {
				return errUnreadable
			}
			*out = append(*out, step{cmd: bound(cmds[i], bind), looped: looped})
			continue
		}
		j, depth := i+1, 1
		for ; j < len(cmds); j++ {
			if k, _ := loopStart(cmds[j]); k != "" {
				depth++
			} else if isDone(cmds[j]) {
				depth--
				if depth == 0 {
					break
				}
			}
		}
		end := j
		if end > len(cmds) {
			end = len(cmds)
		}
		body := cmds[i+1 : end]
		name, values, ok := "", []string(nil), false
		if kw == "for" {
			name, values, ok = forList(rest)
		}
		if ok && !clobbers(body, name) {
			for _, v := range values {
				b := map[string]string{name: v}
				for k, x := range bind {
					if k != name {
						b[k] = x
					}
				}
				if err := unroll(body, b, looped, out); err != nil {
					return err
				}
			}
		} else {
			if kw != "for" { // the condition of while and until runs at every turn
				*out = append(*out, step{cmd: bound(cmds[i], bind), looped: true})
			}
			if err := unroll(body, bind, true, out); err != nil {
				return err
			}
		}
		i = j
	}
	return nil
}

// bound puts the values of bind in the words of c whose only expansions are
// those variables.
func bound(c simpleCmd, bind map[string]string) simpleCmd {
	if len(bind) == 0 {
		return c
	}
	words := make([]word, len(c.words))
	for i, w := range c.words {
		words[i] = w
		if !w.dynamic || w.opaque || len(w.refs) == 0 {
			continue
		}
		known := true
		for _, r := range w.refs {
			_, ok := bind[r.name]
			known = known && ok
		}
		if !known {
			continue
		}
		var b strings.Builder
		last := 0
		for _, r := range w.refs {
			b.WriteString(w.text[last:r.at])
			b.WriteString(bind[r.name])
			last = r.at
		}
		b.WriteString(w.text[last:])
		words[i] = word{text: b.String(), quoted: w.quoted}
	}
	return simpleCmd{words: words, heredocs: c.heredocs}
}

func (f finder) cd(dir string, args []word) string {
	for len(args) > 0 && strings.HasPrefix(args[0].text, "-") && args[0].text != "-" {
		args = args[1:]
	}
	switch {
	case len(args) == 0:
		return f.home
	case args[0].dynamic || args[0].text == "-" || dir == "":
		return ""
	}
	target := args[0].text
	if strings.HasPrefix(target, "~/") || target == "~" {
		target = filepath.Join(f.home, strings.TrimPrefix(target, "~"))
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(dir, target)
	}
	return filepath.Clean(target)
}

func isName(s string) bool {
	if s == "" || isDigit(s[0]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isNameByte(s[i]) {
			return false
		}
	}
	return true
}

// The flags of gh pr create (gh 2.105). A flag not listed here is not judged.
var (
	createValueFlags = map[string]string{"a": "assignee", "B": "base", "b": "body", "F": "body-file",
		"H": "head", "l": "label", "m": "milestone", "p": "project", "r": "reviewer", "T": "template",
		"t": "title", "R": "repo"}
	createLongValue = map[string]bool{"attach": true, "recover": true}
	createBoolFlags = map[string]string{"d": "draft", "e": "editor", "f": "fill", "w": "web"}
	createLongBool  = map[string]bool{"dry-run": true, "fill-first": true, "fill-verbose": true,
		"no-maintainer-edit": true, "help": true}
)

// ghCall reads the arguments of gh. It returns ok for "gh pr create" and for a
// "gh api" call that opens a pull request.
func ghCall(args []word, dir string, vars map[string]string, dynamicRepo bool) (PRCall, bool) {
	// The positional words, with -R taken away: gh accepts "gh pr -R o/r create".
	var pos []string
	for i := 0; i < len(args); i++ {
		t := args[i].text
		if t == "-R" || t == "--repo" {
			i++
			continue
		}
		if strings.HasPrefix(t, "-") {
			continue
		}
		pos = append(pos, t)
		if len(pos) == 2 {
			break
		}
	}
	if len(pos) >= 1 && pos[0] == "api" {
		if apiOpensPR(args) {
			return PRCall{Dir: dir, Unjudgeable: []string{"gh api may open a pull request here (a POST to /pulls, a createPullRequest mutation, or a path or field fab cannot read): write the path out, or use gh pr create"}}, true
		}
		return PRCall{}, false
	}
	if len(pos) < 2 || pos[0] != "pr" || pos[1] != "create" {
		return PRCall{}, false
	}
	call := PRCall{Dir: dir, Repo: vars["GH_REPO"]}
	if dynamicRepo {
		call.Unjudgeable = append(call.Unjudgeable, "GH_REPO comes from an expansion: write the repository")
	}
	stop := func(format string, a ...any) { call.Unjudgeable = append(call.Unjudgeable, fmt.Sprintf(format, a...)) }
	unread := func(format string, a ...any) { call.BodyUnread = append(call.BodyUnread, fmt.Sprintf(format, a...)) }
	seen := 0 // "pr" and "create"
	set := map[string]word{}
	bools := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := a.text
		switch {
		case t == "--":
			i = len(args)
		case strings.HasPrefix(t, "--"):
			name, value, hasValue := strings.Cut(t[2:], "=")
			isValue := createLongValue[name]
			for _, long := range createValueFlags {
				isValue = isValue || long == name
			}
			isBool := createLongBool[name]
			for _, long := range createBoolFlags {
				isBool = isBool || long == name
			}
			switch {
			case isValue && hasValue:
				set[name] = word{text: value, dynamic: a.dynamic}
			case isValue:
				if i+1 >= len(args) {
					stop("--%s has no value", name)
					continue
				}
				i++
				set[name] = args[i]
			case isBool:
				bools[name] = !hasValue || value == "true"
			default:
				stop("gh pr create has no flag --%s that fab knows", name)
			}
		case strings.HasPrefix(t, "-") && len(t) > 1:
			for j := 1; j < len(t); j++ {
				short := string(t[j])
				if long, ok := createValueFlags[short]; ok {
					if j+1 < len(t) {
						set[long] = word{text: strings.TrimPrefix(t[j+1:], "="), dynamic: a.dynamic}
					} else if i+1 < len(args) {
						i++
						set[long] = args[i]
					} else {
						stop("-%s has no value", short)
					}
					break
				}
				if long, ok := createBoolFlags[short]; ok {
					bools[long] = true
					continue
				}
				stop("gh pr create has no flag -%s that fab knows", short)
				break
			}
		default:
			if seen < 2 && (t == "pr" || t == "create") {
				seen++
				continue
			}
			stop("gh pr create takes no argument %q", t)
		}
	}
	if bools["help"] {
		return PRCall{}, false
	}
	for _, name := range []string{"web", "editor", "fill", "fill-first", "fill-verbose"} {
		if bools[name] {
			unread("--%s writes a body that fab cannot read: pass --body or --body-file", name)
		}
	}
	for _, name := range []string{"template", "recover"} {
		if _, ok := set[name]; ok {
			unread("--%s gives a body that fab cannot read: pass --body or --body-file", name)
		}
	}
	if r, ok := set["repo"]; ok {
		if r.dynamic {
			stop("--repo comes from an expansion: write the repository")
		}
		call.Repo = r.text
	}
	body, hasBody := set["body"]
	file, hasFile := set["body-file"]
	switch {
	case hasBody && hasFile:
		stop("both --body and --body-file: pass one")
	case hasBody && body.dynamic:
		unread("the body comes from an expansion that fab cannot read: pass a plain --body, \"$(cat <<'EOF' ... EOF)\" or --body-file")
	case hasBody:
		call.Body, call.HasBody = body.text, true
	case hasFile && (file.dynamic || file.text == "-"):
		unread("the body file is not a path that fab can read: write the body to a file and pass its path")
	case hasFile:
		path := file.text
		if !filepath.IsAbs(path) {
			if dir == "" {
				unread("--body-file %s is relative to a directory fab does not know: pass an absolute path", path)
				break
			}
			path = filepath.Join(dir, path)
		}
		call.BodyFile = path
	default:
		unread("no --body or --body-file: fab cannot read the body")
	}
	return call, true
}

// apiOpensPR tells whether "gh api" args create a pull request: a POST to
// .../pulls, or a GraphQL mutation createPullRequest. gh sends a POST when
// fields are given and no method is. A path or a GraphQL query that fab cannot
// read counts as one that does.
func apiOpensPR(args []word) bool {
	valueFlags := map[string]bool{"-X": true, "--method": true, "-f": true, "--raw-field": true, "-F": true,
		"--field": true, "-H": true, "--header": true, "--input": true, "-q": true, "--jq": true, "-t": true,
		"--template": true, "--hostname": true, "--cache": true, "-p": true, "--preview": true}
	fieldFlags := map[string]bool{"-f": true, "--raw-field": true, "-F": true, "--field": true, "--input": true}
	method, fields, unknownField := "", false, false
	path, pathKnown, seenAPI := "", true, false
	for _, a := range args {
		if strings.Contains(a.text, "createPullRequest") {
			return true
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		t := a.text
		flag, value, hasValue := t, "", false
		if strings.HasPrefix(t, "--") {
			flag, value, hasValue = strings.Cut(t, "=")
		} else if strings.HasPrefix(t, "-") && len(t) > 2 {
			flag, value, hasValue = t[:2], strings.TrimPrefix(t[2:], "="), true
		}
		if valueFlags[flag] {
			v := word{text: value, dynamic: a.dynamic}
			if !hasValue {
				if i+1 >= len(args) {
					break
				}
				i++
				v = args[i]
			}
			if flag == "-X" || flag == "--method" {
				method = strings.ToUpper(v.text)
			}
			if fieldFlags[flag] {
				fields = true
				if v.dynamic || strings.Contains(v.text, "=@") || flag == "--input" {
					unknownField = true
				}
			}
			continue
		}
		if strings.HasPrefix(t, "-") {
			continue
		}
		if !seenAPI && t == "api" {
			seenAPI = true
			continue
		}
		if path == "" {
			path, pathKnown = t, !a.dynamic
		}
	}
	if method == "" && fields {
		method = "POST"
	}
	if method != "POST" {
		return false
	}
	if !pathKnown {
		return true
	}
	if strings.Trim(path, "/") == "graphql" {
		return unknownField
	}
	p := strings.TrimRight(strings.SplitN(path, "?", 2)[0], "/")
	return strings.HasSuffix(p, "/pulls")
}

// Forge is what the rules need to know from GitHub. GH asks gh.
type Forge interface {
	Login(ctx context.Context) (string, error)
	Orgs(ctx context.Context) ([]string, error)
	Remotes(ctx context.Context, dir string) ([]string, error)
	Repo(ctx context.Context, fullName string) (Repository, error)
	SearchPRs(ctx context.Context, query string) (int, []FoundPR, error)
	Issue(ctx context.Context, fullName string, number int) (Issue, error)
	Comments(ctx context.Context, fullName string, number int) ([]Comment, error)
}

type Repository struct {
	FullName string
	Fork     bool
	Parent   string // full name of the parent, for a fork
}

type FoundPR struct {
	URL     string
	Repo    string // owner/name
	Created time.Time
}

type Issue struct {
	IsPR        bool
	State       string
	Created     time.Time
	Author      string
	Association string
}

type Comment struct {
	Author      string
	Association string
}

// Ledger keeps the pull requests that fab let through, for the time the search
// of GitHub has not seen them yet.
type Ledger interface {
	Since(t time.Time) ([]LedgerEntry, error)
	Add(e LedgerEntry) error
}

type LedgerEntry struct {
	Time time.Time `json:"time"`
	Repo string    `json:"repo"`
}

// Verdict is the judgement of one call.
type Verdict struct {
	Repo     string   `json:"repo,omitempty"`
	Own      bool     `json:"own"`
	Problems []string `json:"problems,omitempty"`
}

// Judge applies the rules to one call. A problem in asking GitHub is a problem
// of the call: what fab cannot verify does not pass.
func Judge(ctx context.Context, call PRCall, forge Forge, ledger Ledger, now time.Time) Verdict {
	if len(call.Unjudgeable) > 0 {
		return Verdict{Problems: call.Unjudgeable}
	}
	fail := func(format string, a ...any) Verdict {
		return Verdict{Problems: []string{fmt.Sprintf(format, a...)}}
	}
	me, err := forge.Login(ctx)
	if err != nil {
		return fail("cannot tell who is logged in to gh: %v", err)
	}
	orgs, err := forge.Orgs(ctx)
	if err != nil {
		return fail("cannot read the organizations of %s: %v", me, err)
	}
	own := map[string]bool{strings.ToLower(me): true}
	for _, o := range orgs {
		own[strings.ToLower(o)] = true
	}
	isOwn := func(fullName string) bool { return own[strings.ToLower(ownerOf(fullName))] }

	repo, why := target(ctx, call, forge, isOwn)
	if why != "" {
		return fail("%s", why)
	}
	if isOwn(repo) {
		return Verdict{Repo: repo, Own: true}
	}
	if len(call.BodyUnread) > 0 {
		return Verdict{Repo: repo, Problems: call.BodyUnread}
	}
	v := Verdict{Repo: repo}
	body := call.Body
	if call.BodyFile != "" {
		raw, err := readBodyFile(call.BodyFile)
		if err != nil {
			v.Problems = append(v.Problems, err.Error())
			return v
		}
		body = raw
	}
	v.Problems = append(v.Problems, ruleRate(ctx, forge, ledger, me, own, now)...)
	v.Problems = append(v.Problems, ruleFirstRepo(ctx, forge, ledger, me, repo, now)...)
	v.Problems = append(v.Problems, ruleIssue(ctx, forge, me, repo, body, now)...)
	v.Problems = append(v.Problems, ruleDisclosure(body)...)
	return v
}

func ownerOf(fullName string) string {
	owner, _, _ := strings.Cut(fullName, "/")
	return owner
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// target is the repository that the pull request goes to.
func target(ctx context.Context, call PRCall, forge Forge, isOwn func(string) bool) (string, string) {
	if call.Repo != "" {
		r := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(call.Repo, "https://"), "http://"), ".git")
		if parts := strings.Split(r, "/"); len(parts) == 3 {
			if !strings.EqualFold(parts[0], "github.com") {
				return "", fmt.Sprintf("--repo %s is not on github.com, which is the only forge fab judges", call.Repo)
			}
			r = parts[1] + "/" + parts[2]
		}
		if !repoName.MatchString(r) {
			return "", fmt.Sprintf("--repo %q is not OWNER/REPO", call.Repo)
		}
		return r, ""
	}
	if call.Dir == "" {
		return "", "the command runs in a directory fab does not know: pass --repo OWNER/REPO"
	}
	urls, err := forge.Remotes(ctx, call.Dir)
	if err != nil {
		return "", fmt.Sprintf("cannot read the remotes of %s (%v): pass --repo OWNER/REPO", call.Dir, err)
	}
	var repos []string
	for _, u := range urls {
		if r := githubRepoOf(u); r != "" && !contains(repos, r) {
			repos = append(repos, r)
		}
	}
	if len(repos) == 0 {
		return "", fmt.Sprintf("%s has no GitHub remote: pass --repo OWNER/REPO", call.Dir)
	}
	for _, r := range repos {
		if !isOwn(r) {
			return "", fmt.Sprintf("%s has a remote of somebody else (%s), and gh may open the pull request there: pass --repo OWNER/REPO", call.Dir, r)
		}
	}
	for _, r := range repos {
		info, err := forge.Repo(ctx, r)
		if err != nil {
			return "", fmt.Sprintf("cannot read %s (%v): pass --repo OWNER/REPO", r, err)
		}
		if info.Fork && info.Parent != "" && !isOwn(info.Parent) {
			return "", fmt.Sprintf("%s is a fork of %s, and gh may open the pull request there: pass --repo OWNER/REPO", r, info.Parent)
		}
	}
	return repos[0], ""
}

var githubURL = regexp.MustCompile(`^(?:https?://(?:[^@/]+@)?github\.com/|ssh://git@github\.com/|git@github\.com:)([A-Za-z0-9-]+/[A-Za-z0-9._-]+?)(?:\.git)?/?$`)

func githubRepoOf(url string) string {
	if m := githubURL.FindStringSubmatch(strings.TrimSpace(url)); m != nil {
		return m[1]
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

func readBodyFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("cannot read the body file %s: it must exist before the command runs (%v)", path, err)
	}
	if info.Size() > maxBodyFile {
		return "", fmt.Errorf("the body file %s is larger than %d bytes", path, maxBodyFile)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read the body file %s: %v", path, err)
	}
	return string(raw), nil
}

// R1: at most MaxNewPRs new pull requests to other people's repositories in
// NewPRsWindow. The search may not show the newest ones yet: the ledger of
// what fab let through counts too, and the larger of the two counts wins.
func ruleRate(ctx context.Context, forge Forge, ledger Ledger, me string, own map[string]bool, now time.Time) []string {
	since := now.Add(-NewPRsWindow)
	q := fmt.Sprintf("is:pr author:%s created:>=%s", me, since.UTC().Format(time.RFC3339))
	for _, o := range sortedKeys(own) {
		q += " -user:" + o
	}
	_, found, err := forge.SearchPRs(ctx, q)
	if err != nil {
		return []string{fmt.Sprintf("R1 cannot count the recent pull requests: %v", err)}
	}
	var times []time.Time
	for _, pr := range found {
		if !own[strings.ToLower(ownerOf(pr.Repo))] && !pr.Created.Before(since) {
			times = append(times, pr.Created)
		}
	}
	entries, err := ledger.Since(since)
	if err != nil {
		return []string{fmt.Sprintf("R1 cannot read the ledger of fab guard: %v", err)}
	}
	if len(entries) > len(times) {
		times = times[:0]
		for _, e := range entries {
			times = append(times, e.Time)
		}
	}
	if len(times) < MaxNewPRs {
		return nil
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	// One more may go when all but MaxNewPRs-1 have left the window.
	free := times[len(times)-MaxNewPRs].Add(NewPRsWindow)
	return []string{fmt.Sprintf("R1 at most %d new pull requests to other people's repositories in %d days: there are %d already. The next one may go after %s",
		MaxNewPRs, int(NewPRsWindow.Hours()/24), len(times), free.Local().Format("2006-01-02 15:04"))}
}

// R2: in a repository where none of the pull requests is merged yet, at most
// MaxOpenPRsFirst open at a time.
func ruleFirstRepo(ctx context.Context, forge Forge, ledger Ledger, me, repo string, now time.Time) []string {
	merged, _, err := forge.SearchPRs(ctx, fmt.Sprintf("is:pr author:%s repo:%s is:merged", me, repo))
	if err != nil {
		return []string{fmt.Sprintf("R2 cannot count the merged pull requests in %s: %v", repo, err)}
	}
	if merged > 0 {
		return nil
	}
	open, found, err := forge.SearchPRs(ctx, fmt.Sprintf("is:pr author:%s repo:%s is:open", me, repo))
	if err != nil {
		return []string{fmt.Sprintf("R2 cannot count the open pull requests in %s: %v", repo, err)}
	}
	entries, err := ledger.Since(now.Add(-ledgerLag))
	if err != nil {
		return []string{fmt.Sprintf("R2 cannot read the ledger of fab guard: %v", err)}
	}
	recent := 0
	for _, e := range entries {
		if strings.EqualFold(e.Repo, repo) {
			recent++
		}
	}
	if recent > open {
		open = recent
	}
	if open < MaxOpenPRsFirst {
		return nil
	}
	var urls []string
	for _, pr := range found {
		urls = append(urls, pr.URL)
	}
	msg := fmt.Sprintf("R2 %s has no merged pull request of %s and %d open already: wait until it is merged or closed", repo, me, open)
	if len(urls) > 0 {
		msg += " (" + strings.Join(urls, ", ") + ")"
	}
	return []string{msg}
}

var maintainers = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true}

var (
	refShort = regexp.MustCompile(`(?:^|[^\w/&])#(\d+)\b`)
	refLong  = regexp.MustCompile(`\b([A-Za-z0-9-]+/[A-Za-z0-9._-]+)#(\d+)\b`)
)

// issueURLs returns, for each link in body to an issue on github.com, its
// OWNER/REPO and number. A link starts after a space or a bracket or quote, so
// a github.com address inside another address (a redirect, a query) is not one;
// the host must be github.com itself, with no user and no port.
func issueURLs(body string) [][2]string {
	var out [][2]string
	words := strings.FieldsFunc(body, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("<>()[]{}\"'`", r)
	})
	for _, w := range words {
		w = strings.TrimRight(w, ".,;:!?*_")
		lw := strings.ToLower(w)
		if !strings.HasPrefix(lw, "https://") && !strings.HasPrefix(lw, "http://") {
			continue
		}
		u, err := url.Parse(w)
		if err != nil || u.User != nil || !strings.EqualFold(u.Host, "github.com") {
			continue
		}
		parts := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
		if len(parts) != 5 || parts[0] != "" || parts[3] != "issues" || parts[4] == "" || strings.Trim(parts[4], "0123456789") != "" || !repoName.MatchString(parts[1]+"/"+parts[2]) {
			continue
		}
		out = append(out, [2]string{parts[1] + "/" + parts[2], parts[4]})
	}
	return out
}

// IssueRefs returns the numbers of the issues of repo that body mentions.
func IssueRefs(body, repo string) []int {
	var out []int
	add := func(s string) {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return
		}
		for _, x := range out {
			if x == n {
				return
			}
		}
		out = append(out, n)
	}
	for _, m := range issueURLs(body) {
		if strings.EqualFold(m[0], repo) {
			add(m[1])
		}
	}
	for _, m := range refLong.FindAllStringSubmatch(body, -1) {
		if strings.EqualFold(m[1], repo) {
			add(m[2])
		}
	}
	for _, m := range refShort.FindAllStringSubmatch(body, -1) {
		add(m[1])
	}
	return out
}

// R3: the body names an open issue of the repository that is IssueMinAge old,
// or that a maintainer opened or answered. One such issue is enough.
func ruleIssue(ctx context.Context, forge Forge, me, repo, body string, now time.Time) []string {
	refs := IssueRefs(body, repo)
	if len(refs) == 0 {
		return []string{fmt.Sprintf("R3 the body names no issue of %s (#N, %s#N or its URL): open one and wait %d days or for a maintainer to answer",
			repo, repo, int(IssueMinAge.Hours()/24))}
	}
	if len(refs) > maxIssueRefs {
		refs = refs[:maxIssueRefs]
	}
	var why []string
	for _, n := range refs {
		issue, err := forge.Issue(ctx, repo, n)
		if err != nil {
			why = append(why, fmt.Sprintf("#%d cannot be read: %v", n, err))
			continue
		}
		switch {
		case issue.IsPR:
			why = append(why, fmt.Sprintf("#%d is a pull request", n))
			continue
		case !strings.EqualFold(issue.State, "open"):
			why = append(why, fmt.Sprintf("#%d is %s", n, strings.ToLower(issue.State)))
			continue
		case now.Sub(issue.Created) >= IssueMinAge:
			return nil
		case maintainers[issue.Association] && !strings.EqualFold(issue.Author, me):
			return nil
		}
		comments, err := forge.Comments(ctx, repo, n)
		if err != nil {
			why = append(why, fmt.Sprintf("#%d: cannot read the comments: %v", n, err))
			continue
		}
		for _, c := range comments {
			if maintainers[c.Association] && !strings.EqualFold(c.Author, me) {
				return nil
			}
		}
		age := now.Sub(issue.Created)
		why = append(why, fmt.Sprintf("#%d is %s old and no maintainer answered it", n, roundAge(age)))
	}
	return []string{fmt.Sprintf("R3 no issue of %s named in the body is open and either %d days old or answered by a maintainer: %s",
		repo, int(IssueMinAge.Hours()/24), strings.Join(why, "; "))}
}

func roundAge(d time.Duration) string {
	if d < 48*time.Hour {
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

var (
	disclosureLine = regexp.MustCompile(`(?i)^\s*(?:[*_>-]\s*)*\**AI disclosure\**\s*:`)
	disclosureText = regexp.MustCompile(`(?i)AI disclosure\**\s*:\**\s*\S`)
	claudeFooter   = regexp.MustCompile(`(?i)generated\s+(?:with|by)\s+\[?\s*claude\s*code`)
)

// R4: one line "AI disclosure: ...", and no "Generated with Claude Code".
func ruleDisclosure(body string) []string {
	var out []string
	lines, empty := 0, 0
	for _, line := range strings.Split(body, "\n") {
		if disclosureLine.MatchString(line) {
			lines++
			if !disclosureText.MatchString(line) {
				empty++
			}
		}
	}
	switch {
	case lines == 0:
		out = append(out, "R4 the body has no line 'AI disclosure: ...' saying how AI was used")
	case lines > 1:
		out = append(out, fmt.Sprintf("R4 the body has %d lines 'AI disclosure:': keep one", lines))
	case empty > 0:
		out = append(out, "R4 the line 'AI disclosure:' says nothing: write how AI was used, on the same line")
	}
	if claudeFooter.MatchString(body) {
		out = append(out, "R4 the body carries the footer 'Generated with Claude Code': remove it")
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
