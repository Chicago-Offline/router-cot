package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/cot"
	"github.com/Chicago-Offline/router-cot/internal/gnss"
	"github.com/Chicago-Offline/router-cot/internal/gnss/gpsd"
	"github.com/Chicago-Offline/router-cot/internal/gnss/nmea"
	"github.com/Chicago-Offline/router-cot/internal/gnss/static"
	"github.com/Chicago-Offline/router-cot/internal/identity"
	"github.com/Chicago-Offline/router-cot/internal/report"
	"github.com/Chicago-Offline/router-cot/internal/takserver"
	"github.com/Chicago-Offline/router-cot/internal/telemetry"
	"github.com/Chicago-Offline/router-cot/internal/transport"
	"github.com/Chicago-Offline/router-cot/internal/usbpower"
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
	gnssProvider := fs.String("gnss-provider", "nmea", "GNSS provider: nmea or gpsd")
	gpsdAddress := fs.String("gpsd-address", gpsd.DefaultAddress, "GPSD TCP address (host:port)")
	gpsdDevice := fs.String("gpsd-device", "", "GPSD device path (optional; first device if unset)")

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

	// Upstream TAK server. The one destination that is meant to leave the
	// local network: the connection is routed like any outbound TCP
	// session, which on a travel router means the WAN uplink.
	takServer := fs.String("tak-server", "", "also stream events to a TAK server at host:port (routed; normally leaves by the WAN)")
	takProto := fs.String("tak-protocol", "tls", "TAK server transport: tls (8089-style, client certificate) or tcp (8087-style, plain)")
	takP12 := fs.String("tak-p12", "", "client identity: PKCS#12 bundle as issued by the TAK server")
	takP12Pass := fs.String("tak-p12-password", "", "password for -tak-p12 (or env "+envTAKP12Password+")")
	takCert := fs.String("tak-cert", "", "client identity: PEM certificate (with -tak-key)")
	takKey := fs.String("tak-key", "", "client identity: PEM private key (with -tak-cert)")
	takCA := fs.String("tak-ca", "", "trust: PEM CA bundle for the server certificate")
	takTruststore := fs.String("tak-truststore", "", "trust: the TAK server's truststore-root.p12")
	takTruststorePass := fs.String("tak-truststore-password", "", "password for -tak-truststore (or env "+envTAKTruststorePassword+"; defaults to the .p12 password)")
	takVerify := fs.String("tak-verify", string(takserver.VerifyFull), "server certificate check: full, chain (chain only, hostname ignored) or none")

	// Identity and presentation.
	uidFile := fs.String("uid-file", identity.DefaultPath, "file holding this node's persistent CoT UID")
	callsign := fs.String("callsign", "", "ATAK callsign (default: hostname)")
	cotType := fs.String("type", cot.DefaultType, "CoT event type")
	how := fs.String("how", cot.DefaultHow, "CoT how")
	remarks := fs.String("remarks", "", "free text carried in detail/remarks")

	// Router telemetry. Off unless fields are named, and there is no "all":
	// some of these describe the network, and every recipient of the event
	// gets them.
	var telemFields repeatable
	fs.Var(&telemFields, "telemetry", "router stats to add to each event (repeatable or comma-separated): "+telemetry.Names())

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
	strategy := fs.String("strategy", string(report.ModeInterval), "when to publish: interval, adaptive or power-cycle")
	acquireTimeout := fs.Duration("acquire-timeout", 2*time.Minute, "power-cycle: maximum time to acquire and publish a fix")
	maxInterval := fs.Duration("max-interval", report.DefaultMaxInterval, "adaptive: publish at least this often even when nothing changed")
	moveMetres := fs.Float64("move-threshold", report.DefaultMoveMetres, "adaptive: metres from the last published position that trigger a report (0 disables)")
	turnDegrees := fs.Float64("turn-threshold", report.DefaultTurnDegrees, "adaptive: course change in degrees that triggers a report (0 disables)")
	minSpeed := fs.Float64("min-speed", report.DefaultMinSpeedMPS, "adaptive: ground speed in m/s below which course changes are treated as noise")
	minSats := fs.Int("min-sats", report.DefaultMinSats, "adaptive: satellites below which movement is not believed (0 disables)")
	require3D := fs.Bool("require-3d", report.DefaultRequire3D, "adaptive: do not believe movement reported by a 2D solution")

	dryRun := fs.Bool("dry-run", false, "print the CoT XML instead of transmitting")
	gpsStatus := fs.Bool("gps-status", false, "expose local GPS status and manual clock setting on the private Unix socket")
	statusFile := fs.String("status-file", "", "local runtime status JSON file (disabled unless set)")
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
	if *acquireTimeout <= 0 {
		errLog.Print("error: -acquire-timeout must be positive")
		return 2
	}

	telemSet, err := telemetry.ParseFields(telemFields)
	if err != nil {
		errLog.Printf("error: -telemetry: %v", err)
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
	if rc.Mode == report.ModePowerCycle {
		if *interval > time.Duration(math.MaxInt64)-*acquireTimeout {
			errLog.Print("error: interval plus acquisition timeout is too large")
			return 2
		}
		gap, gapFlag = *interval+*acquireTimeout, "-interval plus -acquire-timeout"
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
	if *gnssProvider != "nmea" && *gnssProvider != "gpsd" {
		errLog.Print("error: -gnss-provider must be nmea or gpsd")
		return 2
	}
	if *gnssProvider == "gpsd" {
		if _, _, err := net.SplitHostPort(*gpsdAddress); err != nil {
			errLog.Printf("error: -gpsd-address must be host:port: %v", err)
			return 2
		}
		if staticMode || *device != "" || *usbID != "" || *usbSerial != "" {
			errLog.Print("error: GPSD cannot be combined with fixed coordinates or direct receiver selectors")
			return 2
		}
		if rc.Mode == report.ModePowerCycle {
			errLog.Print("error: GPSD cannot be combined with USB power cycling; the receiver is shared")
			return 2
		}
	} else if set["gpsd-address"] || set["gpsd-device"] {
		errLog.Print("error: GPSD options require -gnss-provider gpsd")
		return 2
	}
	if staticMode && !(set["lat"] && set["lon"]) {
		errLog.Print("error: -lat and -lon must be given together")
		return 2
	}
	if staticMode && (*device != "" || *usbID != "" || *usbSerial != "") {
		errLog.Print("error: a fixed position and a receiver selector are mutually exclusive; pick one")
		return 2
	}
	if staticMode && rc.Mode == report.ModePowerCycle {
		errLog.Print("error: power-cycle requires a USB GNSS receiver, not a fixed position")
		return 2
	}
	if *dryRun && rc.Mode == report.ModePowerCycle {
		errLog.Print("error: -dry-run cannot be combined with USB power cycling")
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
	var tak *takserver.Client
	var takInfo takserver.TLSInfo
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
		switch {
		case err == transport.ErrNoDestinations && *takServer != "":
			// Server-only: a fixed site with no local ATAK users. Nothing
			// goes on the local wire, so no interface is needed.
			sender = nil
		case err != nil:
			errLog.Printf("error: %v", err)
			if err == transport.ErrNoDestinations {
				errLog.Print("hint: pass -interface br-lan (there is no default; an unpinned multicast send leaves by the WAN)")
			}
			return 2
		default:
			defer sender.Close()
		}

		if *autoIfaces {
			errLog.Print("WARNING: -auto-interfaces includes the WAN; position data may leave the local network")
		}

		if *takServer != "" {
			tc := takserver.TLSConfig{
				P12File:            *takP12,
				P12Password:        firstNonEmpty(*takP12Pass, os.Getenv(envTAKP12Password)),
				CertFile:           *takCert,
				KeyFile:            *takKey,
				CAFile:             *takCA,
				TruststoreFile:     *takTruststore,
				TruststorePassword: firstNonEmpty(*takTruststorePass, os.Getenv(envTAKTruststorePassword)),
				Verify:             takserver.Verify(*takVerify),
			}
			tak, takInfo, err = buildTAK(*takServer, *takProto, tc, logger.Printf)
			if err != nil {
				errLog.Printf("error: %v", err)
				return 2
			}
		}
	}

	logger.Printf("router-cot %s starting", version)
	logger.Printf("uid       %s", uid)
	logger.Printf("callsign  %s", cs)
	logger.Printf("type      %s how=%s stale=%s", cfg.Type, cfg.How, cfg.Stale)
	if *dryRun {
		logger.Print("dest      dry-run, nothing is transmitted")
	} else if sender != nil {
		logger.Printf("dest      %s via %s", sender.Group(), destDescription(ifaces, *autoIfaces, unicast))
	} else {
		logger.Print("dest      no local multicast or unicast; TAK server only")
	}
	if tak != nil {
		logTAKSetup(logger, errLog, tak, takInfo)
	}

	var telem *telemetry.Collector
	if len(telemSet) > 0 {
		telem = telemetry.NewCollector(telemetry.Config{Fields: telemSet, LAN: ifaces, Logf: logger.Printf})
		logger.Printf("telemetry %s (sampled every %s)", telemSet, telem.Every)
		if telemSet.Has(telemetry.LANIP) || telemSet.Has(telemetry.WANIP) {
			switch {
			case tak != nil:
				errLog.Print("WARNING: -telemetry includes this router's addresses and -tak-server is set; they leave the local network with every event")
			case *autoIfaces:
				errLog.Print("WARNING: -telemetry includes this router's addresses and -auto-interfaces includes the WAN; they may leave the local network")
			}
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	p := &publisher{
		cfg:    cfg,
		sender: sender,
		tak:    tak,
		telem:  telem,
		logger: logger,
		errLog: errLog,
		gate:   report.New(rc),
		maxAge: *maxAge,
		dryRun: *dryRun,
	}
	provider := *gnssProvider
	if staticMode {
		provider = "static"
	}
	p.status = newRuntimeStatus(version, uid, cs, provider, runtimeDestinations(
		*dryRun, sender, *group, *port, ifaces, *autoIfaces, unicast, tak, *takProto,
	), *dryRun, time.Now())
	var gps *gpsState
	if *gpsStatus {
		gps = &gpsState{static: staticMode, setClock: func(t time.Time) error {
			err := setSystemClock(t)
			if err != nil {
				errLog.Printf("GPS clock setting failed: %v", err)
			} else {
				logger.Print("system clock manually set from GPS")
			}
			return err
		}}
		listener, err := startGPSStatus(ctx, gpsSocketPath, gps, *maxAge)
		if err != nil {
			errLog.Printf("GPS status: %v", err)
			return 1
		}
		defer listener.Close()
	}

	// Telemetry samples on its own goroutine for the same reason the server
	// link does: a slow reading must never delay a position. The first
	// sample is taken here so the first event already carries it.
	if telem != nil {
		telem.Refresh(ctx)
		go telem.Run(ctx)
	}

	// The server link runs on its own goroutine so a slow or dead WAN can
	// never hold up the local publisher; the publisher only ever hands it
	// the latest event and moves on.
	var takDone chan struct{}
	if tak != nil {
		takDone = make(chan struct{})
		go func() {
			defer close(takDone)
			_ = tak.Run(ctx)
		}()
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
	} else if *gnssProvider == "gpsd" {
		src = &gpsd.Reader{
			Address: *gpsdAddress,
			Device:  *gpsdDevice,
			OnEvent: func(m string) { logger.Printf("gnss: %s", m) },
		}
	} else {
		src = &nmea.Reader{
			Selector: nmea.Selector{Path: *device, VIDPID: *usbID, Serial: *usbSerial},
			OnEvent:  func(m string) { logger.Printf("gnss: %s", m) },
		}
	}

	onFix := func(f gnss.Fix) {
		p.reportFixStatus(f, time.Now())
		if gps != nil && !staticMode {
			gps.update(f)
		}
		p.onFix(f)
	}
	publishFix := func(f gnss.Fix) bool {
		p.reportFixStatus(f, time.Now())
		if gps != nil {
			gps.update(f)
		}
		return p.onFix(f)
	}
	var statusWriter *runtimeStatusWriter
	if *statusFile != "" {
		statusWriter, err = startRuntimeStatusWriter(*statusFile, func() runtimeStatusDocument {
			return p.status.snapshot(time.Now(), *maxAge, p.tak)
		}, errLog.Printf)
		if err != nil {
			errLog.Printf("error: start status file: %v", err)
			return 1
		}
	}
	var recoveryErr error
	if rc.Mode == report.ModePowerCycle {
		var power *usbpower.Controller
		power, err = usbpower.New()
		if err == nil {
			err = runPowerCycles(ctx, src, publishFix, func() error {
				return checkUSBDevices(nmea.Selector{Path: *device, VIDPID: *usbID, Serial: *usbSerial})
			}, statusPower{cyclePower: power, gps: gps}, *interval, *acquireTimeout, logger, errLog)
			recoveryErr = power.Close()
		}
	} else {
		err = src.Run(ctx, onFix)
	}
	interrupted := ctx.Err() != nil
	cancel()
	if takDone != nil {
		<-takDone
	}
	if err != nil && !interrupted {
		p.status.setError(err.Error())
	}
	p.status.stop()
	var statusCloseErr error
	if statusWriter != nil {
		statusCloseErr = statusWriter.close()
		if statusCloseErr != nil {
			errLog.Printf("status file: %v", statusCloseErr)
		}
	}
	p.summary()
	if statusCloseErr != nil {
		return 1
	}
	if recoveryErr != nil {
		errLog.Printf("USB power recovery failed: %v", recoveryErr)
		return 1
	}
	if err != nil && !interrupted {
		errLog.Printf("position source stopped: %v", err)
		return 1
	}
	logger.Print("shutdown")
	return 0
}

// publisher turns fixes into CoT events, subject to a reporting strategy.
type publisher struct {
	cfg    cot.Config
	sender *transport.Sender    // local multicast/unicast; nil in server-only mode
	tak    *takserver.Client    // upstream TAK server; nil unless configured
	telem  *telemetry.Collector // router stats; nil unless -telemetry names fields
	logger *log.Logger          // routine progress -> stdout -> daemon.info
	errLog *log.Logger          // genuine faults   -> stderr -> daemon.err
	gate   *report.Gate
	maxAge time.Duration
	dryRun bool
	status *runtimeStatus

	mu        sync.Mutex
	lastSent  time.Time
	sent      int
	skipped   int
	failed    int
	lastKey   string
	whyRepeat int

	fixStatus   string
	fixStatusAt time.Time

	telemOversize bool
}

// maxEventBytes is the largest event that may carry telemetry.
//
// An Ethernet datagram holds 1472 bytes of UDP payload, and a mesh or VPN
// encapsulation takes some of that. Past it the kernel fragments, and a
// fragmented multicast datagram is lost whole if any piece is. The position
// is the reason this daemon exists, so when the two do not fit together it
// is the telemetry that goes.
const maxEventBytes = 1400

// encode marshals ev, adding telemetry when there is a current sample and
// the result still fits in one datagram.
func (p *publisher) encode(ev *cot.Event) ([]byte, error) {
	base, err := ev.Marshal()
	if err != nil || p.telem == nil {
		return base, err
	}
	snap, ok := p.telem.Latest()
	if !ok {
		return base, nil
	}

	// Work on a copy so the event is unchanged if telemetry is dropped.
	with, detail := *ev, *ev.Detail
	with.Detail = &detail
	with.AttachTelemetry(snap)
	full, err := with.Marshal()
	if err != nil {
		return base, nil
	}

	oversize := len(full) > maxEventBytes
	if oversize != p.telemOversize {
		p.telemOversize = oversize
		if oversize {
			p.errLog.Printf("telemetry omitted: the event would be %d bytes, over the %d-byte datagram budget (shorten -remarks or enable fewer -telemetry fields)", len(full), maxEventBytes)
		} else {
			p.logger.Print("telemetry fits again and is being sent")
		}
	}
	if oversize {
		return base, nil
	}
	return full, nil
}

func (p *publisher) onFix(f gnss.Fix) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	p.status.observeFix(f, now)
	d := p.gate.Decide(f, now)
	if !d.Publish {
		return false
	}

	ev, err := cot.FromFix(f, p.cfg, now, p.maxAge)
	if err != nil {
		p.skipped++
		p.status.skipped()
		p.note(p.logger, "withheld", err.Error())
		return false
	}
	payload, err := p.encode(ev)
	if err != nil {
		p.failed++
		p.status.eventFailed(err.Error())
		p.errLog.Printf("marshal: %v", err)
		return false
	}

	if p.dryRun {
		fmt.Println(string(payload))
		p.accept(f, now, d)
		return true
	}

	// Local delivery is synchronous and decides whether this counts as a
	// publication. The TAK server gets the same bytes, asynchronously,
	// and only counts on its own when there is no local destination at
	// all: otherwise a dead WAN would make a healthy mesh look failed.
	var res transport.Result
	delivered := false
	if p.sender != nil {
		var err error
		res, err = p.sender.Send(payload)
		p.status.packetCounts(len(res.Sent), len(res.Failed))
		if err != nil {
			p.failed++
			p.status.eventFailed(err.Error())
			p.note(p.errLog, "send", err.Error())
		} else {
			delivered = true
		}
	}
	if p.tak != nil {
		p.tak.Offer(payload, now.Add(p.cfg.Stale))
		if p.sender == nil {
			delivered = true
			res.Sent = []string{"tak-server (queued)"}
		}
	}
	if !delivered {
		return false
	}
	p.accept(f, now, d)
	if len(res.Failed) > 0 {
		p.status.setError("partial delivery: " + res.String())
		p.note(p.errLog, "partial", "partial delivery: "+res.String())
	}
	if p.sent == 1 {
		p.logger.Printf("first event published: %s (%d bytes, %s)", ev.UID, len(payload), res)
	}
	return true
}

func (p *publisher) reportFixStatus(f gnss.Fix, now time.Time) {
	if f.Valid && f.Mode != gnss.ModeNoFix && f.Quality != gnss.QualityInvalid {
		p.mu.Lock()
		p.fixStatus, p.fixStatusAt = "", time.Time{}
		p.mu.Unlock()
		return
	}

	var counts []string
	if f.SatsUsedValid {
		counts = append(counts, fmt.Sprintf("used: %d", f.SatsUsed))
	}
	if f.SatsInViewValid {
		counts = append(counts, fmt.Sprintf("in view: %d", f.SatsInView))
	}
	message := "no fix yet"
	if len(counts) != 0 {
		message += " (satellites " + strings.Join(counts, ", ") + ")"
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fixStatus != "no-fix" || now.Sub(p.fixStatusAt) >= time.Minute {
		p.logger.Printf("gnss: %s", message)
		p.fixStatus, p.fixStatusAt = "no-fix", now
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
	p.status.sendAccepted(now, !p.dryRun && p.sender != nil)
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
	if p.tak != nil {
		p.logger.Printf("tak server %s: %s", p.tak.Addr(), p.tak.Stats())
	}
}

// Environment variables for secrets, so the init script can keep a
// passphrase out of the command line where 'ps' shows it.
const (
	envTAKP12Password        = "ROUTER_COT_TAK_P12_PASSWORD"
	envTAKTruststorePassword = "ROUTER_COT_TAK_TRUSTSTORE_PASSWORD"
)

// buildTAK constructs the server client from flags.
func buildTAK(addr, proto string, tc takserver.TLSConfig, logf func(string, ...any)) (*takserver.Client, takserver.TLSInfo, error) {
	cfg := takserver.Config{Addr: addr, Logf: logf}
	var info takserver.TLSInfo
	switch strings.ToLower(proto) {
	case "tls":
		var err error
		cfg.TLS, info, err = tc.Build(addr)
		if err != nil {
			return nil, info, err
		}
	case "tcp":
		if tc.P12File != "" || tc.CertFile != "" || tc.KeyFile != "" || tc.CAFile != "" || tc.TruststoreFile != "" {
			return nil, info, fmt.Errorf("-tak-protocol tcp is plaintext; certificate options only apply to tls")
		}
	default:
		return nil, info, fmt.Errorf("-tak-protocol must be tls or tcp, not %q", proto)
	}
	c, err := takserver.New(cfg)
	return c, info, err
}

func logTAKSetup(logger, errLog *log.Logger, tak *takserver.Client, info takserver.TLSInfo) {
	logger.Printf("tak       %s://%s (routed, normally via the WAN uplink)", tak.Scheme(), tak.Addr())
	if tak.Scheme() == "tcp" {
		errLog.Print("WARNING: -tak-protocol tcp sends position in plaintext with no server authentication")
		return
	}
	logger.Printf("          identity %s", info.Identity)
	logger.Printf("          trust    %s, verify=%s", info.Trust, info.Verify)
	for _, w := range info.Warnings {
		errLog.Printf("WARNING: tak server: %s", w)
	}
	if info.Verify == takserver.VerifyNone {
		errLog.Print("WARNING: -tak-verify none: the server is not authenticated; anyone on the path can read or alter the stream")
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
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

func runtimeDestinations(dryRun bool, sender *transport.Sender, group string, port int, ifaces []string, auto bool, unicast []string, tak *takserver.Client, takProtocol string) []string {
	var destinations []string
	if dryRun {
		destinations = append(destinations, "dry-run (no transmission)")
	}
	if sender != nil || dryRun {
		if len(ifaces) > 0 {
			destinations = append(destinations, fmt.Sprintf("udp://%s:%d via %s", group, port, strings.Join(ifaces, ",")))
		} else if auto {
			destinations = append(destinations, fmt.Sprintf("udp://%s:%d via auto-interfaces", group, port))
		}
		for _, address := range unicast {
			destinations = append(destinations, "udp://"+address)
		}
	}
	if tak != nil {
		protocol := takProtocol
		if protocol == "" {
			protocol = "tls"
		}
		destinations = append(destinations, protocol+"://"+tak.Addr())
	}
	if len(destinations) == 0 {
		destinations = append(destinations, "none")
	}
	return destinations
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
