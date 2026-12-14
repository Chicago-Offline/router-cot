package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

func TestRuntimeStatusSnapshotOmitsUnknownFixValues(t *testing.T) {
	now := time.Date(2026, 12, 14, 22, 0, 0, 0, time.UTC)
	status := newRuntimeStatus("test-build", "router-uid", "router", "nmea", []string{"udp://239.2.3.1:6969 via br-lan"}, false, now.Add(-time.Minute))
	status.observeFix(gnss.Fix{Mode: gnss.ModeNoFix}, now.Add(-time.Second))

	doc := status.snapshot(now, time.Minute, nil)
	if doc.State != "waiting_for_fix" || doc.GPSConnected == nil || !*doc.GPSConnected {
		t.Fatalf("status state/connection = %q/%v", doc.State, doc.GPSConnected)
	}
	if doc.Position != nil || doc.FixAgeSeconds != nil || doc.SatellitesUsed != nil || doc.SatellitesInView != nil {
		t.Fatalf("unknown fix values were populated: %+v", doc)
	}
	if doc.Version != "test-build" || doc.UID != "router-uid" || doc.Callsign != "router" {
		t.Fatalf("identity fields missing: %+v", doc)
	}

	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"position"`, `"fix_age_seconds"`, `"satellites_used"`, `"satellites_in_view"`} {
		if strings.Contains(string(data), field) {
			t.Errorf("unknown field %s appeared in JSON: %s", field, data)
		}
	}
}

func TestRuntimeStatusSnapshotIncludesFixAndCounters(t *testing.T) {
	now := time.Date(2026, 12, 14, 22, 0, 0, 0, time.UTC)
	status := newRuntimeStatus("test-build", "router-uid", "router", "gpsd", []string{"tls://tak.example:8089"}, false, now.Add(-90*time.Second))
	fix := gnss.Fix{
		Time:            now.Add(-2 * time.Second),
		TimeValid:       true,
		Lat:             41.5,
		Lon:             -87.6,
		Valid:           true,
		Mode:            gnss.Mode3D,
		Quality:         gnss.QualityGPS,
		SatsUsed:        8,
		SatsUsedValid:   true,
		SatsInView:      12,
		SatsInViewValid: true,
	}
	status.observeFix(fix, now.Add(-time.Second))
	status.packetCounts(3, 1)
	status.sendAccepted(now.Add(-500*time.Millisecond), true)

	doc := status.snapshot(now, time.Minute, nil)
	if doc.State != "running" || doc.GPSConnected == nil || !*doc.GPSConnected {
		t.Fatalf("unexpected state/connection: %+v", doc)
	}
	if doc.Position == nil || doc.Position.Latitude != fix.Lat || doc.Position.Longitude != fix.Lon {
		t.Fatalf("position not reported: %+v", doc.Position)
	}
	if doc.FixAgeSeconds == nil || *doc.FixAgeSeconds != 2 || doc.FixPublishable == nil || !*doc.FixPublishable {
		t.Fatalf("fix timing not reported: %+v", doc)
	}
	if doc.SatellitesUsed == nil || *doc.SatellitesUsed != 8 || doc.SatellitesInView == nil || *doc.SatellitesInView != 12 {
		t.Fatalf("satellite counts not reported: %+v", doc)
	}
	if doc.EventsPublished != 1 || doc.PacketsSent != 3 || doc.PacketsFailed != 1 || doc.LastSuccessfulTransmission == nil {
		t.Fatalf("counters not reported: %+v", doc)
	}
}

func TestRuntimeStatusSnapshotMarksStaleProviderAndStoppedState(t *testing.T) {
	now := time.Now().UTC()
	status := newRuntimeStatus("dev", "uid", "callsign", "nmea", nil, false, now.Add(-time.Minute))
	status.observeFix(gnss.Fix{Mode: gnss.ModeNoFix}, now.Add(-gpsFreshness-time.Second))
	if got := status.snapshot(now, time.Minute, nil).State; got != "waiting_for_gps" {
		t.Fatalf("stale provider state = %q", got)
	}

	status.setError("receiver failed")
	if got := status.snapshot(now, time.Minute, nil).State; got != "degraded" {
		t.Fatalf("error state = %q", got)
	}
	status.stop()
	if got := status.snapshot(now, time.Minute, nil).State; got != "stopped" {
		t.Fatalf("stopped state = %q", got)
	}
}

func TestRuntimeStatusWriterUsesAtomicPrivateJSONFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "status.json")
	doc := runtimeStatusDocument{SchemaVersion: 1, State: "running", Version: "test"}
	writer, err := startRuntimeStatusWriter(path, func() runtimeStatusDocument { return doc }, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("status file permissions = %04o, want 0600", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got runtimeStatusDocument
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("status file is not valid JSON: %v", err)
	}
	if got.SchemaVersion != 1 || got.State != "running" {
		t.Fatalf("unexpected initial status: %+v", got)
	}

	doc.State = "stopped"
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("final status is not valid JSON: %v", err)
	}
	if got.State != "stopped" {
		t.Fatalf("final status state = %q", got.State)
	}
}

func TestCmdStatusPrintsJSONFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	want := runtimeStatusDocument{SchemaVersion: 1, State: "running", Version: "test"}
	data, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = writer
	code := cmdStatus([]string{"-file", path})
	_ = writer.Close()
	os.Stdout = oldStdout
	output, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if code != 0 {
		t.Fatalf("status command exit = %d", code)
	}
	var got runtimeStatusDocument
	if err := json.Unmarshal(output, &got); err != nil {
		t.Fatalf("status command did not print JSON: %v: %s", err, output)
	}
	if got.SchemaVersion != want.SchemaVersion || got.Version != want.Version {
		t.Fatalf("status command output = %+v, want %+v", got, want)
	}
}
