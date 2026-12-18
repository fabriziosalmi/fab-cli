// Package answer asks every offline source the same question: the knowledge
// bases, the recipes, the registered tools and the repository docs. The CLI and
// the MCP server share it, so both give the same answer.
package answer

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/search"
)

// confident is the share of a query a recipe has to be about to be proposed as
// the command for it.
const confident = knowledge.MinCoverage

// aboutIt is what a recipe needs when the query has none of its values. At half
// of the query the other half is the point: "togli lo sfondo da una foto" is not
// about the metadata of a photo.
const aboutIt = 0.6

// Sources says where the offline data lives.
type Sources struct {
	Registry     *registry.Registry
	ConfigDir    string
	KnowledgeDir string
	BinDir       string
}

// Report holds what each source has on a query, best first.
type Report struct {
	Query       string                       `json:"query"`
	Answered    bool                         `json:"answered"`
	Tools       []string                     `json:"tools,omitempty"`
	Recipes     []recipes.SearchMatch        `json:"recipes,omitempty"`
	Repos       []string                     `json:"repos,omitempty"`
	FAQMatches  []knowledge.Match            `json:"faq_matches,omitempty"`
	Definitions []knowledge.SmallWorldsMatch `json:"definitions,omitempty"`
	// NotSynced lists the knowledge bases that are not on this machine.
	NotSynced []string `json:"not_synced,omitempty"`
	// Problems lists the sources that exist but could not be used. An empty
	// result with a problem is not a "no match".
	Problems []string `json:"problems,omitempty"`
}

// Recipe returns the command that answers the query, if there is one.
func (r *Report) Recipe() *recipes.SearchMatch {
	if len(r.Recipes) == 0 || r.Recipes[0].Aside {
		return nil
	}
	need := aboutIt
	if len(r.Recipes[0].Params) > 0 {
		need = confident
	}
	if r.Recipes[0].Coverage < need {
		return nil
	}
	return &r.Recipes[0]
}

// CommandFits reports whether the recipe can answer alone, without an article
// that does. A question about a meaning is not for a command, and an article
// that covers more of the question is the better lead even when it is unsure.
func (r *Report) CommandFits() bool {
	m := r.Recipe()
	return m != nil && !r.AsksMeaning() && (len(m.Params) > 0 || r.leads(m.Coverage))
}

// AsksMeaning reports whether the question is about what something is, not
// about the state of a machine.
func (r *Report) AsksMeaning() bool { return knowledge.AsksMeaning(r.Query) }

func (r *Report) leads(coverage float64) bool {
	return !r.AsksMeaning() && (len(r.FAQMatches) == 0 || coverage >= r.FAQMatches[0].Coverage)
}

// FAQ returns the entry that answers the query, if there is one.
func (r *Report) FAQ() *knowledge.Match {
	if len(r.FAQMatches) > 0 && r.FAQMatches[0].Confident {
		return &r.FAQMatches[0]
	}
	return nil
}

// Definition returns the concept that answers the query, if there is one. The
// concepts are general knowledge, so sharing the root of a word is not enough
// ("testamento" is not the Turing test): the name has to contain a word of the
// query as it is written.
func (r *Report) Definition() *knowledge.SmallWorldsMatch {
	if len(r.Definitions) == 0 || r.Definitions[0].Coverage < 0.75 {
		return nil
	}
	name := search.Words(r.Definitions[0].Concept)
	for _, w := range search.Words(r.Query) {
		if len(w) > 3 && slices.Contains(name, w) || r.Definitions[0].Named == 1 {
			return &r.Definitions[0]
		}
	}
	return nil
}

// Empty reports whether no source has anything close to the query.
func (r *Report) Empty() bool {
	return len(r.Tools)+len(r.Recipes)+len(r.Repos)+len(r.FAQMatches)+len(r.Definitions) == 0
}

// Find queries every source and returns up to limit results from each one.
func Find(src Sources, query string, limit int) Report {
	if limit <= 0 {
		limit = 3
	}
	rep := Report{Query: query}
	note := func(source string, err error) {
		if errors.Is(err, fs.ErrNotExist) {
			rep.NotSynced = append(rep.NotSynced, source)
		} else {
			rep.Problems = append(rep.Problems, source+": "+err.Error())
		}
	}

	tools := 0.0 // how much of the query the best tool is about, when it can be the answer
	if src.Registry != nil {
		docs := make([][]search.Field, len(src.Registry.Tools))
		for i, t := range src.Registry.Tools {
			docs[i] = []search.Field{
				{Text: t.Name, Weight: 3, Title: true, Name: true},
				{Text: strings.Join(t.Aliases, " ") + " " + t.Description, Weight: 1.5, Title: true},
			}
		}
		for _, h := range search.New(docs, nil).Search(query, limit) {
			// "certificate problem" does not ask for certmate, and who asks what
			// something is gets a tool only when it is the tool they ask about.
			if h.Coverage >= confident && (h.Named == 1 || !rep.AsksMeaning() && (h.Matched > 1 || !search.ReportsTrouble(query))) {
				// Two words of a description are a hint, not an answer: "from yaml to
				// json" is not for a tool that exports yaml and json.
				if h.Named == 1 || h.Matched > 2 {
					tools = max(tools, h.Coverage)
				}
				rep.Tools = append(rep.Tools, src.Registry.Tools[h.Doc].Name)
			}
		}
	}

	if store, err := recipes.Load(src.ConfigDir, filepath.Join(src.KnowledgeDir, "recipes")); err != nil {
		note("recipes", err)
	} else {
		rep.Recipes = store.Search(query, "", false, runtime.GOOS, src.BinDir, limit)
	}

	if docs, err := knowledge.LoadRepoSummaries(filepath.Join(src.KnowledgeDir, "repodocs")); err != nil {
		note("repodocs", err)
	} else {
		fields := make([][]search.Field, len(docs))
		for i, d := range docs {
			fields[i] = []search.Field{
				{Text: d.Repo, Weight: 4, Title: true, Name: true},
				{Text: d.Content, Weight: 1},
			}
		}
		for _, h := range search.New(fields, nil).Search(query, limit) {
			if h.Matched > 0 {
				rep.Repos = append(rep.Repos, docs[h.Doc].Repo)
			}
		}
	}

	if store, err := knowledge.LoadStore(src.KnowledgeDir); err != nil {
		note("fabgpt-faq", err)
	} else {
		rep.FAQMatches = store.Search(query, false, limit)
	}

	if store, err := knowledge.LoadSmallWorlds(filepath.Join(src.KnowledgeDir, "small-worlds")); err != nil {
		note("small-worlds", err)
	} else {
		rep.Definitions = store.Search(query, "", limit)
	}

	rep.Answered = rep.FAQ() != nil || rep.Definition() != nil || rep.CommandFits() || tools > 0 && rep.leads(tools)
	return rep
}

// DefaultSources returns the sources of the current user.
func DefaultSources(reg *registry.Registry, configDir string) Sources {
	if configDir == "" {
		configDir = registry.DefaultConfigDir()
	}
	return Sources{Registry: reg, ConfigDir: configDir, KnowledgeDir: knowledge.DefaultDir(), BinDir: installer.DefaultBinDir()}
}

// CommandFor writes the fab command that runs a recipe, with the values found
// in the query and a <placeholder> for each one that is still missing.
func CommandFor(m recipes.SearchMatch, r recipes.Recipe) (cmd string, complete bool) {
	parts := []string{"fab", "cmd", m.ID}
	if m.Network == "required" {
		parts = []string{"fab", "--online", "cmd", m.ID}
	}
	values, complete := valuesFor(m, r)
	parts = append(append(parts, values...), "--exec")
	if m.Risk == "mut" {
		parts = append(parts, "--yes")
	}
	return strings.Join(parts, " "), complete
}

// CopyCommandFor writes the fab command that copies the command of a recipe to
// the clipboard. It runs nothing, so it needs neither the network nor --yes.
func CopyCommandFor(m recipes.SearchMatch, r recipes.Recipe) string {
	values, _ := valuesFor(m, r)
	return strings.Join(append(append([]string{"fab", "cmd", m.ID}, values...), "--copy"), " ")
}

// valuesFor writes the values of a recipe as key=value, with a <placeholder> for
// each required one that the query did not give.
func valuesFor(m recipes.SearchMatch, r recipes.Recipe) (values []string, complete bool) {
	complete = true
	for _, name := range recipes.ParamNames(r) {
		v, ok := m.Params[name]
		switch {
		case ok:
			values = append(values, name+"="+recipes.ShellQuote(v))
		case r.Params[name].Required:
			values = append(values, name+"=<"+name+">")
			complete = false
		}
	}
	return values, complete
}

// SyncHint tells how to get the knowledge bases that are missing.
func SyncHint(rep Report) string {
	if len(rep.NotSynced) == 0 {
		return ""
	}
	hint := "not on this machine: " + strings.Join(rep.NotSynced, ", ")
	if _, err := os.Stat(knowledge.DefaultDir()); err != nil {
		return hint + " (get the main one with 'fab --online airlock')"
	}
	return hint + " (see 'fab airlock --help')"
}
