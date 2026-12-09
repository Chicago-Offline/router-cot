package cot

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/telemetry"
)

func fullSnapshot() telemetry.Snapshot {
	return telemetry.Snapshot{
		Uptime: 3199 * time.Second, UptimeValid: true,
		Load1: 0.03, Load5: 0.02, Load15: 0, LoadValid: true,
		MemUsedPct: 22.4141, MemValid: true,
		TempC: 59.032, TempValid: true,
		WifiClients: 0, WifiClientsValid: true,
		LAN: []telemetry.Iface{{Name: "br-lan", IP: "10.73.0.1", RxBytes: 134257730, TxBytes: 218380537, TrafficValid: true}},
		Uplink: &telemetry.Iface{Name: "phy1-sta0", IP: "192.0.2.23", RSSI: -59, RSSIValid: true,
			RxBytes: 232156582, TxBytes: 140000000, TrafficValid: true},
	}
}

// Asserted on the marshalled bytes, not the struct (see the D8 lesson): the
// attribute spellings are the interface a plugin or dashboard will parse.
func TestTelemetryOnTheWire(t *testing.T) {
	cfg := testConfig()
	cfg.Remarks = "Chicago Offline MANET Node"
	ev := mustEvent(t, goodFix(), cfg)
	ev.AttachTelemetry(fullSnapshot())
	s := string(mustMarshal(t, ev))

	for _, want := range []string{
		// Zero is a reading. load15="0.00" and wifi_clients="0" must
		// survive; an omitted attribute means "not reported".
		`<__routercot v="1" uptime_s="3199" load1="0.03" load5="0.02" load15="0.00" mem_used_pct="22.4" temp_c="59.0" wifi_clients="0">`,
		`<lan dev="br-lan" ip="10.73.0.1" rx_bytes="134257730" tx_bytes="218380537"></lan>`,
		`<uplink dev="phy1-sta0" ip="192.0.2.23" rssi_dbm="-59" rx_bytes="232156582" tx_bytes="140000000"></uplink>`,
		// The operator's text comes first and is kept.
		`<remarks>Chicago Offline MANET Node&#xA;up 53m | load 0.03 | mem 22% | 59C | wifi clients 0&#xA;lan br-lan`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in\n%s", want, s)
		}
	}

	var back Event
	if err := xml.Unmarshal([]byte(s), &back); err != nil {
		t.Fatalf("our own event does not parse: %v", err)
	}
	if back.Detail.Router == nil || back.Detail.Router.Uplink == nil || back.Detail.Router.Uplink.RSSIdBm != "-59" {
		t.Errorf("round trip lost the element: %+v", back.Detail.Router)
	}
	if !strings.HasPrefix(back.Detail.Remarks, "Chicago Offline MANET Node\nup 53m") {
		t.Errorf("remarks did not round-trip with a newline: %q", back.Detail.Remarks)
	}
}

func TestTelemetryOmitsWhatWasNotRead(t *testing.T) {
	ev := mustEvent(t, goodFix(), testConfig())
	ev.AttachTelemetry(telemetry.Snapshot{
		Uptime: 90 * time.Second, UptimeValid: true,
		Uplink: &telemetry.Iface{Name: "eth0"},
	})
	s := string(mustMarshal(t, ev))

	if !strings.Contains(s, `<__routercot v="1" uptime_s="90"><uplink dev="eth0"></uplink></__routercot>`) {
		t.Errorf("unexpected element in\n%s", s)
	}
	for _, bad := range []string{"load1", "mem_used_pct", "temp_c", "wifi_clients", "rssi_dbm", "rx_bytes", `ip=`, "<lan"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s present although it was never read:\n%s", bad, s)
		}
	}
	if !strings.Contains(s, "<remarks>up 1m&#xA;uplink eth0</remarks>") {
		t.Errorf("remarks wrong in\n%s", s)
	}
}

// An empty sample must not leave a bare <__routercot/> claiming telemetry.
func TestEmptyTelemetryChangesNothing(t *testing.T) {
	ev := mustEvent(t, goodFix(), testConfig())
	before := mustMarshal(t, ev)
	ev.AttachTelemetry(telemetry.Snapshot{})
	if after := mustMarshal(t, ev); !bytes.Equal(before, after) {
		t.Errorf("event changed:\n%s\n%s", before, after)
	}
}
