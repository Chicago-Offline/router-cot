// Package static provides a fixed, operator-asserted position source.
//
// Most routers never move. A mast-mounted node, a shop repeater or a mains
// powered gateway has a position that is known to the person installing it
// and does not need a GNSS receiver to discover it.
//
// This is not a violation of the project's "never fabricate" rule (SPEC §6).
// The rule forbids the *software* inventing a quantity it was not told. A
// coordinate typed by the installer is an assertion by a human, and CoT has a
// dedicated way to say so: how="h-e", human entered, as distinct from
// how="m-g", machine/GPS derived. A consumer can tell the difference.
//
// What is still not invented: accuracy. A static source leaves EPH and EPV
// invalid, so the event carries the CoT unknown sentinel rather than a
// confident-looking radius the installer never measured.
package static

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// minPlausibleClock is the floor for the host clock in static mode.
//
// A static position has no receiver time, so it must be stamped with host
// time, and an OpenWrt router with no RTC and no NTP boots at the epoch. A
// CoT event stamped 1970 arrives already stale and the marker never appears,
// which is a confusing failure to debug from the client end.
//
// 🔴 This catches an *unset* clock, not a merely wrong one. OpenWrt seeds the
// clock from the firmware build date, which looks plausible and is not
// detectable here. Static mode still needs working NTP to be correct; this
// only turns the worst case into a clear log line.
var minPlausibleClock = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// ErrClockUnset reports a host clock too early to be real.
var ErrClockUnset = errors.New("static: host clock is unset (before 2020); a CoT event stamped this early arrives permanently stale. Fix NTP first")

// Source emits one fix per Interval at a fixed coordinate.
type Source struct {
	// Lat and Lon are decimal degrees, WGS-84.
	Lat, Lon float64

	// HAE is height above the WGS-84 ellipsoid in metres. Optional: leave
	// HAEValid false and the event carries no altitude rather than a
	// guessed one.
	HAE      float64
	HAEValid bool

	// Interval is the emit period. The publisher rate-limits independently;
	// this only needs to be fast enough to feed it.
	Interval time.Duration

	// Now defaults to time.Now. Injectable for tests.
	Now func() time.Time

	// OnEvent, when set, receives human-readable lifecycle notes, matching
	// nmea.Reader so serve can treat the two sources alike.
	OnEvent func(string)
}

// Validate checks the coordinate before anything is transmitted.
func (s *Source) Validate() error {
	if math.IsNaN(s.Lat) || math.IsNaN(s.Lon) {
		return errors.New("static: latitude and longitude are both required")
	}
	if s.Lat < -90 || s.Lat > 90 {
		return fmt.Errorf("static: latitude %g is outside [-90,90]", s.Lat)
	}
	if s.Lon < -180 || s.Lon > 180 {
		return fmt.Errorf("static: longitude %g is outside [-180,180]", s.Lon)
	}
	// Null Island. Nothing is ever really here, and 0,0 is overwhelmingly
	// the signature of an unset field rather than a deliberate coordinate.
	// Refusing it is the same instinct as refusing a synthesized position:
	// a plausible-looking lie is worse than an error.
	if s.Lat == 0 && s.Lon == 0 {
		return errors.New("static: refusing 0,0 (Null Island) - that is almost always an unset value, not a position")
	}
	if s.Interval <= 0 {
		return errors.New("static: interval must be positive")
	}
	return nil
}

func (s *Source) note(msg string) {
	if s.OnEvent != nil {
		s.OnEvent(msg)
	}
}

// Run emits fixes until ctx is cancelled.
func (s *Source) Run(ctx context.Context, fn func(gnss.Fix)) error {
	if err := s.Validate(); err != nil {
		return err
	}
	now := s.Now
	if now == nil {
		now = time.Now
	}
	if t := now().UTC(); t.Before(minPlausibleClock) {
		return ErrClockUnset
	}

	alt := "no altitude"
	if s.HAEValid {
		alt = fmt.Sprintf("hae %.1fm", s.HAE)
	}
	s.note(fmt.Sprintf("static position %.7f,%.7f (%s), accuracy unknown", s.Lat, s.Lon, alt))

	tick := time.NewTicker(s.Interval)
	defer tick.Stop()

	emit := func() { fn(s.fix(now().UTC())) }
	emit() // Publish immediately; do not make the operator wait one interval.

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			emit()
		}
	}
}

func (s *Source) fix(t time.Time) gnss.Fix {
	f := gnss.Fix{
		Time:      t,
		TimeValid: true,
		Lat:       s.Lat,
		Lon:       s.Lon,
		Valid:     true,
		// QualityManual is the NMEA code for an operator-entered position,
		// which is exactly what this is.
		Quality: gnss.QualityManual,
		Mode:    gnss.Mode2D,
	}
	if s.HAEValid {
		f.HAE, f.HAEValid = s.HAE, true
		f.Mode = gnss.Mode3D
	}
	// EPH and EPV stay invalid on purpose. The installer gave a position,
	// not a measurement of its own error.
	return f
}
