package smart

import (
	"cmp"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/fabriziosalmi/fab-cli/internal/knowledge"
)

type CIDRInfo struct {
	Input      string `json:"input"`
	Network    string `json:"network"`
	Broadcast  string `json:"broadcast,omitempty"`
	FirstHost  string `json:"first_host"`
	LastHost   string `json:"last_host"`
	Netmask    string `json:"netmask,omitempty"`
	PrefixBits int    `json:"prefix_bits"`
	// TotalAddrs is left out when it does not fit: Total always says it.
	TotalAddrs  uint64 `json:"total_addrs,omitempty"`
	UsableHosts uint64 `json:"usable_hosts,omitempty"`
	Total       string `json:"total"`
	Version     int    `json:"ip_version"`
}

type CronInfo struct {
	Expression string `json:"expression"`
	Minute     string `json:"minute"`
	Hour       string `json:"hour"`
	DayOfMonth string `json:"day_of_month"`
	Month      string `json:"month"`
	DayOfWeek  string `json:"day_of_week"`
	Summary    string `json:"summary"`
}

type Result struct {
	Kind  string               `json:"kind"` // port, cidr, cron
	Ports []knowledge.PortInfo `json:"ports,omitempty"`
	CIDR  *CIDRInfo            `json:"cidr,omitempty"`
	Cron  *CronInfo            `json:"cron,omitempty"`
}

// Detect inspects a single CLI argument and returns a deterministic offline
// smart-dispatch result when it matches a TCP/UDP port, IPv4/IPv6 CIDR, or 5-field cron.
func Detect(arg string) (*Result, bool) {
	s := strings.TrimSpace(arg)
	if s == "" {
		return nil, false
	}

	// 1. Numeric port (1..65535)
	if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= 65535 {
		ports := knowledge.LookupPort(s)
		if len(ports) > 0 {
			return &Result{Kind: "port", Ports: ports}, true
		}
		return &Result{
			Kind:  "port",
			Ports: []knowledge.PortInfo{{Port: n, Proto: "TCP/UDP", Service: "unassigned/custom", Description: "No built-in entry for this port"}},
		}, true
	}

	// 2. CIDR notation (e.g. 10.0.0.0/24 or 2001:db8::/32)
	if strings.Contains(s, "/") {
		if info, ok := parseCIDR(s); ok {
			return &Result{Kind: "cidr", CIDR: info}, true
		}
	}

	// 3. 5-field cron expression (e.g. "*/5 * * * *")
	if info, ok := parseCron(s); ok {
		return &Result{Kind: "cron", Cron: info}, true
	}

	return nil, false
}

func parseCIDR(s string) (*CIDRInfo, bool) {
	pfx, err := netip.ParsePrefix(s)
	if err != nil {
		return nil, false
	}
	masked := pfx.Masked()
	bits := masked.Bits()
	addr := masked.Addr()

	if addr.Is4() {
		a4 := addr.As4()
		netInt := uint32(a4[0])<<24 | uint32(a4[1])<<16 | uint32(a4[2])<<8 | uint32(a4[3])
		hostBits := uint(32 - bits)
		var mask uint32
		if bits > 0 {
			mask = ^uint32(0) << hostBits
		}
		bcastInt := netInt | ^mask
		total := uint64(1) << hostBits
		usable := total
		firstInt, lastInt := netInt, bcastInt
		if bits <= 30 {
			usable = total - 2
			firstInt = netInt + 1
			lastInt = bcastInt - 1
		}
		return &CIDRInfo{
			Input:       s,
			Network:     uint32ToIP(netInt),
			Broadcast:   uint32ToIP(bcastInt),
			FirstHost:   uint32ToIP(firstInt),
			LastHost:    uint32ToIP(lastInt),
			Netmask:     uint32ToIP(mask),
			PrefixBits:  bits,
			TotalAddrs:  total,
			UsableHosts: usable,
			Total:       strconv.FormatUint(total, 10),
			Version:     4,
		}, true
	}

	last := addr.As16()
	for i := bits; i < 128; i++ {
		last[i/8] |= 1 << (7 - i%8)
	}
	info := &CIDRInfo{
		Input:      s,
		Network:    addr.String(),
		FirstHost:  addr.String(),
		LastHost:   netip.AddrFrom16(last).String(),
		PrefixBits: bits,
		Total:      fmt.Sprintf("2^%d", 128-bits),
		Version:    6,
	}
	if bits > 64 {
		info.TotalAddrs = 1 << (128 - bits)
		info.UsableHosts = info.TotalAddrs
	}
	return info, true
}

func uint32ToIP(v uint32) string {
	return fmt.Sprintf("%d.%d.%d.%d", byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

var cronFields = [5]struct {
	name   string
	lo, hi int
}{{"minute", 0, 59}, {"hour", 0, 23}, {"day of month", 1, 31}, {"month", 1, 12}, {"day of week", 0, 7}}

// CronProblem explains what is wrong with something written as a cron
// expression. It returns nothing when s is valid or is not one.
func CronProblem(s string) string {
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return ""
	}
	numbers := withoutNames(fields)
	if strings.Trim(strings.Join(numbers, ""), "0123456789*/,-") != "" {
		return ""
	}
	for i, f := range numbers {
		if c := cronFields[i]; !validCronField(f, c.lo, c.hi) {
			return fmt.Sprintf("%q is not a valid %s (%d-%d)", fields[i], c.name, c.lo, c.hi)
		}
	}
	return ""
}

func parseCron(s string) (*CronInfo, bool) {
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return nil, false
	}
	numbers := withoutNames(fields)
	for i, f := range numbers {
		if !validCronField(f, cronFields[i].lo, cronFields[i].hi) {
			return nil, false
		}
	}
	minDesc := describeField(fields[0], "minute")
	hrDesc := describeField(fields[1], "hour")
	domDesc := describeField(fields[2], "day of month")
	monDesc := describeField(fields[3], "month")
	dowDesc := describeField(fields[4], "day of week")

	days := domDesc + ", " + monDesc + ", " + dowDesc
	if !strings.HasPrefix(fields[2], "*") && !strings.HasPrefix(fields[4], "*") {
		// The one rule of cron that nobody expects: with both, either is enough.
		days = monDesc + ", " + domDesc + " or " + dowDesc + " (either one is enough)"
	}
	summary := fmt.Sprintf("Runs %s, %s, %s", minDesc, hrDesc, days)
	return &CronInfo{
		Expression: strings.Join(fields, " "),
		Minute:     minDesc,
		Hour:       hrDesc,
		DayOfMonth: domDesc,
		Month:      monDesc,
		DayOfWeek:  dowDesc,
		Summary:    summary,
	}, true
}

// validCronField accepts *, n, a-b and comma lists of them, each with an
// optional /step, and checks every number against the range of the field.
func validCronField(field string, lo, hi int) bool {
	for _, part := range strings.Split(field, ",") {
		base, step, hasStep := strings.Cut(part, "/")
		if hasStep {
			if n, err := strconv.Atoi(step); err != nil || n < 1 || n > hi {
				return false
			}
		}
		if base == "*" {
			continue
		}
		from, to, isRange := strings.Cut(base, "-")
		a, err := strconv.Atoi(from)
		if err != nil || a < lo || a > hi {
			return false
		}
		if isRange {
			if b, err := strconv.Atoi(to); err != nil || b < a || b > hi {
				return false
			}
		}
	}
	return true
}

var plurals = map[string]string{"day of month": "days of the month", "day of week": "days of the week"}

func describeField(val, unit string) string {
	if val == "*" {
		return "every " + unit
	}
	if step, ok := strings.CutPrefix(val, "*/"); ok && strings.Trim(step, "0123456789") == "" {
		if step == "1" {
			return "every " + unit
		}
		return fmt.Sprintf("every %s %s", step, cmp.Or(plurals[unit], unit+"s"))
	}
	return fmt.Sprintf("at %s %s", unit, val)
}

var cronNames = map[int][]string{
	3: {"", "jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"},
	4: {"sun", "mon", "tue", "wed", "thu", "fri", "sat"},
}

var cronWordRe = regexp.MustCompile(`\b[A-Za-z]+\b`)

// withoutNames writes the months and the days of the week as numbers.
func withoutNames(fields []string) []string {
	out := slices.Clone(fields)
	for i, names := range cronNames {
		out[i] = cronWordRe.ReplaceAllStringFunc(out[i], func(w string) string {
			if n := slices.Index(names, strings.ToLower(w)); n >= 0 {
				return strconv.Itoa(n)
			}
			return w
		})
	}
	return out
}
