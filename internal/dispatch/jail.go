package dispatch

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/netguard"
)

// Credential stores: never readable from a jail, whatever the workspace is.
var jailCredentialPaths = []string{
	".ssh", ".aws", ".gnupg", ".kube", ".netrc", ".git-credentials", ".docker",
	".npmrc", ".pypirc", ".config/fab", ".config/gh", ".config/glab-cli",
	".config/gcloud", "Library/Keychains",
}

// Personal folders: closed by default, but a workspace inside one is legitimate
// (projects often live under ~/Documents).
var jailPersonalPaths = []string{"Documents", "Desktop", "Downloads"}

func sbString(p string) string {
	p = strings.ReplaceAll(p, `\`, `\\`)
	p = strings.ReplaceAll(p, `"`, `\"`)
	return `"` + p + `"`
}

func resolveCanonical(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if realPath, err := filepath.EvalSymlinks(abs); err == nil {
		return realPath
	}
	return abs
}

// within reports whether path is dir itself or lies below it. The comparison
// ignores case, like the default macOS filesystem.
func within(path, dir string) bool {
	rel, err := filepath.Rel(strings.ToLower(dir), strings.ToLower(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// checkJailWorkDir refuses workspaces that would turn the jail into a no-op:
// the workspace is writable, so it cannot contain the home directory, and it
// cannot be a credential store.
func checkJailWorkDir(homeDir, workDir string) error {
	if homeDir == "" {
		return fmt.Errorf("--jail needs a home directory to know what to protect")
	}
	home, work := resolveCanonical(homeDir), resolveCanonical(workDir)
	if within(home, work) {
		return fmt.Errorf("--jail refuses %s as workspace: it contains your home directory, so nothing would be protected; run it from a project directory", work)
	}
	for _, rel := range jailCredentialPaths {
		store := resolveCanonical(filepath.Join(home, rel))
		if within(work, store) {
			return fmt.Errorf("--jail refuses %s as workspace: it is inside a credential store (~/%s)", work, rel)
		}
		// The workspace is writable, so what is in it can be moved to a path that
		// the profile does not name.
		if within(store, work) {
			return fmt.Errorf("--jail refuses %s as workspace: a credential store is inside it (~/%s is %s)", work, rel, store)
		}
	}
	return nil
}

// BuildSeatbeltProfile constructs a macOS Seatbelt (.sb) profile that:
//   - denies reads and writes of credential stores, even inside workDir
//   - denies reads of personal folders, except the part that is workDir
//   - denies all filesystem writes outside workDir, jailTmp, and the standard devices
//   - blocks outbound traffic: all of it with strictNetwork, all but loopback and
//     unix sockets with denyNetwork
//
// Seatbelt applies the last matching rule, so the order below is the policy.
func BuildSeatbeltProfile(homeDir, workDir, jailTmp string, strictNetwork, denyNetwork bool) string {
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n\n")

	realHome := resolveCanonical(homeDir)
	realWork := resolveCanonical(workDir)
	realTmp := resolveCanonical(jailTmp)

	b.WriteString("; Personal folders are closed, then the workspace is opened\n")
	for _, rel := range jailPersonalPaths {
		fmt.Fprintf(&b, "(deny file-read* (subpath %s))\n", sbString(filepath.Join(realHome, rel)))
	}
	fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n", sbString(realWork))
	fmt.Fprintf(&b, "(allow file-read* (subpath %s))\n\n", sbString(realTmp))

	b.WriteString("; No writes outside the workspace, the jail tmp, and the standard devices\n")
	b.WriteString("(deny file-write*)\n")
	fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", sbString(realWork))
	fmt.Fprintf(&b, "(allow file-write* (subpath %s))\n", sbString(realTmp))
	b.WriteString("(allow file-write* (literal \"/dev/null\"))\n")
	b.WriteString("(allow file-write* (literal \"/dev/tty\"))\n")
	b.WriteString("(allow file-write* (subpath \"/dev/fd\"))\n\n")

	b.WriteString("; Credential stores last: no earlier rule can reopen them\n")
	for _, rel := range jailCredentialPaths {
		// A store may be a symlink; Seatbelt matches the resolved path.
		fmt.Fprintf(&b, "(deny file-read* file-write* (subpath %s))\n", sbString(resolveCanonical(filepath.Join(realHome, rel))))
	}

	b.WriteString(netguard.NoHandOff)

	if strictNetwork || denyNetwork {
		b.WriteString("\n; Outbound network\n")
		b.WriteString(netguard.Rules(!strictNetwork))
	}
	return b.String()
}

type jailContext struct {
	sandboxExec string
	profilePath string
	jailDir     string
	jailTmp     string
}

func prepareSeatbeltJail(workDir string, strictNetwork, denyNetwork bool) (*jailContext, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("--jail requires macOS sandbox-exec (unsupported OS %q)", runtime.GOOS)
	}
	sbBin, err := exec.LookPath("/usr/bin/sandbox-exec")
	if err != nil {
		return nil, fmt.Errorf("--jail requires sandbox-exec: %w", err)
	}
	if workDir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("resolve working directory for jail: %w", err)
		}
		workDir = wd
	}
	homeDir, _ := os.UserHomeDir()
	if err := checkJailWorkDir(homeDir, workDir); err != nil {
		return nil, err
	}

	jailDir, err := os.MkdirTemp("", "fab-jail-*")
	if err != nil {
		return nil, fmt.Errorf("create jail dir: %w", err)
	}
	if err := os.Chmod(jailDir, 0o700); err != nil {
		_ = os.RemoveAll(jailDir)
		return nil, err
	}
	jailTmp := filepath.Join(jailDir, "tmp")
	if err := os.MkdirAll(jailTmp, 0o700); err != nil {
		_ = os.RemoveAll(jailDir)
		return nil, err
	}

	profile := BuildSeatbeltProfile(homeDir, workDir, jailTmp, strictNetwork, denyNetwork)
	profilePath := filepath.Join(jailDir, "profile.sb")
	if err := os.WriteFile(profilePath, []byte(profile), 0o600); err != nil {
		_ = os.RemoveAll(jailDir)
		return nil, fmt.Errorf("write seatbelt profile: %w", err)
	}

	return &jailContext{
		sandboxExec: sbBin,
		profilePath: profilePath,
		jailDir:     jailDir,
		jailTmp:     jailTmp,
	}, nil
}

func (j *jailContext) cleanup() {
	if j != nil && j.jailDir != "" {
		_ = os.RemoveAll(j.jailDir)
	}
}
