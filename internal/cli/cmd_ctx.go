package cli

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/ctxprofile"
	"github.com/fabriziosalmi/fab-cli/internal/names"
	"github.com/fabriziosalmi/fab-cli/internal/output"
	"github.com/fabriziosalmi/fab-cli/internal/posture"
	"github.com/fabriziosalmi/fab-cli/internal/registry"
)

func cmdCtx(streams IO, opts Options, mode posture.Mode, args []string) int {
	cfgDir := opts.ConfigDir
	if cfgDir == "" {
		cfgDir = registry.DefaultConfigDir()
	}
	st, err := ctxprofile.Load(cfgDir)
	if err != nil {
		return emitError(streams, opts.JSON, "ctx", mode, output.ErrRuntime, err.Error())
	}
	for name, p := range st.Profiles {
		st.Profiles[name] = p.Masked() // only for the output: a change loads the file again
	}

	sub := "list"
	var rest []string
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}

	switch sub {
	case "list":
		if len(rest) > 0 {
			return emitError(streams, opts.JSON, "ctx", mode, output.ErrUsage, unknownArg(rest[0], "ctx list"))
		}
		return ctxList(streams, opts.JSON, mode, st)
	case "current":
		return ctxCurrent(streams, opts.JSON, mode, st)
	case "unset":
		return ctxUnset(streams, opts.JSON, mode, cfgDir)
	case "use":
		return ctxUse(streams, opts.JSON, mode, cfgDir, rest)
	case "show":
		return ctxShow(streams, opts.JSON, mode, st, rest)
	case "set":
		return ctxSet(streams, opts.JSON, mode, cfgDir, rest)
	default:
		return emitError(streams, opts.JSON, "ctx", mode, output.ErrUsage, fmt.Sprintf("unknown ctx subcommand %q (expected list|current|use|unset|show|set)", sub))
	}
}

func ctxList(streams IO, asJSON bool, mode posture.Mode, st *ctxprofile.Store) int {
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ctx", OK: true, Posture: mode, Data: st})
		return 0
	}
	names := st.SortedNames()
	if len(names) == 0 {
		fmt.Fprintln(streams.Stdout, "no profiles configured (use 'fab ctx set <name> --env K=V')")
		return 0
	}
	for _, n := range names {
		mark := " "
		if n == st.Active {
			mark = "*"
		}
		p := st.Profiles[n]
		fmt.Fprintf(streams.Stdout, "%s %-16s env=%d secret_refs=%d %s\n", mark, n, len(p.Env), len(p.SecretRefs), p.Description)
	}
	return 0
}

func ctxCurrent(streams IO, asJSON bool, mode posture.Mode, st *ctxprofile.Store) int {
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ctx", OK: true, Posture: mode, Data: map[string]string{"active": st.Active}})
		return 0
	}
	if st.Active == "" {
		fmt.Fprintln(streams.Stdout, "active: (none)")
	} else {
		fmt.Fprintf(streams.Stdout, "active: %s\n", st.Active)
	}
	return 0
}

func ctxUnset(streams IO, asJSON bool, mode posture.Mode, cfgDir string) int {
	err := ctxprofile.Update(cfgDir, func(st *ctxprofile.Store) error {
		st.Active = ""
		return nil
	})
	if err != nil {
		return emitError(streams, asJSON, "ctx", mode, output.ErrRuntime, err.Error())
	}
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ctx", OK: true, Posture: mode, Data: map[string]string{"active": ""}})
		return 0
	}
	fmt.Fprintln(streams.Stdout, "active profile cleared")
	return 0
}

func ctxUse(streams IO, asJSON bool, mode posture.Mode, cfgDir string, rest []string) int {
	if len(rest) != 1 {
		return emitError(streams, asJSON, "ctx", mode, output.ErrUsage, "usage: fab ctx use <name>")
	}
	name := rest[0]
	found := true
	err := ctxprofile.Update(cfgDir, func(st *ctxprofile.Store) error {
		if _, found = st.Profiles[name]; !found {
			return fmt.Errorf("profile %q not found", name)
		}
		st.Active = name
		return nil
	})
	if !found {
		return emitError(streams, asJSON, "ctx", mode, output.ErrUsage, err.Error())
	}
	if err != nil {
		return emitError(streams, asJSON, "ctx", mode, output.ErrRuntime, err.Error())
	}
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ctx", OK: true, Posture: mode, Data: map[string]string{"active": name}})
		return 0
	}
	fmt.Fprintf(streams.Stdout, "switched active profile to %s\n", name)
	return 0
}

func ctxShow(streams IO, asJSON bool, mode posture.Mode, st *ctxprofile.Store, rest []string) int {
	name := st.Active
	if len(rest) > 0 {
		name = rest[0]
	}
	p, ok := st.Profiles[name]
	if !ok {
		return emitError(streams, asJSON, "ctx", mode, output.ErrUsage, fmt.Sprintf("profile %q not found", name))
	}
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ctx", OK: true, Posture: mode, Data: p})
		return 0
	}
	fmt.Fprintf(streams.Stdout, "profile: %s (%s)\n", p.Name, p.Description)
	for _, k := range slices.Sorted(maps.Keys(p.Env)) {
		fmt.Fprintf(streams.Stdout, "  env: %s=%s\n", k, p.Env[k])
	}
	for _, k := range slices.Sorted(maps.Keys(p.SecretRefs)) {
		fmt.Fprintf(streams.Stdout, "  secret_ref: %s -> %s\n", k, p.SecretRefs[k])
	}
	return 0
}

func ctxSet(streams IO, asJSON bool, mode posture.Mode, cfgDir string, rest []string) int {
	if len(rest) < 1 {
		return emitError(streams, asJSON, "ctx", mode, output.ErrUsage, "usage: fab ctx set <name> [--desc TEXT] [--env K=V]... [--secret-ref K=REF]...")
	}
	name := rest[0]
	if err := names.Check("profile name", name); err != nil {
		return emitError(streams, asJSON, "ctx", mode, output.ErrUsage, err.Error())
	}
	var p ctxprofile.Profile
	var usage error
	err := ctxprofile.Update(cfgDir, func(st *ctxprofile.Store) error {
		p = st.Profiles[name]
		p.Name = name
		if p.Env == nil {
			p.Env = make(map[string]string)
		}
		if p.SecretRefs == nil {
			p.SecretRefs = make(map[string]string)
		}
		if usage = applyCtxSetFlags(&p, rest[1:]); usage != nil {
			return usage
		}
		st.Profiles[name] = p
		return nil
	})
	if usage != nil {
		return emitError(streams, asJSON, "ctx", mode, output.ErrUsage, usage.Error())
	}
	if err != nil {
		return emitError(streams, asJSON, "ctx", mode, output.ErrRuntime, err.Error())
	}
	p = p.Masked()
	if asJSON {
		_ = output.WriteJSON(streams.Stdout, output.Envelope{Command: "ctx", OK: true, Posture: mode, Data: p})
		return 0
	}
	fmt.Fprintf(streams.Stdout, "saved profile %s (env=%d, secret_refs=%d)\n", name, len(p.Env), len(p.SecretRefs))
	return 0
}

func applyCtxSetFlags(p *ctxprofile.Profile, args []string) error {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--desc":
			if i+1 >= len(args) {
				return fmt.Errorf("--desc requires a value")
			}
			i++
			if ctxprofile.LooksSecret(args[i]) {
				return fmt.Errorf("--desc looks like it holds a secret, and a description is shown")
			}
			p.Description = args[i]
		case "--env":
			if i+1 >= len(args) {
				return fmt.Errorf("--env requires KEY=VALUE")
			}
			i++
			k, v, ok := strings.Cut(args[i], "=")
			if !ok {
				return fmt.Errorf("--env wants KEY=VALUE")
			}
			if err := ctxprofile.ValidateNonSecretEnv(k, v); err != nil {
				return err
			}
			p.Env[k] = v
		case "--secret-ref":
			if i+1 >= len(args) {
				return fmt.Errorf("--secret-ref requires KEY=REF")
			}
			i++
			k, ref, ok := strings.Cut(args[i], "=")
			if !ok {
				return fmt.Errorf("--secret-ref wants KEY=REF")
			}
			if err := ctxprofile.ValidateSecretRef(k, ref); err != nil {
				return err
			}
			p.SecretRefs[k] = ref
		default:
			return fmt.Errorf("unknown flag %q for ctx set", args[i])
		}
	}
	return nil
}
