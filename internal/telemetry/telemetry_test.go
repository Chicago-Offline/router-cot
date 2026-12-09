package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// benchTree mirrors what the GL-MT3000 bench router reported on 2026-12-09,
// with the uplink address moved into a documentation range because this
// repository is public.
func benchTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("proc/uptime", "3199.56 6285.82\n")
	write("proc/loadavg", "0.03 0.02 0.00 1/104 4106\n")
	write("proc/meminfo", "MemTotal:         496724 kB\nMemFree:          393176 kB\nMemAvailable:     385388 kB\nBuffers:               0 kB\n")
	write("sys/class/thermal/thermal_zone0/temp", "59032\n")
	write("proc/net/route", "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"+
		"phy1-sta0\t00000000\t0101A8C0\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"+
		"br-lan\t0000490A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n"+
		"phy1-sta0\t0001A8C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n")
	write("sys/class/net/br-lan/statistics/rx_bytes", "134257730\n")
	write("sys/class/net/br-lan/statistics/tx_bytes", "218380537\n")
	write("sys/class/net/phy1-sta0/statistics/rx_bytes", "232156582\n")
	write("sys/class/net/phy1-sta0/statistics/tx_bytes", "140000000\n")
	return root
}

// fakeUbus answers iwinfo calls from a table of device -> info JSON and
// device -> associated station count.
type fakeUbus struct {
	info     map[string]string
	stations map[string]int
	fail     map[string]error // keyed "method" or "method:device"
	calls    []string
}

func (f *fakeUbus) run(_ context.Context, object, method, args string) ([]byte, error) {
	f.calls = append(f.calls, method+" "+args)
	if object != "iwinfo" {
		return nil, fmt.Errorf("unexpected object %s", object)
	}
	dev := ""
	if i := strings.Index(args, `"device":"`); i >= 0 {
		dev = args[i+len(`"device":"`):]
		dev = dev[:strings.Index(dev, `"`)]
	}
	for _, key := range []string{method, method + ":" + dev} {
		if err := f.fail[key]; err != nil {
			return nil, err
		}
	}
	switch method {
	case "devices":
		var names []string
		for d := range f.info {
			names = append(names, `"`+d+`"`)
		}
		return []byte(`{"devices":[` + strings.Join(names, ",") + `]}`), nil
	case "info":
		j, ok := f.info[dev]
		if !ok {
			return nil, errors.New("Not found")
		}
		return []byte(j), nil
	case "assoclist":
		rows := make([]string, f.stations[dev])
		for i := range rows {
			rows[i] = `{"mac":"02:00:00:00:00:01","signal":-50}`
		}
		return []byte(`{"results":[` + strings.Join(rows, ",") + `]}`), nil
	}
	return nil, fmt.Errorf("unexpected method %s", method)
}

func benchUbus() *fakeUbus {
	return &fakeUbus{
		info: map[string]string{
			"phy1-sta0": `{"phy":"phy1","mode":"Client","signal":-59,"noise":-92}`,
			"phy0-ap0":  `{"phy":"phy0","mode":"Master","signal":-36,"noise":-75}`,
		},
		stations: map[string]int{"phy0-ap0": 1, "phy1-sta0": 1},
	}
}

func benchAddr(name string) (string, error) {
	switch name {
	case "br-lan":
		return "10.73.0.1", nil
	case "phy1-sta0":
		return "192.0.2.23", nil
	}
	return "", errors.New("no such interface")
}

func allFields() Fields {
	fs := Fields{}
	for _, f := range All {
		fs[f] = true
	}
	return fs
}

func TestSampleReadsEveryField(t *testing.T) {
	cfg := Config{Fields: allFields(), LAN: []string{"br-lan"}, Root: benchTree(t), Addr: benchAddr, Ubus: benchUbus().run}
	s, problems := Sample(context.Background(), cfg)
	if len(problems) != 0 {
		t.Fatalf("problems on a complete fixture: %v", problems)
	}

	if !s.UptimeValid || s.Uptime != 3199*time.Second {
		t.Errorf("uptime = %v valid=%v", s.Uptime, s.UptimeValid)
	}
	if !s.LoadValid || s.Load1 != 0.03 || s.Load5 != 0.02 || s.Load15 != 0 {
		t.Errorf("load = %v %v %v valid=%v", s.Load1, s.Load5, s.Load15, s.LoadValid)
	}
	// (496724 - 385388) / 496724. MemFree would give 20.8% and is the wrong
	// number: it ignores reclaimable cache.
	if !s.MemValid || s.MemUsedPct < 22.40 || s.MemUsedPct > 22.42 {
		t.Errorf("mem used = %v valid=%v, want ~22.41", s.MemUsedPct, s.MemValid)
	}
	if !s.TempValid || s.TempC != 59.032 {
		t.Errorf("temp = %v valid=%v", s.TempC, s.TempValid)
	}
	// Only the AP's station counts. The STA interface also has an assoclist
	// entry (its own AP), and that is not a client of this router.
	if !s.WifiClientsValid || s.WifiClients != 1 {
		t.Errorf("wifi clients = %v valid=%v, want 1", s.WifiClients, s.WifiClientsValid)
	}

	if len(s.LAN) != 1 {
		t.Fatalf("lan = %+v", s.LAN)
	}
	want := Iface{Name: "br-lan", IP: "10.73.0.1", RxBytes: 134257730, TxBytes: 218380537, TrafficValid: true}
	if s.LAN[0] != want {
		t.Errorf("lan = %+v, want %+v", s.LAN[0], want)
	}
	wantUp := Iface{Name: "phy1-sta0", IP: "192.0.2.23", RSSI: -59, RSSIValid: true, RxBytes: 232156582, TxBytes: 140000000, TrafficValid: true}
	if s.Uplink == nil || *s.Uplink != wantUp {
		t.Errorf("uplink = %+v, want %+v", s.Uplink, wantUp)
	}

	wantSummary := "up 53m | load 0.03 | mem 22% | 59C | wifi clients 1\n" +
		"lan br-lan 10.73.0.1 rx 128M tx 208M\n" +
		"uplink phy1-sta0 -59dBm 192.0.2.23 rx 221M tx 134M"
	if got := s.Summary(); got != wantSummary {
		t.Errorf("summary:\n%s\nwant:\n%s", got, wantSummary)
	}
}

// The GNSS rule applied to telemetry: nothing readable means nothing sent,
// not a row of zeros.
func TestUnreadableFieldsAreAbsentNotZero(t *testing.T) {
	ubus := &fakeUbus{fail: map[string]error{"devices": errors.New("ubus: not found")}}
	cfg := Config{Fields: allFields(), LAN: []string{"br-lan"}, Root: t.TempDir(), Addr: benchAddr, Ubus: ubus.run}
	cfg.Addr = func(string) (string, error) { return "", errors.New("no such interface") }

	s, problems := Sample(context.Background(), cfg)
	if !s.Empty() {
		t.Errorf("snapshot not empty: %+v", s)
	}
	if got := s.Summary(); got != "" {
		t.Errorf("summary = %q, want empty", got)
	}
	for _, f := range All {
		if problems[f] == "" {
			t.Errorf("no reason recorded for %s", f)
		}
	}
}

func TestOnlyEnabledFieldsAreSampled(t *testing.T) {
	ubus := benchUbus()
	cfg := Config{Fields: Fields{Uptime: true}, LAN: []string{"br-lan"}, Root: benchTree(t), Addr: benchAddr, Ubus: ubus.run}
	s, _ := Sample(context.Background(), cfg)
	if !s.UptimeValid {
		t.Error("uptime missing")
	}
	if s.LoadValid || s.MemValid || s.TempValid || s.WifiClientsValid || len(s.LAN) != 0 || s.Uplink != nil {
		t.Errorf("fields that were not enabled were sampled: %+v", s)
	}
	if len(ubus.calls) != 0 {
		t.Errorf("ubus was called for a set with no wireless field: %v", ubus.calls)
	}
}

// An AP-mode interface also reports "signal" (-36 on the bench router). It is
// an average over the AP's clients and must never be published as the
// uplink's RSSI.
func TestUplinkRSSIOnlyFromAClientInterface(t *testing.T) {
	cases := []struct {
		name string
		info string
		want bool
	}{
		{"client", `{"mode":"Client","signal":-59}`, true},
		{"ap", `{"mode":"Master","signal":-36}`, false},
		{"not associated", `{"mode":"Client","signal":0}`, false},
		{"no signal reported", `{"mode":"Client"}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ubus := &fakeUbus{info: map[string]string{"phy1-sta0": c.info}}
			cfg := Config{Fields: Fields{Uplink: true}, Root: benchTree(t), Ubus: ubus.run}
			s, problems := Sample(context.Background(), cfg)
			if s.Uplink == nil || s.Uplink.Name != "phy1-sta0" {
				t.Fatalf("uplink = %+v (problems %v)", s.Uplink, problems)
			}
			if s.Uplink.RSSIValid != c.want {
				t.Errorf("RSSIValid = %v, want %v", s.Uplink.RSSIValid, c.want)
			}
		})
	}

	t.Run("wired", func(t *testing.T) {
		root := benchTree(t)
		route := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\n" +
			"eth0\t00000000\t0101A8C0\t0003\t0\t0\t0\t00000000\n"
		if err := os.WriteFile(filepath.Join(root, "proc/net/route"), []byte(route), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := Config{Fields: Fields{Uplink: true}, Root: root, Ubus: benchUbus().run}
		s, problems := Sample(context.Background(), cfg)
		if s.Uplink == nil || s.Uplink.Name != "eth0" || s.Uplink.RSSIValid {
			t.Errorf("uplink = %+v", s.Uplink)
		}
		// A wired uplink has no RSSI by nature; that is not a fault to log.
		if len(problems) != 0 {
			t.Errorf("problems = %v", problems)
		}
	})
}

// A count that silently skipped a radio would be an undercount presented as
// a fact, so any failure withholds the whole number.
func TestClientCountIsWithheldWhenIncomplete(t *testing.T) {
	two := func() *fakeUbus {
		return &fakeUbus{
			info: map[string]string{
				"phy0-ap0": `{"mode":"Master"}`,
				"phy1-ap0": `{"mode":"Master"}`,
			},
			stations: map[string]int{"phy0-ap0": 3, "phy1-ap0": 2},
		}
	}
	cfg := Config{Fields: Fields{Clients: true}, Root: t.TempDir()}

	ok := two()
	cfg.Ubus = ok.run
	s, _ := Sample(context.Background(), cfg)
	if !s.WifiClientsValid || s.WifiClients != 5 {
		t.Errorf("clients = %d valid=%v, want 5", s.WifiClients, s.WifiClientsValid)
	}

	broken := two()
	broken.fail = map[string]error{"assoclist:phy1-ap0": errors.New("timeout")}
	cfg.Ubus = broken.run
	s, problems := Sample(context.Background(), cfg)
	if s.WifiClientsValid {
		t.Errorf("clients reported as %d with one radio unreadable", s.WifiClients)
	}
	if problems[Clients] == "" {
		t.Error("no reason recorded")
	}

	// A router with no AP has no client count; zero would read as "nobody
	// connected".
	sta := &fakeUbus{info: map[string]string{"phy1-sta0": `{"mode":"Client","signal":-59}`}}
	cfg.Ubus = sta.run
	if s, _ := Sample(context.Background(), cfg); s.WifiClientsValid {
		t.Error("client count reported with no AP-mode interface")
	}
}

func TestDefaultRoute(t *testing.T) {
	const header = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\n"
	cases := []struct {
		name, table, want string
	}{
		{"lowest metric wins", header +
			"eth1\t00000000\t01010A0A\t0003\t0\t0\t20\t00000000\n" +
			"phy1-sta0\t00000000\t0101A8C0\t0003\t0\t0\t10\t00000000\n", "phy1-sta0"},
		{"down route ignored", header +
			"eth1\t00000000\t01010A0A\t0002\t0\t0\t0\t00000000\n", ""},
		{"subnet route is not a default", header +
			"br-lan\t0000490A\t00000000\t0001\t0\t0\t0\t00FFFFFF\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "route")
			if err := os.WriteFile(p, []byte(c.table), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := defaultRouteIface(p)
			if err != nil || got != c.want {
				t.Errorf("got %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

func TestParseFields(t *testing.T) {
	fs, err := ParseFields([]string{"uptime", " LAN_IP "})
	if err != nil || !fs.Has(Uptime) || !fs.Has(LANIP) || len(fs) != 2 {
		t.Errorf("got %v, %v", fs, err)
	}
	// No shorthand: "all" would let a later release widen what an existing
	// configuration discloses.
	for _, bad := range []string{"all", "wan", ""} {
		if _, err := ParseFields([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFormatting(t *testing.T) {
	for d, want := range map[time.Duration]string{
		42 * time.Second:                  "42s",
		53 * time.Minute:                  "53m",
		4*time.Hour + 12*time.Minute:      "4h12m",
		76*time.Hour + 59*time.Minute:     "3d4h",
		24 * time.Hour:                    "1d0h",
		59*time.Minute + 59*time.Second:   "59m",
		23*time.Hour + 59*time.Minute + 1: "23h59m",
	} {
		if got := formatUptime(d); got != want {
			t.Errorf("formatUptime(%v) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[uint64]string{
		0:           "0B",
		1023:        "1023B",
		1024:        "1.0K",
		1536:        "1.5K",
		10444800:    "10M",  // 9.96 MiB rounds to 10, not "10.0"
		1048575:     "1.0M", // 1023.999 KiB must not print as 1024K
		134257730:   "128M",
		1288490189:  "1.2G",
		^uint64(0):  "16E",
		1 << 40 * 3: "3.0T",
	} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestCollectorWithholdsAStaleSample(t *testing.T) {
	c := NewCollector(Config{Fields: Fields{Uptime: true}, Root: benchTree(t)})
	if _, ok := c.Latest(); ok {
		t.Fatal("a sample was available before the first refresh")
	}
	c.Refresh(context.Background())
	if s, ok := c.Latest(); !ok || !s.UptimeValid {
		t.Fatalf("no sample after refresh: %+v", s)
	}
	c.MaxAge = time.Nanosecond
	time.Sleep(2 * time.Millisecond)
	if _, ok := c.Latest(); ok {
		t.Error("a sample older than MaxAge was still offered")
	}
}

// A reading that fails on every refresh for a week must be one log line,
// and the text of the error must not defeat that (see publisher.note).
func TestCollectorLogsTransitionsNotRepeats(t *testing.T) {
	root := t.TempDir()
	var lines []string
	n := 0
	cfg := Config{
		Fields: Fields{Uptime: true, Clients: true},
		Root:   root,
		Ubus: func(context.Context, string, string, string) ([]byte, error) {
			n++
			return nil, fmt.Errorf("attempt %d failed", n)
		},
		Logf: func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) },
	}
	c := NewCollector(cfg)
	for i := 0; i < 3; i++ {
		c.Refresh(context.Background())
	}
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want one per failing field:\n%s", len(lines), strings.Join(lines, "\n"))
	}

	if err := os.MkdirAll(filepath.Join(root, "proc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc/uptime"), []byte("10.0 5.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.Refresh(context.Background())
	if len(lines) != 3 || !strings.Contains(lines[2], "uptime available again") {
		t.Errorf("recovery not logged once:\n%s", strings.Join(lines, "\n"))
	}
}
