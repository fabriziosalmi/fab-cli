package answer

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/datapack"
	"github.com/fabriziosalmi/fab-cli/internal/recipes"
)

// DatapackHit is a data pack with rows on a query, and the command that shows them.
type DatapackHit struct {
	Namespace string `json:"namespace"`
	Matches   int    `json:"matches"`
	Command   string `json:"command"`
}

// FullReport is what fab find says: every source, the data packs included.
type FullReport struct {
	Report
	Datapacks []DatapackHit `json:"datapacks,omitempty"`
}

// Found reports whether a source has something on the query.
func (r *FullReport) Found() bool {
	return r.Answered || len(r.Datapacks) > 0 || len(r.Repos) > 0
}

// FindAll queries every source and the data packs.
func FindAll(src Sources, query string, limit int) FullReport {
	rep := FullReport{Report: Find(src, query, limit)}
	store, err := datapack.Load(src.ConfigDir, filepath.Join(src.KnowledgeDir, "datapacks"))
	if err != nil {
		rep.Problems = append(rep.Problems, "datapacks: "+err.Error())
		return rep
	}
	tokens := strings.Fields(query)
	for _, ns := range store.Namespaces() {
		if res := store.Packs[ns].Query(datapack.QueryOptions{Tokens: tokens}, time.Now().UTC()); res.Total > 0 {
			command := []string{"fab", ns}
			for _, tok := range tokens {
				command = append(command, recipes.ShellQuote(tok))
			}
			rep.Datapacks = append(rep.Datapacks, DatapackHit{Namespace: ns, Matches: res.Total, Command: strings.Join(command, " ")})
		}
	}
	return rep
}
