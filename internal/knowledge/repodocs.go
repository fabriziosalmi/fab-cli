package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

var ValidTokenBudgets = []int{128, 256, 512, 1024, 2048, 4096, 8192}

type RepoDoc struct {
	Repo             string `json:"repo"`
	Tokens           int    `json:"tokens"`
	AvailableBudgets []int  `json:"available_budgets"`
	Content          string `json:"content"`
}

func DefaultRepoDocsDir() string {
	return filepath.Join(DefaultDir(), "repodocs")
}

func IsValidTokenBudget(tokens int) bool {
	for _, b := range ValidTokenBudgets {
		if b == tokens {
			return true
		}
	}
	return false
}

// SyncRepoDocsFromLocal copies <repo>/<repo>-<budget>.md files from a local
// repodocs checkout into targetDir using *os.Root confinement and SHA256 diffing.
func SyncRepoDocsFromLocal(sourceDir, targetDir string) (*SyncReport, error) {
	srcRoot, err := os.OpenRoot(sourceDir)
	if err != nil {
		return nil, fmt.Errorf("open repodocs source %s: %w", sourceDir, err)
	}
	defer srcRoot.Close()

	// A checkout of the public repository has the documents in docs/.
	files, err := repoDocsIn(srcRoot, "docs")
	if err == nil && len(files) == 0 || errors.Is(err, fs.ErrNotExist) {
		files, err = repoDocsIn(srcRoot, ".")
	}
	if err != nil {
		return nil, fmt.Errorf("read repodocs source %s: %w", sourceDir, err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no repo markdown docs found in %s", sourceDir)
	}

	return writeRepoDocsFiles("local:"+sourceDir, targetDir, files)
}

// repoDocsIn reads the <repository>/*.md of a directory of root.
func repoDocsIn(root *os.Root, dir string) (map[string][]byte, error) {
	repos, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	for _, repo := range repos {
		if !repo.IsDir() || strings.HasPrefix(repo.Name(), ".") {
			continue
		}
		docs, err := fs.ReadDir(root.FS(), path.Join(dir, repo.Name()))
		if err != nil {
			return nil, err
		}
		for _, doc := range docs {
			if doc.IsDir() || !strings.HasSuffix(doc.Name(), ".md") {
				continue
			}
			rel := path.Join(repo.Name(), doc.Name())
			if files[rel], err = root.ReadFile(path.Join(dir, rel)); err != nil {
				return nil, err
			}
		}
	}
	return files, nil
}

func writeRepoDocsFiles(source, targetDir string, files map[string][]byte) (*SyncReport, error) {
	prev, err := LoadManifest(targetDir)
	if err != nil {
		return nil, err
	}

	rep := &SyncReport{
		Source:     source,
		TargetDir:  targetDir,
		TotalFiles: len(files),
	}
	next := &Manifest{
		Schema:   ManifestSchema,
		SyncedAt: time.Now().UTC().Format(time.RFC3339),
		Source:   source,
		Files:    make(map[string]string, len(files)),
	}

	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, rel := range keys {
		data := files[rel]
		sum := sha256.Sum256(data)
		hexSum := hex.EncodeToString(sum[:])
		next.Files[rel] = hexSum

		prevSum, existed := prev.Files[rel]
		dst := filepath.Join(targetDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return nil, err
		}
		if !existed || prevSum != hexSum {
			tmp := dst + ".tmp"
			if err := os.WriteFile(tmp, data, 0o600); err != nil {
				return nil, err
			}
			if err := os.Rename(tmp, dst); err != nil {
				_ = os.Remove(tmp)
				return nil, err
			}
		}

		switch {
		case !existed:
			rep.Added = append(rep.Added, rel)
		case prevSum != hexSum:
			rep.Updated = append(rep.Updated, rel)
		default:
			rep.Unchanged = append(rep.Unchanged, rel)
		}
	}

	manifestBytes, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return nil, err
	}
	manifestBytes = append(manifestBytes, '\n')
	tmpM := filepath.Join(targetDir, ".manifest.json.tmp")
	if err := os.WriteFile(tmpM, manifestBytes, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpM, filepath.Join(targetDir, "manifest.json")); err != nil {
		_ = os.Remove(tmpM)
		return nil, err
	}
	return rep, nil
}

// ListRepoDocs returns all synced repository names in deterministic sorted order.
func ListRepoDocs(repoDocsDir string) ([]string, error) {
	root, err := os.OpenRoot(repoDocsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notSynced(fmt.Sprintf("offline repodocs not found at %s (clone https://github.com/fabriziosalmi/repodocs and run 'fab airlock --repodocs <dir>')", repoDocsDir))
		}
		return nil, err
	}
	defer root.Close()

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var repos []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			repos = append(repos, e.Name())
		}
	}
	sort.Strings(repos)
	return repos, nil
}

// LoadRepoDoc reads the requested token-budget markdown doc for repoName offline.
func LoadRepoDoc(repoDocsDir, repoName string, tokens int) (*RepoDoc, error) {
	if tokens == 0 {
		tokens = 1024
	}
	if !IsValidTokenBudget(tokens) {
		return nil, fmt.Errorf("invalid token budget %d (valid: 128, 256, 512, 1024, 2048, 4096, 8192)", tokens)
	}

	root, err := os.OpenRoot(repoDocsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notSynced(fmt.Sprintf("offline repodocs not found at %s (clone https://github.com/fabriziosalmi/repodocs and run 'fab airlock --repodocs <dir>')", repoDocsDir))
		}
		return nil, err
	}
	defer root.Close()

	canonical, err := resolveRepoDirName(root.FS(), repoName)
	if err != nil {
		return nil, err
	}

	avail := availableBudgets(root.FS(), canonical)
	rel := filepath.ToSlash(filepath.Join(canonical, fmt.Sprintf("%s-%d.md", canonical, tokens)))
	raw, err := root.ReadFile(rel)
	if err != nil {
		return nil, fmt.Errorf("repo %q does not have a %d-token doc (available: %v)", canonical, tokens, avail)
	}
	manifest, err := LoadManifest(repoDocsDir)
	if err != nil {
		return nil, fmt.Errorf("read repodocs manifest: %w", err)
	}
	if err := CheckDigest(manifest.Files, rel, raw); err != nil {
		return nil, err
	}

	return &RepoDoc{
		Repo:             canonical,
		Tokens:           tokens,
		AvailableBudgets: avail,
		Content:          output.CleanText(string(raw)),
	}, nil
}

// LoadRepoSummaries reads the shortest doc of every synced repository.
func LoadRepoSummaries(repoDocsDir string) ([]RepoDoc, error) {
	repos, err := ListRepoDocs(repoDocsDir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(repoDocsDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	manifest, err := LoadManifest(repoDocsDir)
	if err != nil {
		return nil, fmt.Errorf("read repodocs manifest: %w", err)
	}
	docs := make([]RepoDoc, 0, len(repos))
	for _, r := range repos {
		avail := availableBudgets(root.FS(), r)
		if len(avail) == 0 {
			continue
		}
		rel := fmt.Sprintf("%s/%s-%d.md", r, r, avail[0])
		raw, err := root.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		if err := CheckDigest(manifest.Files, rel, raw); err != nil {
			return nil, err
		}
		docs = append(docs, RepoDoc{Repo: r, Tokens: avail[0], AvailableBudgets: avail, Content: output.CleanText(string(raw))})
	}
	return docs, nil
}

func resolveRepoDirName(fsys fs.FS, query string) (string, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return "", errors.New("repo name is required")
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return "", err
	}
	low := strings.ToLower(q)
	for _, e := range entries {
		if e.IsDir() && e.Name() == q {
			return e.Name(), nil
		}
	}
	for _, e := range entries {
		if e.IsDir() && strings.ToLower(e.Name()) == low {
			return e.Name(), nil
		}
	}
	return "", fmt.Errorf("repo %q not found in offline repodocs (run 'fab repo --list')", q)
}

func availableBudgets(fsys fs.FS, repoName string) []int {
	entries, err := fs.ReadDir(fsys, repoName)
	if err != nil {
		return nil
	}
	prefix := repoName + "-"
	var budgets []int
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".md") {
			numStr := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ".md")
			if n, err := strconv.Atoi(numStr); err == nil {
				budgets = append(budgets, n)
			}
		}
	}
	sort.Ints(budgets)
	return budgets
}
