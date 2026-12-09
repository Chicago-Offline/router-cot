package static

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

func good() *Source {
	return &Source{Lat: 41.9228, Lon: -87.6828, Interval: time.Millisecond}
}

func TestValidateRejectsBadInput(t *testing.T) {
	cases := map[string]*Source{
		"no coords":   {Lat: math.NaN(), Lon: math.NaN(), Interval: time.Second},
		"lat range":   {Lat: 91, Lon: 0, Interval: time.Second},
		"lon range":   {Lat: 0, Lon: 181, Interval: time.Second},
		"null island": {Lat: 0, Lon: 0, Interval: time.Second},
		"no interval": {Lat: 1, Lon: 1},
	}
	for name, s := range cases {
		if err := s.Validate(); err == nil {
			t.Errorf("%s: expected an error, got nil", name)
		}
	}
	if err := good().Validate(); err != nil {
		t.Errorf("valid source rejected: %v", err)
	}
}

// A static fix is stamped with host time, so an unset clock would put a
// permanently stale marker on every client. Fail loudly instead.
func TestRunRefusesUnsetClock(t *testing.T) {
	s := good()
	s.Now = func() time.Time { return time.Unix(0, 0).UTC() }
	err := s.Run(context.Background(), func(gnss.Fix) { t.Fatal("emitted with an unset clock") })
	if !errors.Is(err, ErrClockUnset) {
		t.Fatalf("err = %v, want ErrClockUnset", err)
	}
}

func TestEmitsImmediatelyAndLeavesAccuracyUnknown(t *testing.T) {
	s := good()
	s.Interval = time.Hour // Only the immediate emit can fire.
	ctx, cancel := context.WithCancel(context.Background())

	var got gnss.Fix
	done := make(chan struct{})
	go func() {
		_ = s.Run(ctx, func(f gnss.Fix) { got = f; close(done) })
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("no fix emitted before the first tick")
	}
	cancel()

	if !got.Valid || !got.TimeValid {
		t.Fatal("static fix must be valid and timestamped")
	}
	if got.Lat != s.Lat || got.Lon != s.Lon {
		t.Errorf("position = %v,%v want %v,%v", got.Lat, got.Lon, s.Lat, s.Lon)
	}
	if got.Quality != gnss.QualityManual {
		t.Errorf("quality = %v, want QualityManual", got.Quality)
	}
	// The whole point: a typed coordinate is not a measured accuracy.
	if got.EPHValid || got.EPVValid {
		t.Error("static source must not assert accuracy it was never given")
	}
	if got.HAEValid {
		t.Error("altitude was not supplied; it must not appear")
	}
}

func TestAltitudeIsOptionalAndPromotesTo3D(t *testing.T) {
	s := good()
	s.HAE, s.HAEValid = 180.5, true
	f := s.fix(time.Now().UTC())
	if !f.HAEValid || f.HAE != 180.5 {
		t.Errorf("hae = %v valid=%v", f.HAE, f.HAEValid)
	}
	if f.Mode != gnss.Mode3D {
		t.Errorf("mode = %v, want 3d once altitude is known", f.Mode)
	}
}
