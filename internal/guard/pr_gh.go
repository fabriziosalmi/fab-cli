package guard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/git"
	"github.com/fabriziosalmi/fab-cli/internal/proc"
)

// GH is the Forge that asks gh, with the login gh has.
type GH struct{}

func (GH) api(ctx context.Context, args ...string) ([]byte, error) {
	cmd := proc.OwnGroup(exec.CommandContext(ctx, "gh", append([]string{"api"}, args...)...))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("gh is not installed")
		}
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			msg = strings.SplitN(msg, "\n", 2)[0]
			if !strings.HasPrefix(msg, "gh: ") {
				msg = "gh: " + msg
			}
			return nil, errors.New(msg)
		}
		return nil, fmt.Errorf("gh: %w", err)
	}
	return out.Bytes(), nil
}

// pages decodes the output of "gh api --paginate" on a list: one JSON array
// for each page, one after the other.
func pages[T any](raw []byte) ([]T, error) {
	var out []T
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var page []T
		if err := dec.Decode(&page); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("parse the answer of gh: %w", err)
		}
		out = append(out, page...)
	}
}

type ghUser struct {
	Login string `json:"login"`
}

func (g GH) Login(ctx context.Context) (string, error) {
	raw, err := g.api(ctx, "user")
	if err != nil {
		return "", err
	}
	var u ghUser
	if err := json.Unmarshal(raw, &u); err != nil || u.Login == "" {
		return "", errors.New("gh does not say who is logged in")
	}
	return u.Login, nil
}

func (g GH) Orgs(ctx context.Context) ([]string, error) {
	raw, err := g.api(ctx, "--paginate", "user/orgs?per_page=100")
	if err != nil {
		return nil, err
	}
	orgs, err := pages[ghUser](raw)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(orgs))
	for _, o := range orgs {
		out = append(out, o.Login)
	}
	return out, nil
}

func (GH) Remotes(ctx context.Context, dir string) ([]string, error) {
	out, err := git.Run(ctx, dir, nil, nil, "remote", "-v")
	if err != nil {
		return nil, err
	}
	var urls []string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) >= 2 {
			urls = append(urls, f[1])
		}
	}
	return urls, nil
}

func (g GH) Repo(ctx context.Context, fullName string) (Repository, error) {
	raw, err := g.api(ctx, "repos/"+fullName)
	if err != nil {
		return Repository{}, err
	}
	var r struct {
		FullName string `json:"full_name"`
		Fork     bool   `json:"fork"`
		Parent   *struct {
			FullName string `json:"full_name"`
		} `json:"parent"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return Repository{}, fmt.Errorf("parse the answer of gh: %w", err)
	}
	out := Repository{FullName: r.FullName, Fork: r.Fork}
	if r.Parent != nil {
		out.Parent = r.Parent.FullName
	}
	return out, nil
}

func (g GH) SearchPRs(ctx context.Context, query string) (int, []FoundPR, error) {
	raw, err := g.api(ctx, "-X", "GET", "search/issues", "-f", "q="+query, "-f", "per_page=100")
	if err != nil {
		return 0, nil, err
	}
	var res struct {
		Total int `json:"total_count"`
		Items []struct {
			URL     string    `json:"html_url"`
			RepoURL string    `json:"repository_url"`
			Created time.Time `json:"created_at"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, nil, fmt.Errorf("parse the answer of gh: %w", err)
	}
	out := make([]FoundPR, 0, len(res.Items))
	for _, it := range res.Items {
		_, repo, _ := strings.Cut(it.RepoURL, "/repos/")
		out = append(out, FoundPR{URL: it.URL, Repo: repo, Created: it.Created})
	}
	return res.Total, out, nil
}

func (g GH) Issue(ctx context.Context, fullName string, number int) (Issue, error) {
	raw, err := g.api(ctx, fmt.Sprintf("repos/%s/issues/%d", fullName, number))
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 301") { // GitHub answers so for an issue moved to another repository
			return Issue{}, fmt.Errorf("it was moved to another repository (%v)", err)
		}
		return Issue{}, err
	}
	var r struct {
		State       string          `json:"state"`
		Created     time.Time       `json:"created_at"`
		User        ghUser          `json:"user"`
		Association string          `json:"author_association"`
		PullRequest json.RawMessage `json:"pull_request"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return Issue{}, fmt.Errorf("parse the answer of gh: %w", err)
	}
	return Issue{IsPR: len(r.PullRequest) > 0 && string(r.PullRequest) != "null", State: r.State,
		Created: r.Created, Author: r.User.Login, Association: r.Association}, nil
}

func (g GH) Comments(ctx context.Context, fullName string, number int) ([]Comment, error) {
	raw, err := g.api(ctx, "--paginate", fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100", fullName, number))
	if err != nil {
		return nil, err
	}
	list, err := pages[struct {
		User        ghUser `json:"user"`
		Association string `json:"author_association"`
	}](raw)
	if err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(list))
	for _, c := range list {
		out = append(out, Comment{Author: c.User.Login, Association: c.Association})
	}
	return out, nil
}

// FileLedger keeps one JSON line for each pull request that fab let through.
type FileLedger struct{ Path string }

// DefaultLedgerPath is $XDG_STATE_HOME/fab/pr-guard.jsonl, or
// ~/.local/state/fab/pr-guard.jsonl.
func DefaultLedgerPath() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "fab", "pr-guard.jsonl"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "fab", "pr-guard.jsonl"), nil
}

func (l FileLedger) Since(t time.Time) ([]LedgerEntry, error) {
	f, err := os.Open(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []LedgerEntry
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e LedgerEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return nil, fmt.Errorf("%s line %d: %v", l.Path, n, err)
		}
		if !e.Time.Before(t) {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

func (l FileLedger) Add(e LedgerEntry) error {
	if err := os.MkdirAll(filepath.Dir(l.Path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(raw, '\n'))
	return errors.Join(werr, f.Close())
}
