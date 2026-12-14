package recipes

import (
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/names"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/search"
)

//go:embed core.json
var coreFS embed.FS

const SchemaVersion = "fab-recipes-v1"

type Pack struct {
	Schema  string   `json:"schema"`
	Pack    string   `json:"pack"`
	Version string   `json:"version"`
	Recipes []Recipe `json:"recipes"`
}

type ParamSpec struct {
	Type        string   `json:"type"`
	Required    bool     `json:"required,omitempty"`
	Default     string   `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Values      []string `json:"values,omitempty"`
	Min         *int     `json:"min,omitempty"`
	Max         *int     `json:"max,omitempty"`
	// Ext lists the file types a path takes: with it "video.mp4" in a question is
	// the value, without it only a word that starts with / ./ or ../ is.
	Ext []string `json:"ext,omitempty"`
	// Units are the words that say a number in a question is for this parameter:
	// "800 pixel", "800px", "crf 23". An empty one lets "to 800" be it too.
	Units []string `json:"units,omitempty"`
	// Remote lets a path name a place on another machine, "host:path". Elsewhere
	// such a prefix is an instruction to the tool: ImageMagick reads "jpg:x" as a
	// format and a name, and then x is the file that it writes.
	Remote bool `json:"remote,omitempty"`
}

type Variant struct {
	OS       []string   `json:"os"`
	Requires []string   `json:"requires"`
	Stages   [][]string `json:"stages"`
	Stdin    *string    `json:"stdin,omitempty"`
	// Creates is the file the command writes ("{out}", or "{out}-*.png" for many).
	// fab does not run the command when it is already there: most tools overwrite
	// without a word.
	Creates string `json:"creates,omitempty"`
}

// Agent is a tool that has no command line, only an MCP server: fab cannot run
// it, it says which one it is and what to ask.
type Agent struct {
	Server string `json:"server"`
	Tool   string `json:"tool,omitempty"`
	Say    string `json:"say"`
}

type Edge struct {
	ID   string            `json:"id"`
	When string            `json:"when,omitempty"`
	Pass map[string]string `json:"pass,omitempty"`
}

type Recipe struct {
	ID       string               `json:"id"`
	Domain   string               `json:"domain"`
	Title    string               `json:"title"`
	Ask      []string             `json:"ask,omitempty"` // how people ask for it, in any language
	Aliases  []string             `json:"aliases,omitempty"`
	Tags     []string             `json:"tags,omitempty"`
	Exit1    string               `json:"exit_1,omitempty"` // what exit 1 means, when the command says nothing
	Risk     string               `json:"risk"`             // ro, mut
	Network  string               `json:"network"`          // offline, optional, required
	Params   map[string]ParamSpec `json:"params,omitempty"`
	Variants []Variant            `json:"variants,omitempty"`
	Agent    *Agent               `json:"agent,omitempty"` // instead of variants
	Next     []Edge               `json:"next,omitempty"`
	Source   string               `json:"source,omitempty"` // core, airlock:<pack>, local
}

type Store struct {
	Recipes map[string]Recipe
	Order   []string

	once  sync.Once
	index *search.Index
	exts  map[string]bool // the file types the recipes work on
}

type BoundEdge struct {
	ID      string            `json:"id"`
	When    string            `json:"when,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
	Command string            `json:"command,omitempty"`
}

type ResolvedRecipe struct {
	Recipe          Recipe            `json:"recipe"`
	Params          map[string]string `json:"params"`
	Stages          [][]string        `json:"stages"`
	Stdin           *string           `json:"stdin,omitempty"`
	Creates         string            `json:"creates,omitempty"`
	RenderedCommand string            `json:"rendered_command"`
	Ready           bool              `json:"ready"`
	MissingBinaries []string          `json:"missing_binaries,omitempty"`
	Next            []BoundEdge       `json:"next,omitempty"`

	createsGlob string // Creates with the values taken literally
}

type SearchMatch struct {
	ID              string   `json:"id"`
	Domain          string   `json:"domain"`
	Title           string   `json:"title"`
	Risk            string   `json:"risk"`
	Network         string   `json:"network"`
	Source          string   `json:"source"`
	Ready           bool     `json:"ready"`
	MissingBinaries []string `json:"missing_binaries,omitempty"`
	Score           int      `json:"score"`
	// Coverage is how much of the query the recipe is about (0 to 1).
	Coverage float64 `json:"coverage"`
	// Params are the values of its parameters that the query already contains.
	Params map[string]string `json:"params,omitempty"`
	// Unused are the numbers of the query that the command does not have: "50%"
	// in "riduci foto.jpg del 50%", when the recipe takes pixels.
	Unused []string `json:"unused,omitempty"`
	// Aside is true when the recipe shares the subject of the query but not what
	// the person is after: it only looks and they want a change (or the other way
	// round), they only say that something does not work, or they name something
	// that the command has nothing to do with.
	Aside bool   `json:"aside,omitempty"`
	Agent *Agent `json:"agent,omitempty"`
}

type GraphNode struct {
	ID       string            `json:"id"`
	Title    string            `json:"title,omitempty"`
	When     string            `json:"when,omitempty"`
	Params   map[string]string `json:"params,omitempty"`
	Cycle    bool              `json:"cycle,omitempty"`
	Children []GraphNode       `json:"children,omitempty"`
}

var (
	placeholderRe = regexp.MustCompile(`\{([a-zA-Z0-9_]+)\}`)
	hostRe        = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?$`)
	ifaceRe       = regexp.MustCompile(`^[a-zA-Z0-9._:][a-zA-Z0-9._:-]{0,31}$`)
	serviceRe     = regexp.MustCompile(`^[a-zA-Z0-9@._:][a-zA-Z0-9@._:-]{0,127}$`)
)

// DefaultAirlockDir returns ~/.local/share/fab/knowledge/recipes.
func DefaultAirlockDir() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "fab", "knowledge", "recipes")
}

// Load merges the 3 recipe layers: embedded core -> Airlock packs -> local config overrides.
func Load(configDir, airlockDir string) (*Store, error) {
	st := &Store{Recipes: make(map[string]Recipe)}

	coreBytes, err := coreFS.ReadFile("core.json")
	if err != nil {
		return nil, fmt.Errorf("read embedded core recipes: %w", err)
	}
	if err := st.mergePackBytes(coreBytes, SourceCore); err != nil {
		return nil, fmt.Errorf("load core recipes: %w", err)
	}

	if airlockDir != "" {
		if err := st.mergeAirlockDir(airlockDir); err != nil {
			return nil, err
		}
	}

	if configDir != "" {
		if err := st.mergeLocalOverride(configDir); err != nil {
			return nil, err
		}
	}

	st.rebuildOrder()
	return st, nil
}

func (s *Store) mergeAirlockDir(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "manifest.json" {
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil
	}
	// Packs are commands that fab can execute: without a recorded digest they do not load.
	var manifest airlockManifest
	mb, err := root.ReadFile("manifest.json")
	if err != nil {
		return fmt.Errorf("read airlock recipe manifest (sync again with 'fab airlock --recipes <dir>'): %w", err)
	}
	if err := json.Unmarshal(mb, &manifest); err != nil {
		return fmt.Errorf("parse airlock recipe manifest: %w", err)
	}
	for _, name := range files {
		data, err := root.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read airlock recipe pack %s: %w", name, err)
		}
		if err := knowledge.CheckDigest(manifest.Files, name, data); err != nil {
			return fmt.Errorf("airlock recipe pack: %w", err)
		}
		if err := s.mergePackBytes(data, "airlock:"+strings.TrimSuffix(name, ".json")); err != nil {
			return fmt.Errorf("load airlock recipe pack %s: %w", name, err)
		}
	}
	return nil
}

func (s *Store) mergeLocalOverride(configDir string) error {
	root, err := os.OpenRoot(configDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()

	data, err := root.ReadFile("recipes.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return s.mergePackBytes(data, SourceLocal)
}

func (s *Store) mergePackBytes(data []byte, source string) error {
	pack, err := ParseAndValidatePack(data)
	if err != nil {
		return err
	}
	for _, r := range pack.Recipes {
		// Who writes a pack does not decide what a command of fab runs. The user does, in recipes.json.
		if source != SourceLocal && s.Recipes[r.ID].Source == SourceCore {
			continue
		}
		r.Source = source
		s.Recipes[r.ID] = r
	}
	return nil
}

func (s *Store) rebuildOrder() {
	s.Order = make([]string, 0, len(s.Recipes))
	for id := range s.Recipes {
		s.Order = append(s.Order, id)
	}
	sort.Strings(s.Order)
}

// ParseAndValidatePack strictly validates a fab-recipes-v1 pack file (fail-closed).
func ParseAndValidatePack(data []byte) (*Pack, error) {
	var p Pack
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("parse recipes json: %w", err)
	}
	output.CleanAll(&p)
	if p.Schema != SchemaVersion {
		return nil, fmt.Errorf("unsupported recipe pack schema %q (expected %q)", p.Schema, SchemaVersion)
	}
	seen := make(map[string]bool, len(p.Recipes))
	for _, r := range p.Recipes {
		if err := validateRecipe(r); err != nil {
			return nil, err
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("duplicate recipe id %q in pack %q", r.ID, p.Pack)
		}
		seen[r.ID] = true
	}
	return &p, nil
}

// extractPlaceholders returns all recipe parameter names referenced as {name},
// ignoring curl format tokens (%{...}) and Go template braces ({{...}}).
func extractPlaceholders(s string) []string {
	var out []string
	locs := placeholderRe.FindAllStringSubmatchIndex(s, -1)
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if start > 0 && (s[start-1] == '%' || s[start-1] == '{') {
			continue
		}
		if end < len(s) && s[end] == '}' {
			continue
		}
		out = append(out, s[loc[2]:loc[3]])
	}
	return out
}

func validateRecipe(r Recipe) error {
	if strings.TrimSpace(r.ID) == "" {
		return errors.New("recipe id cannot be empty")
	}
	for _, n := range append([]string{r.ID, r.Domain}, r.Aliases...) {
		if err := names.Check("name in recipe "+strconv.Quote(r.ID), n); err != nil {
			return err
		}
	}
	for _, e := range r.Next {
		if err := names.Check("next recipe of "+strconv.Quote(r.ID), e.ID); err != nil {
			return err
		}
		for k := range e.Pass {
			if err := names.Check("parameter that "+r.ID+" passes on", k); err != nil {
				return err
			}
		}
	}
	for name, spec := range r.Params {
		if err := names.Check("parameter of "+r.ID, name); err != nil {
			return err
		}
		if spec.Remote && spec.Type != "path" {
			return fmt.Errorf("recipe %q: only a path can be remote, %q is a %s", r.ID, name, spec.Type)
		}
	}
	if r.Risk != "ro" && r.Risk != "mut" {
		return fmt.Errorf("recipe %q: invalid risk %q (expected ro|mut)", r.ID, r.Risk)
	}
	if r.Network != "offline" && r.Network != "optional" && r.Network != "required" {
		return fmt.Errorf("recipe %q: invalid network %q", r.ID, r.Network)
	}
	if a := r.Agent; a != nil {
		if strings.TrimSpace(a.Server) == "" || strings.TrimSpace(a.Say) == "" {
			return fmt.Errorf("recipe %q: an agent recipe needs a server and what to say", r.ID)
		}
		if len(r.Variants) > 0 || len(r.Params) > 0 {
			return fmt.Errorf("recipe %q: an agent recipe has no variants and no params", r.ID)
		}
		return nil
	}
	if len(r.Variants) == 0 {
		return fmt.Errorf("recipe %q: at least one variant required", r.ID)
	}
	for _, v := range r.Variants {
		if len(v.Stages) == 0 {
			return fmt.Errorf("recipe %q: variant must declare at least one stage", r.ID)
		}
		for _, name := range extractPlaceholders(v.Creates) {
			if _, ok := r.Params[name]; !ok {
				return fmt.Errorf("recipe %q: undeclared parameter placeholder {%s} in creates", r.ID, name)
			}
		}
		for _, stage := range v.Stages {
			if len(stage) == 0 {
				return fmt.Errorf("recipe %q: empty stage argv", r.ID)
			}
			for _, arg := range stage {
				for _, name := range extractPlaceholders(arg) {
					if _, ok := r.Params[name]; !ok {
						return fmt.Errorf("recipe %q: undeclared parameter placeholder {%s}", r.ID, name)
					}
				}
			}
		}
	}
	return nil
}

// ValidateParamValue enforces strict type validation on a recipe parameter value.
func ValidateParamValue(name string, spec ParamSpec, val string) error {
	if strings.ContainsRune(val, '\x00') {
		return fmt.Errorf("param %q contains NUL byte", name)
	}
	switch spec.Type {
	case "host":
		if _, err := netip.ParseAddr(val); err == nil {
			return nil
		}
		if !hostRe.MatchString(val) {
			return fmt.Errorf("param %q: invalid host %q", name, val)
		}
	case "url":
		u, err := url.Parse(val)
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("param %q: invalid URL %q (http or https)", name, val)
		}
	case "port":
		n, err := strconv.Atoi(val)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("param %q: invalid port %q (must be 1..65535)", name, val)
		}
	case "cidr":
		if _, err := netip.ParsePrefix(val); err != nil {
			return fmt.Errorf("param %q: invalid CIDR %q", name, val)
		}
	case "pid":
		n, err := strconv.Atoi(val)
		if err != nil || n < 1 || n > 4194304 {
			return fmt.Errorf("param %q: invalid PID %q", name, val)
		}
	case "iface":
		if !ifaceRe.MatchString(val) {
			return fmt.Errorf("param %q: invalid interface %q", name, val)
		}
	case "service":
		if !serviceRe.MatchString(val) {
			return fmt.Errorf("param %q: invalid service %q", name, val)
		}
	case "path":
		if val == "" {
			return fmt.Errorf("param %q: path cannot be empty", name)
		}
		for _, ch := range val {
			if ch < 0x20 {
				return fmt.Errorf("param %q: path contains control character", name)
			}
		}
		if first, _, _ := strings.Cut(val, "/"); !spec.Remote && strings.Contains(first, ":") {
			return fmt.Errorf("param %q: %q can be read as something other than a file: write ./%s", name, val, val)
		}
	case "pattern":
		if val == "" || len(val) > 256 {
			return fmt.Errorf("param %q: pattern must be 1..256 chars", name)
		}
	case "int":
		n, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("param %q: invalid integer %q", name, val)
		}
		if spec.Min != nil && n < *spec.Min {
			return fmt.Errorf("param %q: %d below minimum %d", name, n, *spec.Min)
		}
		if spec.Max != nil && n > *spec.Max {
			return fmt.Errorf("param %q: %d above maximum %d", name, n, *spec.Max)
		}
	case "enum":
		matched := false
		for _, allowed := range spec.Values {
			if val == allowed {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("param %q: value %q not in allowlist [%s]", name, val, strings.Join(spec.Values, ","))
		}
	default:
		return fmt.Errorf("param %q: unsupported type %q", name, spec.Type)
	}
	return nil
}

func osMatches(list []string, goos string) bool {
	for _, o := range list {
		if o == "any" || o == goos {
			return true
		}
	}
	return false
}

func selectVariant(variants []Variant, goos, binDir string) (Variant, bool, []string, error) {
	var fallback *Variant
	var fallbackMissing []string

	for i := range variants {
		v := variants[i]
		if !osMatches(v.OS, goos) {
			continue
		}
		var missing []string
		for _, bin := range v.Requires {
			if _, err := installer.LookBinary(binDir, bin); err != nil {
				missing = append(missing, bin)
			}
		}
		if len(missing) == 0 {
			return v, true, nil, nil
		}
		if fallback == nil {
			vc := v
			fallback = &vc
			fallbackMissing = missing
		}
	}
	if fallback != nil {
		return *fallback, false, fallbackMissing, nil
	}
	return Variant{}, false, nil, fmt.Errorf("no variant available for OS %q", goos)
}

func bindString(tmpl string, bound map[string]string) string {
	locs := placeholderRe.FindAllStringSubmatchIndex(tmpl, -1)
	if len(locs) == 0 {
		return tmpl
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		if (start > 0 && (tmpl[start-1] == '%' || tmpl[start-1] == '{')) || (end < len(tmpl) && tmpl[end] == '}') {
			continue
		}
		key := tmpl[loc[2]:loc[3]]
		val, ok := bound[key]
		if !ok {
			continue
		}
		b.WriteString(tmpl[last:start])
		b.WriteString(val)
		last = end
	}
	b.WriteString(tmpl[last:])
	return b.String()
}

// Resolve binds and validates parameters, picks the OS/tool-aware variant,
// renders the shell-quoted command preview, and binds next graph edges.
func (s *Store) Resolve(id string, rawParams map[string]string, goos, binDir string) (*ResolvedRecipe, error) {
	r, ok := s.Recipes[id]
	if !ok {
		return nil, fmt.Errorf("unknown recipe %q", id)
	}

	for k := range rawParams {
		if _, declared := r.Params[k]; !declared {
			return nil, fmt.Errorf("unknown parameter %q for recipe %q", k, id)
		}
	}

	bound := make(map[string]string, len(r.Params))
	for k, spec := range r.Params {
		val, provided := rawParams[k]
		if !provided || val == "" {
			if spec.Default != "" {
				val = spec.Default
			} else if spec.Required {
				return nil, fmt.Errorf("missing required parameter %q (%s) for recipe %q", k, spec.Type, id)
			} else {
				continue
			}
		}
		if err := ValidateParamValue(k, spec, val); err != nil {
			return nil, err
		}
		bound[k] = val
	}

	if r.Agent != nil {
		return &ResolvedRecipe{Recipe: r, Params: bound, Next: []BoundEdge{}}, nil
	}
	variant, ready, missing, err := selectVariant(r.Variants, goos, binDir)
	if err != nil {
		return nil, err
	}

	stages := make([][]string, len(variant.Stages))
	for i, st := range variant.Stages {
		stages[i] = make([]string, len(st))
		for j, arg := range st {
			stages[i][j] = bindString(arg, bound)
			// A value that starts an argument with a dash is an option of the tool,
			// unless what comes before says that a value follows.
			if j > 0 && strings.HasPrefix(arg, "{") && strings.HasPrefix(stages[i][j], "-") && stages[i][j] != arg &&
				st[j-1] != "--" && st[j-1] != "-e" {
				return nil, fmt.Errorf("value %q of recipe %q would be read as an option of %s: write a file as ./%s", stages[i][j], id, st[0], stages[i][j])
			}
		}
	}
	literal := make(map[string]string, len(bound))
	for k, v := range bound {
		literal[k] = globEscaper.Replace(v)
		if r.creates(k) && strings.Contains(v, "%") {
			return nil, fmt.Errorf("parameter %q of recipe %q names a file to write, and a %% in it can stand for a number", k, id)
		}
	}

	nextEdges := make([]BoundEdge, 0, len(r.Next))
	for _, e := range r.Next {
		be := BoundEdge{ID: e.ID, When: e.When}
		if len(e.Pass) > 0 {
			be.Params = make(map[string]string, len(e.Pass))
			var parts []string
			pkeys := make([]string, 0, len(e.Pass))
			for pk := range e.Pass {
				pkeys = append(pkeys, pk)
			}
			sort.Strings(pkeys)
			for _, pk := range pkeys {
				pv := bindString(e.Pass[pk], bound)
				if !strings.Contains(pv, "{") {
					be.Params[pk] = pv
					parts = append(parts, ShellQuote(pk+"="+pv))
				}
			}
			if len(parts) > 0 {
				be.Command = fmt.Sprintf("fab cmd %s %s", e.ID, strings.Join(parts, " "))
			} else {
				be.Command = "fab cmd " + e.ID
			}
		} else {
			be.Command = "fab cmd " + e.ID
		}
		nextEdges = append(nextEdges, be)
	}

	return &ResolvedRecipe{
		Recipe:          r,
		Params:          bound,
		Stages:          stages,
		Stdin:           variant.Stdin,
		Creates:         bindString(variant.Creates, bound),
		createsGlob:     bindString(variant.Creates, literal),
		RenderedCommand: RenderStages(stages),
		Ready:           ready,
		MissingBinaries: missing,
		Next:            nextEdges,
	}, nil
}

var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// Overwrites returns a file that is already where the recipe wants to write.
func (res *ResolvedRecipe) Overwrites() string {
	if res.Creates == "" {
		return ""
	}
	if _, err := os.Lstat(res.Creates); err == nil {
		return res.Creates
	}
	if found, _ := filepath.Glob(cmp.Or(res.createsGlob, res.Creates)); len(found) > 0 {
		return found[0]
	}
	return ""
}

// RenderStages produces a clean POSIX-quoted command preview string.
func RenderStages(stages [][]string) string {
	parts := make([]string, len(stages))
	for i, st := range stages {
		quoted := make([]string, len(st))
		for j, arg := range st {
			quoted[j] = ShellQuote(arg)
		}
		parts[i] = strings.Join(quoted, " ")
	}
	return strings.Join(parts, " | ")
}

// ShellQuote quotes s for display when a shell would change it.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '=' || r == ',' || r == '+' || r == '@') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// Search ranks the recipes against a query in Italian or English. An empty
// query lists every recipe.
func (s *Store) Search(query, domain string, readyOnly bool, goos, binDir string, limit int) []SearchMatch {
	query = strings.TrimSpace(query)
	dLow := strings.ToLower(strings.TrimSpace(domain))

	var matches []SearchMatch
	add := func(id string, score int, coverage float64, matched int, missing ...search.Missing) {
		r := s.Recipes[id]
		if dLow != "" && strings.ToLower(r.Domain) != dLow {
			return
		}
		_, ready, lacking, err := selectVariant(r.Variants, goos, binDir)
		if err != nil {
			ready = false
		}
		if readyOnly && !ready || limit > 0 && len(matches) >= limit {
			return
		}
		m := SearchMatch{
			ID:              r.ID,
			Domain:          r.Domain,
			Title:           r.Title,
			Risk:            r.Risk,
			Network:         r.Network,
			Source:          r.Source,
			Ready:           ready,
			MissingBinaries: lacking,
			Score:           score,
			Coverage:        coverage,
			Agent:           r.Agent,
		}
		if query != "" {
			m.Params = ParamsIn(r, query)
			m.Unused = unusedNumbers(m.Params, query)
			if name := r.soughtParam(); name != "" {
				if v, _, ok := r.sought(query); ok && ValidateParamValue(name, r.Params[name], v) == nil {
					if m.Params == nil {
						m.Params = make(map[string]string)
					}
					m.Params[name] = v
				}
			}
			m.Aside = r.Risk == "ro" && search.AsksChange(query) && !slices.ContainsFunc(r.Ask, search.AsksChange) ||
				r.Risk == "mut" && search.AsksLook(query) && !slices.ContainsFunc(r.Ask, search.AsksLook) ||
				search.ReportsTrouble(query) && matched < 2 && len(m.Params) == 0 ||
				search.IgnoresName(query, missing, goos) || slices.ContainsFunc(missing, pointsElsewhere)
		}
		matches = append(matches, m)
	}

	if query == "" {
		for _, id := range s.Order {
			add(id, 1, 0, 0)
		}
		return matches
	}
	if _, ok := s.Recipes[strings.ToLower(query)]; ok {
		add(strings.ToLower(query), 1000, 1, 2)
	}
	s.once.Do(func() {
		s.exts = make(map[string]bool)
		docs := make([][]search.Field, len(s.Order))
		for i, id := range s.Order {
			r := s.Recipes[id]
			for _, spec := range r.Params {
				for _, ext := range spec.Ext {
					s.exts[strings.ToLower(ext)] = true
				}
			}
			docs[i] = []search.Field{
				{Text: strings.Join(r.Ask, "\n"), Weight: 3, Title: true, Asks: true},
				{Text: r.Title, Weight: 2, Title: true},
				{Text: r.ID + " " + strings.Join(append(r.Aliases, r.Tags...), " "), Weight: 2, Title: true},
			}
		}
		s.index = search.New(docs, lexicon).Peers()
	})
	if id := s.sameAsk(query); id != "" {
		add(id, 1000, 1, 2)
		return matches
	}
	if id := s.madeWith(query); id != "" {
		add(id, 1000, 1, 2)
		return matches
	}
	for _, h := range s.fitting(query) {
		if id := s.Order[h.Doc]; id != strings.ToLower(query) {
			add(id, int(h.Score*10), h.Coverage, h.Matched, h.Missing...)
		}
	}
	if len(matches) == 0 {
		// A piece of an identifier, such as "expir" or "net.tl".
		for _, id := range s.Order {
			if strings.Contains(id, strings.ToLower(query)) {
				add(id, 1, 1, 2)
			}
		}
	}
	return matches
}

// pointsElsewhere reports whether a word that a recipe is not about is what
// another recipe is about. "zip a folder with a password" is close to the recipe
// for archives, and the password is the point. A word that no recipe has says
// less: it may be one of the many ways to say the same thing.
func pointsElsewhere(w search.Missing) bool {
	return w.Known && !light[w.Stem] && !amountRe.MatchString(w.Stem)
}

// light are the roots of the words that some recipe has and that do not tell one
// need from another: looking, making, the thing without its name, and where it is.
var light = func() map[string]bool {
	m := make(map[string]bool)
	for _, w := range strings.Fields(`file files documento document documenti nome name info informazioni information dati data
		mostra mostrami mostrare vedere vedo show see list lista elenca fammi dimmi leggi leggere read vedi view check checks controlla controllo controllare verifica verificare verify analizza analizzare analyze
		genera generate crea create make ricava tira last latest ultimo ultima recent su altro altra another stato stati local locale
		copiato copied messo scritto written scaricato downloaded post posta pubblica
		repo repository progetto project code codice codebase rete network disco disk giorno giorni day days command comando line terminal terminale`) {
		m[search.Stem(w)] = true
	}
	return m
}()

// sameAsk finds the recipe for a question made only of common words, such as
// "cosa devo fare oggi". The index drops them, so the question is compared as a
// whole with the phrases of the recipes.
func (s *Store) sameAsk(query string) string {
	words := search.Words(query)
	for _, w := range words {
		if !search.Filler(w) {
			return ""
		}
	}
	asked := plainWords(words)
	if len(asked) < 2 {
		return ""
	}
	for _, id := range s.Order {
		for _, ask := range s.Recipes[id].Ask {
			if slices.Equal(asked, plainWords(search.Words(ask))) {
				return id
			}
		}
	}
	return ""
}

// madeWith finds the recipe for "make a logo with a rocket". What comes after
// "with" is for a value, so the recipe has to make something, to take a free
// text, and to be all about what comes before.
func (s *Store) madeWith(query string) string {
	loc := withRe.FindStringIndex(query)
	if loc == nil {
		return ""
	}
	hits := s.index.Search(withoutValues(query[:loc[0]]), 1)
	if len(hits) == 0 || hits[0].Coverage < 0.99 {
		return ""
	}
	r := s.Recipes[s.Order[hits[0].Doc]]
	for name, spec := range r.Params {
		if spec.Type == "pattern" && !spec.Required && slices.ContainsFunc(r.Variants, func(v Variant) bool { return v.Creates != "" }) && !r.creates(name) {
			return r.ID
		}
	}
	return ""
}

var withRe = regexp.MustCompile(`(?i)\s(with|con)\s`)

// plainWords drops the words that do not tell two such questions apart: when it
// is asked, the articles, "ho da" and "devo".
func plainWords(words []string) []string {
	return slices.DeleteFunc(slices.Clone(words), func(w string) bool { return whenOrWhich[w] })
}

var whenOrWhich = setOf(`oggi adesso ora today now right currently il lo la i gli le the mie miei mia mio my di da ho devo`)

// fitting is hits, corrected by the values in the query. A recipe that reads
// PDF files is not for "note.md", and "porte aperte su 10.0.0.5" is for the
// recipe that takes an address, not for the one that looks at this machine.
func (s *Store) fitting(query string) []search.Hit {
	hits := s.seeking(query, s.hits(query))
	hits = slices.DeleteFunc(hits, func(h search.Hit) bool { return s.Recipes[s.Order[h.Doc]].refuses(query) })
	if len(hits) == 0 || usesTarget(s.Recipes[s.Order[hits[0].Doc]], query) {
		return hits
	}
	recipe := func(h search.Hit) Recipe { return s.Recipes[s.Order[h.Doc]] }
	at := slices.IndexFunc(hits, func(h search.Hit) bool {
		return h.Coverage >= 0.5 && h.Coverage >= 0.75*hits[0].Coverage && usesTarget(recipe(h), query)
	})
	if at < 0 && recipe(hits[0]).needs("host") {
		// No address in the question: it is about this machine, if a recipe is.
		at = slices.IndexFunc(hits, func(h search.Hit) bool {
			return h.Coverage >= 0.9*hits[0].Coverage && !recipe(h).needs("")
		})
	}
	if at > 0 {
		h := hits[at]
		hits = slices.Insert(slices.Delete(hits, at, at+1), 0, h)
	}
	return hits
}

// seeking puts first the recipe that looks for something in the place the query
// names. Its coverage is about the query without what is sought.
func (s *Store) seeking(query string, hits []search.Hit) []search.Hit {
	if len(hits) > 0 && hits[0].Coverage >= seekCoverage && !s.Recipes[s.Order[hits[0].Doc]].seeks() {
		return hits // "cerca segreti nel repo" is all about another recipe
	}
	best, at := search.Hit{}, -1
	for i, id := range s.Order {
		_, rest, ok := s.Recipes[id].sought(query)
		if !ok {
			continue
		}
		for _, h := range s.hits(rest) {
			if h.Doc == i && h.Coverage >= seekCoverage && (at < 0 || h.Coverage > best.Coverage || h.Coverage == best.Coverage && h.Score > best.Score) {
				best, at = h, i
			}
		}
	}
	if at < 0 {
		return hits
	}
	if len(hits) > 0 {
		best.Score = max(best.Score, hits[0].Score)
	}
	return slices.Insert(slices.DeleteFunc(hits, func(h search.Hit) bool { return h.Doc == at }), 0, best)
}

// seekCoverage is how much of the query, without what is sought, has to be about
// the recipe.
const seekCoverage = 0.6

// hits ranks the recipes by the words of a query. A file name says its type, and
// the type is a word too: "comprimi ferie.mp4" is about a video. It can only
// help a recipe, because "fly.sh" may as well be a host.
func (s *Store) hits(query string) []search.Hit {
	asked := []string{withoutValues(query)}
	if rest, types := s.splitFiles(query); len(types) > 0 {
		asked = append(asked, withoutValues(rest)+" "+strings.Join(types, " "))
	}
	// "la ventola va a mille, chi usa la cpu?" tells something and then asks.
	parts := slices.DeleteFunc(clauseRe.Split(query, -1), func(p string) bool { return strings.TrimSpace(p) == "" })
	if len(parts) > 1 && !search.ReportsTrouble(parts[len(parts)-1]) {
		// What was told may still name the subject: "docker takes 60 GB, free some space".
		last := len(parts) - 1
		asked = append(asked, withoutValues(strings.Join(append(search.NamesIn(strings.Join(parts[:last], " ")), parts[last]), " ")))
	}
	if len(asked) == 1 {
		return s.index.Search(asked[0], 0)
	}
	best := make(map[int]search.Hit)
	for i, q := range asked {
		for _, h := range s.index.Search(q, 0) {
			if i > 0 && h.Matched < 2 {
				continue // one word is too little to take a part for the whole
			}
			if old, ok := best[h.Doc]; !ok || h.Coverage > old.Coverage || h.Coverage == old.Coverage && h.Score > old.Score {
				best[h.Doc] = h
			}
		}
	}
	out := slices.Collect(maps.Values(best))
	slices.SortFunc(out, func(a, b search.Hit) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Doc, b.Doc))
	})
	return out
}

// clauseRe is where a part of a sentence ends. The dot of "note.md" is not one.
var clauseRe = regexp.MustCompile(`[,;:?!.]+(\s+|$)`)

// splitFiles takes the file names out of a query and returns their types.
func (s *Store) splitFiles(query string) (rest string, types []string) {
	var words []string
	for _, w := range valueWords(query) {
		if ext := fileType(w); s.exts[ext] {
			types = append(types, ext)
			continue
		}
		words = append(words, w)
	}
	return strings.Join(words, " "), types
}

// Preview is the command line of a recipe as the person would type it, with
// <name> where a value is still to choose. It is for reading, not for running.
func (s *Store) Preview(id string, params map[string]string, goos, binDir string) string {
	r := s.Recipes[id]
	variant, _, _, err := selectVariant(r.Variants, goos, binDir)
	if err != nil {
		return ""
	}
	bound := make(map[string]string, len(r.Params))
	for name, spec := range r.Params {
		bound[name] = cmp.Or(params[name], spec.Default, "<"+name+">")
	}
	parts := make([]string, len(variant.Stages))
	for i, stage := range variant.Stages {
		words := make([]string, len(stage))
		for j, arg := range stage {
			words[j] = ShellQuote(bindString(arg, bound))
		}
		parts[i] = strings.Join(words, " ")
	}
	return strings.Join(parts, " | ")
}

// BuildGraph traverses the operational web from a starting recipe ID with cycle detection.
func (s *Store) BuildGraph(id string, params map[string]string, maxDepth int) (*GraphNode, error) {
	if _, ok := s.Recipes[id]; !ok {
		return nil, fmt.Errorf("unknown recipe %q", id)
	}
	if maxDepth <= 0 {
		maxDepth = 3
	}
	if maxDepth > 4 {
		maxDepth = 4
	}
	visited := make(map[string]bool)
	node := s.buildGraphRec(id, "", params, 0, maxDepth, visited)
	return &node, nil
}

func (s *Store) buildGraphRec(id, when string, params map[string]string, depth, maxDepth int, visited map[string]bool) GraphNode {
	r, ok := s.Recipes[id]
	node := GraphNode{ID: id, When: when, Params: params}
	if ok {
		node.Title = r.Title
	}
	if visited[id] {
		node.Cycle = true
		return node
	}
	if !ok || depth >= maxDepth {
		return node
	}
	nextVisited := make(map[string]bool, len(visited)+1)
	for k, v := range visited {
		nextVisited[k] = v
	}
	nextVisited[id] = true

	for _, e := range r.Next {
		childParams := make(map[string]string)
		for pk, pv := range e.Pass {
			bound := bindString(pv, params)
			if !strings.Contains(bound, "{") {
				childParams[pk] = bound
			}
		}
		if len(childParams) == 0 {
			childParams = nil
		}
		node.Children = append(node.Children, s.buildGraphRec(e.ID, e.When, childParams, depth+1, maxDepth, nextVisited))
	}
	return node
}

// Domains returns the sorted list of unique recipe domains in the store.
func (s *Store) Domains() []string {
	seen := make(map[string]struct{})
	for _, r := range s.Recipes {
		if d := strings.ToLower(strings.TrimSpace(r.Domain)); d != "" {
			seen[d] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// HasDomain reports whether any recipe belongs to the given domain.
func (s *Store) HasDomain(name string) bool {
	q := strings.ToLower(strings.TrimSpace(name))
	if q == "" {
		return false
	}
	for _, r := range s.Recipes {
		if strings.EqualFold(r.Domain, q) {
			return true
		}
	}
	return false
}

// Aliases returns all unique shortcut aliases declared across recipes, sorted.
func (s *Store) Aliases() []string {
	seen := make(map[string]struct{})
	for _, id := range s.Order {
		r := s.Recipes[id]
		for _, a := range r.Aliases {
			a = strings.ToLower(strings.TrimSpace(a))
			if a != "" {
				seen[a] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

// SourceCore and SourceLocal name the layers around the packs ("airlock:<pack>").
const (
	SourceCore  = "core"
	SourceLocal = "local"
)

// LookupAlias finds the deterministic recipe claiming the given shortcut alias.
// The recipes inside fab come first, then those of the user: a pack cannot put
// its own command behind a shortcut that is already taken.
func (s *Store) LookupAlias(name string) (Recipe, bool) {
	q := strings.ToLower(strings.TrimSpace(name))
	if q == "" {
		return Recipe{}, false
	}
	var found Recipe
	best := 3
	for _, id := range s.Order {
		r := s.Recipes[id]
		rank := 2
		switch r.Source {
		case SourceCore:
			rank = 0
		case SourceLocal:
			rank = 1
		}
		if rank < best && slices.ContainsFunc(r.Aliases, func(a string) bool { return strings.EqualFold(a, q) }) {
			found, best = r, rank
		}
	}
	return found, best < 3
}

// PrimaryRequiredParam returns the single required parameter name for a recipe
// (so positional CLI args like `fab dns example.com` bind cleanly), or "" if
// the recipe has zero or multiple required parameters.
func PrimaryRequiredParam(r Recipe) string {
	var req []string
	for k, spec := range r.Params {
		if spec.Required {
			req = append(req, k)
		}
	}
	if len(req) == 1 {
		return req[0]
	}
	return ""
}
