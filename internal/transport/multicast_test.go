package transport

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestNewAppliesDefaults(t *testing.T) {
	s, err := New(Config{Interfaces: []string{"lo0"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	if got := s.Group().String(); got != "239.2.3.1:6969" {
		t.Errorf("group = %s, want 239.2.3.1:6969", got)
	}
	if s.cfg.TTL != DefaultTTL {
		t.Errorf("ttl = %d, want %d", s.cfg.TTL, DefaultTTL)
	}
	// Loopback must default off: router-cot is send-only and dmr-cot's
	// re-encode loop is what the echo costs once someone adds an RX path.
	if s.cfg.Loopback {
		t.Error("multicast loopback defaulted on")
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{"not multicast", Config{Group: "192.168.1.1", Interfaces: []string{"lo0"}}, "not multicast"},
		{"not an address", Config{Group: "take.my.position", Interfaces: []string{"lo0"}}, "not an IPv4 address"},
		{"ipv6 group", Config{Group: "ff02::1", Interfaces: []string{"lo0"}}, "not an IPv4 address"},
		{"port high", Config{Port: 70000, Interfaces: []string{"lo0"}}, "out of range"},
		{"port negative", Config{Port: -1, Interfaces: []string{"lo0"}}, "out of range"},
		{"ttl high", Config{TTL: 300, Interfaces: []string{"lo0"}}, "out of range"},
		{"bad unicast", Config{Interfaces: []string{"lo0"}, Unicast: []string{"nocolon"}}, "unicast destination"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg); err == nil {
				t.Fatal("accepted")
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// Refusing an empty configuration is the point: there is no "just send it
// somewhere" default, because the routing table's choice is the WAN.
func TestNewRefusesEmptyDestinationSet(t *testing.T) {
	_, err := New(Config{})
	if !errors.Is(err, ErrNoDestinations) {
		t.Fatalf("err = %v, want ErrNoDestinations", err)
	}
}

func TestNewAcceptsUnicastOnly(t *testing.T) {
	s, err := New(Config{Unicast: []string{"127.0.0.1:6969"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.Close()
}

// A named interface that does not exist must fail loudly, not quietly fall
// back to an unpinned socket.
func TestMissingInterfaceIsAnError(t *testing.T) {
	s, err := New(Config{Interfaces: []string{"definitely-not-an-interface0"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	res, err := s.Send([]byte("<event/>"))
	if err == nil {
		t.Fatalf("Send succeeded with no usable interface: %s", res)
	}
	if res.Delivered() {
		t.Errorf("reported delivery: %s", res)
	}
	if len(res.Failed) != 1 {
		t.Errorf("failures = %v, want exactly one", res.Failed)
	}
}

func TestEligibleInterfacesExcludesLoopback(t *testing.T) {
	names, err := EligibleInterfaces(nil)
	if err != nil {
		t.Fatalf("EligibleInterfaces: %v", err)
	}
	for _, n := range names {
		ifi, err := net.InterfaceByName(n)
		if err != nil {
			t.Fatalf("returned unknown interface %q: %v", n, err)
		}
		if ifi.Flags&net.FlagLoopback != 0 {
			t.Errorf("loopback interface %q is eligible", n)
		}
		if ifi.Flags&net.FlagUp == 0 {
			t.Errorf("down interface %q is eligible", n)
		}
		if ifi.Flags&net.FlagMulticast == 0 {
			t.Errorf("non-multicast interface %q is eligible", n)
		}
	}
}

func TestEligibleInterfacesHonoursExclusion(t *testing.T) {
	all, err := EligibleInterfaces(nil)
	if err != nil {
		t.Fatalf("EligibleInterfaces: %v", err)
	}
	if len(all) == 0 {
		t.Skip("no eligible interfaces on this host")
	}
	victim := all[0]

	rest, err := EligibleInterfaces([]string{victim})
	if err != nil {
		t.Fatalf("EligibleInterfaces: %v", err)
	}
	for _, n := range rest {
		if n == victim {
			t.Fatalf("%q survived exclusion", victim)
		}
	}
	if len(rest) != len(all)-1 {
		t.Errorf("excluded one interface but count went %d -> %d", len(all), len(rest))
	}
}

// Unicast is the reliable end-to-end path to test without assuming anything
// about this host's multicast routing.
func TestSendUnicastReachesListener(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer pc.Close()

	s, err := New(Config{Unicast: []string{pc.LocalAddr().String()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	want := []byte(`<event version="2.0" uid="router-cot-test"/>`)
	res, err := s.Send(want)
	if err != nil {
		t.Fatalf("Send: %v (%s)", err, res)
	}
	if !res.Delivered() {
		t.Fatalf("not delivered: %s", res)
	}

	buf := make([]byte, 2048)
	if err := pc.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := string(buf[:n]); got != string(want) {
		t.Errorf("received %q, want %q", got, want)
	}
}

// Partial delivery must not be reported as failure: one radio down does not
// mean the position never went out.
func TestPartialDeliveryIsSuccess(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer pc.Close()

	s, err := New(Config{
		Interfaces: []string{"definitely-not-an-interface0"},
		Unicast:    []string{pc.LocalAddr().String()},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	res, err := s.Send([]byte("<event/>"))
	if err != nil {
		t.Fatalf("Send reported failure despite a working destination: %v (%s)", err, res)
	}
	if len(res.Sent) != 1 {
		t.Errorf("sent = %v, want one destination", res.Sent)
	}
	if len(res.Failed) != 1 {
		t.Errorf("failed = %v, want one destination", res.Failed)
	}
	if !strings.Contains(res.String(), "failed=") {
		t.Errorf("Result.String hides the failure: %s", res)
	}
}

func TestSendAfterCloseFails(t *testing.T) {
	s, err := New(Config{Unicast: []string{"127.0.0.1:1"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := s.Send([]byte("x")); err == nil {
		t.Error("Send succeeded after Close")
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	s, err := New(Config{Unicast: []string{"127.0.0.1:1"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// The real thing, when the host will let us: a pinned multicast socket with
// loopback enabled, received by a listener joined to the group on the same
// interface. Skipped rather than failed where multicast is unavailable
// (sandboxes, CI containers) — SPEC §15 says the authoritative test is on
// hardware anyway.
func TestMulticastRoundTrip(t *testing.T) {
	names, err := EligibleInterfaces(nil)
	if err != nil || len(names) == 0 {
		t.Skipf("no eligible multicast interface: %v", err)
	}

	group := &net.UDPAddr{IP: net.IPv4(239, 2, 3, 99), Port: 0}

	for _, name := range names {
		ifi, err := net.InterfaceByName(name)
		if err != nil {
			continue
		}
		pc, err := net.ListenMulticastUDP("udp4", ifi, &net.UDPAddr{IP: group.IP, Port: 16969})
		if err != nil {
			t.Logf("join on %s: %v", name, err)
			continue
		}
		defer pc.Close()

		s, err := New(Config{
			Group:      group.IP.String(),
			Port:       16969,
			Interfaces: []string{name},
			Loopback:   true,
			TTL:        1,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		defer s.Close()

		// 🔴 A dial failure here is OUR bug, not an unavailable host
		// feature, so it fails the test. The previous version logged and
		// continued, which is how an EADDRINUSE in dialPinned reached the
		// GL-MT3000 with a green test suite behind it.
		want := []byte("<event uid=\"mcast-test\"/>")
		res, err := s.Send(want)
		if err != nil {
			t.Errorf("pinned send on %s failed: %v (%s)", name, err, res)
			continue
		}

		if err := pc.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 2048)
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			t.Logf("read on %s: %v", name, err)
			continue
		}
		if got := string(buf[:n]); got != string(want) {
			t.Fatalf("received %q, want %q", got, want)
		}
		return // one working interface proves the path
	}
	t.Skip("no interface completed a multicast round trip on this host")
}
