package nmea

import (
	"math"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// Fixtures mirror the sentence mix captured from the u-blox 7 on the
// GL-MT3000 (docs/research.md), but the coordinates have been moved to
// Buckingham Fountain. The real capture is a residence and this repo is
// public, so no real fix ever lands in testdata.
//
// The ORDER here is load-bearing: it is the order the receiver actually
// emits (RMC, VTG, GGA, GSA, GSV, GLL). An earlier version of this file
// listed GGA first, which let a parser bug through — see Parser's comment.
var epochGood = []string{
	"$GPRMC,030205.00,A,4152.54800,N,08737.13400,W,1.329,,091226,,,A*67",
	"$GPVTG,,T,,M,1.329,N,2.461,K,A*2B",
	"$GPGGA,030205.00,4152.54800,N,08737.13400,W,1,05,4.43,209.0,M,-33.8,M,,*64",
	"$GPGSA,A,3,07,30,11,13,20,,,,,,,,8.86,4.43,7.66*04",
	"$GPGSV,3,1,12,05,13,040,,07,45,100,24,08,06,290,,09,02,180,*7D",
	"$GPGSV,3,2,12,11,30,230,18,13,60,310,22,14,10,075,,17,25,125,*77",
	"$GPGSV,3,3,12,20,55,200,19,28,15,320,,30,70,045,26,01,08,150,*71",
	"$GPGLL,4152.54800,N,08737.13400,W,030205.00,A,A*79",
}

// No-fix epoch: the receiver is powered and talking but has no solution.
var epochVoid = []string{
	"$GPRMC,030206.00,V,,,,,,,091226,,,N*74",
	"$GPGGA,030206.00,,,,,0,00,99.99,,,,,,*61",
}

// feedAndFlush feeds a single epoch and closes it, which is what a caller
// does at end of stream.
func feedAndFlush(t *testing.T, p *Parser, lines []string) []*gnss.Fix {
	t.Helper()
	out := feedAll(t, p, lines)
	if f := p.Flush(); f != nil {
		out = append(out, f)
	}
	return out
}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func feedAll(t *testing.T, p *Parser, lines []string) []*gnss.Fix {
	t.Helper()
	var out []*gnss.Fix
	for _, l := range lines {
		f, err := p.Feed(l)
		if err != nil {
			t.Fatalf("Feed(%q): %v", l, err)
		}
		if f != nil {
			out = append(out, f)
		}
	}
	return out
}

func TestChecksumRejectsCorruption(t *testing.T) {
	good := "$GPRMC,030205.00,A,4152.54800,N,08737.13400,W,1.329,,091226,,,A*67"
	if _, err := Parse(good); err != nil {
		t.Fatalf("valid sentence rejected: %v", err)
	}
	bad := "$GPRMC,030205.00,A,4152.54800,N,08737.13400,W,1.329,,091226,,,A*68"
	if _, err := Parse(bad); err == nil {
		t.Fatal("corrupt checksum accepted")
	}
	// A line that is not a sentence at all is noise, not corruption. Serial
	// reads routinely start mid-sentence.
	if _, err := Parse("4152.548,N,08737.134,W"); err != ErrNotSentence {
		t.Fatalf("want ErrNotSentence, got %v", err)
	}
}

func TestParseLatLon(t *testing.T) {
	cases := []struct {
		val, hemi string
		want      float64
		ok        bool
	}{
		{"4152.54800", "N", 41.875800, true},
		{"08737.13400", "W", -87.618900, true},
		{"4152.54800", "S", -41.875800, true},
		{"00000.00000", "E", 0, true},
		{"", "N", 0, false},
		{"4152.548", "", 0, false},
		{"4152.548", "Q", 0, false},
		{"4199.99999", "N", 0, false}, // minutes >= 60 is malformed
	}
	for _, c := range cases {
		got, ok := parseLatLon(c.val, c.hemi)
		if ok != c.ok {
			t.Errorf("parseLatLon(%q,%q) ok=%v want %v", c.val, c.hemi, ok, c.ok)
			continue
		}
		if ok && !near(got, c.want, 1e-6) {
			t.Errorf("parseLatLon(%q,%q) = %f want %f", c.val, c.hemi, got, c.want)
		}
	}
}

func TestParseDatePivot(t *testing.T) {
	if y, m, d, ok := parseDate("091226"); !ok || y != 2026 || m != 12 || d != 9 {
		t.Errorf("091226 -> %d-%d-%d ok=%v", y, m, d, ok)
	}
	if y, _, _, ok := parseDate("010199"); !ok || y != 1999 {
		t.Errorf("010199 -> year %d ok=%v", y, ok)
	}
	if _, _, _, ok := parseDate("321326"); ok {
		t.Error("accepted day 32 / month 13")
	}
	if _, _, _, ok := parseDate("310226"); ok {
		t.Error("accepted invalid calendar date")
	}
}

func TestGPSStatusValidity(t *testing.T) {
	p := NewParser()
	f := feedAndFlush(t, p, epochGood)[0]
	if !f.TimeTrusted || f.TimeReceivedAt.IsZero() || !f.SatsUsedValid || !f.SatsInViewValid {
		t.Fatalf("missing valid status fields: %+v", f)
	}
	f = feedAndFlush(t, NewParser(), epochVoid)[0]
	if f.TimeTrusted || !f.SatsUsedValid || f.SatsUsed != 0 || f.SatsInViewValid {
		t.Fatalf("incorrect no-fix status fields: %+v", f)
	}
}

func TestParserBuildsCompleteFix(t *testing.T) {
	p := NewParser()
	fixes := feedAndFlush(t, p, epochGood)
	if len(fixes) != 1 {
		t.Fatalf("want exactly 1 fix, got %d", len(fixes))
	}
	f := fixes[0]

	if !f.Valid {
		t.Error("fix not marked valid despite RMC status A")
	}
	if !near(f.Lat, 41.875800, 1e-6) || !near(f.Lon, -87.618900, 1e-6) {
		t.Errorf("position = %f,%f", f.Lat, f.Lon)
	}

	// The whole point of pairing GGA with RMC: GGA alone has no date.
	if !f.TimeValid {
		t.Fatal("TimeValid false; GGA+RMC must yield a UTC instant")
	}
	want := time.Date(2026, 12, 9, 3, 2, 5, 0, time.UTC)
	if !f.Time.Equal(want) {
		t.Errorf("Time = %s want %s", f.Time, want)
	}

	// HAE must be derived, not copied from MSL.
	if !f.MSLValid || !near(f.MSL, 209.0, 1e-9) {
		t.Errorf("MSL = %v valid=%v", f.MSL, f.MSLValid)
	}
	if !f.GeoidSepValid || !near(f.GeoidSep, -33.8, 1e-9) {
		t.Errorf("GeoidSep = %v valid=%v", f.GeoidSep, f.GeoidSepValid)
	}
	if !f.HAEValid || !near(f.HAE, 175.2, 1e-6) {
		t.Errorf("HAE = %v valid=%v, want 175.2", f.HAE, f.HAEValid)
	}

	if f.Mode != gnss.Mode3D {
		t.Errorf("Mode = %v want 3d", f.Mode)
	}
	if f.Quality != gnss.QualityGPS {
		t.Errorf("Quality = %v want 1", f.Quality)
	}
	if f.SatsUsed != 5 {
		t.Errorf("SatsUsed = %d want 5", f.SatsUsed)
	}
	if f.SatsInView != 12 {
		t.Errorf("SatsInView = %d want 12", f.SatsInView)
	}
	if !f.HDOPValid || !near(f.HDOP, 4.43, 1e-9) {
		t.Errorf("HDOP = %v valid=%v", f.HDOP, f.HDOPValid)
	}
	if !f.VDOPValid || !near(f.VDOP, 7.66, 1e-9) {
		t.Errorf("VDOP = %v valid=%v", f.VDOP, f.VDOPValid)
	}
	if !f.SpeedValid || !near(f.SpeedMPS, 1.329*0.514444, 1e-6) {
		t.Errorf("SpeedMPS = %v valid=%v", f.SpeedMPS, f.SpeedValid)
	}

	// Course was empty in both RMC and VTG because the unit is stationary.
	// It must stay invalid rather than becoming a confident 0.0 heading.
	if f.CourseValid {
		t.Errorf("CourseValid true with empty course fields; got %v", f.CourseDeg)
	}

	// Raw NMEA carries no error estimates. Synthesising them from HDOP would
	// require inventing a UERE. See D5.
	if f.EPHValid || f.EPVValid {
		t.Error("EPH/EPV reported from raw NMEA; must stay unknown")
	}
}

func TestParserVoidFixIsNotPublishable(t *testing.T) {
	p := NewParser()
	fixes := feedAndFlush(t, p, epochVoid)
	var got *gnss.Fix
	for _, f := range fixes {
		if f != nil {
			got = f
		}
	}
	if got == nil {
		t.Fatal("no fix emitted for the void epoch")
	}
	if got.Valid {
		t.Error("RMC status V produced a valid fix")
	}
	if got.MSLValid || got.HAEValid {
		t.Error("altitude reported from an empty GGA")
	}
	now := time.Date(2026, 12, 9, 3, 2, 6, 0, time.UTC)
	if got.Publishable(now, time.Minute) {
		t.Error("a void fix must never be publishable")
	}
}

func TestParserSeparatesEpochs(t *testing.T) {
	p := NewParser()
	var all []*gnss.Fix
	all = append(all, feedAll(t, p, epochGood)...)
	all = append(all, feedAll(t, p, epochVoid)...)
	if f := p.Flush(); f != nil {
		all = append(all, f)
	}
	if len(all) != 2 {
		t.Fatalf("want 2 fixes across 2 epochs, got %d", len(all))
	}
	if !all[0].Valid || all[1].Valid {
		t.Errorf("epoch validity = %v,%v want true,false", all[0].Valid, all[1].Valid)
	}
	// State must not leak forward: the good epoch's altitude must not
	// reappear in the no-fix epoch.
	if all[1].MSLValid {
		t.Error("altitude leaked from the previous epoch")
	}
}

func TestPublishableRequiresTrustworthyTime(t *testing.T) {
	now := time.Date(2026, 12, 9, 3, 2, 5, 0, time.UTC)
	base := gnss.Fix{
		Valid: true, Mode: gnss.Mode3D, Quality: gnss.QualityGPS,
		Time: now, TimeValid: true,
	}
	if !base.Publishable(now, time.Minute) {
		t.Error("a good fresh fix should publish")
	}

	noTime := base
	noTime.TimeValid = false
	if noTime.Publishable(now, time.Minute) {
		t.Error("published without trustworthy UTC")
	}

	stale := base
	stale.Time = now.Add(-10 * time.Minute)
	if stale.Publishable(now, time.Minute) {
		t.Error("published a stale fix")
	}

	// A host clock weeks behind the receiver is the GL-MT3000's default
	// state before NTP. The magnitude of the skew, not its sign, is what
	// disqualifies the fix.
	skewed := base
	skewed.Time = now.Add(7 * 24 * time.Hour)
	if skewed.Publishable(now, time.Minute) {
		t.Error("published a fix from the future")
	}
}

func TestFeedToleratesLeadingGarbage(t *testing.T) {
	p := NewParser()
	// Opening a serial port mid-stream yields a partial first line.
	if _, err := p.Feed("54800,N,08737.13400,W,1,05,4.43,209.0,M,-33.8,M,,*64"); err == nil {
		t.Error("partial line accepted as a sentence")
	}
	fixes := feedAndFlush(t, p, epochGood)
	if len(fixes) != 1 {
		t.Fatalf("parser did not recover after garbage: got %d fixes", len(fixes))
	}
}

// TestParserCapturesGSAInReceiverOrder is a regression test for the bug that
// only showed up on hardware: with the receiver's real sentence order, an
// eager emit on GGA+RMC fired before GSA and dropped Mode, PDOP and VDOP.
func TestParserCapturesGSAInReceiverOrder(t *testing.T) {
	p := NewParser()
	fixes := feedAndFlush(t, p, epochGood)
	if len(fixes) != 1 {
		t.Fatalf("want 1 fix, got %d", len(fixes))
	}
	f := fixes[0]
	if f.Mode != gnss.Mode3D {
		t.Errorf("Mode = %v, want 3d: GSA was dropped", f.Mode)
	}
	if !f.PDOPValid || !f.VDOPValid {
		t.Errorf("PDOP/VDOP valid = %v/%v, want both true: GSA was dropped",
			f.PDOPValid, f.VDOPValid)
	}
}
