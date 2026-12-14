// Package netguard turns the airgap posture from a declaration into a limit the
// operating system enforces on child processes.
//
// On macOS every guarded child runs under a Seatbelt profile that denies
// outbound traffic to anything but loopback and unix sockets, DNS included.
// Where no kernel mechanism is available, children run unguarded and Status
// says so: callers must surface that instead of claiming "0 bytes".
package netguard

import (
	"errors"
	"net"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
)

// Absolute on purpose: a sandbox-exec found through PATH could be anything.
const sandboxExec = "/usr/bin/sandbox-exec"

// Level says who, if anyone, enforces the airgap on child processes.
type Level string

const (
	Kernel    Level = "kernel"    // fab wraps the child in a Seatbelt profile
	Inherited Level = "inherited" // fab itself already runs without outbound network
	Declared  Level = "declared"  // nothing enforces it: only the registry metadata does
)

// State is the enforcement available on this machine for this process.
type State struct {
	Level  Level  `json:"level"`
	Detail string `json:"detail"`
}

// Enforced reports whether a guarded child is really unable to reach the network.
func (s State) Enforced() bool { return s.Level == Kernel || s.Level == Inherited }

var status = sync.OnceValue(probe)

// Status probes the platform once and returns the enforcement level.
func Status() State { return status() }

func probe() State {
	if runtime.GOOS != "darwin" {
		if outboundDenied() {
			return State{Inherited, "fab already runs without outbound network"}
		}
		return State{Declared, "no kernel enforcement on " + runtime.GOOS + ": the airgap relies on each tool's declared network policy"}
	}
	// Seatbelt profiles do not nest, so this fails when fab is itself sandboxed.
	err := exec.Command(sandboxExec, "-p", "(version 1)(allow default)", "/usr/bin/true").Run()
	if err == nil {
		return State{Kernel, "macOS Seatbelt denies outbound traffic except loopback and unix sockets"}
	}
	if outboundDenied() {
		return State{Inherited, "fab already runs without outbound network"}
	}
	return State{Declared, "sandbox-exec is not usable here (" + err.Error() + "): the airgap relies on each tool's declared network policy"}
}

// outboundDenied connects a UDP socket to a documentation address (RFC 5737).
// A UDP connect sends no packet, but a sandbox refuses it with EPERM.
func outboundDenied() bool {
	c, err := net.Dial("udp", "192.0.2.1:9")
	if err == nil {
		_ = c.Close()
		return false
	}
	return errors.Is(err, syscall.EPERM)
}

// NoHandOff keeps a child from having macOS start something for it: "open" asks
// LaunchServices, and what starts that way is outside the profile.
const NoHandOff = "(deny lsopen)\n(deny job-creation)\n"

// Rules returns the Seatbelt rules that deny outbound traffic. allowLocal keeps
// loopback and unix sockets open (local daemons such as Docker stay reachable).
func Rules(allowLocal bool) string {
	var b strings.Builder
	b.WriteString("(deny network-outbound)\n")
	if allowLocal {
		b.WriteString("(allow network-outbound (remote ip \"localhost:*\"))\n")
		b.WriteString("(allow network-outbound (remote unix-socket))\n")
	}
	// These system daemons would otherwise reach the network on the child's behalf.
	b.WriteString("(deny network-outbound (literal \"/private/var/run/mDNSResponder\"))\n")
	b.WriteString("(deny mach-lookup (global-name \"com.apple.dnssd.service\") (global-name \"com.apple.nsurlsessiond\"))\n")
	b.WriteString(NoHandOff)
	return b.String()
}

// Seatbelt refuses to exec setuid binaries (ps, top), and log refuses to run
// inside it. The three are part of macOS, cannot open connections, and are
// needed by recipes, so they run outside it.
const sandboxExceptions = "(allow process-exec* (with no-sandbox) (literal \"/bin/ps\") (literal \"/usr/bin/top\") (literal \"/usr/bin/log\"))\n"

// isJobListing matches "launchctl list" and nothing else. launchctl does not
// work in any sandbox. It cannot be an exception in the profile, where every
// tool could use it to start a job outside the airgap: only this read-only
// command, when fab itself starts it, runs without the sandbox.
func isJobListing(bin string, args []string) bool {
	return bin == "/bin/launchctl" && len(args) == 1 && args[0] == "list"
}

// Wrap returns the command line that runs bin without outbound network. It
// returns the command unchanged when Status is not Kernel.
func Wrap(bin string, args []string) (string, []string) {
	if Status().Level != Kernel || isJobListing(bin, args) {
		return bin, args
	}
	profile := "(version 1)\n(allow default)\n" + Rules(true) + sandboxExceptions
	return sandboxExec, append([]string{"-p", profile, bin}, args...)
}
