package nmea

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// Reader streams fixes from an NMEA device.
//
// It owns the file handle and reopens it on error, because a USB receiver
// that is unplugged and replugged comes back as a brand new device node
// (SPEC §6: recover from receiver unplug/replug).
type Reader struct {
	Selector Selector

	// ReopenDelay is the wait between reopen attempts after an I/O error.
	ReopenDelay time.Duration

	// OnEvent, when set, receives human-readable lifecycle notes: device
	// resolution, reopen attempts, parse-error counts. Keeping this a
	// callback avoids forcing a logging dependency on this package.
	OnEvent func(string)

	// BadLines counts sentences rejected for checksum or syntax since the
	// last successful open. A steadily climbing count with no fixes means
	// wrong baud or a non-NMEA device.
	BadLines int
}

// ErrClosed is returned when the context is cancelled.
var ErrClosed = errors.New("nmea: reader closed")

func (r *Reader) event(msg string) {
	if r.OnEvent != nil {
		r.OnEvent(msg)
	}
}

// Run reads until ctx is cancelled, delivering each complete fix to fn.
//
// fn must not block for long; it runs on the read goroutine.
func (r *Reader) Run(ctx context.Context, fn func(gnss.Fix)) error {
	delay := r.ReopenDelay
	if delay <= 0 {
		delay = 2 * time.Second
	}
	for {
		if ctx.Err() != nil {
			return ErrClosed
		}
		dev, err := Resolve(r.Selector)
		if err != nil {
			r.event("resolve: " + err.Error())
			if !sleepCtx(ctx, delay) {
				return ErrClosed
			}
			continue
		}
		r.event("opened " + dev.String() + "; waiting for first GNSS fix")
		if err := r.stream(ctx, dev, fn); err != nil && !errors.Is(err, ErrClosed) {
			r.event("stream ended: " + err.Error())
		}
		if ctx.Err() != nil {
			return ErrClosed
		}
		if !sleepCtx(ctx, delay) {
			return ErrClosed
		}
	}
}

func (r *Reader) stream(ctx context.Context, dev Device, fn func(gnss.Fix)) error {
	// O_NOCTTY matters: without it, opening a tty from a process without a
	// controlling terminal can acquire one. No termios setup is needed for a
	// USB CDC-ACM receiver, which ignores baud entirely.
	f, err := os.OpenFile(dev.Path, os.O_RDONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	go func() {
		<-ctx.Done()
		f.Close()
	}()

	r.BadLines = 0
	p := NewParser()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 4096), 16*1024)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ErrClosed
		}
		fix, err := p.Feed(sc.Text())
		if err != nil {
			r.BadLines++
			continue
		}
		if fix != nil {
			fn(*fix)
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
