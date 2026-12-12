package main

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
	"github.com/Chicago-Offline/router-cot/internal/gnss/nmea"
)

type testCycleSource struct {
	calls chan time.Time
	emit  bool
}

func (s *testCycleSource) Run(ctx context.Context, fn func(gnss.Fix)) error {
	s.calls <- time.Now()
	if s.emit {
		fn(gnss.Fix{})
	}
	<-ctx.Done()
	return ctx.Err()
}

type testCyclePower struct {
	calls chan string
	done  chan struct{}
}

func (p *testCyclePower) On() error             { p.calls <- "on"; return nil }
func (p *testCyclePower) Off() error            { p.calls <- "off"; return nil }
func (p *testCyclePower) Done() <-chan struct{} { return p.done }

func waitCall(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("power call = %q, want %q", got, want)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for power %s", want)
	}
}

func TestPowerCycleRetryAfterTimeout(t *testing.T) {
	src := &testCycleSource{calls: make(chan time.Time, 2)}
	power := &testCyclePower{calls: make(chan string, 4), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := log.New(io.Discard, "", 0)
	result := make(chan error, 1)
	const interval = 80 * time.Millisecond
	const timeout = 40 * time.Millisecond
	go func() {
		result <- runPowerCycles(ctx, src, func(gnss.Fix) bool { return true }, func() error { return nil }, power, interval, timeout, logs, logs)
	}()
	waitCall(t, power.calls, "on")
	start := <-src.calls
	waitCall(t, power.calls, "off")
	off := time.Now()
	if off.Sub(start) < timeout {
		t.Fatal("powered off before the acquisition timeout")
	}
	waitCall(t, power.calls, "on")
	next := <-src.calls
	if next.Sub(off) < interval-5*time.Millisecond {
		t.Fatal("next acquisition began before the off interval")
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestPowerCyclePublishesBeforePowerOff(t *testing.T) {
	src := &testCycleSource{calls: make(chan time.Time, 1), emit: true}
	power := &testCyclePower{calls: make(chan string, 2), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	logs := log.New(io.Discard, "", 0)
	published := false
	go func() {
		result <- runPowerCycles(ctx, src, func(gnss.Fix) bool {
			published = true
			return true
		}, func() error { return nil }, power, time.Hour, time.Second, logs, logs)
	}()
	waitCall(t, power.calls, "on")
	waitCall(t, power.calls, "off")
	if !published {
		t.Fatal("USB was switched off before publication")
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestPowerCycleWaitsForPublishableFix(t *testing.T) {
	src := &testCycleSource{calls: make(chan time.Time, 1), emit: true}
	power := &testCyclePower{calls: make(chan string, 2), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := log.New(io.Discard, "", 0)
	result := make(chan error, 1)
	const timeout = 60 * time.Millisecond
	go func() {
		result <- runPowerCycles(ctx, src, func(gnss.Fix) bool { return false }, func() error { return nil }, power, time.Hour, timeout, logs, logs)
	}()
	waitCall(t, power.calls, "on")
	start := <-src.calls
	waitCall(t, power.calls, "off")
	if time.Since(start) < timeout {
		t.Fatal("an unpublishable fix ended the acquisition early")
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestPowerCycleRejectsUnsafeUSB(t *testing.T) {
	src := &testCycleSource{calls: make(chan time.Time, 1), emit: true}
	power := &testCyclePower{calls: make(chan string, 2), done: make(chan struct{})}
	logs := log.New(io.Discard, "", 0)
	err := runPowerCycles(context.Background(), src, func(gnss.Fix) bool { return true }, func() error {
		return errors.New("another USB device")
	}, power, time.Second, time.Second, logs, logs)
	if err == nil || !strings.Contains(err.Error(), "another USB device") {
		t.Fatalf("unexpected error: %v", err)
	}
	waitCall(t, power.calls, "on")
	select {
	case call := <-power.calls:
		t.Fatalf("unexpected power call %q", call)
	default:
	}
}

func TestPowerOffClearsGPSStatus(t *testing.T) {
	power := &testCyclePower{calls: make(chan string, 1), done: make(chan struct{})}
	gps := &gpsState{}
	gps.update(gnss.Fix{Valid: true})
	if err := (statusPower{cyclePower: power, gps: gps}).Off(); err != nil {
		t.Fatal(err)
	}
	waitCall(t, power.calls, "off")
	status := gps.response(time.Now(), time.Minute, false)
	if status.State != "waiting" || status.CanSetTime || status.Publishable {
		t.Fatalf("GPS status was not cleared: %+v", status)
	}
}

func TestPowerCycleGuardFailureStopsAcquisition(t *testing.T) {
	src := &testCycleSource{calls: make(chan time.Time, 1)}
	power := &testCyclePower{calls: make(chan string, 2), done: make(chan struct{})}
	logs := log.New(io.Discard, "", 0)
	result := make(chan error, 1)
	go func() {
		result <- runPowerCycles(context.Background(), src, func(gnss.Fix) bool { return true }, func() error { return nil }, power, time.Second, time.Minute, logs, logs)
	}()
	waitCall(t, power.calls, "on")
	close(power.done)
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "guard exited") {
			t.Fatalf("unexpected error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("guard failure did not stop acquisition")
	}
}

func TestCheckUSBDevices(t *testing.T) {
	root := t.TempDir()
	add := func(name string) {
		t.Helper()
		if err := os.Mkdir(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "idVendor"), []byte("1546"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	resolve := func(nmea.Selector) (nmea.Device, error) {
		return nmea.Device{USBPath: "1-1"}, nil
	}
	add("usb1")
	if err := checkUSBDevicesAt(root, nmea.Selector{}, resolve); err != nil {
		t.Fatalf("root hub only: %v", err)
	}
	add("1-1")
	if err := checkUSBDevicesAt(root, nmea.Selector{}, resolve); err != nil {
		t.Fatalf("selected GPS: %v", err)
	}
	wrong := func(nmea.Selector) (nmea.Device, error) {
		return nmea.Device{USBPath: "2-1"}, nil
	}
	if err := checkUSBDevicesAt(root, nmea.Selector{}, wrong); err == nil {
		t.Fatal("accepted a different USB device")
	}
	add("1-2")
	if err := checkUSBDevicesAt(root, nmea.Selector{}, resolve); err == nil {
		t.Fatal("accepted an additional USB device")
	}
}
