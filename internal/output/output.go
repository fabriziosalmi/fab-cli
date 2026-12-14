package output

import (
	"encoding/json"
	"io"

	"github.com/fabriziosalmi/fab-cli/internal/posture"
)

const SchemaVersion = "fab-cli-v1"

const (
	ErrUsage           = "ERR_USAGE"
	ErrAirgapBlocked   = "ERR_AIRGAP_BLOCKED"
	ErrToolMissing     = "ERR_TOOL_MISSING"
	ErrRegistryInvalid = "ERR_REGISTRY_INVALID"
	ErrRuntime         = "ERR_RUNTIME"
	// ErrVerdict says that the command did its work and the answer is no: the gate
	// failed, nothing matched, the receipt is not valid. The reason is in data.
	ErrVerdict = "ERR_VERDICT"
)

type ErrorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Hint is the next command to try, when there is one.
	Hint string `json:"hint,omitempty"`
}

type Envelope struct {
	Schema  string       `json:"schema"`
	Command string       `json:"command"`
	OK      bool         `json:"ok"`
	Posture posture.Mode `json:"posture"`
	Data    any          `json:"data,omitempty"`
	Error   *ErrorInfo   `json:"error"`
}

func WriteJSON(w io.Writer, env Envelope) error {
	env.Schema = SchemaVersion
	if !env.OK && env.Error == nil {
		env.Error = &ErrorInfo{Code: ErrVerdict, Message: "the command ran and its result is negative: see data"}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(env)
}
