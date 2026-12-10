// Package nmea parses the NMEA 0183 sentences emitted by a serial or USB CDC
// GNSS receiver into gnss.Fix values.
//
// Scope notes from real hardware (docs/research.md): the u-blox 7 on our
// GL-MT3000 emits GGA, GLL, GSA, GSV, RMC, VTG and TXT at ~1 Hz, all with the
// "GP" talker. Parsers that key on the "GN" talker see nothing from this unit,
// so talker IDs are accepted generically and never matched exactly.
package nmea

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrNotSentence is returned for a line that is not an NMEA sentence at
	// all. Serial lines routinely begin mid-sentence after an open, so this
	// is expected noise, not a fault.
	ErrNotSentence = errors.New("nmea: not a sentence")
	// ErrChecksum is returned when the trailing *HH does not match.
	ErrChecksum = errors.New("nmea: checksum mismatch")
)

const knotsToMPS = 0.514444

// Sentence is a split, checksum-verified NMEA sentence.
type Sentence struct {
	Talker string   // e.g. "GP", "GN", "GL"
	Type   string   // e.g. "GGA", "RMC"
	Fields []string // comma-separated fields after the address field
	Raw    string
}

// Parse splits and validates one line.
//
// A checksum is required when present. Some receivers emit sentences without
// one; those are accepted, because rejecting them would silently drop a
// working receiver, but a malformed checksum is always an error.
func Parse(line string) (Sentence, error) {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "\x00")
	if len(line) < 6 || (line[0] != '$' && line[0] != '!') {
		return Sentence{}, ErrNotSentence
	}
	body := line[1:]

	if star := strings.LastIndexByte(body, '*'); star >= 0 {
		sum := body[star+1:]
		if len(sum) < 2 {
			return Sentence{}, ErrChecksum
		}
		want, err := strconv.ParseUint(strings.TrimSpace(sum[:2]), 16, 8)
		if err != nil {
			return Sentence{}, ErrChecksum
		}
		var got byte
		for i := 0; i < star; i++ {
			got ^= body[i]
		}
		if got != byte(want) {
			return Sentence{}, fmt.Errorf("%w: computed %02X want %02X", ErrChecksum, got, want)
		}
		body = body[:star]
	}

	parts := strings.Split(body, ",")
	addr := parts[0]
	if len(addr) < 5 {
		// Proprietary sentences such as $PUBX have a different shape.
		return Sentence{Talker: "", Type: addr, Fields: parts[1:], Raw: line}, nil
	}
	return Sentence{
		Talker: addr[:2],
		Type:   addr[2:],
		Fields: parts[1:],
		Raw:    line,
	}, nil
}

func strEqFold(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), b) }

func strings_ToUpper(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }

func field(f []string, i int) string {
	if i < 0 || i >= len(f) {
		return ""
	}
	return strings.TrimSpace(f[i])
}

func parseFloat(f []string, i int) (float64, bool) {
	s := field(f, i)
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func parseInt(f []string, i int) (int, bool) {
	s := field(f, i)
	if s == "" {
		return 0, false
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return v, true
}

// parseLatLon converts NMEA ddmm.mmmm / dddmm.mmmm plus a hemisphere letter
// into decimal degrees.
func parseLatLon(value, hemi string) (float64, bool) {
	value = strings.TrimSpace(value)
	hemi = strings.ToUpper(strings.TrimSpace(hemi))
	if value == "" || hemi == "" {
		return 0, false
	}
	dot := strings.IndexByte(value, '.')
	if dot < 0 {
		dot = len(value)
	}
	if dot < 3 {
		return 0, false
	}
	degDigits := dot - 2
	deg, err := strconv.ParseFloat(value[:degDigits], 64)
	if err != nil || math.IsNaN(deg) || math.IsInf(deg, 0) || deg < 0 {
		return 0, false
	}
	min, err := strconv.ParseFloat(value[degDigits:], 64)
	if err != nil || math.IsNaN(min) || math.IsInf(min, 0) || min < 0 {
		return 0, false
	}
	if min >= 60 {
		return 0, false
	}
	d := deg + min/60
	switch hemi {
	case "N", "E":
	case "S", "W":
		d = -d
	default:
		return 0, false
	}
	if hemi == "N" || hemi == "S" {
		if d < -90 || d > 90 {
			return 0, false
		}
	} else if d < -180 || d > 180 {
		return 0, false
	}
	return d, true
}

// parseTimeOfDay parses hhmmss or hhmmss.sss.
func parseTimeOfDay(s string) (h, m int, sec float64, ok bool) {
	s = strings.TrimSpace(s)
	if len(s) < 6 {
		return 0, 0, 0, false
	}
	hh, err1 := strconv.Atoi(s[0:2])
	mm, err2 := strconv.Atoi(s[2:4])
	ss, err3 := strconv.ParseFloat(s[4:], 64)
	if err1 != nil || err2 != nil || err3 != nil || math.IsNaN(ss) || math.IsInf(ss, 0) {
		return 0, 0, 0, false
	}
	if hh < 0 || hh > 23 || mm < 0 || mm > 59 || ss < 0 || ss >= 61 {
		return 0, 0, 0, false
	}
	return hh, mm, ss, true
}

// parseDate parses the RMC ddmmyy date field.
//
// The two-digit year is pivoted on 1980: NMEA predates nothing we care about,
// and a GNSS receiver reporting 1970-something is reporting garbage.
func parseDate(s string) (y, m, d int, ok bool) {
	s = strings.TrimSpace(s)
	if len(s) != 6 {
		return 0, 0, 0, false
	}
	dd, err1 := strconv.Atoi(s[0:2])
	mm, err2 := strconv.Atoi(s[2:4])
	yy, err3 := strconv.Atoi(s[4:6])
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, false
	}
	if dd < 1 || dd > 31 || mm < 1 || mm > 12 {
		return 0, 0, 0, false
	}
	year := 2000 + yy
	if yy >= 80 {
		year = 1900 + yy
	}
	date := time.Date(year, time.Month(mm), dd, 0, 0, 0, 0, time.UTC)
	if date.Year() != year || int(date.Month()) != mm || date.Day() != dd {
		return 0, 0, 0, false
	}
	return year, mm, dd, true
}

func combine(y, mo, d, h, mi int, sec float64) time.Time {
	whole := int(sec)
	nanos := int((sec - float64(whole)) * 1e9)
	return time.Date(y, time.Month(mo), d, h, mi, whole, nanos, time.UTC)
}
