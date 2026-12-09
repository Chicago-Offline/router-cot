// Package telemetry samples router state for the optional <__routercot> CoT
// detail: uptime, load, memory, temperature, addresses, Wi-Fi clients, uplink
// signal and interface byte counters. See D12 in docs/research.md.
//
// The rule is the one the GNSS path already follows: a value that cannot be
// read is absent, never zero and never a guess. Every reading therefore
// carries its own validity, and consumers emit only what is valid.
package telemetry

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Field names one opt-in group of readings. Nothing is sampled or sent unless
// the operator lists it, because several of these describe the network rather
// than the node and go to everyone who receives the event.
type Field string

const (
	Uptime      Field = "uptime"
	Load        Field = "load"
	Memory      Field = "memory"
	Temperature Field = "temperature"
	LANIP       Field = "lan_ip"
	Clients     Field = "clients"
	Uplink      Field = "uplink"
	Traffic     Field = "traffic"
	WANIP       Field = "wan_ip"
)

// All lists every field in the order they are documented and logged.
var All = []Field{Uptime, Load, Memory, Temperature, LANIP, Clients, Uplink, Traffic, WANIP}

// Names lists every valid field name, comma-separated.
func Names() string {
	names := make([]string, len(All))
	for i, f := range All {
		names[i] = string(f)
	}
	return strings.Join(names, ",")
}

// Fields is the set the operator enabled.
type Fields map[Field]bool

// ParseFields validates operator-supplied names.
//
// There is deliberately no "all": the set includes addresses, and a shorthand
// would let a later release widen what an existing configuration discloses.
func ParseFields(names []string) (Fields, error) {
	known := make(Fields, len(All))
	for _, f := range All {
		known[f] = true
	}
	out := Fields{}
	for _, n := range names {
		f := Field(strings.ToLower(strings.TrimSpace(n)))
		if !known[f] {
			return nil, fmt.Errorf("unknown field %q (valid: %s)", n, Names())
		}
		out[f] = true
	}
	return out, nil
}

// Has reports whether f is enabled.
func (fs Fields) Has(f Field) bool { return fs[f] }

// String lists the enabled fields in canonical order.
func (fs Fields) String() string {
	var names []string
	for _, f := range All {
		if fs[f] {
			names = append(names, string(f))
		}
	}
	return strings.Join(names, ",")
}

// Snapshot is one sample. Each group has a Valid flag; a false flag means
// "not enabled or not readable", and the value beside it is meaningless.
type Snapshot struct {
	Uptime      time.Duration
	UptimeValid bool

	Load1, Load5, Load15 float64
	LoadValid            bool

	// MemUsedPct is (MemTotal - MemAvailable) / MemTotal, the kernel's own
	// estimate of memory that cannot be reclaimed, as a percentage.
	MemUsedPct float64
	MemValid   bool

	// TempC is the hottest thermal zone, in degrees Celsius.
	TempC     float64
	TempValid bool

	// WifiClients counts stations associated to this router's AP-mode
	// interfaces. Wired clients are not counted.
	WifiClients      int
	WifiClientsValid bool

	// LAN holds the interfaces the daemon publishes on. Uplink is the
	// interface carrying the IPv4 default route, nil when there is none.
	LAN    []Iface
	Uplink *Iface
}

// Iface is what is known about one network interface.
type Iface struct {
	Name string

	// IP is the interface's own IPv4 address, empty when not enabled or
	// not assigned. For the uplink this is the address the upstream
	// network gave us, which behind NAT is not a public address.
	IP string

	// RSSI is the received signal in dBm, for a wireless uplink only.
	RSSI      int
	RSSIValid bool

	RxBytes, TxBytes uint64
	TrafficValid     bool
}

// Empty reports whether the snapshot carries nothing worth sending.
func (s Snapshot) Empty() bool {
	return !s.UptimeValid && !s.LoadValid && !s.MemValid && !s.TempValid &&
		!s.WifiClientsValid && len(s.LAN) == 0 && s.Uplink == nil
}

// Summary renders the snapshot for a human, one topic per line. It is what
// goes in CoT remarks, which is the only place a stock TAK client shows it.
func (s Snapshot) Summary() string {
	var lines []string

	var sys []string
	if s.UptimeValid {
		sys = append(sys, "up "+formatUptime(s.Uptime))
	}
	if s.LoadValid {
		sys = append(sys, "load "+strconv.FormatFloat(s.Load1, 'f', 2, 64))
	}
	if s.MemValid {
		sys = append(sys, fmt.Sprintf("mem %.0f%%", s.MemUsedPct))
	}
	if s.TempValid {
		sys = append(sys, fmt.Sprintf("%.0fC", s.TempC))
	}
	if s.WifiClientsValid {
		sys = append(sys, fmt.Sprintf("wifi clients %d", s.WifiClients))
	}
	if len(sys) > 0 {
		lines = append(lines, strings.Join(sys, " | "))
	}

	for _, l := range s.LAN {
		lines = append(lines, "lan "+l.summary())
	}
	if s.Uplink != nil {
		lines = append(lines, "uplink "+s.Uplink.summary())
	}
	return strings.Join(lines, "\n")
}

func (i Iface) summary() string {
	parts := []string{i.Name}
	if i.RSSIValid {
		parts = append(parts, fmt.Sprintf("%ddBm", i.RSSI))
	}
	if i.IP != "" {
		parts = append(parts, i.IP)
	}
	if i.TrafficValid {
		parts = append(parts, "rx "+formatBytes(i.RxBytes), "tx "+formatBytes(i.TxBytes))
	}
	return strings.Join(parts, " ")
}

// formatUptime keeps the two most significant units: 42s, 53m, 4h12m, 3d4h.
func formatUptime(d time.Duration) string {
	sec := int64(d / time.Second)
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm", sec/60)
	case sec < 86400:
		return fmt.Sprintf("%dh%dm", sec/3600, sec%3600/60)
	default:
		return fmt.Sprintf("%dd%dh", sec/86400, sec%86400/3600)
	}
}

// formatBytes renders a counter in binary units to about two significant
// figures: 512B, 1.2G, 128M.
func formatBytes(n uint64) string {
	const units = "KMGTPE"
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	v := float64(n)
	u := -1
	// Compare the rounded value so 1023.9K becomes 1.0M rather than 1024K.
	for math.Round(v) >= 1024 && u < len(units)-1 {
		v /= 1024
		u++
	}
	// Likewise decide the form after rounding: 9.96 prints as 10M, not 10.0M.
	if r := math.Round(v*10) / 10; r < 10 {
		return strconv.FormatFloat(r, 'f', 1, 64) + string(units[u])
	}
	return strconv.FormatFloat(math.Round(v), 'f', 0, 64) + string(units[u])
}
