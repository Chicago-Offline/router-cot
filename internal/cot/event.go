// Package cot builds Cursor-on-Target 2.0 events.
//
// Written clean-room against the public CoT 2.0 event schema. Both of the
// obvious local references — OpenMANET's openmanetd and our own dmr-cot — are
// GPL-3.0, and router-cot is MIT, so neither may be copied here. See D4 and
// D7 in docs/research.md.
package cot

import (
	"encoding/xml"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// Unknown is the CoT sentinel for an unknown ce/le. ATAK renders it as "no
// accuracy information" rather than drawing a misleadingly tight error ring.
//
// This matters because raw NMEA gives us DOP, not metres (D5): emitting a
// converted DOP would be inventing an accuracy figure.
const Unknown = 9999999.0

// DefaultType is the CoT type for this node.
//
// SPEC §7 proposed "a-f-G-E" but flagged it unvalidated. OpenMANET ships
// "a-f-G-E-S" for its GPS-derived position event, so that is our default
// until checked against real ATAK. Friendly / Ground / Equipment / Sensor.
const DefaultType = "a-f-G-E-S"

// DefaultHow is "machine, GPS derived".
const DefaultHow = "m-g"

// Source values for detail/precisionlocation, which tells a TAK client where
// a coordinate came from independently of the event's how attribute.
const (
	SrcGPS  = "GPS"
	SrcUser = "USER"
)

// precisionFor keeps detail/precisionlocation honest.
//
// Hardcoding geopointsrc="GPS" made every event claim a GPS origin, including
// events built from a coordinate an installer typed into LuCI. ATAK surfaces
// this in the marker detail, so it is a visible claim and not just metadata.
//
// altsrc is reported separately because altitude has its own provenance: a
// static node often knows where it is without knowing how high it is, and an
// absent altitude must not be attributed to a source at all.
func precisionFor(how string, haeValid bool) *PrecisionLocation {
	src := SrcGPS
	if how == HowHumanEntered {
		src = SrcUser
	}
	pl := &PrecisionLocation{GeoPointSrc: src}
	if haeValid {
		pl.AltSrc = src
	}
	return pl
}

// HowHumanEntered is "human, estimated/entered": a position asserted by an
// operator rather than measured by a receiver. Used when the daemon is given
// fixed coordinates, so a consumer can tell the two apart.
const HowHumanEntered = "h-e"

// Event is a CoT 2.0 event.
//
// Field order in the struct is the order ATAK and TAK Server expect to see,
// which matters for a few stricter parsers.
type Event struct {
	XMLName xml.Name `xml:"event"`
	Version string   `xml:"version,attr"`
	UID     string   `xml:"uid,attr"`
	Type    string   `xml:"type,attr"`
	How     string   `xml:"how,attr"`
	Time    string   `xml:"time,attr"`
	Start   string   `xml:"start,attr"`
	Stale   string   `xml:"stale,attr"`
	Point   Point    `xml:"point"`
	Detail  *Detail  `xml:"detail,omitempty"`
}

// Num is a float64 that always marshals as a plain decimal.
//
// This exists because encoding/xml formats float64 with %g, which turns the
// ce/le unknown sentinel 9999999.0 into "9.999999e+06". CoT consumers expect
// a decimal literal, and a TAK client that fails to parse the attribute may
// drop the whole event. Caught by TestMarshalShape, not by inspection.
type Num float64

// MarshalXMLAttr renders the value with strconv's shortest round-trip
// decimal form: no exponent, no trailing zeros.
func (n Num) MarshalXMLAttr(name xml.Name) (xml.Attr, error) {
	return xml.Attr{Name: name, Value: strconv.FormatFloat(float64(n), 'f', -1, 64)}, nil
}

// UnmarshalXMLAttr accepts either form, so an event we did not produce still
// round-trips.
func (n *Num) UnmarshalXMLAttr(attr xml.Attr) error {
	v, err := strconv.ParseFloat(attr.Value, 64)
	if err != nil {
		return fmt.Errorf("cot: attribute %s: %w", attr.Name.Local, err)
	}
	*n = Num(v)
	return nil
}

// Rounding limits for CoT numeric attributes.
//
// A float64 straight out of an NMEA division carries noise that is both
// meaningless and ugly on the wire: the first hardware capture sent
// lat="41.922776166666665" and hae="158.60000000000002". These limits are
// chosen well below what the hardware can actually resolve, so nothing real
// is discarded.
const (
	// latLonPlaces is ~11 mm at the equator. A u-blox 7 is good to metres.
	latLonPlaces = 7
	// metrePlaces is centimetres, for altitude, accuracy and speed.
	metrePlaces = 2
	// degreePlaces is for course over ground.
	degreePlaces = 1
)

// round trims a value to places decimal digits.
//
// The unknown sentinel is already integral, so it passes through untouched.
func round(v float64, places int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	p := math.Pow(10, float64(places))
	return math.Round(v*p) / p
}

// Point is the CoT location element. All values are required by the schema,
// so unknown ce/le are sent as Unknown rather than omitted.
type Point struct {
	Lat Num `xml:"lat,attr"`
	Lon Num `xml:"lon,attr"`
	HAE Num `xml:"hae,attr"`
	CE  Num `xml:"ce,attr"`
	LE  Num `xml:"le,attr"`
}

// Detail carries the optional descriptive sub-elements.
type Detail struct {
	Contact           *Contact           `xml:"contact,omitempty"`
	Group             *Group             `xml:"__group,omitempty"`
	PrecisionLocation *PrecisionLocation `xml:"precisionlocation,omitempty"`
	Track             *Track             `xml:"track,omitempty"`
	TAKv              *TAKv              `xml:"takv,omitempty"`
	Status            *Status            `xml:"status,omitempty"`
	Remarks           string             `xml:"remarks,omitempty"`
	Router            *Router            `xml:"__routercot,omitempty"`
}

type Contact struct {
	Callsign string `xml:"callsign,attr"`
}

type Group struct {
	Name string `xml:"name,attr"`
	Role string `xml:"role,attr"`
}

type PrecisionLocation struct {
	GeoPointSrc string `xml:"geopointsrc,attr"`
	AltSrc      string `xml:"altsrc,attr,omitempty"`
}

type Track struct {
	Speed  Num `xml:"speed,attr"`
	Course Num `xml:"course,attr"`
}

// TAKv identifies the producing software. We report router-cot honestly
// rather than impersonating an ATAK end-user device (SPEC §7).
type TAKv struct {
	Device   string `xml:"device,attr"`
	Platform string `xml:"platform,attr"`
	OS       string `xml:"os,attr"`
	Version  string `xml:"version,attr"`
}

type Status struct {
	Battery   string `xml:"battery,attr,omitempty"`
	Readiness string `xml:"readiness,attr,omitempty"`
}

// Config describes the node for every event it emits.
type Config struct {
	UID      string        // stable across reboots; see internal/identity
	Type     string        // defaults to DefaultType
	How      string        // defaults to DefaultHow
	Callsign string        // operator-visible name
	Remarks  string        // free text
	Stale    time.Duration // defaults to 1 minute

	// Device/Platform/OS/Version populate takv.
	Device   string
	Platform string
	OS       string
	Version  string
}

// TimeFormat is CoT's timestamp form: RFC3339 UTC with milliseconds.
const TimeFormat = "2006-01-02T15:04:05.000Z"

// FormatTime renders t in CoT form. The value is always expressed in UTC;
// CoT has no concept of a local timezone.
func FormatTime(t time.Time) string { return t.UTC().Format(TimeFormat) }

// ErrNotPublishable is returned when a fix must not be turned into an event.
type ErrNotPublishable struct{ Reason string }

func (e ErrNotPublishable) Error() string { return "cot: not publishable: " + e.Reason }

// FromFix builds an event from a GNSS fix.
//
// It refuses rather than guesses. SPEC §6 and §7 both forbid inventing
// position or accuracy, so a fix that is invalid, undated or stale produces
// an error, never an event at 0,0.
func FromFix(f gnss.Fix, cfg Config, now time.Time, maxAge time.Duration) (*Event, error) {
	if !f.Valid {
		return nil, ErrNotPublishable{"no valid position"}
	}
	if !f.TimeValid {
		return nil, ErrNotPublishable{"no trustworthy UTC from the receiver"}
	}
	if !f.Publishable(now, maxAge) {
		return nil, ErrNotPublishable{fmt.Sprintf("fix age %s exceeds %s", f.Age(now).Round(time.Second), maxAge)}
	}
	if cfg.UID == "" {
		return nil, ErrNotPublishable{"no UID configured"}
	}

	typ := cfg.Type
	if typ == "" {
		typ = DefaultType
	}
	how := cfg.How
	if how == "" {
		how = DefaultHow
	}
	stale := cfg.Stale
	if stale <= 0 {
		stale = time.Minute
	}

	// hae is required by the schema. When the receiver gave no usable
	// altitude we send the unknown sentinel rather than sea level.
	hae := Unknown
	if f.HAEValid {
		hae = f.HAE
	}

	ev := &Event{
		Version: "2.0",
		UID:     cfg.UID,
		Type:    typ,
		How:     how,
		Time:    FormatTime(f.Time),
		Start:   FormatTime(f.Time),
		Stale:   FormatTime(f.Time.Add(stale)),
		Point: Point{
			Lat: Num(round(f.Lat, latLonPlaces)),
			Lon: Num(round(f.Lon, latLonPlaces)),
			HAE: Num(round(hae, metrePlaces)),
			CE:  Num(round(valueOrUnknown(f.EPH, f.EPHValid), metrePlaces)),
			LE:  Num(round(valueOrUnknown(f.EPV, f.EPVValid), metrePlaces)),
		},
	}

	d := &Detail{
		PrecisionLocation: precisionFor(how, f.HAEValid),
	}
	if cfg.Callsign != "" {
		d.Contact = &Contact{Callsign: cfg.Callsign}
	}
	if cfg.Device != "" || cfg.Platform != "" {
		d.TAKv = &TAKv{Device: cfg.Device, Platform: cfg.Platform, OS: cfg.OS, Version: cfg.Version}
	}
	// Only emit track when the receiver actually reported motion. A
	// stationary u-blox omits course entirely, and a hardcoded 0.0 heading
	// would be a fabricated bearing.
	if f.SpeedValid && f.CourseValid {
		d.Track = &Track{
			Speed:  Num(round(f.SpeedMPS, metrePlaces)),
			Course: Num(round(f.CourseDeg, degreePlaces)),
		}
	}
	d.Remarks = cfg.Remarks
	ev.Detail = d

	return ev, nil
}

func valueOrUnknown(v float64, ok bool) float64 {
	if !ok {
		return Unknown
	}
	return v
}

// MarshalXML renders the event as a CoT datagram payload.
//
// No XML declaration and no trailing newline: TAK clients expect the bare
// element in a UDP datagram.
func (e *Event) Marshal() ([]byte, error) { return xml.Marshal(e) }
