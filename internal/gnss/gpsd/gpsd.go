// Package gpsd consumes fixes from a GPSD server without opening its devices.
package gpsd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

const DefaultAddress = "127.0.0.1:2947"

// Reader reconnects to GPSD until its context is cancelled.
type Reader struct {
	Address string
	Device  string
	OnEvent func(string)
}

func (r *Reader) event(s string) {
	if r.OnEvent != nil {
		r.OnEvent(s)
	}
}

func (r *Reader) Run(ctx context.Context, fn func(gnss.Fix)) error {
	address := r.Address
	if address == "" {
		address = DefaultAddress
	}
	delay := time.Second
	for ctx.Err() == nil {
		conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", address)
		if err == nil {
			r.event("connected to " + address + "; waiting for first GNSS fix")
			delay = time.Second
			err = r.stream(ctx, conn, fn)
			conn.Close()
			fn(gnss.Fix{})
		}
		if ctx.Err() != nil {
			break
		}
		r.event(fmt.Sprintf("GPSD connection: %v; retrying in %s", err, delay))
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if delay < 30*time.Second {
			delay *= 2
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
		}
	}
	return ctx.Err()
}

func (r *Reader) stream(ctx context.Context, conn net.Conn, fn func(gnss.Fix)) error {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	watch := struct {
		Enable bool   `json:"enable"`
		JSON   bool   `json:"json"`
		Device string `json:"device,omitempty"`
	}{true, true, r.Device}
	data, err := json.Marshal(watch)
	if err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "?WATCH=%s;\n", data); err != nil {
		return err
	}
	state := decoder{device: r.Device, event: r.event}
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
			return err
		}
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return err
			}
			return io.EOF
		}
		fix, err := state.decode(scanner.Bytes(), time.Now())
		if err != nil {
			r.event("GPSD report: " + err.Error())
		}
		if fix != nil {
			fn(*fix)
		}
	}
}

type report struct {
	Class      string          `json:"class"`
	Device     string          `json:"device"`
	Path       string          `json:"path"`
	Mode       int             `json:"mode"`
	Time       string          `json:"time"`
	Lat        *float64        `json:"lat"`
	Lon        *float64        `json:"lon"`
	HAE        *float64        `json:"altHAE"`
	MSL        *float64        `json:"altMSL"`
	Geoid      *float64        `json:"geoidSep"`
	EPH        *float64        `json:"eph"`
	EPV        *float64        `json:"epv"`
	Speed      *float64        `json:"speed"`
	Track      *float64        `json:"track"`
	HDOP       *float64        `json:"hdop"`
	VDOP       *float64        `json:"vdop"`
	PDOP       *float64        `json:"pdop"`
	Used       *int            `json:"uSat"`
	InView     *int            `json:"nSat"`
	Satellites *[]satellite    `json:"satellites"`
	Activated  json.RawMessage `json:"activated"`
	Message    string          `json:"message"`
}

type satellite struct {
	PRN  int   `json:"PRN"`
	Used *bool `json:"used"`
}

type decoder struct {
	device      string
	event       func(string)
	sky         gnss.Fix
	skyAt       time.Time
	lastTime    time.Time
	lastReceipt time.Time
	consecutive int
	trusted     bool
	otherNoted  bool
}

func (d *decoder) decode(data []byte, now time.Time) (*gnss.Fix, error) {
	var v report
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	if v.Class == "ERROR" {
		return nil, errors.New(v.Message)
	}
	if v.Class != "TPV" && v.Class != "SKY" && v.Class != "DEVICE" {
		return nil, nil
	}
	if v.Class == "DEVICE" {
		if d.device != "" && v.Path == d.device && string(v.Activated) == "0" {
			d.reset()
			return &gnss.Fix{}, nil
		}
		return nil, nil
	}
	if v.Device == "" {
		return nil, errors.New("report has no device identifier")
	}
	if d.device == "" {
		d.device = v.Device
		d.event("using GPSD device " + d.device)
	}
	if v.Device != d.device {
		if !d.otherNoted {
			d.event("ignoring other GPSD devices; select one explicitly if needed")
			d.otherNoted = true
		}
		return nil, nil
	}
	if v.Class == "SKY" {
		d.sky = gnss.Fix{}
		d.sky.HDOP, d.sky.HDOPValid = nonnegative(v.HDOP)
		d.sky.VDOP, d.sky.VDOPValid = nonnegative(v.VDOP)
		d.sky.PDOP, d.sky.PDOPValid = nonnegative(v.PDOP)
		if v.Used != nil && *v.Used >= 0 {
			d.sky.SatsUsed, d.sky.SatsUsedValid = *v.Used, true
		}
		if v.InView != nil && *v.InView >= 0 {
			d.sky.SatsInView, d.sky.SatsInViewValid = *v.InView, true
		}
		if v.Satellites != nil {
			visible := make(map[int]bool)
			complete, usedComplete := true, true
			for _, sat := range *v.Satellites {
				if sat.PRN <= 0 {
					complete = false
					break
				}
				if sat.Used == nil {
					usedComplete = false
				}
				visible[sat.PRN] = visible[sat.PRN] || (sat.Used != nil && *sat.Used)
			}
			if complete {
				d.sky.SatsInView, d.sky.SatsInViewValid = len(visible), true
				if usedComplete {
					used := 0
					for _, inUse := range visible {
						if inUse {
							used++
						}
					}
					d.sky.SatsUsed, d.sky.SatsUsedValid = used, true
				}
			}
		}
		d.skyAt = now
		return nil, nil
	}
	if v.Mode < 2 || v.Mode > 3 {
		d.reset()
		return &gnss.Fix{Mode: gnss.ModeNoFix}, nil
	}
	// Only complete TPVs are used. Combining fields from different reports
	// without an epoch identifier could resurrect a previous position.
	if v.Lat == nil || v.Lon == nil || v.Time == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v.Time)
	if err != nil || math.Abs(*v.Lat) > 90 || math.Abs(*v.Lon) > 180 {
		d.reset()
		return &gnss.Fix{}, fmt.Errorf("invalid position or UTC timestamp")
	}
	if !d.lastTime.IsZero() && (t.Before(d.lastTime) || t.Sub(d.lastTime) > 30*time.Second || now.Sub(d.lastReceipt) > 30*time.Second) {
		d.consecutive, d.trusted = 0, false
		d.lastTime = time.Time{}
	}
	if !t.Equal(d.lastTime) {
		d.lastTime, d.lastReceipt = t, now
		if v.Mode == 3 {
			d.consecutive++
			if d.consecutive >= 3 {
				d.trusted = true
			}
		} else if !d.trusted {
			d.consecutive = 0
		}
	}
	if now.Sub(d.lastReceipt) > 5*time.Second {
		d.reset()
		return &gnss.Fix{}, errors.New("GPSD timestamp stopped advancing")
	}
	f := gnss.Fix{Lat: *v.Lat, Lon: *v.Lon, Valid: true, Mode: gnss.Mode(v.Mode), Quality: gnss.QualityUnknown}
	if d.trusted {
		f.Time, f.TimeValid, f.TimeTrusted, f.TimeReceivedAt = t, true, true, d.lastReceipt
	}
	f.HAE, f.HAEValid = number(v.HAE)
	f.MSL, f.MSLValid = number(v.MSL)
	f.GeoidSep, f.GeoidSepValid = number(v.Geoid)
	f.EPH, f.EPHValid = nonnegative(v.EPH)
	f.EPV, f.EPVValid = nonnegative(v.EPV)
	f.SpeedMPS, f.SpeedValid = nonnegative(v.Speed)
	f.CourseDeg, f.CourseValid = nonnegative(v.Track)
	if f.CourseDeg >= 360 {
		f.CourseValid = false
	}
	if !d.skyAt.IsZero() && now.Sub(d.skyAt) >= 0 && now.Sub(d.skyAt) <= 5*time.Second {
		f.HDOP, f.HDOPValid = d.sky.HDOP, d.sky.HDOPValid
		f.VDOP, f.VDOPValid = d.sky.VDOP, d.sky.VDOPValid
		f.PDOP, f.PDOPValid = d.sky.PDOP, d.sky.PDOPValid
		f.SatsUsed, f.SatsUsedValid = d.sky.SatsUsed, d.sky.SatsUsedValid
		f.SatsInView, f.SatsInViewValid = d.sky.SatsInView, d.sky.SatsInViewValid
	}
	return &f, nil
}

func (d *decoder) reset() {
	d.sky = gnss.Fix{}
	d.skyAt, d.lastTime, d.lastReceipt = time.Time{}, time.Time{}, time.Time{}
	d.consecutive, d.trusted = 0, false
}

func number(p *float64) (float64, bool) {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
		return 0, false
	}
	return *p, true
}

func nonnegative(p *float64) (float64, bool) {
	n, ok := number(p)
	return n, ok && n >= 0
}
