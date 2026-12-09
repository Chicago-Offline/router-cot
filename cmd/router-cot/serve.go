package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/cot"
	"github.com/Chicago-Offline/router-cot/internal/gnss"
	"github.com/Chicago-Offline/router-cot/internal/gnss/nmea"
	"github.com/Chicago-Offline/router-cot/internal/gnss/static"
	"github.com/Chicago-Offline/router-cot/internal/identity"
	"github.com/Chicago-Offline/router-cot/internal/report"
	"github.com/Chicago-Offline/router-cot/internal/transport"
)

// version is stamped at build time with -ldflags "-X main.version=...".
var version = "dev"

// repeatable collects a flag that may be given more than once, and also
// accepts a comma-separated list so a procd init script can pass one string.
type repeatable []string

func (r *repeatable) String() string { return strings.Join(*r, ",") }

func (r *repeatable) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*r = append(*r, part)
		}
	}
	return nil
}

func cmdServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)

	// Receiver selection.
	device := fs.String("device", "", "explicit device path, e.g. /dev/ttyACM0")
	usbID := fs.String("usb-id", "", "select receiver by USB id, e.g. 1546:01a7")
	usbSerial := fs.String("usb-serial", "", "select receiver by USB iSerial")

	// Destination.
	var ifaces, excludes, unicast repeatable
	fs.Var(&ifaces, "interface", "multicast egress interface (repeatable or comma-separated)")
	autoIfaces := fs.Bool("auto-interfaces", false, "fan out over every eligible interface (INCLUDES THE WAN)")
	fs.Var(&excludes, "exclude-interface", "interface to skip in -auto-interfaces mode")
	fs.Var(&unicast, "unicast", "extra host:port destination (repeatable or comma-separated)")
	group := fs.String("group", transport.DefaultGroup, "multicast group")
	port := fs.Int("port", transport.DefaultPort, "destination UDP port")
	ttl := fs.Int("ttl", transport.DefaultTTL, "multicast TTL")
	loopback := fs.Bool("loopback", false, "enable multicast loopback so co-hosted listeners see our traffic")

	// Identity and presentation.
	uidFile := fs.String("uid-file", identity.DefaultPath, "file holding this node's persistent CoT UID")
	callsign := fs.String("callsign", "", "ATAK callsign (default: hostname)")
	cotType := fs.String("type", cot.DefaultType, "CoT event type")
	how := fs.String("how", cot.DefaultHow, "CoT how")
	remarks := fs.String("remarks", "", "free text carried in detail/remarks")

	// Fixed position. Most routers never move, and a mast-mounted node's
	// position is known to whoever installed it. Supplying both switches
	// the daemon off GNSS entirely.
	lat := fs.Float64("lat", math.NaN(), "fixed latitude in decimal degrees (requires -lon; disables GNSS)")
	lon := fs.Float64("lon", math.NaN(), "fixed longitude in decimal degrees (requires -lat; disables GNSS)")
	hae := fs.Float64("hae", math.NaN(), "fixed height above the WGS-84 ellipsoid in metres (optional)")

	// Timing and reporting strategy.
	interval := fs.Duration("interval", report.DefaultMinInterval, "minimum time between published events (the publication period in -strategy interval)")
	stale := fs.Duration("stale", time.Minute, "how long ATAK should keep the marker after the event time")
	maxAge := fs.Duration("max-age", time.Minute, "reject a fix whose receiver time differs from host time by more than this")
	strategy := fs.String("strategy", string(report.ModeInterval), "when to publish: interval or adaptive")
	maxInterval := fs.Duration("max-interval", report.DefaultMaxInterval, "adaptive: publish at least this often even when nothing changed")
	moveMetres := fs.Float64("move-threshold", report.DefaultMoveMetres, "adaptive: metres from the last published position that trigger a report (0 disables)")
	turnDegrees := fs.Float64("turn-threshold", report.DefaultTurnDegrees, "adaptive: course change in degrees that triggers a report (0 disables)")
	minSpeed := fs.Float64("min-speed", report.DefaultMinSpeedMPS, "adaptive: ground speed in m/s below which course changes are treated as noise")
	minSats := fs.Int("min-sats", report.DefaultMinSats, "adaptive: satellites below which movement is not believed (0 disables)")
	require3D := fs.Bool("require-3d", report.DefaultRequire3D, "adaptive: do not believe movement reported by a 2D solution")

	dryRun := fs.Bool("dry-run", false, "print the CoT XML instead of transmitting")
	_ = fs.Parse(args)

	// Two streams, because procd maps them to syslog severities: stdout
	// becomes daemon.info, stderr becomes daemon.err. With everything on
	// stderr the first packaged run logged "first event published" at error
	// severity, so 'logread -p err' -- the one filter an operator reaches
	// for when something is broken -- returned nothing but healthy
	// heartbeats. Routine progress goes to stdout; only genuine faults go
	// to stderr.
	logger := log.New(os.Stdout, "", log.LstdFlags|log.LUTC)
	errLog := log.New(os.Stderr, "", log.LstdFlags|log.LUTC)

	if *interval <= 0 {
		errLog.Print("error: -interval must be positive")
		return 2
	}

	rc := report.Config{
		Mode:        report.Mode(*strategy),
		MinInterval: *interval,
		MaxInterval: *maxInterval,
		MoveMetres:  *moveMetres,
		TurnDegrees: *turnDegrees,
		MinSpeedMPS: *minSpeed,
		MinSats:     *minSats,
		Require3D:   *require3D,
	}
	if err := rc.Validate(); err != nil {
		errLog.Printf("error: %v", err)
		return 2
	}

	// A marker that goes stale before the next update blinks out of ATAK
	// between transmissions. Catch it here rather than in the field. The
	// worst-case gap is the heartbeat in adaptive mode, not the floor:
	// checking -stale against -interval there would pass a configuration
	// that reports every 5 s when moving, goes quiet for 10 minutes when
	// parked, and expires from every client in between.
	gap, gapFlag := *interval, "-interval"
	if rc.Mode == report.ModeAdaptive {
		gap, gapFlag = *maxInterval, "-max-interval"
	}
	if *stale <= gap {
		errLog.Printf("error: -stale (%s) must exceed %s (%s), or the marker expires between updates", *stale, gapFlag, gap)
		return 2
	}
	if rc.Degenerate() {
		errLog.Printf("WARNING: -strategy adaptive with no movement or turn threshold is just interval reporting every %s", *maxInterval)
	}

	uid, err := identity.Load(*uidFile)
	if err != nil {
		errLog.Printf("error: %v", err)
		errLog.Print("hint: 'router-cot uid -reset' mints a new identity; do that only on purpose, every ATAK that saw the old UID keeps that marker until it goes stale")
		return 1
	}

	// Which flags the operator actually typed, as opposed to defaults.
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	staticMode := set["lat"] || set["lon"] || set["hae"]
	if staticMode && !(set["lat"] && set["lon"]) {
		errLog.Print("error: -lat and -lon must be given together")
		return 2
	}
	if staticMode && (*device != "" || *usbID != "" || *usbSerial != "") {
		errLog.Print("error: a fixed position and a receiver selector are mutually exclusive; pick one")
		return 2
	}

	cs := *callsign
	if cs == "" {
		h, err := os.Hostname()
		if err != nil || h == "" {
			h = "router-cot"
		}
		cs = h
	}

	// CoT how records *provenance*, and a coordinate typed by an installer
	// did not come from a GPS. Default it to h-e (human entered) in static
	// mode so a consumer can tell an asserted position from a measured one.
	// An explicit -how still wins; the operator may know better.
	effectiveHow := *how
	if staticMode && !set["how"] {
		effectiveHow = cot.HowHumanEntered
	}

	cfg := cot.Config{
		UID:      uid,
		Type:     *cotType,
		How:      effectiveHow,
		Callsign: cs,
		Remarks:  *remarks,
		Stale:    *stale,
		Device:   hardwareModel(),
		Platform: "router-cot",
		OS:       osRelease(),
		Version:  version,
	}

	var sender *transport.Sender
	if !*dryRun {
		sender, err = transport.New(transport.Config{
			Group:             *group,
			Port:              *port,
			Interfaces:        ifaces,
			AutoInterfaces:    *autoIfaces,
			ExcludeInterfaces: excludes,
			TTL:               *ttl,
			Loopback:          *loopback,
			Unicast:           unicast,
			Logf:              logger.Printf,
		})
		if err != nil {
			errLog.Printf("error: %v", err)
			if err == transport.ErrNoDestinations {
				errLog.Print("hint: pass -interface br-lan (there is no default; an unpinned multicast send leaves by the WAN)")
			}
			return 2
		}
		defer sender.Close()

		if *autoIfaces {
			errLog.Print("WARNING: -auto-interfaces includes the WAN; position data may leave the local network")
		}
	}

	logger.Printf("router-cot %s starting", version)
	logger.Printf("uid       %s", uid)
	logger.Printf("callsign  %s", cs)
	logger.Printf("type      %s how=%s stale=%s", cfg.Type, cfg.How, cfg.Stale)
	if *dryRun {
		logger.Print("dest      dry-run, nothing is transmitted")
	} else {
		logger.Printf("dest      %s via %s", sender.Group(), destDescription(ifaces, *autoIfaces, unicast))
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	p := &publisher{
		cfg:    cfg,
		sender: sender,
		logger: logger,
		errLog: errLog,
		gate:   report.New(rc),
		maxAge: *maxAge,
		dryRun: *dryRun,
	}

	// Both sources present the same shape, so the publisher below does not
	// care which one it is fed by.
	type source interface {
		Run(context.Context, func(gnss.Fix)) error
	}

	var src source
	if staticMode {
		st := &static.Source{
			Lat:      *lat,
			Lon:      *lon,
			Interval: *interval,
			OnEvent:  func(m string) { logger.Printf("position: %s", m) },
		}
		if set["hae"] {
			st.HAE, st.HAEValid = *hae, true
		}
		if err := st.Validate(); err != nil {
			errLog.Printf("error: %v", err)
			return 2
		}
		src = st
	} else {
		src = &nmea.Reader{
			Selector: nmea.Selector{Path: *device, VIDPID: *usbID, Serial: *usbSerial},
			OnEvent:  func(m string) { logger.Printf("gnss: %s", m) },
		}
	}

	err = src.Run(ctx, p.onFix)
	p.summary()
	if err != nil && ctx.Err() == nil {
		errLog.Printf("position source stopped: %v", err)
		return 1
	}
	logger.Print("shutdown")
	return 0
}

// publisher turns fixes into CoT events, subject to a reporting strategy.
type publisher struct {
	cfg    cot.Config
	sender *transport.Sender
	logger *log.Logger // routine progress -> stdout -> daemon.info
	errLog *log.Logger // genuine faults   -> stderr -> daemon.err
	gate   *report.Gate
	maxAge time.Duration
	dryRun bool

	mu        sync.Mutex
	lastSent  time.Time
	sent      int
	skipped   int
	failed    int
	lastKey   string
	whyRepeat int
}

func (p *publisher) onFix(f gnss.Fix) {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now().UTC()
	d := p.gate.Decide(f, now)
	if !d.Publish {
		return
	}

	ev, err := cot.FromFix(f, p.cfg, now, p.maxAge)
	if err != nil {
		p.skipped++
		p.note(p.logger, "withheld", err.Error())
		return
	}
	payload, err := ev.Marshal()
	if err != nil {
		p.failed++
		p.errLog.Printf("marshal: %v", err)
		return
	}

	if p.dryRun {
		fmt.Println(string(payload))
		p.accept(f, now, d)
		return
	}

	res, err := p.sender.Send(payload)
	if err != nil {
		p.failed++
		p.note(p.errLog, "send", err.Error())
		return
	}
	p.accept(f, now, d)
	if len(res.Failed) > 0 {
		p.note(p.errLog, "partial", "partial delivery: "+res.String())
	}
	if p.sent == 1 {
		p.logger.Printf("first event published: %s (%d bytes, %s)", ev.UID, len(payload), res)
	}
}

// accept records a successful publication. Only transmitted positions advance
// the gate: a fix withheld for clock skew, or one whose send failed, must not
// become the reference the next distance comparison is made against.
//
// The reason is logged through note, keyed on the category, so a vehicle
// reporting "moved" a thousand times produces one line and a count rather
// than a thousand lines.
func (p *publisher) accept(f gnss.Fix, now time.Time, d report.Decision) {
	p.gate.Accept(f, now, d.Reason)
	p.lastSent = now
	p.sent++
	if d.Detail != "" {
		p.note(p.logger, d.Reason, d.Detail)
	}
}

// note logs a reason once to out and then counts repeats, so a receiver that has
// been searching for satellites for an hour does not fill the log with one
// identical line per second.
//
// 🔴 Deduplication is keyed on a caller-supplied category, not on the message
// text. Socket errors embed the ephemeral source port, so every retry
// produced a different string and the suppression never fired: thirteen
// copies of one failure in fourteen seconds on the first hardware run. Text
// that varies per occurrence is exactly the text you most want collapsed.
func (p *publisher) note(out *log.Logger, key, why string) {
	if key == p.lastKey {
		p.whyRepeat++
		if p.whyRepeat%60 != 0 {
			return
		}
		out.Printf("%s (still failing, %d occurrences; latest: %s)", key, p.whyRepeat, why)
		return
	}
	p.lastKey, p.whyRepeat = key, 1
	out.Print(why)
}

func (p *publisher) summary() {
	p.mu.Lock()
	defer p.mu.Unlock()
	line := fmt.Sprintf("published=%d withheld=%d failed=%d", p.sent, p.skipped, p.failed)
	if b := p.gate.Breakdown(); b != "" {
		line += " [" + b + "]"
	}
	p.logger.Print(line)
}

func destDescription(ifaces []string, auto bool, unicast []string) string {
	var parts []string
	switch {
	case len(ifaces) > 0:
		parts = append(parts, "interfaces "+strings.Join(ifaces, ","))
	case auto:
		names, err := transport.EligibleInterfaces(nil)
		if err != nil || len(names) == 0 {
			parts = append(parts, "auto (none eligible right now)")
		} else {
			parts = append(parts, "auto ["+strings.Join(names, ",")+"]")
		}
	}
	if len(unicast) > 0 {
		parts = append(parts, "unicast "+strings.Join(unicast, ","))
	}
	if len(parts) == 0 {
		return "nowhere"
	}
	return strings.Join(parts, " + ")
}

// hardwareModel reports the board name for detail/takv.
//
// /tmp/sysinfo/board_name is OpenWrt's own answer and is cheaper and more
// accurate than parsing the device tree.
func hardwareModel() string {
	for _, p := range []string{"/tmp/sysinfo/model", "/tmp/sysinfo/board_name"} {
		if b, err := os.ReadFile(p); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	return "unknown"
}

// osRelease reports a short OS description for detail/takv.
func osRelease() string {
	b, err := os.ReadFile("/etc/openwrt_release")
	if err != nil {
		return ""
	}
	var distrib, rel string
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "DISTRIB_ID":
			distrib = v
		case "DISTRIB_RELEASE":
			rel = v
		}
	}
	return strings.TrimSpace(distrib + " " + rel)
}

func cmdUID(args []string) int {
	fs := flag.NewFlagSet("uid", flag.ExitOnError)
	path := fs.String("file", identity.DefaultPath, "UID file")
	reset := fs.Bool("reset", false, "mint a new identity, discarding the current one")
	_ = fs.Parse(args)

	var (
		uid string
		err error
	)
	if *reset {
		uid, err = identity.Reset(*path)
	} else {
		uid, err = identity.Load(*path)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Println(uid)
	return 0
}

func cmdInterfaces(args []string) int {
	fs := flag.NewFlagSet("interfaces", flag.ExitOnError)
	_ = fs.Parse(args)

	names, err := transport.EligibleInterfaces(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if len(names) == 0 {
		fmt.Println("no interface is currently up, multicast-capable and IPv4-addressed")
		return 1
	}
	for _, n := range names {
		fmt.Println(n)
	}
	return 0
}
