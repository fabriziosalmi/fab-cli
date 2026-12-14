package posture

import (
	"fmt"
	"os"
	"strings"
)

// Mode represents the network posture of a fab invocation.
type Mode string

const (
	Airgap  Mode = "airgap"
	Airlock Mode = "airlock"
	Online  Mode = "online"
)

// Resolve determines the active network posture.
// Default is always Airgap (0 bytes on the network).
func Resolve(onlineFlag bool) Mode {
	if onlineFlag {
		return Online
	}
	v := strings.TrimSpace(strings.ToLower(os.Getenv("FAB_ONLINE")))
	if v == "1" || v == "true" || v == "yes" {
		return Online
	}
	return Airgap
}

// CheckNetwork enforces the posture contract for a tool or operation
// with the given network declaration ("offline", "optional", "required").
func CheckNetwork(mode Mode, requirement string) error {
	if requirement == "required" && mode == Airgap {
		return fmt.Errorf("blocked by airgap posture: pass --online or set FAB_ONLINE=1 to allow network access")
	}
	return nil
}
