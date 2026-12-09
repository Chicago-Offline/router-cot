package report

import (
	"math"
	"testing"
	"time"

	"github.com/Chicago-Offline/router-cot/internal/gnss"
)

// fixAt returns a solution good enough to be believed: 3D on seven
// satellites. Tests that care about weak fixes degrade it explicitly.
func fixAt(lat, lon float64) gnss.Fix {
	return gnss.Fix{Lat: lat, Lon: lon, Valid: true, Mode: gnss.Mode3D, SatsUsed: 7}
}

func TestValidateRejectsBadConfigs(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{"unknown mode", Config{Mode: "smart", MinInterval: time.Second}},
		{"zero min interval", Config{Mode: ModeInterval}},
		{"max not above min", Config{Mode: ModeAdaptive, MinInterval: time.Minute, MaxInterval: time.Minute}},
		{"negative distance", Config{Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Minute, MoveMetres: -1}},
		{"turn over 180", Config{Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Minute, TurnDegrees: 200}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}

	ok := Config{Mode: ModeAdaptive, MinInterval: 5 * time.Second, MaxInterval: time.Minute, MoveMetres: 25, TurnDegrees: 45, MinSpeedMPS: 1}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestIntervalModePublishesOnTheClock(t *testing.T) {
	g := New(Config{Mode: ModeInterval, MinInterval: 5 * time.Second})
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	f := fixAt(41.9228, -87.6828)

	d := g.Decide(f, t0)
	if !d.Publish || d.Reason != "first" {
		t.Fatalf("first fix should publish, got %+v", d)
	}
	g.Accept(f, t0, d.Reason)

	if d := g.Decide(f, t0.Add(4*time.Second)); d.Publish {
		t.Fatal("published inside the minimum interval")
	}
	d = g.Decide(f, t0.Add(5*time.Second))
	if !d.Publish || d.Reason != "interval" {
		t.Fatalf("expected an interval report, got %+v", d)
	}
}

// A stationary node in adaptive mode must still report, or its ATAK marker
// goes stale and disappears.
func TestAdaptiveHeartbeatKeepsAStationaryNodeAlive(t *testing.T) {
	g := New(Config{Mode: ModeAdaptive, MinInterval: 5 * time.Second, MaxInterval: time.Minute, MoveMetres: 25})
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	f := fixAt(41.9228, -87.6828)

	g.Accept(f, t0, "first")

	if d := g.Decide(f, t0.Add(30*time.Second)); d.Publish {
		t.Fatalf("stationary node reported before the heartbeat: %+v", d)
	}
	d := g.Decide(f, t0.Add(time.Minute))
	if !d.Publish || d.Reason != "heartbeat" {
		t.Fatalf("expected a heartbeat, got %+v", d)
	}
}

func TestAdaptivePublishesOnMovement(t *testing.T) {
	g := New(Config{Mode: ModeAdaptive, MinInterval: 5 * time.Second, MaxInterval: time.Hour, MoveMetres: 25})
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	start := fixAt(41.9228, -87.6828)
	g.Accept(start, t0, "first")

	// ~11 m north: under the threshold.
	near := fixAt(41.92290, -87.6828)
	if d := g.Decide(near, t0.Add(10*time.Second)); d.Publish {
		t.Fatalf("11 m tripped a 25 m threshold: %+v", d)
	}
	// ~56 m north: over it.
	far := fixAt(41.92330, -87.6828)
	d := g.Decide(far, t0.Add(10*time.Second))
	if !d.Publish || d.Reason != "moved" {
		t.Fatalf("expected a movement report, got %+v", d)
	}
}

// The minimum interval is a hard floor: a node travelling fast still cannot
// flood the group.
func TestMinIntervalBeatsMovement(t *testing.T) {
	g := New(Config{Mode: ModeAdaptive, MinInterval: 5 * time.Second, MaxInterval: time.Minute, MoveMetres: 25})
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	g.Accept(fixAt(41.9228, -87.6828), t0, "first")

	far := fixAt(41.9328, -87.6828) // ~1.1 km
	if d := g.Decide(far, t0.Add(time.Second)); d.Publish {
		t.Fatalf("published inside the minimum interval: %+v", d)
	}
}

func TestTurnTriggerIgnoresAStationaryReceiver(t *testing.T) {
	cfg := Config{Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Hour, TurnDegrees: 45, MinSpeedMPS: 1}
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// Parked: course wanders wildly but speed is below the floor.
	parked := New(cfg)
	north := gnss.Fix{Lat: 41.9228, Lon: -87.6828, Valid: true, CourseDeg: 10, CourseValid: true, SpeedMPS: 0.2, SpeedValid: true}
	parked.Accept(north, t0, "first")
	spun := north
	spun.CourseDeg = 200
	if d := parked.Decide(spun, t0.Add(10*time.Second)); d.Publish {
		t.Fatalf("course noise from a parked receiver caused a report: %+v", d)
	}

	// Driving: the same course change is real.
	driving := New(cfg)
	moving := north
	moving.SpeedMPS = 12
	driving.Accept(moving, t0, "first")
	turned := moving
	turned.CourseDeg = 200
	d := driving.Decide(turned, t0.Add(10*time.Second))
	if !d.Publish || d.Reason != "turned" {
		t.Fatalf("expected a turn report, got %+v", d)
	}
}

// A withheld or failed fix must not become the new reference position.
// Otherwise a send outage quietly moves the goalposts and the distance
// trigger measures from somewhere that was never transmitted.
func TestOnlyAcceptedFixesAdvanceTheGate(t *testing.T) {
	g := New(Config{Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Hour, MoveMetres: 25})
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	g.Accept(fixAt(41.9228, -87.6828), t0, "first")

	drifted := fixAt(41.92330, -87.6828) // ~56 m
	if d := g.Decide(drifted, t0.Add(10*time.Second)); !d.Publish {
		t.Fatal("expected a movement report")
	}
	// Pretend the send failed: no Accept. The same fix must still qualify.
	if d := g.Decide(drifted, t0.Add(20*time.Second)); !d.Publish || d.Reason != "moved" {
		t.Fatalf("gate advanced on an unpublished fix: %+v", d)
	}
}

// Measured on hardware 2026-12-09: a stationary GL-MT3000 with a u-blox 7
// indoors flipped between 2D and 3D on three to four satellites, reported
// 2.1-2.6 m/s of ground speed while bolted to a shelf, and hopped 30 m in
// five seconds. Ten of ten adaptive reports in that run claimed "moved".
func TestWeakSolutionDoesNotCountAsMovement(t *testing.T) {
	cfg := Config{
		Mode: ModeAdaptive, MinInterval: 5 * time.Second, MaxInterval: time.Minute,
		MoveMetres: 25, MinSats: DefaultMinSats, Require3D: DefaultRequire3D,
	}
	g := New(cfg)
	t0 := time.Date(2026, 12, 9, 4, 43, 25, 0, time.UTC)
	g.Accept(fixAt(41.9228, -87.6828), t0, "first")

	// 56 m away, but on a 3-satellite 2D solution.
	weak := fixAt(41.92330, -87.6828)
	weak.Mode = gnss.Mode2D
	weak.SatsUsed = 3
	if d := g.Decide(weak, t0.Add(10*time.Second)); d.Publish {
		t.Fatalf("a 3-satellite 2D hop was reported as movement: %+v", d)
	}
	if g.Untrusted() != 1 {
		t.Fatalf("untrusted count = %d, want 1", g.Untrusted())
	}

	// The marker must still not be allowed to go stale.
	d := g.Decide(weak, t0.Add(time.Minute))
	if !d.Publish || d.Reason != "heartbeat" {
		t.Fatalf("a weak fix must still heartbeat, got %+v", d)
	}

	// The same distance on a good solution is real movement.
	strong := fixAt(41.92330, -87.6828)
	if d := g.Decide(strong, t0.Add(10*time.Second)); !d.Publish || d.Reason != "moved" {
		t.Fatalf("expected movement on a 3D fix, got %+v", d)
	}
}

// Phantom speed is why MinSpeedMPS alone is not enough: the measured 2.5 m/s
// sails past any sane floor.
func TestPhantomSpeedCannotFireTheTurnTrigger(t *testing.T) {
	cfg := Config{
		Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Hour,
		TurnDegrees: 45, MinSpeedMPS: 1, MinSats: DefaultMinSats, Require3D: DefaultRequire3D,
	}
	g := New(cfg)
	t0 := time.Date(2026, 12, 9, 4, 43, 25, 0, time.UTC)

	parked := gnss.Fix{
		Lat: 41.9228, Lon: -87.6828, Valid: true,
		Mode: gnss.Mode2D, SatsUsed: 3,
		CourseDeg: 71.44, CourseValid: true,
		SpeedMPS: 2.57, SpeedValid: true, // phantom: the router is bolted down
	}
	g.Accept(parked, t0, "first")
	spun := parked
	spun.CourseDeg = 250
	if d := g.Decide(spun, t0.Add(10*time.Second)); d.Publish {
		t.Fatalf("phantom speed on a weak fix fired the turn trigger: %+v", d)
	}
}

// A reference position that was itself a hop must not seed a phantom move on
// the next good fix.
func TestUntrustedReferenceDisqualifiesTheDistanceTrigger(t *testing.T) {
	cfg := Config{
		Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Hour,
		MoveMetres: 25, MinSats: DefaultMinSats, Require3D: DefaultRequire3D,
	}
	g := New(cfg)
	t0 := time.Date(2026, 12, 9, 4, 43, 25, 0, time.UTC)

	hop := fixAt(41.9228, -87.6828)
	hop.Mode = gnss.Mode2D
	hop.SatsUsed = 3
	g.Accept(hop, t0, "heartbeat") // transmitted, but not believable

	good := fixAt(41.92330, -87.6828) // 56 m from the hop
	if d := g.Decide(good, t0.Add(10*time.Second)); d.Publish {
		t.Fatalf("measured movement from an untrusted reference: %+v", d)
	}
	// Once a believable position is transmitted, the trigger works again.
	g.Accept(good, t0.Add(20*time.Second), "heartbeat")
	further := fixAt(41.92380, -87.6828)
	if d := g.Decide(further, t0.Add(30*time.Second)); !d.Publish || d.Reason != "moved" {
		t.Fatalf("expected movement from a trusted reference, got %+v", d)
	}
}

func TestTrustMotionChecksAreIndependentlyDisableable(t *testing.T) {
	weak := gnss.Fix{Valid: true, Mode: gnss.Mode2D, SatsUsed: 3}
	if !(Config{}).TrustMotion(weak) {
		t.Fatal("with both checks disabled every valid fix should be trusted")
	}
	if (Config{Require3D: true}).TrustMotion(weak) {
		t.Fatal("Require3D should reject a 2D fix")
	}
	if (Config{MinSats: 5}).TrustMotion(weak) {
		t.Fatal("MinSats should reject a 3-satellite fix")
	}
	if (Config{}).TrustMotion(gnss.Fix{Valid: false}) {
		t.Fatal("an invalid fix is never trustworthy")
	}
}

func TestDegenerateAdaptiveIsDetected(t *testing.T) {
	c := Config{Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Minute}
	if !c.Degenerate() {
		t.Fatal("adaptive with no triggers should be reported as degenerate")
	}
	c.MoveMetres = 25
	if c.Degenerate() {
		t.Fatal("a distance trigger is a trigger")
	}
}

func TestCourseChangeWrapsAtNorth(t *testing.T) {
	if got := CourseChangeDegrees(350, 10); math.Abs(got-20) > 1e-9 {
		t.Fatalf("350->010 should be 20 degrees, got %v", got)
	}
	if got := CourseChangeDegrees(10, 350); math.Abs(got-20) > 1e-9 {
		t.Fatalf("010->350 should be 20 degrees, got %v", got)
	}
	if got := CourseChangeDegrees(0, 180); math.Abs(got-180) > 1e-9 {
		t.Fatalf("reversal should be 180 degrees, got %v", got)
	}
}

func TestDistanceMetres(t *testing.T) {
	// One minute of latitude is a nautical mile, 1852 m, to within the
	// sphere/ellipsoid difference.
	got := DistanceMetres(41.9228, -87.6828, 41.9228+1.0/60.0, -87.6828)
	if math.Abs(got-1852) > 10 {
		t.Fatalf("one arcminute of latitude should be ~1852 m, got %.1f", got)
	}
	if got := DistanceMetres(41.9228, -87.6828, 41.9228, -87.6828); got != 0 {
		t.Fatalf("identical points should be 0 m apart, got %v", got)
	}
}

func TestBreakdownCountsReasons(t *testing.T) {
	g := New(Config{Mode: ModeAdaptive, MinInterval: time.Second, MaxInterval: time.Minute, MoveMetres: 25})
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	g.Accept(fixAt(41.9228, -87.6828), t0, "first")
	g.Accept(fixAt(41.9229, -87.6828), t0.Add(time.Minute), "moved")
	g.Accept(fixAt(41.9229, -87.6828), t0.Add(2*time.Minute), "heartbeat")
	g.Accept(fixAt(41.9229, -87.6828), t0.Add(3*time.Minute), "heartbeat")

	if got, want := g.Breakdown(), "first=1 moved=1 heartbeat=2"; got != want {
		t.Fatalf("breakdown = %q, want %q", got, want)
	}
	if got := New(Config{Mode: ModeInterval, MinInterval: time.Second}).Breakdown(); got != "" {
		t.Fatalf("interval mode should have no breakdown, got %q", got)
	}
}
