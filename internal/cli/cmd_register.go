package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

func cmdRegister(streams IO, opts Options, mode posture.Mode, args []string) int {
	cfgDir := opts.ConfigDir
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}

	var name, binary, layer, network, desc, envPrefix, removeName string
	var aliases, doctorArgs, gateArgs []string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--remove", "--rm":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--remove requires a tool name")
			}
			i++
			removeName = strings.TrimSpace(args[i])
		case "--bin":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--bin requires a binary name")
			}
			i++
			binary = strings.TrimSpace(args[i])
		case "--alias":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--alias requires comma-separated aliases")
			}
			i++
			for _, a := range strings.Split(args[i], ",") {
				if t := strings.TrimSpace(a); t != "" {
					aliases = append(aliases, t)
				}
			}
		case "--layer":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--layer requires infra|gate|ai|topology")
			}
			i++
			layer = strings.TrimSpace(args[i])
		case "--network":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--network requires offline|optional|required")
			}
			i++
			network = strings.TrimSpace(args[i])
		case "--desc":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--desc requires a description")
			}
			i++
			desc = strings.TrimSpace(args[i])
		case "--doctor-args":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--doctor-args requires space-separated args")
			}
			i++
			doctorArgs = strings.Fields(args[i])
		case "--gate-args":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--gate-args requires space-separated args")
			}
			i++
			gateArgs = strings.Fields(args[i])
		case "--env-prefix":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "--env-prefix requires a prefix")
			}
			i++
			envPrefix = strings.TrimSpace(args[i])
		default:
			if strings.HasPrefix(args[i], "-") {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, unknownArg(args[i], "register"))
			}
			if name != "" {
				return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, fmt.Sprintf("unexpected extra arg %q", args[i]))
			}
			name = strings.TrimSpace(args[i])
		}
	}

	localFile, err := loadLocalRegistryFile(cfgDir)
	if err != nil {
		return emitError(streams, opts.JSON, "register", mode, output.ErrRegistryInvalid, err.Error())
	}

	if removeName != "" {
		found := false
		filtered := make([]registry.Tool, 0, len(localFile.Tools))
		for _, t := range localFile.Tools {
			if t.Name == removeName {
				found = true
				continue
			}
			filtered = append(filtered, t)
		}
		if !found {
			return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, fmt.Sprintf("tool %q not found in local registry", removeName))
		}
		localFile.Tools = filtered
		if err := saveLocalRegistryFile(cfgDir, localFile); err != nil {
			return emitError(streams, opts.JSON, "register", mode, output.ErrRuntime, err.Error())
		}
		if opts.JSON {
			_ = output.WriteJSON(streams.Stdout, output.Envelope{
				Command: "register",
				OK:      true,
				Posture: mode,
				Data:    map[string]any{"action": "removed", "name": removeName},
			})
			return 0
		}
		st := ui.NewStyle(streams.Stdout, false)
		fmt.Fprintf(streams.Stdout, "%s removed %s from %s\n", st.Icon("ok"), st.Bold(removeName), filepath.Join(cfgDir, "registry.json"))
		return 0
	}

	if name == "" {
		return emitError(streams, opts.JSON, "register", mode, output.ErrUsage, "usage: fab register <name> [--bin BIN] [--alias a1,a2] [--layer infra|gate|ai|topology] [--desc TEXT] [--gate-args ARGS]")
	}
	if binary == "" {
		binary = name
	}
	if layer == "" {
		layer = "infra"
	}
	if network == "" {
		network = "offline"
	}
	if desc == "" {
		desc = "Local user-registered CLI tool"
	}
	if len(doctorArgs) == 0 {
		doctorArgs = []string{"--version"}
	}

	tool := registry.Tool{
		Name:        name,
		Aliases:     aliases,
		Binary:      binary,
		Layer:       layer,
		Visibility:  "private",
		Description: desc,
		Install:     registry.InstallSpec{Method: "path"},
		Network:     network,
		DoctorArgs:  doctorArgs,
		GateArgs:    gateArgs,
		EnvPrefix:   envPrefix,
	}

	updated := false
	for i := range localFile.Tools {
		if localFile.Tools[i].Name == name {
			localFile.Tools[i] = tool
			updated = true
			break
		}
	}
	if !updated {
		localFile.Tools = append(localFile.Tools, tool)
	}

	// Validate against full merged registry (core + local) before persisting (fail-closed).
	tmpDir, err := os.MkdirTemp("", "fab-reg-val-*")
	if err != nil {
		return emitError(streams, opts.JSON, "register", mode, output.ErrRuntime, err.Error())
	}
	defer os.RemoveAll(tmpDir)
	if err := saveLocalRegistryFile(tmpDir, localFile); err != nil {
		return emitError(streams, opts.JSON, "register", mode, output.ErrRuntime, err.Error())
	}
	if _, err := registry.Load(tmpDir); err != nil {
		return emitError(streams, opts.JSON, "register", mode, output.ErrRegistryInvalid, err.Error())
	}

	if err := saveLocalRegistryFile(cfgDir, localFile); err != nil {
		return emitError(streams, opts.JSON, "register", mode, output.ErrRuntime, err.Error())
	}

	action := "registered"
	if updated {
		action = "updated"
	}
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "register",
			OK:      true,
			Posture: mode,
			Data:    map[string]any{"action": action, "tool": tool, "path": filepath.Join(cfgDir, "registry.json")},
		})
		return 0
	}
	st := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s %s %s (bin=%s, layer=%s, net=%s) -> %s\n",
		st.Icon("ok"), action, st.Bold(st.Cyan(name)), binary, layer, network, st.Dim(filepath.Join(cfgDir, "registry.json")))
	return 0
}

func loadLocalRegistryFile(configDir string) (*registry.File, error) {
	f := &registry.File{Schema: registry.SchemaVersion}
	root, err := os.OpenRoot(configDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return f, nil
		}
		return nil, err
	}
	defer root.Close()

	data, err := root.ReadFile("registry.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return f, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("parse local registry.json: %w", err)
	}
	if f.Schema == "" {
		f.Schema = registry.SchemaVersion
	}
	return f, nil
}

func saveLocalRegistryFile(configDir string, f *registry.File) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return err
	}
	f.Schema = registry.SchemaVersion
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := filepath.Join(configDir, ".registry.json.tmp")
	target := filepath.Join(configDir, "registry.json")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}
