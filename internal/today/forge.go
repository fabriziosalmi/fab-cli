package today

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/proc"
)

type pullRequest struct {
	host, project string
	number        int
	title         string
	author        string
	url           string
	updated       time.Time
	mine          bool
	bot           bool
	draft         bool
	conflicts     bool
}

// pullRequests asks every forge that the repositories use, through its own CLI
// and the login it already has. What nobody was asked about is in notAsked: it is
// no failure, and it is not "no pull requests" either.
func pullRequests(ctx context.Context, hosts map[string][]string) (prs []pullRequest, notAsked, problems []string) {
	for _, host := range slices.Sorted(maps.Keys(hosts)) {
		var ask func(context.Context, string) ([]pullRequest, string, error)
		switch {
		case host == "github.com":
			ask = gitHub
		case strings.Contains(host, "gitlab"):
			ask = gitLab
		default:
			notAsked = append(notAsked, fmt.Sprintf("%s: fab asks GitHub and GitLab only", output.Clean(host)))
			continue
		}
		got, owner, err := ask(ctx, host)
		if err != nil {
			problems = append(problems, "pull requests on "+host+" not read: "+output.Clean(err.Error()))
		}
		prs = append(prs, got...)
		if owner == "" {
			continue
		}
		others := 0
		for _, project := range hosts[host] {
			if who, _, _ := strings.Cut(project, "/"); !strings.EqualFold(who, owner) {
				others++
			}
		}
		if others > 0 {
			notAsked = append(notAsked, fmt.Sprintf("%s: %s of other owners", host, count(others, "repository", "repositories")))
		}
	}
	return prs, notAsked, problems
}

// gitHubLimit is the most that the search of GitHub returns.
const gitHubLimit = 1000

// gitHub returns the open pull requests on the repositories of the owner, and who
// that is: the others are not asked about.
func gitHub(ctx context.Context, host string) ([]pullRequest, string, error) {
	out, err := forgeCLI(ctx, "gh", "api", "user")
	if err != nil {
		return nil, "", err
	}
	var me struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(out, &me); err != nil || me.Login == "" {
		return nil, "", errors.New("gh does not say who is logged in")
	}
	out, err = forgeCLI(ctx, "gh", "search", "prs", "--owner", me.Login, "--state", "open", "--archived=false",
		"--limit", fmt.Sprint(gitHubLimit), "--json", "repository,number,title,author,isDraft,updatedAt,url")
	if err != nil {
		return nil, "", err
	}
	var found []struct {
		Repository struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"repository"`
		Number int    `json:"number"`
		Title  string `json:"title"`
		Author struct {
			Login string `json:"login"`
			IsBot bool   `json:"is_bot"`
		} `json:"author"`
		IsDraft   bool      `json:"isDraft"`
		UpdatedAt time.Time `json:"updatedAt"`
		URL       string    `json:"url"`
	}
	if err := json.Unmarshal(out, &found); err != nil {
		return nil, "", fmt.Errorf("parse the answer of gh: %w", err)
	}
	prs := make([]pullRequest, 0, len(found))
	for _, p := range found {
		prs = append(prs, pullRequest{
			host: host, project: p.Repository.NameWithOwner, number: p.Number, title: p.Title, author: p.Author.Login,
			url: p.URL, updated: p.UpdatedAt, draft: p.IsDraft,
			mine: p.Author.Login == me.Login, bot: p.Author.IsBot || isBot(p.Author.Login),
		})
	}
	if len(found) >= gitHubLimit {
		return prs, me.Login, fmt.Errorf("more than %d are open, the rest is missing", gitHubLimit)
	}
	return prs, me.Login, nil
}

// gitLab returns the owner of what it asked about only where it did not ask about
// everything that the login can see.
func gitLab(ctx context.Context, host string) ([]pullRequest, string, error) {
	out, err := forgeCLI(ctx, "glab", "api", "--hostname", host, "user")
	if err != nil {
		return nil, "", err
	}
	var me struct {
		Username string `json:"username"`
	}
	if err := json.Unmarshal(out, &me); err != nil || me.Username == "" {
		return nil, "", errors.New("glab does not say who is logged in")
	}
	// On gitlab.com "all" is everybody's: there, only those of the owner.
	scope, owner := "all", ""
	if host == "gitlab.com" {
		scope, owner = "created_by_me", me.Username
	}
	out, err = forgeCLI(ctx, "glab", "api", "--hostname", host, "--paginate", "merge_requests?state=opened&per_page=100&scope="+scope)
	if err != nil {
		return nil, "", err
	}
	type mergeRequest struct {
		IID        int `json:"iid"`
		References struct {
			Full string `json:"full"`
		} `json:"references"`
		Title  string `json:"title"`
		Author struct {
			Username string `json:"username"`
		} `json:"author"`
		Draft        bool      `json:"draft"`
		HasConflicts bool      `json:"has_conflicts"`
		UpdatedAt    time.Time `json:"updated_at"`
		WebURL       string    `json:"web_url"`
	}
	var prs []pullRequest
	// With --paginate the answer is one array after the other.
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var page []mergeRequest
		if err := dec.Decode(&page); errors.Is(err, io.EOF) {
			return prs, owner, nil
		} else if err != nil {
			return prs, owner, fmt.Errorf("parse the answer of glab: %w", err)
		}
		for _, m := range page {
			project, _, _ := strings.Cut(m.References.Full, "!")
			prs = append(prs, pullRequest{
				host: host, project: project, number: m.IID, title: m.Title, author: m.Author.Username, url: m.WebURL,
				updated: m.UpdatedAt, draft: m.Draft, conflicts: m.HasConflicts,
				mine: m.Author.Username == me.Username, bot: isBot(m.Author.Username),
			})
		}
	}
}

func forgeCLI(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := proc.OwnGroup(exec.CommandContext(ctx, name, args...))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("%s is not installed", name)
		}
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return nil, fmt.Errorf("%s: %s", name, strings.SplitN(msg, "\n", 2)[0])
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return out.Bytes(), nil
}

// isBot goes by the name: "dependabot[bot]" on GitHub, "project_12_bot_..." for
// the access tokens of GitLab.
func isBot(author string) bool {
	return strings.HasSuffix(author, "[bot]") || strings.HasPrefix(author, "app/") ||
		((strings.HasPrefix(author, "project_") || strings.HasPrefix(author, "group_")) && strings.Contains(author, "_bot"))
}
