// Package gnss defines the provider-independent representation of a GNSS fix.
//
// Design rule, from SPEC §6: never fabricate values. Every optional quantity
// carries an explicit validity flag, and a consumer that ignores the flag gets
// a zero, not a plausible lie. In particular there is no "0,0 means no fix"
// convention anywhere in this package.
package gnss

import "time"

// Mode is the solution dimensionality reported by the receiver.
type Mode int

const (
	ModeUnknown Mode = iota
	ModeNoFix
	Mode2D
	Mode3D
)

func (m Mode) String() string {
	switch m {
	case ModeNoFix:
		return "no-fix"
	case Mode2D:
		return "2d"
	case Mode3D:
		return "3d"
	default:
		return "unknown"
	}
}

// Quality is the GGA fix-quality indicator.
type Quality int

const (
	QualityInvalid   Quality = 0
	QualityGPS       Quality = 1
	QualityDGPS      Quality = 2
	QualityPPS       Quality = 3
	QualityRTKFix    Quality = 4
	QualityRTKF      Quality = 5
	QualityEstimated Quality = 6
	QualityManual    Quality = 7
	QualitySim       Quality = 8
)

// Fix is one position solution.
//
// Time is the UTC instant reported by the receiver itself, not host time. The
// host clock on an OpenWrt router without an RTC is routinely weeks wrong (we
// measured ~7 weeks on the GL-MT3000), so receiver time is the authority.
type Fix struct {
	// Time is the receiver's UTC timestamp for this solution.
	Time      time.Time
	TimeValid bool
	// TimeReceivedAt is the host monotonic time at which the RMC timestamp
	// arrived. TimeTrusted requires an active RMC with position and date.
	TimeReceivedAt time.Time
	TimeTrusted    bool

	// Lat and Lon are decimal degrees, WGS-84. Only meaningful when Valid.
	Lat float64
	Lon float64

	// Valid reports that the receiver asserted a usable 2D position
	// (RMC status A, or GGA quality != 0). A Fix with Valid false must never
	// be published.
	Valid bool

	Mode    Mode
	Quality Quality

	// MSL is altitude above mean sea level in metres, as reported by GGA.
	MSL      float64
	MSLValid bool

	// GeoidSep is the geoid separation in metres (GGA field 11).
	GeoidSep      float64
	GeoidSepValid bool

	// HAE is height above the WGS-84 ellipsoid in metres. This is what CoT
	// wants. For NMEA it is derived as MSL + GeoidSep and is only valid when
	// both inputs are.
	HAE      float64
	HAEValid bool

	// SpeedMPS is ground speed in metres per second.
	SpeedMPS   float64
	SpeedValid bool

	// CourseDeg is course over ground in true degrees. Receivers omit this
	// when stationary, so absence is normal and must not become 0.0.
	CourseDeg   float64
	CourseValid bool

	// Dilution of precision. Unitless.
	PDOP, HDOP, VDOP                float64
	PDOPValid, HDOPValid, VDOPValid bool

	SatsUsed        int
	SatsUsedValid   bool
	SatsInView      int
	SatsInViewValid bool

	// EPH and EPV are 1-sigma horizontal/vertical position error estimates in
	// metres, when the provider actually reports them (gpsd does; raw NMEA
	// does not). See D5 in docs/research.md: we do not synthesise these from
	// HDOP, because that requires inventing a UERE.
	EPH      float64
	EPHValid bool
	EPV      float64
	EPVValid bool
}

// Age reports how old the fix is relative to now.
func (f Fix) Age(now time.Time) time.Duration {
	if !f.TimeValid {
		return 0
	}
	return now.Sub(f.Time)
}

// Publishable reports whether this fix may be turned into a CoT event.
//
// SPEC §6: reject invalid and expired fixes, and withhold publication until
// trustworthy UTC is available. A fix with no receiver timestamp fails the
// second test even if the position itself is good.
func (f Fix) Publishable(now time.Time, maxAge time.Duration) bool {
	if !f.Valid || !f.TimeValid {
		return false
	}
	if f.Mode == ModeNoFix || f.Quality == QualityInvalid {
		return false
	}
	age := f.Age(now)
	if age < 0 {
		age = -age
	}
	return age <= maxAge
}
