package nmea

import (
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// Parser accumulates sentences into complete fixes.
//
// NMEA spreads one solution across several sentences. GGA carries altitude and
// fix quality, RMC carries the date and the authoritative validity flag, GSA
// carries dimensionality and DOP, GSV carries satellites in view. A consumer
// that acts on GGA alone has no date and cannot build a UTC timestamp.
//
// Parser groups sentences by their time-of-day field and emits the accumulated
// fix when a *new* epoch begins, or on Flush at end of stream.
//
// Emitting earlier — as soon as the epoch has both GGA and RMC — looks
// tempting and is wrong. The u-blox 7 emits RMC, VTG, GGA, GSA, GSV, GLL in
// that order, so GGA+RMC are both in hand before GSA has been seen, and an
// eager parser silently loses fix dimensionality and PDOP/VDOP every single
// epoch. We shipped that bug and only caught it on real hardware; the
// fixtures, written in a different sentence order, happily passed. Hence
// epochGood below is now ordered exactly as the receiver emits it.
//
// The cost is one epoch of latency (1 s at the default rate), which is
// irrelevant for a beacon that publishes every few seconds.
type Parser struct {
	epoch         string // time-of-day key of the epoch being accumulated
	cur           gnss.Fix
	haveGGA       bool
	haveRMC       bool
	emitted       bool
	satsView      int
	satsViewValid bool
	satsViewAt    time.Time

	// gsvTotal/gsvSeen track GSV message groups so SatsInView is only
	// reported from a complete group.
	gsvTotal int
	gsvSeen  int
	gsvAccum int
}

// NewParser returns a ready Parser.
func NewParser() *Parser { return &Parser{} }

// Feed consumes one line. It returns a complete fix when an epoch closes, and
// nil otherwise. A parse error is returned for malformed sentences; callers
// should count them and carry on, because a serial stream opened mid-sentence
// always produces at least one.
func (p *Parser) Feed(line string) (*gnss.Fix, error) {
	s, err := Parse(line)
	if err != nil {
		return nil, err
	}

	switch s.Type {
	case "GGA", "RMC", "GLL", "GSA", "GSV", "VTG", "TXT":
	default:
		return nil, nil
	}

	// Determine this sentence's epoch key where it has one.
	var key string
	switch s.Type {
	case "GGA", "RMC", "GLL":
		if s.Type == "GLL" {
			key = field(s.Fields, 4)
		} else {
			key = field(s.Fields, 0)
		}
	}

	var out *gnss.Fix
	if key != "" && key != p.epoch {
		out = p.flush()
		p.reset(key)
	}

	switch s.Type {
	case "GGA":
		p.applyGGA(s)
		p.haveGGA = true
	case "RMC":
		p.applyRMC(s)
		p.haveRMC = true
	case "GSA":
		p.applyGSA(s)
	case "GSV":
		p.applyGSV(s)
	case "VTG":
		p.applyVTG(s)
	}

	return out, nil
}

// Flush returns any partially accumulated fix. Use at end of stream.
func (p *Parser) Flush() *gnss.Fix { return p.flush() }

func (p *Parser) flush() *gnss.Fix {
	if p.emitted || (!p.haveGGA && !p.haveRMC) {
		return nil
	}
	f := p.cur
	f.SatsInView = p.satsView
	f.SatsInViewValid = p.satsViewValid && time.Since(p.satsViewAt) <= 15*time.Second
	if f.MSLValid && f.GeoidSepValid {
		f.HAE = f.MSL + f.GeoidSep
		f.HAEValid = true
	}
	p.emitted = true
	return &f
}

func (p *Parser) reset(key string) {
	p.epoch = key
	p.cur = gnss.Fix{}
	p.haveGGA = false
	p.haveRMC = false
	p.emitted = false
	p.gsvTotal, p.gsvSeen, p.gsvAccum = 0, 0, 0
}

func (p *Parser) applyGGA(s Sentence) {
	f := s.Fields
	// 0 time, 1 lat, 2 N/S, 3 lon, 4 E/W, 5 quality, 6 sats, 7 hdop,
	// 8 alt, 9 altUnit, 10 geoid, 11 geoidUnit
	if q, ok := parseInt(f, 5); ok {
		p.cur.Quality = gnss.Quality(q)
	}
	if lat, ok := parseLatLon(field(f, 1), field(f, 2)); ok {
		if lon, ok2 := parseLatLon(field(f, 3), field(f, 4)); ok2 {
			p.cur.Lat, p.cur.Lon = lat, lon
			if p.cur.Quality != gnss.QualityInvalid {
				p.cur.Valid = true
			}
		}
	}
	if n, ok := parseInt(f, 6); ok {
		p.cur.SatsUsed = n
		p.cur.SatsUsedValid = n >= 0
	}
	if v, ok := parseFloat(f, 7); ok {
		p.cur.HDOP, p.cur.HDOPValid = v, true
	}
	if v, ok := parseFloat(f, 8); ok && strEqFold(field(f, 9), "M") {
		p.cur.MSL, p.cur.MSLValid = v, true
	}
	if v, ok := parseFloat(f, 10); ok && strEqFold(field(f, 11), "M") {
		p.cur.GeoidSep, p.cur.GeoidSepValid = v, true
	}
}

func (p *Parser) applyRMC(s Sentence) {
	f := s.Fields
	// 0 time, 1 status, 2 lat, 3 N/S, 4 lon, 5 E/W, 6 speed(kn),
	// 7 course, 8 date, 9 magvar, 10 magvar E/W, 11 mode
	status := strings_ToUpper(field(f, 1))
	positionValid := false
	if lat, ok := parseLatLon(field(f, 2), field(f, 3)); ok {
		if lon, ok2 := parseLatLon(field(f, 4), field(f, 5)); ok2 {
			p.cur.Lat, p.cur.Lon = lat, lon
			positionValid = true
		}
	}
	if status == "A" {
		p.cur.Valid = true
	} else if status == "V" {
		p.cur.Valid = false
	}
	if v, ok := parseFloat(f, 6); ok {
		p.cur.SpeedMPS, p.cur.SpeedValid = v*knotsToMPS, true
	}
	if v, ok := parseFloat(f, 7); ok {
		p.cur.CourseDeg, p.cur.CourseValid = v, true
	}
	// Date plus time-of-day is the only way to get a real UTC instant.
	if y, mo, d, ok := parseDate(field(f, 8)); ok {
		if h, mi, sec, ok2 := parseTimeOfDay(field(f, 0)); ok2 {
			p.cur.Time = combine(y, mo, d, h, mi, sec)
			p.cur.TimeValid = true
			p.cur.TimeReceivedAt = time.Now()
			p.cur.TimeTrusted = status == "A" && positionValid && sec < 60
		}
	}
}

func (p *Parser) applyGSA(s Sentence) {
	f := s.Fields
	// 0 selection mode, 1 fix type (1/2/3), 2..13 PRNs, 14 pdop, 15 hdop, 16 vdop
	if m, ok := parseInt(f, 1); ok {
		switch m {
		case 1:
			p.cur.Mode = gnss.ModeNoFix
		case 2:
			p.cur.Mode = gnss.Mode2D
		case 3:
			p.cur.Mode = gnss.Mode3D
		}
	}
	if v, ok := parseFloat(f, 14); ok {
		p.cur.PDOP, p.cur.PDOPValid = v, true
	}
	if v, ok := parseFloat(f, 15); ok {
		p.cur.HDOP, p.cur.HDOPValid = v, true
	}
	if v, ok := parseFloat(f, 16); ok {
		p.cur.VDOP, p.cur.VDOPValid = v, true
	}
}

func (p *Parser) applyGSV(s Sentence) {
	f := s.Fields
	// 0 total msgs, 1 msg num, 2 sats in view
	total, ok1 := parseInt(f, 0)
	num, ok2 := parseInt(f, 1)
	inView, ok3 := parseInt(f, 2)
	if !ok1 || !ok2 || !ok3 {
		return
	}
	if num == 1 {
		p.gsvTotal, p.gsvSeen, p.gsvAccum = total, 0, 0
	}
	p.gsvSeen++
	if inView > p.gsvAccum {
		p.gsvAccum = inView
	}
	if p.gsvTotal > 0 && p.gsvSeen >= p.gsvTotal {
		p.satsView = p.gsvAccum
		p.satsViewValid = true
		p.satsViewAt = time.Now()
	}
}

func (p *Parser) applyVTG(s Sentence) {
	f := s.Fields
	// 0 course true, 1 'T', 2 course mag, 3 'M', 4 speed kn, 5 'N',
	// 6 speed kph, 7 'K'
	if !p.cur.CourseValid {
		if v, ok := parseFloat(f, 0); ok {
			p.cur.CourseDeg, p.cur.CourseValid = v, true
		}
	}
	if !p.cur.SpeedValid {
		if v, ok := parseFloat(f, 4); ok {
			p.cur.SpeedMPS, p.cur.SpeedValid = v*knotsToMPS, true
		}
	}
}
