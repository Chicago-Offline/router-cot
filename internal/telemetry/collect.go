package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRefresh is how often the collector samples. Readings ride on
	// position events, so anything much faster than the slowest sensible
	// reporting interval is wasted work on a router.
	DefaultRefresh = 30 * time.Second

	// DefaultMaxAge is how old a sample may be and still be published. A
	// collector that has stopped producing must not leave its last reading
	// on every client's screen as though it were current.
	DefaultMaxAge = 3 * DefaultRefresh

	sampleTimeout = 10 * time.Second
	ubusTimeout   = 3 * time.Second
)

// Config says what to sample and where from.
type Config struct {
	Fields Fields

	// LAN names the interfaces reported for lan_ip and traffic. The daemon
	// passes its multicast egress list: those are by definition the local
	// networks it serves.
	LAN []string

	// Root is the filesystem root for /proc and /sys. Empty means "/".
	Root string

	// Addr returns an interface's IPv4 address. Nil uses the kernel.
	Addr func(iface string) (string, error)

	// Ubus runs "ubus call object method args" and returns its JSON. Nil
	// executes the ubus binary, which is how OpenWrt exposes wireless
	// state without this daemon speaking nl80211.
	Ubus func(ctx context.Context, object, method, args string) ([]byte, error)

	// Logf receives one line when a field stops or resumes being readable.
	Logf func(format string, args ...any)
}

func (c Config) path(rel string) string {
	root := c.Root
	if root == "" {
		root = "/"
	}
	return filepath.Join(root, rel)
}

// Sample takes one reading of every enabled field.
//
// It never fails as a whole: a field that cannot be read is left invalid and
// its reason returned in the second value, keyed by the field that asked.
func Sample(ctx context.Context, cfg Config) (Snapshot, map[Field]string) {
	ctx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()

	var s Snapshot
	problems := map[Field]string{}
	fail := func(f Field, err error) {
		if prev := problems[f]; prev != "" {
			problems[f] = prev + "; " + err.Error()
		} else {
			problems[f] = err.Error()
		}
	}
	on := cfg.Fields.Has

	if on(Uptime) {
		if d, err := readUptime(cfg.path("proc/uptime")); err != nil {
			fail(Uptime, err)
		} else {
			s.Uptime, s.UptimeValid = d, true
		}
	}
	if on(Load) {
		if l, err := readLoad(cfg.path("proc/loadavg")); err != nil {
			fail(Load, err)
		} else {
			s.Load1, s.Load5, s.Load15, s.LoadValid = l[0], l[1], l[2], true
		}
	}
	if on(Memory) {
		if pct, err := readMemUsedPct(cfg.path("proc/meminfo")); err != nil {
			fail(Memory, err)
		} else {
			s.MemUsedPct, s.MemValid = pct, true
		}
	}
	if on(Temperature) {
		if t, err := readHottestZone(cfg.path("sys/class/thermal")); err != nil {
			fail(Temperature, err)
		} else {
			s.TempC, s.TempValid = t, true
		}
	}

	addr := cfg.Addr
	if addr == nil {
		addr = ipv4Of
	}
	traffic := func(i *Iface) {
		rx, rxErr := readCounter(cfg.path("sys/class/net/" + i.Name + "/statistics/rx_bytes"))
		tx, txErr := readCounter(cfg.path("sys/class/net/" + i.Name + "/statistics/tx_bytes"))
		if err := errors.Join(rxErr, txErr); err != nil {
			fail(Traffic, fmt.Errorf("%s: %w", i.Name, err))
			return
		}
		i.RxBytes, i.TxBytes, i.TrafficValid = rx, tx, true
	}

	if on(LANIP) || on(Traffic) {
		if len(cfg.LAN) == 0 && on(LANIP) {
			fail(LANIP, errors.New("no -interface given, so there is no LAN interface to report"))
		}
		for _, name := range cfg.LAN {
			i := Iface{Name: name}
			if on(LANIP) {
				if ip, err := addr(name); err != nil {
					fail(LANIP, fmt.Errorf("%s: %w", name, err))
				} else {
					i.IP = ip
				}
			}
			if on(Traffic) {
				traffic(&i)
			}
			if i.IP != "" || i.TrafficValid {
				s.LAN = append(s.LAN, i)
			}
		}
	}

	w := &wireless{cfg: cfg}

	if on(Uplink) || on(WANIP) || on(Traffic) {
		name, err := defaultRouteIface(cfg.path("proc/net/route"))
		if err == nil && name == "" {
			err = errors.New("no IPv4 default route")
		}
		if err != nil {
			// Not a traffic fault: the LAN counters are still good.
			for _, f := range []Field{Uplink, WANIP} {
				if on(f) {
					fail(f, err)
				}
			}
		} else {
			i := Iface{Name: name}
			if on(WANIP) {
				if ip, err := addr(name); err != nil {
					fail(WANIP, fmt.Errorf("%s: %w", name, err))
				} else {
					i.IP = ip
				}
			}
			if on(Traffic) {
				traffic(&i)
			}
			if on(Uplink) {
				i.RSSI, i.RSSIValid = w.stationSignal(ctx, name)
			}
			if on(Uplink) || i.IP != "" || i.TrafficValid {
				s.Uplink = &i
			}
		}
	}

	if on(Clients) {
		if n, err := w.apClients(ctx); err != nil {
			fail(Clients, err)
		} else {
			s.WifiClients, s.WifiClientsValid = n, true
		}
	}

	return s, problems
}

func readUptime(path string) (time.Duration, error) {
	f, err := readFields(path)
	if err != nil {
		return 0, err
	}
	if len(f) < 1 {
		return 0, fmt.Errorf("%s: empty", path)
	}
	sec, err := strconv.ParseFloat(f[0], 64)
	if err != nil || sec < 0 {
		return 0, fmt.Errorf("%s: unexpected content %q", path, f[0])
	}
	return time.Duration(sec) * time.Second, nil
}

func readLoad(path string) ([3]float64, error) {
	var out [3]float64
	f, err := readFields(path)
	if err != nil {
		return out, err
	}
	if len(f) < 3 {
		return out, fmt.Errorf("%s: expected three load averages", path)
	}
	for i := range out {
		if out[i], err = strconv.ParseFloat(f[i], 64); err != nil || out[i] < 0 {
			return out, fmt.Errorf("%s: unexpected content %q", path, f[i])
		}
	}
	return out, nil
}

// readMemUsedPct uses MemAvailable rather than MemFree: free memory on Linux
// excludes reclaimable cache, so a healthy router would read as nearly full.
func readMemUsedPct(path string) (float64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	kb := map[string]float64{}
	for _, line := range strings.Split(string(b), "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok || (key != "MemTotal" && key != "MemAvailable") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		if v, err := strconv.ParseFloat(f[0], 64); err == nil {
			kb[key] = v
		}
	}
	total, okT := kb["MemTotal"]
	avail, okA := kb["MemAvailable"]
	if !okT || !okA || total <= 0 || avail < 0 || avail > total {
		return 0, fmt.Errorf("%s: no usable MemTotal/MemAvailable", path)
	}
	return (total - avail) / total * 100, nil
}

// readHottestZone reports the highest reading across the kernel's thermal
// zones. A router SoC usually has exactly one; where there are several, the
// hottest is the one an operator cares about.
func readHottestZone(dir string) (float64, error) {
	paths, _ := filepath.Glob(filepath.Join(dir, "thermal_zone*", "temp"))
	found := false
	var hottest float64
	for _, p := range paths {
		f, err := readFields(p)
		if err != nil || len(f) < 1 {
			continue
		}
		milli, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			continue
		}
		c := milli / 1000
		// A disabled sensor reads as an absurd value on some boards.
		if c < -50 || c > 150 {
			continue
		}
		if !found || c > hottest {
			hottest, found = c, true
		}
	}
	if !found {
		return 0, fmt.Errorf("no readable thermal zone under %s", dir)
	}
	return hottest, nil
}

// defaultRouteIface returns the interface carrying the IPv4 default route,
// or "" when there is none. Lowest metric wins, as it does in the kernel.
func defaultRouteIface(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	const rtfUp = 0x1
	best, bestMetric := "", int64(-1)
	for n, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if n == 0 || len(f) < 8 {
			continue
		}
		if f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseInt(f[3], 16, 64)
		if err != nil || flags&rtfUp == 0 {
			continue
		}
		metric, err := strconv.ParseInt(f[6], 10, 64)
		if err != nil {
			continue
		}
		if bestMetric < 0 || metric < bestMetric {
			best, bestMetric = f[0], metric
		}
	}
	return best, nil
}

func readCounter(path string) (uint64, error) {
	f, err := readFields(path)
	if err != nil {
		return 0, err
	}
	if len(f) < 1 {
		return 0, fmt.Errorf("%s: empty", path)
	}
	return strconv.ParseUint(f[0], 10, 64)
}

func readFields(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(b)), nil
}

func ipv4Of(name string) (string, error) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return "", errors.New("no such interface")
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return "", err
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if v4 := ipn.IP.To4(); v4 != nil {
				return v4.String(), nil
			}
		}
	}
	return "", errors.New("no IPv4 address")
}

// wireless reads Wi-Fi state from rpcd's iwinfo object over ubus, caching
// within one sample so each interface is asked once.
type wireless struct {
	cfg Config

	loaded  bool
	devices []string
	err     error
	info    map[string]iwInfo
}

type iwInfo struct {
	Mode   string `json:"mode"`
	Signal *int   `json:"signal"`
	err    error
}

func (w *wireless) call(ctx context.Context, method string, args any, out any) error {
	run := w.cfg.Ubus
	if run == nil {
		run = execUbus
	}
	a, err := json.Marshal(args)
	if err != nil {
		return err
	}
	b, err := run(ctx, "iwinfo", method, string(a))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("ubus iwinfo %s: %w", method, err)
	}
	return nil
}

func (w *wireless) load(ctx context.Context) ([]string, error) {
	if !w.loaded {
		var r struct {
			Devices []string `json:"devices"`
		}
		w.err = w.call(ctx, "devices", struct{}{}, &r)
		w.devices, w.loaded = r.Devices, true
		w.info = map[string]iwInfo{}
	}
	return w.devices, w.err
}

func (w *wireless) infoFor(ctx context.Context, dev string) iwInfo {
	if i, ok := w.info[dev]; ok {
		return i
	}
	var i iwInfo
	i.err = w.call(ctx, "info", map[string]string{"device": dev}, &i)
	w.info[dev] = i
	return i
}

// stationSignal returns the uplink RSSI when dev is a Wi-Fi client interface.
//
// The mode check is not a nicety. An AP-mode interface also reports a
// "signal" (an average over its clients; -36 dBm on the bench router), and
// publishing that as the uplink RSSI would be a real-looking wrong number.
// A wired uplink simply has no RSSI, which is not worth a log line.
func (w *wireless) stationSignal(ctx context.Context, dev string) (int, bool) {
	devices, err := w.load(ctx)
	if err != nil || !contains(devices, dev) {
		return 0, false
	}
	i := w.infoFor(ctx, dev)
	// iwinfo reports 0 when it has no station to measure; 0 dBm is not a
	// signal level any receiver here will see.
	if i.err != nil || i.Mode != "Client" || i.Signal == nil || *i.Signal >= 0 {
		return 0, false
	}
	return *i.Signal, true
}

// apClients counts stations associated across every AP-mode interface.
//
// Any failure makes the whole count unavailable: a total that silently
// excludes one radio would be an undercount presented as a fact.
func (w *wireless) apClients(ctx context.Context) (int, error) {
	devices, err := w.load(ctx)
	if err != nil {
		return 0, err
	}
	total, aps := 0, 0
	for _, dev := range devices {
		i := w.infoFor(ctx, dev)
		if i.err != nil {
			return 0, i.err
		}
		if i.Mode != "Master" {
			continue
		}
		var r struct {
			Results []json.RawMessage `json:"results"`
		}
		if err := w.call(ctx, "assoclist", map[string]string{"device": dev}, &r); err != nil {
			return 0, err
		}
		total += len(r.Results)
		aps++
	}
	if aps == 0 {
		return 0, errors.New("no AP-mode wireless interface")
	}
	return total, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func execUbus(ctx context.Context, object, method, args string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, ubusTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ubus", "call", object, method, args)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("ubus call %s %s: %s", object, method, msg)
		}
		return nil, fmt.Errorf("ubus call %s %s: %w", object, method, err)
	}
	return out, nil
}

// Collector samples in the background so that a slow reading can never hold
// up a position report. The publisher only ever takes the latest sample.
type Collector struct {
	cfg Config

	// Every and MaxAge default to DefaultRefresh and DefaultMaxAge.
	Every  time.Duration
	MaxAge time.Duration

	mu      sync.Mutex
	snap    Snapshot
	at      time.Time
	failing map[Field]bool
}

// NewCollector returns a collector that has not sampled yet.
func NewCollector(cfg Config) *Collector {
	return &Collector{cfg: cfg, Every: DefaultRefresh, MaxAge: DefaultMaxAge, failing: map[Field]bool{}}
}

// Refresh takes one sample now.
func (c *Collector) Refresh(ctx context.Context) {
	snap, problems := Sample(ctx, c.cfg)
	if ctx.Err() != nil {
		// Shutting down: readings cut short are not findings.
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.snap, c.at = snap, time.Now()

	// Log transitions only, keyed on the field and not the message text,
	// so a reading that fails every 30 s for a week is one line.
	for _, f := range All {
		why, bad := problems[f]
		switch {
		case bad && !c.failing[f]:
			c.logf("telemetry: %s unavailable, omitted from events: %s", f, why)
		case !bad && c.failing[f]:
			c.logf("telemetry: %s available again", f)
		}
		c.failing[f] = bad
	}
}

// Run samples every c.Every until ctx is done. Call Refresh first if the
// first event should already carry telemetry.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(c.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Refresh(ctx)
		}
	}
}

// Latest returns the most recent sample, or false when there is none, it is
// empty, or it is older than MaxAge.
func (c *Collector) Latest() (Snapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() || time.Since(c.at) > c.MaxAge || c.snap.Empty() {
		return Snapshot{}, false
	}
	return c.snap, true
}

func (c *Collector) logf(format string, args ...any) {
	if c.cfg.Logf != nil {
		c.cfg.Logf(format, args...)
	}
}
