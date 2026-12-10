package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

func testGPSFix(now time.Time) gnss.Fix {
	return gnss.Fix{
		Lat: 41.8758, Lon: -87.6189, Valid: true,
		Mode: gnss.Mode3D, Quality: gnss.QualityGPS,
		Time:      time.Date(2026, 12, 9, 3, 2, 5, 0, time.UTC),
		TimeValid: true, TimeTrusted: true, TimeReceivedAt: now.Add(-time.Second),
		SatsUsed: 0, SatsUsedValid: true,
	}
}

func TestGPSStatusAndManualClock(t *testing.T) {
	now := time.Now()
	f := testGPSFix(now)
	var setTime time.Time
	s := &gpsState{fix: f, received: now, setClock: func(t time.Time) error { setTime = t; return nil }}
	r := s.response(now, time.Minute, false)
	if r.State != "locked" || r.Latitude == nil || r.Used == nil || *r.Used != 0 ||
		r.InView != nil || !r.CanSetTime || r.Publishable {
		t.Fatalf("unexpected status: %+v", r)
	}
	r = s.response(now, time.Minute, true)
	if r.Error != "" || !r.ClockSet || !setTime.Equal(f.Time.Add(time.Second)) {
		t.Fatalf("clock result: %+v, set to %v", r, setTime)
	}
}

func TestGPSClockRejectsUnsafeFixes(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name string
		edit func(*gpsState)
	}{
		{"stale stream", func(s *gpsState) { s.received = now.Add(-gpsFreshness - time.Second) }},
		{"stale timestamp", func(s *gpsState) { s.fix.TimeReceivedAt = now.Add(-gpsFreshness - time.Second) }},
		{"missing receipt", func(s *gpsState) { s.fix.TimeReceivedAt = time.Time{} }},
		{"void rmc", func(s *gpsState) { s.fix.TimeTrusted = false }},
		{"no position", func(s *gpsState) { s.fix.Valid = false }},
		{"no mode", func(s *gpsState) { s.fix.Mode = gnss.ModeNoFix }},
		{"no quality", func(s *gpsState) { s.fix.Quality = gnss.QualityInvalid }},
		{"no date", func(s *gpsState) { s.fix.TimeValid = false }},
		{"old date", func(s *gpsState) { s.fix.Time = time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC) }},
		{"static", func(s *gpsState) { s.static = true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			s := &gpsState{fix: testGPSFix(now), received: now, setClock: func(time.Time) error { called = true; return nil }}
			tt.edit(s)
			r := s.response(now, time.Minute, true)
			if r.Error == "" || r.CanSetTime || called {
				t.Fatalf("unsafe clock action accepted: %+v, called=%v", r, called)
			}
			if tt.name == "stale stream" && (r.Latitude != nil || r.Used != nil) {
				t.Fatalf("stale data exposed as current: %+v", r)
			}
		})
	}
}

func TestGPSClockFailureIsReported(t *testing.T) {
	now := time.Now()
	s := &gpsState{fix: testGPSFix(now), received: now, setClock: func(time.Time) error { return errors.New("permission denied") }}
	if r := s.response(now, time.Minute, true); !strings.Contains(r.Error, "permission denied") {
		t.Fatalf("missing error: %+v", r)
	}
}

func TestGPSStatusSocket(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Now()
	s := &gpsState{fix: testGPSFix(now), received: now, setClock: func(time.Time) error { return nil }}
	path := filepath.Join(t.TempDir(), "gps.sock")
	l, err := startGPSStatus(ctx, path, s, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := startGPSStatus(ctx, path, s, time.Minute); err == nil {
		t.Fatal("second server replaced active socket")
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(map[string]string{"method": "status"}); err != nil {
		t.Fatal(err)
	}
	var r gpsResponse
	if err := json.NewDecoder(c).Decode(&r); err != nil {
		t.Fatal(err)
	}
	if r.State != "locked" || r.Latitude == nil {
		t.Fatalf("unexpected socket response: %+v", r)
	}
}
