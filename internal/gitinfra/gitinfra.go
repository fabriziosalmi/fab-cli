// Package gitinfra holds what fab has to know about the answers of git-infra.
package gitinfra

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Decommissioned says whether a repository is retired. git-infra leaves the field
// out of a repository in use and writes an object, with the date and the reason,
// for a retired one.
type Decommissioned bool

// UnmarshalJSON accepts the object, its absence and a plain boolean. Anything else
// is an error: a retired repository must never be read as one in use.
func (d *Decommissioned) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	switch {
	case bytes.Equal(data, []byte("null")), bytes.Equal(data, []byte("false")):
		*d = false
	case bytes.Equal(data, []byte("true")), len(data) > 0 && data[0] == '{':
		*d = true
	default:
		return fmt.Errorf("decommissioned: want an object, a boolean or nothing, got %s", data)
	}
	return nil
}

var _ json.Unmarshaler = (*Decommissioned)(nil)
