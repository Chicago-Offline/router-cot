// Package report decides when a fix is worth transmitting.
//
// Fixed-interval reporting is the honest default: it says nothing about the
// node beyond "still here", and its cost is predictable. But a router bolted
// to a mast sends an identical packet every five seconds forever, and a router
// in a moving vehicle sends one every five seconds whether it has travelled
// two metres or two hundred. Neither matches what a client needs.
//
// Adaptive reporting publishes on *change*: distance since the last published
// position, course change while actually moving, and a heartbeat so the marker
// never expires in ATAK. Nothing here invents a value -- it only gates events
// the position source already produced.
package report

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// Mode selects a reporting strategy.
type Mode string

const (
	// ModeInterval publishes every MinInterval. Predictable, dumb, correct.
	ModeInterval Mode = "interval"
	// ModeAdaptive publishes on movement, course change, or heartbeat.
	ModeAdaptive Mode = "adaptive"
	// ModePowerCycle publishes once per powered GPS acquisition.
	ModePowerCycle Mode = "power-cycle"
)

// Defaults. MoveMetres and TurnDegrees are deliberately coarse: see
// NoisyMoveMetres.
const (
	DefaultMinInterval = 5 * time.Second
	DefaultMaxInterval = time.Minute
	DefaultMoveMetres  = 25
	DefaultTurnDegrees = 45
	DefaultMinSpeedMPS = 1.0

	// DefaultMinSats is one more satellite than a 3D solution geometrically
	// requires, so there is some redundancy behind the position. Measured on
	// a stationary GL-MT3000 with a u-blox 7 indoors: a 3-to-4 satellite
	// solution flipping between 2D and 3D reported 2.1-2.6 m/s of ground
	// speed on a router bolted to a shelf, and hopped 30 m in five seconds
	// when the constellation changed under it.
	DefaultMinSats = 5
	// DefaultRequire3D is true for the same reason. A 2D solution has no
	// height component and is the usual symptom of poor geometry.
	DefaultRequire3D = true

	// NoisyMoveMetres is the point below which ordinary GNSS scatter alone
	// trips a distance trigger. A consumer-grade receiver standing still
	// wanders several metres; set MoveMetres under this and a stationary
	// router reports continuously while claiming to be movement-driven.
	// Not enforced -- an RTK receiver has every right to a 2 m threshold --
	// but worth saying out loud.
	NoisyMoveMetres = 10
)

// earthRadiusMetres is the IUGG mean radius. Great-circle distance on a sphere
// is wrong by up to ~0.5% against the WGS-84 ellipsoid; at thresholds measured
// in tens of metres that is centimetres, and the alternative (Vincenty) buys
// precision this decision does not use.
const earthRadiusMetres = 6371008.8

// Config is a reporting strategy.
type Config struct {
	Mode Mode

	// MinInterval is a floor on publication rate in every mode, and the
	// publication period itself in ModeInterval.
	MinInterval time.Duration

	// MaxInterval is the heartbeat: publish even when nothing changed, so
	// the marker does not go stale. ModeAdaptive only.
	MaxInterval time.Duration

	// MoveMetres is the distance from the last published position that
	// triggers a report. Zero disables the distance trigger.
	MoveMetres float64

	// TurnDegrees is the course change that triggers a report. Zero
	// disables the turn trigger.
	TurnDegrees float64

	// MinSpeedMPS suppresses the turn trigger below this ground speed.
	// A stationary receiver's reported course is noise spinning through
	// 360 degrees, and without this floor it alone would fire the turn
	// trigger on every fix.
	//
	// It is necessary but not sufficient: a marginal fix reports phantom
	// speed well above any sane floor, which is what MinSats and Require3D
	// are for.
	MinSpeedMPS float64

	// MinSats is the number of satellites below which movement is not
	// believed. Zero disables the check.
	MinSats int

	// Require3D suppresses the movement triggers on a 2D solution.
	Require3D bool
}

// TrustMotion reports whether f is a good enough solution for a change in it
// to mean the router moved.
//
// This gates the triggers only. It never gates publication: a marginal fix is
// still a position the operator asked to transmit, and withholding it would
// put a stale marker on somebody's screen. The failure mode it prevents is the
// opposite one -- a parked router reporting continuously because its own
// solution is wandering, and claiming "moved 30 m" while bolted to a shelf.
//
// Both values come straight from the receiver. Nothing is derived from DOP
// (D5): HDOP is geometry, not metres, and converting it would require
// inventing a UERE.
func (c Config) TrustMotion(f gnss.Fix) bool {
	if !f.Valid {
		return false
	}
	if c.Require3D && f.Mode != gnss.Mode3D {
		return false
	}
	if c.MinSats > 0 && f.SatsUsed < c.MinSats {
		return false
	}
	return true
}

// ErrUnknownMode is returned for a strategy name that is not implemented.
var ErrUnknownMode = errors.New("unknown reporting strategy")

// Validate reports whether the configuration can be run.
func (c Config) Validate() error {
	switch c.Mode {
	case ModeInterval, ModeAdaptive, ModePowerCycle:
	default:
		return fmt.Errorf("%w %q (want %q, %q or %q)", ErrUnknownMode, c.Mode, ModeInterval, ModeAdaptive, ModePowerCycle)
	}
	if c.MinInterval <= 0 {
		return errors.New("minimum interval must be positive")
	}
	if c.Mode != ModeAdaptive {
		return nil
	}
	if c.MaxInterval <= c.MinInterval {
		return fmt.Errorf("maximum interval (%s) must exceed minimum interval (%s)", c.MaxInterval, c.MinInterval)
	}
	if c.MoveMetres < 0 {
		return errors.New("move threshold cannot be negative")
	}
	if c.TurnDegrees < 0 || c.TurnDegrees > 180 {
		return errors.New("turn threshold must be between 0 and 180 degrees")
	}
	if c.MinSpeedMPS < 0 {
		return errors.New("minimum speed cannot be negative")
	}
	if c.MinSats < 0 {
		return errors.New("minimum satellite count cannot be negative")
	}
	return nil
}

// Degenerate reports that an adaptive configuration has no change trigger
// left, so it will behave exactly like interval reporting at MaxInterval.
// Legal, but almost always a mistake worth telling the operator about.
func (c Config) Degenerate() bool {
	return c.Mode == ModeAdaptive && c.MoveMetres <= 0 && c.TurnDegrees <= 0
}

// Decision is the gate's answer for one fix.
type Decision struct {
	Publish bool
	// Reason is a short category -- "first", "interval", "moved",
	// "turned", "heartbeat" -- stable enough to count and key a log
	// deduplicator on.
	Reason string
	// Detail is human-readable and may vary per occurrence.
	Detail string
}

// Gate applies a Config to a stream of fixes.
//
// Deciding and recording are separate on purpose: a fix that is withheld for
// clock skew, or whose transmission fails, must not advance the gate. Only a
// position that actually reached the wire becomes the new reference, otherwise
// a send outage silently turns into a distance trigger that can never fire.
type Gate struct {
	cfg Config

	published   bool
	last        time.Time
	lastLat     float64
	lastLon     float64
	lastTrusted bool
	lastCourse  float64
	hasCourse   bool
	reasonCount map[string]int
	untrusted   int
}

// New returns a Gate for cfg. Call Validate first.
func New(cfg Config) *Gate {
	return &Gate{cfg: cfg, reasonCount: map[string]int{}}
}

// Config returns the strategy this gate applies.
func (g *Gate) Config() Config { return g.cfg }

// Decide reports whether f should be published now.
func (g *Gate) Decide(f gnss.Fix, now time.Time) Decision {
	if !g.published {
		return Decision{Publish: true, Reason: "first", Detail: "first fix"}
	}

	since := now.Sub(g.last)
	if since < g.cfg.MinInterval {
		return Decision{}
	}
	if g.cfg.Mode != ModeAdaptive {
		return Decision{Publish: true, Reason: "interval"}
	}

	// The movement triggers need a solution worth believing at BOTH ends of
	// the comparison. Measuring distance from a reference position that was
	// itself a 3-satellite hop produces a phantom move on the next good fix,
	// so an untrusted reference disqualifies the distance trigger until the
	// heartbeat publishes a trustworthy one and resets it.
	trusted := g.cfg.TrustMotion(f)
	if !trusted {
		g.untrusted++
	}

	// Distance and course are checked before the heartbeat so that a report
	// caused by real movement is attributed to movement, not to the clock.
	if trusted && g.lastTrusted {
		if g.cfg.MoveMetres > 0 {
			d := DistanceMetres(g.lastLat, g.lastLon, f.Lat, f.Lon)
			if d >= g.cfg.MoveMetres {
				return Decision{Publish: true, Reason: "moved", Detail: fmt.Sprintf("moved %.0f m", d)}
			}
		}
		if g.cfg.TurnDegrees > 0 && g.hasCourse && f.CourseValid && g.movingEnough(f) {
			t := CourseChangeDegrees(g.lastCourse, f.CourseDeg)
			if t >= g.cfg.TurnDegrees {
				return Decision{Publish: true, Reason: "turned", Detail: fmt.Sprintf("turned %.0f deg", t)}
			}
		}
	}
	if since >= g.cfg.MaxInterval {
		return Decision{Publish: true, Reason: "heartbeat"}
	}
	return Decision{}
}

// movingEnough reports whether f is fast enough for its course to mean
// anything. An unknown speed is treated as fast enough: receivers report
// course mainly when moving, and refusing to trust it would disable the turn
// trigger entirely on providers that omit speed.
func (g *Gate) movingEnough(f gnss.Fix) bool {
	if g.cfg.MinSpeedMPS <= 0 || !f.SpeedValid {
		return true
	}
	return f.SpeedMPS >= g.cfg.MinSpeedMPS
}

// Accept records that f was successfully published at now.
func (g *Gate) Accept(f gnss.Fix, now time.Time, reason string) {
	g.published = true
	g.last = now
	// The reference is always the position that actually went on the wire,
	// trustworthy or not, because "distance since the last report" has to be
	// measured from what the client was last told. Whether that reference is
	// believable is recorded alongside it rather than silently substituted.
	g.lastLat, g.lastLon = f.Lat, f.Lon
	g.lastTrusted = g.cfg.TrustMotion(f)
	g.hasCourse = false
	if f.CourseValid && g.lastTrusted {
		g.lastCourse, g.hasCourse = f.CourseDeg, true
	}
	if reason != "" {
		g.reasonCount[reason]++
	}
}

// Breakdown returns a stable "reason=count" summary of what caused reports,
// or the empty string in interval mode where there is only one answer.
func (g *Gate) Breakdown() string {
	if g.cfg.Mode != ModeAdaptive {
		return ""
	}
	var parts []string
	for _, k := range []string{"first", "moved", "turned", "heartbeat"} {
		if n := g.reasonCount[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", k, n))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	if g.untrusted > 0 {
		parts = append(parts, fmt.Sprintf("untrusted=%d", g.untrusted))
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += " " + p
	}
	return out
}

// Untrusted reports how many fixes were too weak for their movement to be
// believed. A high count next to a low published count means the receiver,
// not the thresholds, is the limiting factor.
func (g *Gate) Untrusted() int { return g.untrusted }

// DistanceMetres is the great-circle distance between two WGS-84 coordinates.
func DistanceMetres(lat1, lon1, lat2, lon2 float64) float64 {
	p1 := lat1 * math.Pi / 180
	p2 := lat2 * math.Pi / 180
	dp := (lat2 - lat1) * math.Pi / 180
	dl := (lon2 - lon1) * math.Pi / 180

	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * earthRadiusMetres * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

// CourseChangeDegrees is the smaller of the two angles between two headings,
// so 350 deg to 010 deg is 20, not 340.
func CourseChangeDegrees(from, to float64) float64 {
	d := math.Mod(math.Abs(to-from), 360)
	if d > 180 {
		d = 360 - d
	}
	return d
}
