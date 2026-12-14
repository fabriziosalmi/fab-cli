package registry

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/names"
)

//go:embed core.json
var coreRegistryJSON []byte

const SchemaVersion = "fab-registry-v1"

// ReservedNativeCommands cannot be claimed as tool names or aliases.
var ReservedNativeCommands = map[string]bool{
	"list":       true,
	"status":     true,
	"doctor":     true,
	"version":    true,
	"help":       true,
	"posture":    true,
	"airlock":    true,
	"gate":       true,
	"ship":       true,
	"guard":      true,
	"today":      true,
	"gaps":       true,
	"explain":    true,
	"mcp":        true,
	"ask":        true,
	"code":       true,
	"cmd":        true,
	"porta":      true,
	"ctx":        true,
	"install":    true,
	"upgrade":    true,
	"eu-check":   true,
	"verify":     true,
	"repo":       true,
	"define":     true,
	"find":       true,
	"completion": true,
	"register":   true,
}

type InstallSpec struct {
	Method string `json:"method"` // binary, uv, local, path
	Forge  string `json:"forge,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Path   string `json:"path,omitempty"`
	// Package is the name on PyPI of a tool that uv installs from there.
	Package string `json:"package,omitempty"`
}

// Source is the address of the repository, "" when the entry does not name one.
func (s InstallSpec) Source() string {
	if s.Repo == "" {
		return ""
	}
	host := s.Forge
	if host == "" || host == "github" {
		host = "github.com"
	}
	return "https://" + host + "/" + s.Repo
}

type Capabilities struct {
	TTY   bool `json:"tty"`
	JSON  bool `json:"json"`
	SARIF bool `json:"sarif"`
	MCP   bool `json:"mcp"`
}

type Tool struct {
	Name         string       `json:"name"`
	Aliases      []string     `json:"aliases,omitempty"`
	Binary       string       `json:"binary"`
	Layer        string       `json:"layer"`
	Visibility   string       `json:"visibility"` // public, private
	Description  string       `json:"description"`
	Install      InstallSpec  `json:"install"`
	Network      string       `json:"network"` // offline, optional, required
	Capabilities Capabilities `json:"capabilities"`
	DoctorArgs   []string     `json:"doctor_args,omitempty"`
	GateArgs     []string     `json:"gate_args,omitempty"`
	EnvPrefix    string       `json:"env_prefix,omitempty"`
	Source       string       `json:"source,omitempty"` // core, local
}

type File struct {
	Schema string `json:"schema"`
	Tools  []Tool `json:"tools"`
}

type Registry struct {
	Tools       []Tool
	byName      map[string]Tool
	byAlias     map[string]string
	LocalLoaded bool
	LocalPath   string
}

func DefaultConfigDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "fab")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".fab"
	}
	return filepath.Join(home, ".config", "fab")
}

// Load merges the embedded public core registry with an optional local user
// registry at <configDir>/registry.json.
func Load(configDir string) (*Registry, error) {
	if configDir == "" {
		configDir = DefaultConfigDir()
	}

	coreFile, err := parseRegistryBytes(coreRegistryJSON, "core")
	if err != nil {
		return nil, fmt.Errorf("parse embedded core registry: %w", err)
	}

	merged := make(map[string]Tool, len(coreFile.Tools))
	for _, t := range coreFile.Tools {
		t.Source = "core"
		merged[t.Name] = t
	}

	localPath := filepath.Join(configDir, "registry.json")
	localLoaded := false

	localBytes, err := readLocalRegistry(configDir, "registry.json")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read local registry %s: %w", localPath, err)
	}
	if err == nil {
		localFile, parseErr := parseRegistryBytes(localBytes, localPath)
		if parseErr != nil {
			return nil, fmt.Errorf("parse local registry %s: %w", localPath, parseErr)
		}
		for _, t := range localFile.Tools {
			t.Source = "local"
			merged[t.Name] = t
		}
		localLoaded = true
	}

	reg := &Registry{
		byName:      make(map[string]Tool, len(merged)),
		byAlias:     make(map[string]string),
		LocalLoaded: localLoaded,
		LocalPath:   localPath,
	}

	order := make([]string, 0, len(merged))
	for name := range merged {
		order = append(order, name)
	}
	sort.Strings(order)

	for _, name := range order {
		t := merged[name]
		if err := validateTool(t); err != nil {
			return nil, err
		}
		reg.Tools = append(reg.Tools, t)
		reg.byName[t.Name] = t
	}

	for _, t := range reg.Tools {
		for _, alias := range t.Aliases {
			if ReservedNativeCommands[alias] {
				return nil, fmt.Errorf("tool %q alias %q collides with reserved native command", t.Name, alias)
			}
			if _, exists := reg.byName[alias]; exists && alias != t.Name {
				return nil, fmt.Errorf("tool %q alias %q collides with existing tool name", t.Name, alias)
			}
			if prev, exists := reg.byAlias[alias]; exists && prev != t.Name {
				return nil, fmt.Errorf("duplicate alias %q claimed by %q and %q", alias, prev, t.Name)
			}
			reg.byAlias[alias] = t.Name
		}
	}

	return reg, nil
}

func readLocalRegistry(configDir, filename string) ([]byte, error) {
	root, err := os.OpenRoot(configDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filename)
}

func parseRegistryBytes(data []byte, origin string) (*File, error) {
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if f.Schema != SchemaVersion {
		return nil, fmt.Errorf("%s: unsupported schema %q (expected %q)", origin, f.Schema, SchemaVersion)
	}
	return &f, nil
}

func validateTool(t Tool) error {
	if strings.TrimSpace(t.Name) == "" {
		return errors.New("tool entry missing name")
	}
	if ReservedNativeCommands[t.Name] {
		return fmt.Errorf("tool name %q collides with reserved native command", t.Name)
	}
	for i, name := range append([]string{t.Name}, t.Aliases...) {
		what := "tool name"
		if i > 0 {
			what = "alias of " + t.Name
		}
		if err := names.Check(what, name); err != nil {
			return err
		}
	}
	if t.Install.Package != "" {
		if err := names.Check("package of "+t.Name, t.Install.Package); err != nil {
			return err
		}
	}
	if strings.TrimSpace(t.Binary) == "" {
		return fmt.Errorf("tool %q missing binary", t.Name)
	}
	switch t.Network {
	case "offline", "optional", "required":
	default:
		return fmt.Errorf("tool %q has invalid network policy %q (expected offline|optional|required)", t.Name, t.Network)
	}
	return nil
}

// Lookup resolves a tool by canonical name or alias.
func (r *Registry) Lookup(nameOrAlias string) (Tool, bool) {
	if t, ok := r.byName[nameOrAlias]; ok {
		return t, true
	}
	if canonical, ok := r.byAlias[nameOrAlias]; ok {
		return r.byName[canonical], true
	}
	return Tool{}, false
}
