package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
	"github.com/Chicago-Offline/router-cot/internal/gnss/nmea"
)

type cycleSource interface {
	Run(context.Context, func(gnss.Fix)) error
}

type cyclePower interface {
	On() error
	Off() error
	Done() <-chan struct{}
}

type statusPower struct {
	cyclePower
	gps *gpsState
}

func (p statusPower) Off() error {
	err := p.cyclePower.Off()
	if p.gps != nil {
		p.gps.clear()
	}
	return err
}

func checkUSBDevices(sel nmea.Selector) error {
	return checkUSBDevicesAt("/sys/bus/usb/devices", sel, nmea.Resolve)
}

func checkUSBDevicesAt(root string, sel nmea.Selector, resolve func(nmea.Selector) (nmea.Device, error)) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return fmt.Errorf("inspect USB devices: %w", err)
	}
	var devices []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "usb") || strings.Contains(name, ":") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, name, "idVendor")); err == nil {
			devices = append(devices, name)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect USB device %s: %w", name, err)
		}
	}
	if len(devices) > 1 {
		return fmt.Errorf("refusing to power off USB: %d devices are attached", len(devices))
	}
	dev, err := resolve(sel)
	if len(devices) == 0 {
		if err == nil && dev.USBPath == "" {
			if _, statErr := os.Stat(dev.Path); statErr == nil {
				return fmt.Errorf("receiver %s is not a USB device", dev.Path)
			} else if !os.IsNotExist(statErr) {
				return statErr
			}
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("refusing to power off an unrecognized USB device: %w", err)
	}
	if dev.USBPath != devices[0] {
		return fmt.Errorf("refusing to power off USB device %s: it is not the selected receiver", devices[0])
	}
	return nil
}

func runPowerCycles(ctx context.Context, src cycleSource, onFix func(gnss.Fix) bool, checkDevices func() error, power cyclePower, interval, timeout time.Duration, logger, errLog *log.Logger) error {
	for ctx.Err() == nil {
		if err := power.On(); err != nil {
			return fmt.Errorf("USB power on: %w", err)
		}
		logger.Print("USB GPS acquisition started")
		acquireCtx, cancel := context.WithTimeout(ctx, timeout)
		watchDone := make(chan struct{})
		go func() {
			select {
			case <-power.Done():
				cancel()
			case <-watchDone:
			}
		}()
		published := false
		err := src.Run(acquireCtx, func(f gnss.Fix) {
			if acquireCtx.Err() != nil {
				return
			}
			if onFix(f) {
				published = true
				cancel()
			}
		})
		timedOut := errors.Is(acquireCtx.Err(), context.DeadlineExceeded)
		close(watchDone)
		cancel()
		select {
		case <-power.Done():
			return errors.New("USB recovery guard exited unexpectedly")
		default:
		}
		if ctx.Err() != nil {
			return nil
		}
		if !published && !timedOut {
			return fmt.Errorf("GPS acquisition stopped unexpectedly: %v", err)
		}
		if timedOut && !published {
			errLog.Printf("USB GPS acquisition timed out after %s; retrying after %s", timeout, interval)
		}
		if err := checkDevices(); err != nil {
			return err
		}
		if err := power.Off(); err != nil {
			return fmt.Errorf("USB power off: %w", err)
		}
		logger.Printf("USB GPS off for %s", interval)
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-power.Done():
			timer.Stop()
			return errors.New("USB recovery guard exited unexpectedly")
		case <-timer.C:
		}
	}
	return nil
}
