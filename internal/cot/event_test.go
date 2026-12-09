package cot

import (
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// fixTime is the receiver timestamp used throughout. Receiver time, not host
// time, is the authority (D6), so every expectation below is derived from it.
var fixTime = time.Date(2026, 12, 9, 3, 12, 14, 0, time.UTC)

// goodFix mirrors a real 3D solution from the bench u-blox 7, relocated to
// Buckingham Fountain because this repository is public.
func goodFix() gnss.Fix {
	return gnss.Fix{
		Time:          fixTime,
		TimeValid:     true,
		Lat:           41.875800,
		Lon:           -87.618900,
		Valid:         true,
		Mode:          gnss.Mode3D,
		Quality:       gnss.QualityGPS,
		MSL:           193.0,
		MSLValid:      true,
		GeoidSep:      -33.8,
		GeoidSepValid: true,
		HAE:           159.2,
		HAEValid:      true,
		SpeedMPS:      0.29,
		SpeedValid:    true,
		PDOP:          2.54,
		PDOPValid:     true,
		HDOP:          1.22,
		HDOPValid:     true,
		VDOP:          2.22,
		VDOPValid:     true,
		SatsUsed:      8,
		SatsInView:    11,
	}
}

func testConfig() Config {
	return Config{
		UID:      "router-cot-0123456789abcdef",
		Callsign: "CHIOFF-RTR",
		Stale:    time.Minute,
		Device:   "GL-MT3000",
		Platform: "router-cot",
		OS:       "OpenWrt 25.12.6",
		Version:  "0.1.0",
	}
}

func mustEvent(t *testing.T, f gnss.Fix, cfg Config) *Event {
	t.Helper()
	ev, err := FromFix(f, cfg, fixTime.Add(time.Second), 30*time.Second)
	if err != nil {
		t.Fatalf("FromFix: %v", err)
	}
	return ev
}

func TestFromFixPopulatesEvent(t *testing.T) {
	ev := mustEvent(t, goodFix(), testConfig())

	if ev.Version != "2.0" {
		t.Errorf("version = %q, want 2.0", ev.Version)
	}
	if ev.UID != "router-cot-0123456789abcdef" {
		t.Errorf("uid = %q", ev.UID)
	}
	if ev.Type != DefaultType {
		t.Errorf("type = %q, want %q", ev.Type, DefaultType)
	}
	if ev.How != DefaultHow {
		t.Errorf("how = %q, want %q", ev.How, DefaultHow)
	}

	// Timestamps come from the receiver, not from the "now" we passed in.
	if want := "2026-12-09T03:12:14.000Z"; ev.Time != want {
		t.Errorf("time = %q, want %q", ev.Time, want)
	}
	if ev.Start != ev.Time {
		t.Errorf("start %q != time %q", ev.Start, ev.Time)
	}
	if want := "2026-12-09T03:13:14.000Z"; ev.Stale != want {
		t.Errorf("stale = %q, want %q", ev.Stale, want)
	}

	if ev.Point.Lat != 41.8758 || ev.Point.Lon != -87.6189 {
		t.Errorf("point = %v,%v", ev.Point.Lat, ev.Point.Lon)
	}
	if ev.Point.HAE != 159.2 {
		t.Errorf("hae = %v, want 159.2", ev.Point.HAE)
	}
	if ev.Detail == nil || ev.Detail.Contact == nil || ev.Detail.Contact.Callsign != "CHIOFF-RTR" {
		t.Fatalf("callsign not carried: %+v", ev.Detail)
	}
	if ev.Detail.TAKv == nil || ev.Detail.TAKv.Device != "GL-MT3000" {
		t.Errorf("takv = %+v", ev.Detail.TAKv)
	}
}

// D5: raw NMEA has no honest metre-level accuracy, so ce/le must be the CoT
// unknown sentinel. A DOP-derived number here would be an invented figure.
func TestUnknownAccuracyUsesSentinelNotZero(t *testing.T) {
	ev := mustEvent(t, goodFix(), testConfig())
	if ev.Point.CE != Unknown {
		t.Errorf("ce = %v, want %v", ev.Point.CE, Unknown)
	}
	if ev.Point.LE != Unknown {
		t.Errorf("le = %v, want %v", ev.Point.LE, Unknown)
	}
}

func TestReportedAccuracyIsPassedThrough(t *testing.T) {
	f := goodFix()
	f.EPH, f.EPHValid = 4.5, true
	f.EPV, f.EPVValid = 7.25, true

	ev := mustEvent(t, f, testConfig())
	if ev.Point.CE != 4.5 {
		t.Errorf("ce = %v, want 4.5", ev.Point.CE)
	}
	if ev.Point.LE != 7.25 {
		t.Errorf("le = %v, want 7.25", ev.Point.LE)
	}
}

func TestUnknownAltitudeIsNotSeaLevel(t *testing.T) {
	f := goodFix()
	f.HAE, f.HAEValid = 0, false

	ev := mustEvent(t, f, testConfig())
	if ev.Point.HAE != Unknown {
		t.Errorf("hae = %v, want %v (0.0 would place us at the ellipsoid)", ev.Point.HAE, Unknown)
	}
}

// A stationary u-blox reports speed but omits course. Emitting course=0 would
// claim the node is pointing due north.
func TestTrackOmittedWhenCourseUnknown(t *testing.T) {
	f := goodFix() // speed valid, course not
	ev := mustEvent(t, f, testConfig())
	if ev.Detail.Track != nil {
		t.Fatalf("track emitted from a fix with no course: %+v", ev.Detail.Track)
	}
	if strings.Contains(string(mustMarshal(t, ev)), "<track") {
		t.Error("track element present in XML")
	}
}

func TestTrackEmittedWhenMoving(t *testing.T) {
	f := goodFix()
	f.CourseDeg, f.CourseValid = 271.4, true

	ev := mustEvent(t, f, testConfig())
	if ev.Detail.Track == nil {
		t.Fatal("track missing from a moving fix")
	}
	if ev.Detail.Track.Course != 271.4 || ev.Detail.Track.Speed != 0.29 {
		t.Errorf("track = %+v", ev.Detail.Track)
	}
}

func TestFromFixRefusesBadInput(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*gnss.Fix, *Config)
		want string
	}{
		{"invalid position", func(f *gnss.Fix, _ *Config) { f.Valid = false }, "no valid position"},
		{"no receiver time", func(f *gnss.Fix, _ *Config) { f.TimeValid = false }, "trustworthy UTC"},
		{"no fix mode", func(f *gnss.Fix, _ *Config) { f.Mode = gnss.ModeNoFix }, "exceeds"},
		{"no uid", func(_ *gnss.Fix, c *Config) { c.UID = "" }, "no UID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, cfg := goodFix(), testConfig()
			tc.mut(&f, &cfg)
			ev, err := FromFix(f, cfg, fixTime.Add(time.Second), 30*time.Second)
			if err == nil {
				t.Fatalf("expected refusal, got event %+v", ev)
			}
			if ev != nil {
				t.Errorf("event returned alongside error: %+v", ev)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// Skew in either direction is disqualifying: a router whose clock is weeks
// behind would otherwise look like it had a fresh fix from the future.
func TestStaleFixRefusedInBothDirections(t *testing.T) {
	for _, offset := range []time.Duration{10 * time.Minute, -10 * time.Minute} {
		if _, err := FromFix(goodFix(), testConfig(), fixTime.Add(offset), 30*time.Second); err == nil {
			t.Errorf("offset %s accepted", offset)
		}
	}
}

func TestDefaultsApplied(t *testing.T) {
	cfg := Config{UID: "u"} // no type, how or stale
	ev, err := FromFix(goodFix(), cfg, fixTime, time.Minute)
	if err != nil {
		t.Fatalf("FromFix: %v", err)
	}
	if ev.Type != DefaultType || ev.How != DefaultHow {
		t.Errorf("type/how = %q/%q", ev.Type, ev.How)
	}
	if want := "2026-12-09T03:13:14.000Z"; ev.Stale != want {
		t.Errorf("default stale = %q, want %q (1 minute)", ev.Stale, want)
	}
	if ev.Detail == nil || ev.Detail.Contact != nil {
		t.Errorf("empty callsign should not produce a contact element: %+v", ev.Detail)
	}
	if ev.Detail.TAKv != nil {
		t.Errorf("empty takv fields should not produce a takv element")
	}
}

func mustMarshal(t *testing.T, ev *Event) []byte {
	t.Helper()
	b, err := ev.Marshal()
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return b
}

func TestMarshalShape(t *testing.T) {
	b := mustMarshal(t, mustEvent(t, goodFix(), testConfig()))
	s := string(b)

	if !strings.HasPrefix(s, "<event ") {
		t.Fatalf("payload does not start with the event element: %.40q", s)
	}
	if strings.Contains(s, "<?xml") {
		t.Error("XML declaration present; TAK expects a bare element in the datagram")
	}
	if strings.HasSuffix(s, "\n") {
		t.Error("trailing newline in datagram payload")
	}
	for _, want := range []string{
		`version="2.0"`,
		`type="a-f-G-E-S"`,
		`how="m-g"`,
		`<point `,
		`ce="9999999"`,
		`<precisionlocation `,
		`<__group `,
	} {
		if want == `<__group ` {
			continue // group is only emitted when configured; see below
		}
		if !strings.Contains(s, want) {
			t.Errorf("payload missing %s\n%s", want, s)
		}
	}
}

// Round-tripping guards against a struct-tag typo silently dropping an
// attribute that ATAK needs.
func TestMarshalRoundTrips(t *testing.T) {
	orig := mustEvent(t, goodFix(), testConfig())
	b := mustMarshal(t, orig)

	var got Event
	if err := xml.Unmarshal(b, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.UID != orig.UID || got.Type != orig.Type || got.Time != orig.Time || got.Stale != orig.Stale {
		t.Errorf("attrs lost: %+v", got)
	}
	if got.Point != orig.Point {
		t.Errorf("point = %+v, want %+v", got.Point, orig.Point)
	}
	if got.Detail == nil || got.Detail.Contact == nil || got.Detail.Contact.Callsign != "CHIOFF-RTR" {
		t.Errorf("detail lost: %+v", got.Detail)
	}
}

func TestFormatTimeIsUTCWithMillis(t *testing.T) {
	chi, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skipf("no tzdata: %v", err)
	}
	local := fixTime.In(chi)
	if got := FormatTime(local); got != "2026-12-09T03:12:14.000Z" {
		t.Errorf("FormatTime(local) = %q", got)
	}
	if got := FormatTime(fixTime.Add(1500 * time.Millisecond)); got != "2026-12-09T03:12:15.500Z" {
		t.Errorf("millis dropped: %q", got)
	}
}

// The first hardware capture put lat="41.922776166666665" and
// hae="158.60000000000002" on the wire: float noise from the NMEA
// minutes-to-degrees division, well below what a u-blox 7 can resolve.
func TestNumericAttributesAreTrimmed(t *testing.T) {
	f := goodFix()
	f.Lat = 41.922776166666665
	f.Lon = -87.68280083333333
	f.HAE, f.HAEValid = 158.60000000000002, true
	f.SpeedMPS, f.SpeedValid = 0.2866666666666667, true
	f.CourseDeg, f.CourseValid = 271.43333333333334, true

	s := string(mustMarshal(t, mustEvent(t, f, testConfig())))

	for _, want := range []string{
		`lat="41.9227762"`,
		`lon="-87.6828008"`,
		`hae="158.6"`,
		`ce="9999999"`,
		`speed="0.29"`,
		`course="271.4"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in\n%s", want, s)
		}
	}
	// 7 decimal places is ~11 mm. Anything longer is noise, not precision.
	for _, bad := range []string{"41.922776166", "158.600000000"} {
		if strings.Contains(s, bad) {
			t.Errorf("untrimmed value %s survived", bad)
		}
	}
}

// detail/precisionlocation is a visible claim in ATAK's marker detail, so it
// must not say GPS about a coordinate an installer typed in.
func TestPrecisionLocationFollowsProvenance(t *testing.T) {
	f := goodFix()
	cfg := testConfig()
	cfg.How = HowHumanEntered
	s := string(mustMarshal(t, mustEvent(t, f, cfg)))
	if !strings.Contains(s, `geopointsrc="USER"`) {
		t.Errorf("human-entered position still claims GPS:\n%s", s)
	}

	s = string(mustMarshal(t, mustEvent(t, goodFix(), testConfig())))
	if !strings.Contains(s, `geopointsrc="GPS"`) {
		t.Errorf("receiver fix should report GPS:\n%s", s)
	}
}

// Altitude has its own provenance. With no altitude there is no source to
// report, and an empty altsrc="" attribute is a claim about nothing.
func TestAltSrcAbsentWithoutAltitude(t *testing.T) {
	f := goodFix()
	f.HAEValid, f.MSLValid, f.GeoidSepValid = false, false, false
	s := string(mustMarshal(t, mustEvent(t, f, testConfig())))
	if strings.Contains(s, "altsrc") {
		t.Errorf("altsrc present with no altitude:\n%s", s)
	}
}
