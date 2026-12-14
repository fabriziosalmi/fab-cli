package cli

import (
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
	"github.com/fabriziosalmi/fab-cli/internal/ui"
)

var (
	unknownFlagRe = regexp.MustCompile(`^unknown flag "(--?[^"]+)"`)
	helpFlagRe    = regexp.MustCompile(`--[a-z0-9][a-z0-9-]*`)
)

// hintFor returns the next thing to type after an error, or nothing when the
// message already says it.
func hintFor(command, code, msg string) string {
	help, hasHelp := commandHelpText[command]
	if code != output.ErrUsage || !hasHelp {
		return ""
	}
	see := fmt.Sprintf("fab %s --help", command)
	if m := unknownFlagRe.FindStringSubmatch(msg); m != nil {
		if s := ui.DidYouMean(m[1], helpFlagRe.FindAllString(help, -1), 3); s != "" {
			return fmt.Sprintf("did you mean %s? (%s)", s, see)
		}
	}
	if strings.Contains(msg, "fab "+command+" --help") {
		return ""
	}
	return see
}

// unknownArg words the refusal of an argument: a word is not a flag.
func unknownArg(arg, command string) string {
	if strings.HasPrefix(arg, "-") {
		return fmt.Sprintf("unknown flag %q for %s", arg, command)
	}
	return fmt.Sprintf("unexpected argument %q for %s (a question that starts with %q goes to fab ask)", arg, command, command)
}

// missingToolHint says how to get a tool whose binary is not on this machine.
func missingToolHint(t registry.Tool) string {
	switch t.Install.Method {
	case "binary", "uv":
		return fmt.Sprintf("fab --online install %s", t.Name)
	default:
		if src := t.Install.Source(); src != "" {
			return fmt.Sprintf("put %q on your PATH: %s says how", t.Binary, src)
		}
		return fmt.Sprintf("put %q on your PATH: fab has no install source for %s", t.Binary, t.Name)
	}
}

// getLine is the last line of a report with checks that are not installed: how to
// get them, for those that fab can install.
func getLine(reg *registry.Registry, missing []string) string {
	var get []string
	needsUV := false
	for _, name := range missing {
		if t, ok := reg.Lookup(name); ok && (t.Install.Method == "binary" || t.Install.Method == "uv") {
			get = append(get, "fab --online install "+t.Name)
			needsUV = needsUV || t.Install.Method == "uv"
		}
	}
	if len(get) == 0 {
		return ""
	}
	line := "to get what is missing: " + strings.Join(get, "; ")
	if _, err := exec.LookPath("uv"); needsUV && err != nil {
		line += " (some need uv: https://docs.astral.sh/uv/)"
	}
	return line
}

var globalFlags = []string{"--json", "--online", "--compact", "--sandbox", "--airgap-strict", "--jail", "--config", "--version", "--help"}

// globalFlagHint finds the first argument that is not a global flag.
func globalFlagHint(args []string) string {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			break
		}
		if slices.Contains(globalFlags, a) || a == "-h" || a == "-v" {
			continue
		}
		if s := ui.DidYouMean(a, globalFlags, 2); s != "" {
			return strings.Join(append([]string{"fab", s}, args[i+1:]...), " ")
		}
		// "fab --strict gate" instead of "fab gate --strict".
		if i+1 < len(args) {
			if help, ok := commandHelpText[args[i+1]]; ok && slices.Contains(helpFlagRe.FindAllString(help, -1), a) {
				return strings.Join(append([]string{"fab", args[i+1], a}, args[i+2:]...), " ")
			}
		}
		break
	}
	return "fab --help"
}

func unknownToolHint(command, name string, reg *registry.Registry) string {
	var names []string
	for _, t := range reg.Tools {
		names = append(append(names, t.Name), t.Aliases...)
	}
	if s := ui.DidYouMean(name, names, 2); s != "" {
		return fmt.Sprintf("fab --online %s %s", command, s)
	}
	return "fab list"
}

func unknownRepoHint(name string, repos []string) string {
	if s := ui.DidYouMean(name, repos, 3); s != "" {
		return "fab repo " + s
	}
	for _, r := range repos {
		if strings.Contains(r, strings.ToLower(name)) {
			return "fab repo " + r
		}
	}
	return "fab repo --list"
}
