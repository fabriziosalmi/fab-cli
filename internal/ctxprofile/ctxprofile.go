package ctxprofile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
)

const SchemaVersion = "fab-contexts-v1"

type Profile struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	SecretRefs  map[string]string `json:"secret_refs,omitempty"`
}

type Store struct {
	Schema   string             `json:"schema"`
	Active   string             `json:"active,omitempty"`
	Profiles map[string]Profile `json:"profiles"`
}

func Load(configDir string) (*Store, error) {
	st := &Store{
		Schema:   SchemaVersion,
		Profiles: make(map[string]Profile),
	}
	root, err := os.OpenRoot(configDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return st, nil
		}
		return nil, err
	}
	defer root.Close()

	data, err := root.ReadFile("contexts.json")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return st, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("parse contexts.json: %w", err)
	}
	if st.Schema != SchemaVersion {
		return nil, fmt.Errorf("unsupported contexts.json schema %q", st.Schema)
	}
	if st.Profiles == nil {
		st.Profiles = make(map[string]Profile)
	}
	return st, nil
}

// Save writes the store in one step, so a reader never sees half of it.
func Save(configDir string, st *Store) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return err
	}
	st.Schema = SchemaVersion
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(configDir, ".contexts.json.*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // nothing is left there after the rename
	_, err = tmp.Write(append(data, '\n'))
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(configDir, "contexts.json"))
}

// Update changes the store while no other fab does, so that two commands at the
// same time both keep their change.
func Update(configDir string, change func(*Store) error) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(configDir, ".contexts.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close() // closing releases the lock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	st, err := Load(configDir)
	if err != nil {
		return err
	}
	if err := change(st); err != nil {
		return err
	}
	return Save(configDir, st)
}

var (
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	refRe    = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://\S+$`)

	// secretKeyTokens make a key secret wherever they are in it.
	secretKeyTokens = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "PASSPHRASE", "API_KEY", "APIKEY", "PRIVATE_KEY"}
	// secretKeyWords do it only as a whole word: PATH is not a PAT.
	secretKeyWords = map[string]bool{
		"PASS": true, "PWD": true, "PAT": true, "KEY": true, "KEYS": true, "CREDENTIAL": true, "CREDENTIALS": true,
		"CREDS": true, "AUTH": true, "COOKIE": true, "JWT": true, "BEARER": true,
	}
	// plainKeyEndings say that the value is about the secret and is not it:
	// SSH_KEY_PATH, AUTH_URL.
	plainKeyEndings = map[string]bool{"PATH": true, "FILE": true, "DIR": true, "URL": true, "HOST": true, "NAME": true, "ID": true, "USER": true, "METHOD": true, "TYPE": true}

	// secretValueRe has the credentials that can be told by their shape.
	secretValueRe = regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_|glpat-|sk[-_]|rk_live_|xox[a-z]-|hf_|npm_|pypi-|dckr_pat_|shp[a-z]{2}_|AGE-SECRET-KEY-)[A-Za-z0-9_-]{6,}` +
		`|\b(?:AKIA|ASIA)[A-Z0-9]{12,}|\bAIza[A-Za-z0-9_-]{20,}|\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+|-----BEGIN [A-Z ]*PRIVATE KEY` +
		`|://[^/\s:@]*:[^/\s@]+@`)
	opaqueRe = regexp.MustCompile(`[A-Za-z0-9+/_-]{32,}={0,2}`)
)

// LooksSecret reports whether value has the shape of a credential: a known
// prefix, a private key, a URL with a password, a long random string. A digest in
// hexadecimal is not one.
func LooksSecret(value string) bool {
	if secretValueRe.MatchString(value) {
		return true
	}
	for _, w := range opaqueRe.FindAllString(value, -1) {
		if strings.ContainsAny(w, "0123456789") && strings.ToLower(w) != w && strings.ToUpper(w) != w && !strings.Contains(w, "/") {
			return true
		}
	}
	return false
}

func secretKey(key string) bool {
	up := strings.ToUpper(key)
	for _, tok := range secretKeyTokens {
		if strings.Contains(up, tok) {
			return true
		}
	}
	words := strings.Split(up, "_")
	if plainKeyEndings[words[len(words)-1]] {
		return false
	}
	for _, w := range words {
		if secretKeyWords[w] && up != "PWD" {
			return true
		}
	}
	return false
}

// ValidateNonSecretEnv rejects what looks like a plaintext secret, by its key or
// by its value: secrets are only recorded as references, in SecretRefs. The
// message never repeats the value.
func ValidateNonSecretEnv(key, value string) error {
	if !envKeyRe.MatchString(key) {
		return fmt.Errorf("%q is not the name of an environment variable", key)
	}
	if secretKey(key) || LooksSecret(value) {
		return fmt.Errorf("refusing to store %s in plaintext, it looks like a secret; use --secret-ref %s=<provider://path> instead", key, key)
	}
	return nil
}

// ValidateSecretRef accepts where a secret is, and not the secret.
func ValidateSecretRef(key, ref string) error {
	if !envKeyRe.MatchString(key) {
		return fmt.Errorf("%q is not the name of an environment variable", key)
	}
	if !refRe.MatchString(ref) || LooksSecret(ref) {
		return fmt.Errorf("--secret-ref %s wants the place of the secret, such as infisical://project/name or file://~/path, and not the secret", key)
	}
	return nil
}

// Masked stands for a value that should not be in the file.
const Masked = "[hidden]"

// Masked returns the profile as it can be shown: a secret that an older version or
// an editor put in the file does not come out of it.
func (p Profile) Masked() Profile {
	mask := func(in map[string]string, bad func(k, v string) error) map[string]string {
		out := make(map[string]string, len(in))
		for k, v := range in {
			if bad(k, v) != nil {
				v = Masked
			}
			out[k] = v
		}
		return out
	}
	p.Env = mask(p.Env, ValidateNonSecretEnv)
	p.SecretRefs = mask(p.SecretRefs, ValidateSecretRef)
	if LooksSecret(p.Description) {
		p.Description = Masked
	}
	return p
}

// Outline is what a model is told about a profile: names, and no value.
type Outline struct {
	Name       string   `json:"name"`
	Active     bool     `json:"active"`
	Env        []string `json:"env,omitempty"`
	SecretRefs []string `json:"secret_refs,omitempty"`
}

// Outline returns the profile called name.
func (s *Store) Outline(name string) (Outline, bool) {
	p, ok := s.Profiles[name]
	return Outline{
		Name: name, Active: ok && name == s.Active,
		Env: slices.Sorted(maps.Keys(p.Env)), SecretRefs: slices.Sorted(maps.Keys(p.SecretRefs)),
	}, ok
}

// SortedNames returns profile names in deterministic alphabetical order.
func (s *Store) SortedNames() []string {
	names := make([]string, 0, len(s.Profiles))
	for k := range s.Profiles {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// ActiveEnvForTool returns sorted KEY=VALUE pairs from the active profile that
// match the tool's envPrefix (or all non-secret vars if envPrefix is empty).
func ActiveEnvForTool(configDir, envPrefix string) ([]string, error) {
	st, err := Load(configDir)
	if err != nil || st.Active == "" {
		return nil, err
	}
	p, ok := st.Profiles[st.Active]
	if !ok {
		return nil, nil
	}
	keys := make([]string, 0, len(p.Env))
	for k := range p.Env {
		if envPrefix == "" || strings.HasPrefix(k, envPrefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+p.Env[k])
	}
	return out, nil
}
