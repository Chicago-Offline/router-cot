// Package transport sends CoT datagrams to ATAK over the serverless SA
// multicast group, and optionally to explicit unicast peers.
//
// 🔴 The central rule here is that multicast egress is always pinned to a
// named interface. An unpinned write to 239.2.3.1 is resolved by the ordinary
// unicast routing table, which gives two failure modes, both observed in
// OpenMANET's openmanetd (see docs/research.md):
//
//   - a node with no uplink fails outright with "network is unreachable",
//     because there is no default route to hang the multicast send off;
//   - a node *with* a WAN uplink succeeds, and sends the operator's position
//     out of the WAN interface to whatever is upstream.
//
// The second is the dangerous one: it looks like it works. So this package
// has no code path that sends multicast without IP_MULTICAST_IF set.
package transport

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// Defaults for the ATAK serverless situational-awareness group.
const (
	DefaultGroup = "239.2.3.1"
	DefaultPort  = 6969

	// DefaultTTL matches openmanetd. 1 would be the cautious choice, but a
	// mesh with an intermediate hop needs room; 64 is what ATAK's own
	// traffic uses.
	DefaultTTL = 64
)

// Config describes where datagrams go.
type Config struct {
	// Group and Port address the multicast destination.
	Group string
	Port  int

	// Interfaces names the egress interfaces for multicast. Each named
	// interface gets its own pinned socket and its own copy of every
	// datagram.
	//
	// There is no implicit default here on purpose: either name the
	// interfaces or set AutoInterfaces and accept what that means.
	Interfaces []string

	// AutoInterfaces fans out across every eligible interface instead of a
	// named list.
	//
	// 🔴 This includes the WAN. It is not the default, and the daemon
	// should not enable it without the operator asking, because the whole
	// point of a serverless CoT router is that position data stays on the
	// local RF/LAN side.
	AutoInterfaces bool

	// ExcludeInterfaces removes names from the automatic selection. Ignored
	// when Interfaces is set.
	ExcludeInterfaces []string

	// TTL is the multicast hop limit. Zero means DefaultTTL.
	TTL int

	// Loopback controls IP_MULTICAST_LOOP.
	//
	// The kernel default is on, so a co-hosted ATAK or logger can see our
	// datagrams. We default it off: router-cot is send-only, nothing local
	// needs the echo, and dmr-cot's re-encode loop is a reminder of what
	// loopback costs when someone later adds a receive path.
	Loopback bool

	// Unicast lists extra "host:port" destinations, routed normally. Useful
	// for an ATAK client on a routed subnet that multicast will not reach.
	Unicast []string

	// Logf, when set, receives one line per recovered error.
	Logf func(format string, args ...any)
}

// Result reports what happened to one datagram.
type Result struct {
	// Sent names the destinations that accepted the write: interface names
	// for multicast, "host:port" for unicast.
	Sent []string
	// Failed maps the same keys to the error that destination returned.
	Failed map[string]error
}

// Delivered reports whether at least one destination accepted the datagram.
func (r Result) Delivered() bool { return len(r.Sent) > 0 }

func (r Result) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "sent=%v", r.Sent)
	if len(r.Failed) > 0 {
		keys := make([]string, 0, len(r.Failed))
		for k := range r.Failed {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString(" failed=[")
		for i, k := range keys {
			if i > 0 {
				b.WriteString(" ")
			}
			fmt.Fprintf(&b, "%s:%v", k, r.Failed[k])
		}
		b.WriteString("]")
	}
	return b.String()
}

// ErrNoDestinations means the configuration selected nowhere to send.
var ErrNoDestinations = errors.New("transport: no destinations configured")

// Sender holds one pinned socket per destination and redials lazily.
//
// Interfaces on a router come and go: a bridge is rebuilt on config reload, a
// USB tether appears, Wi-Fi restarts. A socket pinned to an interface that has
// gone away returns an error on write, so every write error closes that socket
// and the next Send tries to open it again. No background watcher, no netlink
// subscription, and no state that can disagree with the kernel.
type Sender struct {
	cfg   Config
	group *net.UDPAddr

	mu      sync.Mutex
	mcast   map[string]*net.UDPConn // keyed by interface name
	unicast map[string]*net.UDPConn // keyed by host:port
	closed  bool
}

// New validates cfg and returns a Sender. No sockets are opened yet; that
// happens on the first Send, so a Sender is usable before the network is.
func New(cfg Config) (*Sender, error) {
	if cfg.Group == "" {
		cfg.Group = DefaultGroup
	}
	if cfg.Port == 0 {
		cfg.Port = DefaultPort
	}
	if cfg.TTL == 0 {
		cfg.TTL = DefaultTTL
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, fmt.Errorf("transport: port %d out of range", cfg.Port)
	}
	if cfg.TTL < 1 || cfg.TTL > 255 {
		return nil, fmt.Errorf("transport: ttl %d out of range", cfg.TTL)
	}

	ip := net.ParseIP(cfg.Group).To4()
	if ip == nil {
		return nil, fmt.Errorf("transport: group %q is not an IPv4 address", cfg.Group)
	}
	if !ip.IsMulticast() {
		return nil, fmt.Errorf("transport: group %s is not multicast (expected 224.0.0.0/4)", ip)
	}

	for _, u := range cfg.Unicast {
		if _, _, err := net.SplitHostPort(u); err != nil {
			return nil, fmt.Errorf("transport: unicast destination %q: %w", u, err)
		}
	}

	if len(cfg.Interfaces) == 0 && !cfg.AutoInterfaces && len(cfg.Unicast) == 0 {
		return nil, ErrNoDestinations
	}

	return &Sender{
		cfg:     cfg,
		group:   &net.UDPAddr{IP: ip, Port: cfg.Port},
		mcast:   make(map[string]*net.UDPConn),
		unicast: make(map[string]*net.UDPConn),
	}, nil
}

// Group returns the resolved multicast destination.
func (s *Sender) Group() *net.UDPAddr { return s.group }

// Send writes payload to every configured destination.
//
// It returns a non-nil error only when nothing at all accepted the datagram.
// Partial delivery is normal on a multi-interface node — one radio down does
// not mean the position failed to go out — so the per-destination detail is in
// Result rather than in the error.
func (s *Sender) Send(payload []byte) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return Result{}, errors.New("transport: sender is closed")
	}

	res := Result{Failed: map[string]error{}}

	names, err := s.multicastInterfaces()
	if err != nil {
		res.Failed["<interfaces>"] = err
	}
	for _, name := range names {
		if err := s.sendMulticast(name, payload); err != nil {
			res.Failed[name] = err
			continue
		}
		res.Sent = append(res.Sent, name)
	}
	for _, dst := range s.cfg.Unicast {
		if err := s.sendUnicast(dst, payload); err != nil {
			res.Failed[dst] = err
			continue
		}
		res.Sent = append(res.Sent, dst)
	}

	if res.Delivered() {
		return res, nil
	}
	if len(res.Failed) == 0 {
		return res, ErrNoDestinations
	}
	return res, fmt.Errorf("transport: no destination accepted the datagram: %s", res)
}

func (s *Sender) sendMulticast(name string, payload []byte) error {
	conn, ok := s.mcast[name]
	if !ok {
		c, err := dialPinned(name, s.group, s.cfg.TTL, s.cfg.Loopback)
		if err != nil {
			return err
		}
		conn, s.mcast[name] = c, c
	}
	if _, err := conn.Write(payload); err != nil {
		// The interface may have been rebuilt underneath us. Drop the
		// socket so the next Send redials against current reality.
		conn.Close()
		delete(s.mcast, name)
		s.logf("multicast write on %s failed, will reopen: %v", name, err)
		return err
	}
	return nil
}

func (s *Sender) sendUnicast(dst string, payload []byte) error {
	conn, ok := s.unicast[dst]
	if !ok {
		addr, err := net.ResolveUDPAddr("udp4", dst)
		if err != nil {
			return err
		}
		c, err := net.DialUDP("udp4", nil, addr)
		if err != nil {
			return err
		}
		conn, s.unicast[dst] = c, c
	}
	if _, err := conn.Write(payload); err != nil {
		conn.Close()
		delete(s.unicast, dst)
		s.logf("unicast write to %s failed, will reopen: %v", dst, err)
		return err
	}
	return nil
}

// multicastInterfaces returns the egress interface names for this send.
func (s *Sender) multicastInterfaces() ([]string, error) {
	if len(s.cfg.Interfaces) > 0 {
		return s.cfg.Interfaces, nil
	}
	if !s.cfg.AutoInterfaces {
		return nil, nil
	}
	return EligibleInterfaces(s.cfg.ExcludeInterfaces)
}

// EligibleInterfaces lists interfaces that can carry IPv4 multicast right now.
//
// Eligibility is deliberately strict: up, multicast-capable, not loopback, not
// point-to-point, and holding at least one IPv4 address. A pinned socket needs
// a local IPv4 address to pin to, so an interface without one cannot be used
// no matter how up it is.
func EligibleInterfaces(exclude []string) ([]string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("transport: enumerate interfaces: %w", err)
	}
	skip := make(map[string]bool, len(exclude))
	for _, e := range exclude {
		skip[e] = true
	}

	var out []string
	for _, ifi := range ifaces {
		if skip[ifi.Name] {
			continue
		}
		if !eligible(ifi) {
			continue
		}
		if _, err := interfaceIPv4(ifi); err != nil {
			continue
		}
		out = append(out, ifi.Name)
	}
	sort.Strings(out)
	return out, nil
}

func eligible(ifi net.Interface) bool {
	if ifi.Flags&net.FlagUp == 0 {
		return false
	}
	if ifi.Flags&net.FlagMulticast == 0 {
		return false
	}
	if ifi.Flags&net.FlagLoopback != 0 {
		return false
	}
	if ifi.Flags&net.FlagPointToPoint != 0 {
		return false
	}
	return true
}

// interfaceIPv4 returns the first usable IPv4 address on ifi.
//
// Link-local 169.254.0.0/16 is skipped: pinning to an autoconfigured address
// means the interface has no real configuration yet, and a marker sourced from
// it is not reachable by anyone.
func interfaceIPv4(ifi net.Interface) (net.IP, error) {
	addrs, err := ifi.Addrs()
	if err != nil {
		return nil, fmt.Errorf("transport: addresses for %s: %w", ifi.Name, err)
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		default:
			continue
		}
		ip4 := ip.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
			continue
		}
		return ip4, nil
	}
	return nil, fmt.Errorf("transport: interface %s has no usable IPv4 address", ifi.Name)
}

// dialPinned opens a UDP socket whose multicast egress is fixed to one
// interface via IP_MULTICAST_IF.
//
// The socket options are applied from net.Dialer.Control, which the runtime
// calls after the socket exists but before bind and connect. That ordering is
// the whole trick: connect() performs a route lookup, so IP_MULTICAST_IF has
// to be in place first or the kernel resolves the group through the unicast
// table and the datagram leaves by the wrong interface.
//
// 🔴 The obvious implementation — ListenUDP to reserve a source address, set
// the options, then DialUDP using that same local address — fails on Linux
// with EADDRINUSE, because the listening socket still holds the port. It
// happened to work on darwin, so only the GL-MT3000 found it. Do not
// reintroduce the two-socket version.
func dialPinned(name string, group *net.UDPAddr, ttl int, loopback bool) (*net.UDPConn, error) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return nil, fmt.Errorf("transport: interface %s: %w", name, err)
	}
	if !eligible(*ifi) {
		return nil, fmt.Errorf("transport: interface %s is not up and multicast-capable (flags %s)", name, ifi.Flags)
	}
	src, err := interfaceIPv4(*ifi)
	if err != nil {
		return nil, err
	}

	d := net.Dialer{
		// Bind the source address too. IP_MULTICAST_IF is what selects
		// egress, but a matching source address keeps the datagram's src
		// field consistent with the interface it left by, which is what a
		// receiver uses to decide who to answer.
		LocalAddr: &net.UDPAddr{IP: src, Port: 0},
		Control: func(_, _ string, c syscall.RawConn) error {
			return setMulticastOptions(c, src, ttl, loopback)
		},
	}

	conn, err := d.Dial("udp4", group.String())
	if err != nil {
		return nil, fmt.Errorf("transport: dial %s via %s (src %s): %w", group, name, src, err)
	}
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		conn.Close()
		return nil, fmt.Errorf("transport: dial %s via %s returned %T, want *net.UDPConn", group, name, conn)
	}
	return udp, nil
}

// setMulticastOptions applies IP_MULTICAST_IF, _TTL and _LOOP to a raw socket.
func setMulticastOptions(rc syscall.RawConn, src net.IP, ttl int, loopback bool) error {
	var ip4 [4]byte
	copy(ip4[:], src.To4())

	loop := 0
	if loopback {
		loop = 1
	}

	var opErr error
	ctrlErr := rc.Control(func(fd uintptr) {
		h := int(fd)
		if err := syscall.SetsockoptInet4Addr(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, ip4); err != nil {
			opErr = fmt.Errorf("IP_MULTICAST_IF %s: %w", src, err)
			return
		}
		if err := syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, ttl); err != nil {
			opErr = fmt.Errorf("IP_MULTICAST_TTL %d: %w", ttl, err)
			return
		}
		if err := syscall.SetsockoptInt(h, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, loop); err != nil {
			opErr = fmt.Errorf("IP_MULTICAST_LOOP %d: %w", loop, err)
			return
		}
	})
	if ctrlErr != nil {
		return fmt.Errorf("socket control: %w", ctrlErr)
	}
	return opErr
}

// Close releases every socket. The Sender cannot be reused afterwards.
func (s *Sender) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true

	var errs []error
	for name, c := range s.mcast {
		if err := c.Close(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		delete(s.mcast, name)
	}
	for dst, c := range s.unicast {
		if err := c.Close(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", dst, err))
		}
		delete(s.unicast, dst)
	}
	return errors.Join(errs...)
}

func (s *Sender) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}
