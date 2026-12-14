// Package names says what may be a name in fab: of a tool, an alias, a recipe, a
// domain or a data pack.
package names

import (
	"fmt"
	"regexp"
)

var word = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Check refuses a name that is more than a word. fab prints these names in the
// completion script, which the shell of the user runs.
func Check(what, name string) error {
	if !word.MatchString(name) {
		return fmt.Errorf("invalid %s %q: letters, digits, dot, dash and underscore only", what, name)
	}
	return nil
}
