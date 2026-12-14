package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fabriziosalmi/fab-cli/internal/chatbridge"
	"github.com/fabriziosalmi/fab-cli/internal/ctxprofile"
	"github.com/fabriziosalmi/fab-cli/internal/installer"
	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
	"github.com/fabriziosalmi/fab-cli/internal/netguard"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/proc"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
	"github.com/fabriziosalmi/fab-cli/internal/version"
)

func cmdVersion(streams IO, asJSON bool, mode posture.Mode) int {
	data := map[string]string{
		"version": version.Version,
		"commit":  version.Commit,
	}
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "version",
			OK:      true,
			Posture: mode,
			Data:    data,
		})
		return 0
	}
	fmt.Fprintf(streams.Stdout, "fab %s (%s)\n", version.Version, version.Commit)
	return 0
}

func cmdPosture(streams IO, asJSON bool, mode posture.Mode) int {
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "posture",
			OK:      true,
			Posture: mode,
			Data: map[string]any{
				"posture":         mode,
				"network_allowed": mode != posture.Airgap,
				"enforcement":     netguard.Status(),
			},
		})
		return 0
	}
	st := ui.NewStyle(streams.Stdout, false)
	airgapTag := st.Dim("airgap")
	airlockTag := st.Dim("airlock")
	onlineTag := st.Dim("online")
	switch mode {
	case posture.Airgap:
		airgapTag = st.Pill("airgap", "airgap")
	case posture.Airlock:
		airlockTag = st.Pill("airlock", "airlock")
	case posture.Online:
		onlineTag = st.Pill("online", "online")
	}
	fmt.Fprintf(streams.Stdout, "posture: %s  %s  %s  %s  %s\n",
		airgapTag, st.Dim("──▶"), airlockTag, st.Dim("──▶"), onlineTag)
	fmt.Fprintln(streams.Stdout, st.Rule(64))
	if mode == posture.Airgap {
		fmt.Fprintf(streams.Stdout, "  %s  offline & optional tools (without network), local airlock, 3 offline KBs, fab cmd render\n", st.Green("allowed: "))
		fmt.Fprintf(streams.Stdout, "  %s  network=required tools (install, upgrade, eu-check, cf-box, remote --exec)\n", st.Red("blocked: "))
		if ng := netguard.Status(); ng.Enforced() {
			fmt.Fprintf(streams.Stdout, "  %s  %s\n", st.Green("enforced:"), ng.Detail)
		} else {
			fmt.Fprintf(streams.Stdout, "  %s  %s\n", st.Yellow("NOT enforced:"), ng.Detail)
		}
		fmt.Fprintf(streams.Stdout, "  %s  pass --online for one command, or export FAB_ONLINE=1\n", st.Dim("opt-in:  "))
	} else {
		fmt.Fprintf(streams.Stdout, "  %s  network-required tools unlocked for this session\n", st.Yellow("active: "))
		fmt.Fprintf(streams.Stdout, "  %s  omit --online (or unset FAB_ONLINE) to return to airgap (0 bytes)\n", st.Dim("return: "))
	}
	return 0
}

type toolListItem struct {
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases,omitempty"`
	Layer       string   `json:"layer"`
	Visibility  string   `json:"visibility"`
	Source      string   `json:"source"`
	Network     string   `json:"network"`
	Installed   bool     `json:"installed"`
	BinaryPath  string   `json:"binary_path,omitempty"`
	Description string   `json:"description"`
}

func cmdList(ctx context.Context, streams IO, asJSON bool, mode posture.Mode, reg *registry.Registry, args []string) int {
	showConnectors := false
	for _, a := range args {
		switch a {
		case "--connectors":
			showConnectors = true
		default:
			return emitError(streams, asJSON, "list", mode, output.ErrUsage, unknownArg(a, "list"))
		}
	}
	if showConnectors {
		return cmdListConnectors(ctx, streams, asJSON, mode)
	}
	binDir := installer.DefaultBinDir()
	items := make([]toolListItem, 0, len(reg.Tools))
	for _, t := range reg.Tools {
		p, err := installer.LookBinary(binDir, t.Binary)
		items = append(items, toolListItem{
			Name:        t.Name,
			Aliases:     t.Aliases,
			Layer:       t.Layer,
			Visibility:  t.Visibility,
			Source:      t.Source,
			Network:     t.Network,
			Installed:   err == nil,
			BinaryPath:  p,
			Description: t.Description,
		})
	}
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "list",
			OK:      true,
			Posture: mode,
			Data: map[string]any{
				"local_registry_loaded": reg.LocalLoaded,
				"local_registry_path":   reg.LocalPath,
				"tools":                 items,
			},
		})
		return 0
	}

	stUI := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s\n", stUI.Bold(fmt.Sprintf("  %-20s %-10s %-8s %-9s %-8s %s", "TOOL", "ALIASES", "LAYER", "NETWORK", "STATUS", "DESCRIPTION")))
	fmt.Fprintln(streams.Stdout, stUI.Rule(92))
	readyCount := 0
	for _, it := range items {
		st := "missing"
		if it.Installed {
			st = "ready"
			readyCount++
		}
		fmt.Fprintf(streams.Stdout, "%s %-20s %-10s %-8s %-9s %s %s\n",
			stUI.Icon(st), it.Name, strings.Join(it.Aliases, ","), it.Layer, it.Network, stUI.Status(fmt.Sprintf("%-8s", st)), it.Description)
	}
	fmt.Fprintln(streams.Stdout, stUI.Rule(92))
	fmt.Fprintf(streams.Stdout, "  %s  %d/%d ready\n", stUI.Bar(readyCount, len(items), 20), readyCount, len(items))
	return 0
}

func cmdListConnectors(ctx context.Context, streams IO, asJSON bool, mode posture.Mode) int {
	items, err := chatbridge.Catalog(ctx, knowledge.DefaultDir())
	if err != nil {
		return emitError(streams, asJSON, "list", mode, output.ErrRuntime, fmt.Sprintf("chat connectors unavailable (%v) — run 'fab airlock --source <fabgpt-faq>'", err))
	}
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "list",
			OK:      true,
			Posture: mode,
			Data: map[string]any{
				"mode":       "connectors",
				"total":      len(items),
				"connectors": items,
			},
		})
		return 0
	}
	stUI := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s\n", stUI.Bold(fmt.Sprintf("%-16s %-15s %-34s %s", "CONNECTOR", "GROUP", "EXAMPLE (with --online)", "ORIGINS")))
	fmt.Fprintln(streams.Stdout, stUI.Rule(96))
	for _, c := range items {
		ex := c.Example
		if ex != "" {
			ex = "fab " + ex + " --online"
		}
		if len(ex) > 34 {
			ex = ex[:31] + "..."
		}
		orig := strings.Join(c.Origins, ", ")
		fmt.Fprintf(streams.Stdout, "%s %-15s %-34s %s\n",
			stUI.Cyan(fmt.Sprintf("%-16s", c.ID)), c.Group, ex, stUI.Dim(orig))
	}
	fmt.Fprintln(streams.Stdout, stUI.Rule(96))
	fmt.Fprintf(streams.Stdout, "  %d live connectors (airgap-gated by default; append --online to execute)\n", len(items))
	return 0
}

func cmdStatus(streams IO, opts Options, mode posture.Mode, reg *registry.Registry) int {
	binDir := installer.DefaultBinDir()
	ready := 0
	missing := 0
	for _, t := range reg.Tools {
		if _, err := installer.LookBinary(binDir, t.Binary); err == nil {
			ready++
		} else {
			missing++
		}
	}
	data := map[string]any{
		"version":               version.Version,
		"posture":               mode,
		"tools_total":           len(reg.Tools),
		"tools_ready":           ready,
		"tools_missing":         missing,
		"local_registry_loaded": reg.LocalLoaded,
		"local_registry_path":   reg.LocalPath,
	}
	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "status",
			OK:      true,
			Posture: mode,
			Data:    data,
		})
		return 0
	}
	renderCockpitSummary(streams.Stdout, opts, mode, reg)
	return 0
}

type doctorCheck struct {
	Name       string `json:"name"`
	Status     string `json:"status"` // ok, missing, error
	Path       string `json:"path,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Network    string `json:"network,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
}

func cmdDoctor(ctx context.Context, streams IO, opts Options, mode posture.Mode, reg *registry.Registry, args []string) int {
	var fast, verifyLock, auditEnv bool
	for _, a := range args {
		switch a {
		case "--fast":
			fast = true
		case "--verify-lock":
			verifyLock = true
		case "--audit-env":
			auditEnv = true
		default:
			return emitError(streams, opts.JSON, "doctor", mode, output.ErrUsage, unknownArg(a, "doctor"))
		}
	}

	checks := make([]doctorCheck, 0, len(reg.Tools)+4)
	allOK := true

	for _, dep := range []string{"go", "uv"} {
		if p, err := exec.LookPath(dep); err == nil {
			checks = append(checks, doctorCheck{Name: "dep:" + dep, Status: "ok", Path: p})
		} else {
			checks = append(checks, doctorCheck{Name: "dep:" + dep, Status: "missing", Detail: "not found on PATH"})
		}
	}

	binDir := installer.DefaultBinDir()
	toolChecks := make([]doctorCheck, len(reg.Tools))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup

	for i, t := range reg.Tools {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, tool registry.Tool) {
			defer wg.Done()
			defer func() { <-sem }()
			toolChecks[idx] = runDoctorCheck(ctx, binDir, tool, fast, mode)
		}(i, t)
	}
	wg.Wait()

	// Nobody needs the whole catalog: a tool of it that was never installed is said
	// and is not a fault. One that fab installed and is gone is, like one of the user.
	cfgDir := opts.ConfigDir
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}
	lock, lockErr := installer.LoadLockfile(cfgDir)
	optional := 0
	for i, tc := range toolChecks {
		name := reg.Tools[i].Name
		if tc.Status == "missing" && reg.Tools[i].Source == "core" && lockErr == nil && lock.Entries[name].Name == "" {
			optional++
		} else if tc.Status != "ok" {
			allOK = false
		}
		checks = append(checks, tc)
	}

	if verifyLock {
		for _, lc := range verifyLockfileBinaries(cfgDir) {
			if lc.Status != "ok" {
				allOK = false
			}
			checks = append(checks, lc)
		}
	}

	if auditEnv {
		for _, ac := range auditEnvMetadata(cfgDir) {
			if ac.Status == "error" {
				allOK = false
			}
			checks = append(checks, ac)
		}
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: "doctor",
			OK:      allOK,
			Posture: mode,
			Data: map[string]any{
				"local_registry_loaded": reg.LocalLoaded,
				"fast":                  fast,
				"verify_lock":           verifyLock,
				"audit_env":             auditEnv,
				"checks":                checks,
			},
		})
		if !allOK {
			return 1
		}
		return 0
	}

	stUI := ui.NewStyle(streams.Stdout, false)
	fmt.Fprintf(streams.Stdout, "%s  %s  %s\n", stUI.Bold("fab doctor"), stUI.Pill(string(mode), string(mode)), stUI.Dim(fmt.Sprintf("local_registry=%v", reg.LocalLoaded)))
	fmt.Fprintln(streams.Stdout, stUI.Rule(72))
	okCount, errCount, missCount := 0, 0, 0
	for _, c := range checks {
		switch c.Status {
		case "ok":
			okCount++
		case "error":
			errCount++
		case "missing":
			missCount++
		}
		dur := ""
		if c.DurationMs > 0 {
			dur = stUI.Dim(fmt.Sprintf("(%dms) ", c.DurationMs))
		}
		badge := fmt.Sprintf("[%s]", c.Status)
		pad := ""
		if len(badge) < 9 {
			pad = strings.Repeat(" ", 9-len(badge))
		}
		fmt.Fprintf(streams.Stdout, "  %s %s%s %-20s %s%s\n", stUI.Icon(c.Status), stUI.Status(badge), pad, c.Name, dur, c.Detail)
	}
	fmt.Fprintln(streams.Stdout, stUI.Rule(72))
	fmt.Fprintf(streams.Stdout, "  %s  %d/%d ok · %d error · %d missing\n",
		stUI.Bar(okCount, len(checks), 20), okCount, len(checks), errCount, missCount)
	if optional > 0 {
		fmt.Fprintf(streams.Stdout, "  %s\n", stUI.Dim(fmt.Sprintf("%d of the missing are tools of the catalog that you never installed: none is needed (fab --online install <tool>)", optional)))
	}
	if !allOK {
		return 1
	}
	return 0
}

func runDoctorCheck(ctx context.Context, binDir string, t registry.Tool, fast bool, mode posture.Mode) doctorCheck {
	start := time.Now()
	p, err := installer.LookBinary(binDir, t.Binary)
	if err != nil {
		return doctorCheck{
			Name:       t.Name,
			Status:     "missing",
			Network:    t.Network,
			Detail:     fmt.Sprintf("binary %q not found on PATH or %s", t.Binary, binDir),
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	detail := "present"
	status := "ok"
	if !fast && len(t.DoctorArgs) > 0 {
		dctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		var out bytes.Buffer
		bin, args := p, t.DoctorArgs
		if mode == posture.Airgap {
			bin, args = netguard.Wrap(bin, args)
		}
		cmd := proc.OwnGroup(exec.CommandContext(dctx, bin, args...))
		cmd.Stdout = &out
		cmd.Stderr = &out
		runErr := cmd.Run()
		cancel()
		line := summarizeProbeOutput(out.String())
		if runErr != nil {
			status = "error"
			if line != "" {
				detail = line
			} else {
				detail = runErr.Error()
			}
		} else if line != "" {
			detail = line
		}
	}
	return doctorCheck{
		Name:       t.Name,
		Status:     status,
		Path:       p,
		Detail:     detail,
		Network:    t.Network,
		DurationMs: time.Since(start).Milliseconds(),
	}
}

func verifyLockfileBinaries(configDir string) []doctorCheck {
	lf, err := installer.LoadLockfile(configDir)
	if err != nil {
		return []doctorCheck{{Name: "lockfile", Status: "error", Detail: err.Error()}}
	}
	if len(lf.Entries) == 0 {
		return []doctorCheck{{Name: "lockfile", Status: "ok", Detail: "no managed binary entries"}}
	}
	var out []doctorCheck
	names := make([]string, 0, len(lf.Entries))
	for name := range lf.Entries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := lf.Entries[name]
		if entry.Method != "binary" {
			continue
		}
		if entry.BinaryPath == "" {
			out = append(out, doctorCheck{Name: "lock:" + entry.Name, Status: "error", Detail: fmt.Sprintf("cannot verify %s: the lock does not say where the file is (reinstall: fab --online upgrade %s)", entry.Version, entry.Name)})
			continue
		}
		abs, err := filepath.Abs(entry.BinaryPath)
		if err != nil {
			out = append(out, doctorCheck{Name: "lock:" + entry.Name, Status: "error", Detail: err.Error()})
			continue
		}
		root, err := os.OpenRoot(filepath.Dir(abs))
		if err != nil {
			out = append(out, doctorCheck{Name: "lock:" + entry.Name, Status: "error", Detail: fmt.Sprintf("managed binary missing: %v", err)})
			continue
		}
		b, readErr := root.ReadFile(filepath.Base(abs))
		_ = root.Close()
		if readErr != nil {
			out = append(out, doctorCheck{Name: "lock:" + entry.Name, Status: "error", Detail: readErr.Error()})
			continue
		}
		sum := sha256.Sum256(b)
		actual := hex.EncodeToString(sum[:])
		check := doctorCheck{Name: "lock:" + entry.Name, Path: entry.BinaryPath}
		switch {
		case entry.BinSHA256 == "":
			check.Status = "error"
			check.Detail = fmt.Sprintf("cannot verify %s: the lock has no digest for the installed file (reinstall: fab --online upgrade %s)", entry.Version, entry.Name)
		case !strings.EqualFold(entry.BinSHA256, actual):
			check.Status = "error"
			check.Detail = fmt.Sprintf("MODIFIED since install: lock has %.12s..., file is %.12s... (reinstall: fab --online upgrade %s)", entry.BinSHA256, actual, entry.Name)
		default:
			check.Status = "ok"
			check.Detail = fmt.Sprintf("%s matches lock (sha256 %.12s...)", entry.Version, actual)
		}
		out = append(out, check)
	}
	return out
}

func summarizeProbeOutput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			if ver, ok := obj["version"].(string); ok && ver != "" {
				if name, ok := obj["name"].(string); ok && name != "" {
					return strings.TrimSpace(name + " " + ver)
				}
				return ver
			}
		}
	}
	return strings.Join(strings.Fields(firstLine(trimmed)), " ")
}

// auditEnvMetadata inspects filesystem metadata (permissions, symlinks, age) of
// fab config files and file:// secret_refs declared in ctx profiles.
// Invariant: metadata only (os.Lstat), NEVER opens or reads secret values.
func auditEnvMetadata(configDir string) []doctorCheck {
	var out []doctorCheck

	inspectFile := func(label, target string, maxPerm os.FileMode, missingStatus string) doctorCheck {
		info, err := os.Lstat(target)
		if err != nil {
			if os.IsNotExist(err) {
				return doctorCheck{Name: label, Status: missingStatus, Path: target, Detail: "missing-sink"}
			}
			return doctorCheck{Name: label, Status: "warn", Path: target, Detail: fmt.Sprintf("unreachable-sink: %v", err)}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return doctorCheck{Name: label, Status: "warn", Path: target, Detail: "symlink-sink: refusing to trust symlink"}
		}
		perm := info.Mode().Perm()
		if perm&^maxPerm != 0 {
			return doctorCheck{
				Name:   label,
				Status: "error",
				Path:   target,
				Detail: fmt.Sprintf("weak-mode: %04o more permissive than %04o", perm, maxPerm),
			}
		}
		ageDays := int(time.Since(info.ModTime()).Hours() / 24)
		return doctorCheck{
			Name:   label,
			Status: "ok",
			Path:   target,
			Detail: fmt.Sprintf("metadata-only mode=%04o age=%dd", perm, ageDays),
		}
	}

	if info, err := os.Lstat(configDir); err == nil {
		perm := info.Mode().Perm()
		if perm&0o077 != 0 {
			out = append(out, doctorCheck{
				Name:   "env:config-dir",
				Status: "error",
				Path:   configDir,
				Detail: fmt.Sprintf("weak-mode: dir %04o more permissive than 0700", perm),
			})
		} else {
			out = append(out, doctorCheck{
				Name:   "env:config-dir",
				Status: "ok",
				Path:   configDir,
				Detail: fmt.Sprintf("metadata-only mode=%04o", perm),
			})
		}
	}

	if _, err := os.Lstat(filepath.Join(configDir, "contexts.json")); err == nil {
		out = append(out, inspectFile("env:contexts.json", filepath.Join(configDir, "contexts.json"), 0o600, "ok"))
	}
	if _, err := os.Lstat(filepath.Join(configDir, "registry.json")); err == nil {
		out = append(out, inspectFile("env:registry.json", filepath.Join(configDir, "registry.json"), 0o644, "ok"))
	}
	if _, err := os.Lstat(filepath.Join(configDir, "recipes.json")); err == nil {
		out = append(out, inspectFile("env:recipes.json", filepath.Join(configDir, "recipes.json"), 0o600, "ok"))
	}

	st, err := ctxprofile.Load(configDir)
	if err != nil {
		out = append(out, doctorCheck{Name: "env:ctx-store", Status: "error", Detail: err.Error()})
		return out
	}

	homeDir, _ := os.UserHomeDir()
	for _, pName := range st.SortedNames() {
		p := st.Profiles[pName]
		refKeys := make([]string, 0, len(p.SecretRefs))
		for k := range p.SecretRefs {
			refKeys = append(refKeys, k)
		}
		sort.Strings(refKeys)
		for _, k := range refKeys {
			ref := strings.TrimSpace(p.SecretRefs[k])
			if !strings.HasPrefix(ref, "file://") {
				continue
			}
			rawPath := strings.TrimPrefix(ref, "file://")
			if strings.HasPrefix(rawPath, "~/") && homeDir != "" {
				rawPath = filepath.Join(homeDir, rawPath[2:])
			}
			label := fmt.Sprintf("env:%s/%s", pName, k)
			out = append(out, inspectFile(label, rawPath, 0o600, "warn"))
		}
	}
	return out
}

func cmdInstall(ctx context.Context, streams IO, opts Options, mode posture.Mode, reg *registry.Registry, args []string, upgrade bool) int {
	cmdName := "install"
	if upgrade {
		cmdName = "upgrade"
	}

	var toolName, ver, sha, pubKey string
	var dryRun bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dry-run":
			dryRun = true
		case "--version":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, "--version requires a value")
			}
			i++
			ver = args[i]
		case "--sha256":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, "--sha256 requires a 64-char hex digest")
			}
			i++
			sha = args[i]
		case "--pubkey":
			if i+1 >= len(args) {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, "--pubkey requires a hex/base64 key or file path")
			}
			i++
			pubKey = args[i]
		default:
			if strings.HasPrefix(args[i], "-") {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, unknownArg(args[i], cmdName))
			}
			if toolName != "" {
				return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, fmt.Sprintf("expected single tool name, got extra arg %q", args[i]))
			}
			toolName = args[i]
		}
	}

	if toolName == "" {
		return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, fmt.Sprintf("usage: fab --online %s [--version TAG] [--sha256 HEX] [--dry-run] <tool|alias>", cmdName))
	}

	tool, ok := reg.Lookup(toolName)
	if !ok {
		return emitErrorHint(streams, opts.JSON, cmdName, mode, output.ErrUsage, fmt.Sprintf("unknown tool %q", toolName), unknownToolHint(cmdName, toolName, reg))
	}

	if err := posture.CheckNetwork(mode, "required"); err != nil {
		return emitError(streams, opts.JSON, cmdName, mode, output.ErrAirgapBlocked, err.Error())
	}

	ictx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	var stdoutW, stderrW io.Writer = streams.Stdout, streams.Stderr
	if opts.JSON {
		stdoutW = io.Discard
		stderrW = io.Discard
	}

	apiOverride, err := resolveLoopbackOverride()
	if err != nil {
		return emitError(streams, opts.JSON, cmdName, mode, output.ErrUsage, err.Error())
	}

	res, err := installer.Install(ictx, tool, installer.Options{
		Version:         ver,
		SHA256:          sha,
		PublicKey:       pubKey,
		DryRun:          dryRun,
		Upgrade:         upgrade,
		ConfigDir:       opts.ConfigDir,
		BinDir:          installer.DefaultBinDir(),
		APIBaseOverride: apiOverride,
		Stdout:          stdoutW,
		Stderr:          stderrW,
	})
	if err != nil {
		return emitError(streams, opts.JSON, cmdName, mode, output.ErrRuntime, err.Error())
	}

	if opts.JSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{
			Command: cmdName,
			OK:      true,
			Posture: mode,
			Data:    res,
		})
		return 0
	}

	action := "installed"
	if upgrade {
		action = "upgraded"
	}
	if dryRun {
		action = "dry-run"
	}
	fmt.Fprintf(streams.Stdout, "%s %s (%s, %s) -> %s\n", action, res.Tool, res.Method, res.Version, res.BinaryPath)
	if res.SHA256 != "" {
		fmt.Fprintf(streams.Stdout, "  sha256: %s\n", res.SHA256)
	}
	return 0
}
