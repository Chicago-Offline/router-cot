package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/cot"
	"github.com/Chicago-Offline/router-cot/internal/gnss"
	"github.com/Chicago-Offline/router-cot/internal/telemetry"
)

// The position is the reason the daemon exists. When position plus telemetry
// would not fit in one datagram, the telemetry is what gets dropped, and the
// event still goes out.
func TestEncodeDropsTelemetryRatherThanFragment(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "proc"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "proc/uptime"), []byte("3199.56 6285.82\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	telem := telemetry.NewCollector(telemetry.Config{Fields: telemetry.Fields{telemetry.Uptime: true}, Root: root})
	telem.Refresh(context.Background())

	now := time.Date(2026, 12, 9, 3, 12, 14, 0, time.UTC)
	fix := gnss.Fix{Time: now, TimeValid: true, Lat: 41.8758, Lon: -87.6189, Valid: true, Mode: gnss.Mode3D, Quality: gnss.QualityGPS}
	build := func(remarks string) *cot.Event {
		ev, err := cot.FromFix(fix, cot.Config{UID: "router-cot-test", Callsign: "CHIOFF-RTR", Remarks: remarks}, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}

	var errOut bytes.Buffer
	p := &publisher{telem: telem, logger: log.New(io.Discard, "", 0), errLog: log.New(&errOut, "", 0)}

	short, err := p.encode(build("mast node"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(short), `<__routercot v="1" uptime_s="3199">`) {
		t.Errorf("telemetry missing from an event with room for it:\n%s", short)
	}

	longRemarks := strings.Repeat("x", maxEventBytes)
	ev := build(longRemarks)
	long, err := p.encode(ev)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(long), "__routercot") || strings.Contains(string(long), "up 53m") {
		t.Error("telemetry was sent in an event over the datagram budget")
	}
	if !strings.Contains(string(long), longRemarks) || ev.Detail.Router != nil {
		t.Error("dropping telemetry altered the event itself")
	}
	if !strings.Contains(errOut.String(), "telemetry omitted") {
		t.Errorf("the operator was not told: %q", errOut.String())
	}

	// Said once, not on every event.
	errOut.Reset()
	if _, err := p.encode(build(longRemarks)); err != nil {
		t.Fatal(err)
	}
	if errOut.Len() != 0 {
		t.Errorf("repeated: %q", errOut.String())
	}
}

func TestGNSSNoFixStatusIsRateLimitedAndIncludesSatelliteCounts(t *testing.T) {
	var out bytes.Buffer
	p := &publisher{logger: log.New(&out, "", 0)}
	start := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)

	fix := gnss.Fix{
		Mode:            gnss.ModeNoFix,
		SatsUsed:        0,
		SatsUsedValid:   true,
		SatsInView:      7,
		SatsInViewValid: true,
	}
	p.reportFixStatus(fix, start)
	if got, want := out.String(), "gnss: no fix yet (satellites used: 0, in view: 7)\n"; got != want {
		t.Fatalf("first no-fix status = %q, want %q", got, want)
	}

	fix.SatsInView = 8
	p.reportFixStatus(fix, start.Add(30*time.Second))
	if got, want := out.String(), "gnss: no fix yet (satellites used: 0, in view: 7)\n"; got != want {
		t.Fatalf("repeated no-fix status = %q, want %q", got, want)
	}
	p.reportFixStatus(fix, start.Add(time.Minute))
	if got, want := out.String(), "gnss: no fix yet (satellites used: 0, in view: 7)\ngnss: no fix yet (satellites used: 0, in view: 8)\n"; got != want {
		t.Fatalf("periodic no-fix status = %q, want %q", got, want)
	}

	fix.Valid = true
	fix.Mode = gnss.Mode3D
	fix.Quality = gnss.QualityGPS
	p.reportFixStatus(fix, start.Add(61*time.Second))
	p.reportFixStatus(gnss.Fix{Mode: gnss.ModeNoFix}, start.Add(62*time.Second))
	if got, want := out.String(), "gnss: no fix yet (satellites used: 0, in view: 7)\ngnss: no fix yet (satellites used: 0, in view: 8)\ngnss: no fix yet\n"; got != want {
		t.Fatalf("status after fix recovery = %q, want %q", got, want)
	}
}

func TestGPSDRejectsConflictingConfiguration(t *testing.T) {
	tests := [][]string{
		{"-gnss-provider", "invalid"},
		{"-gnss-provider", "gpsd", "-gpsd-address", "bad-address"},
		{"-gnss-provider", "gpsd", "-device", "/dev/ttyACM0"},
		{"-gnss-provider", "gpsd", "-usb-id", "1546:01a7"},
		{"-gnss-provider", "gpsd", "-lat", "41", "-lon", "-87"},
		{"-gnss-provider", "gpsd", "-strategy", "power-cycle", "-stale", "10m"},
		{"-gpsd-device", "/dev/ttyACM0"},
	}
	for _, args := range tests {
		args = append(args, "-uid-file", filepath.Join(t.TempDir(), "uid"), "-dry-run")
		if got := cmdServe(args); got != 2 {
			t.Errorf("%v: exit %d, want 2", args, got)
		}
	}
}
