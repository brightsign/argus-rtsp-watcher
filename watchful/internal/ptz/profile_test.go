package ptz

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchful/internal/geom"
)

func amcrest(t *testing.T) *Profile {
	t.Helper()
	p, err := LoadProfile("amcrest-ip4m-1041b")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBundledProfileLoads(t *testing.T) {
	p := amcrest(t)
	if p.Pan.DegPerUnit != 178 || p.Tilt.Level != 0.9 || !p.Behaviour.AbsoluteMoveBlocks {
		t.Fatalf("unexpected profile values: %+v", p)
	}
}

func TestProfileFromDirWinsOverBundled(t *testing.T) {
	dir := t.TempDir()
	data, _ := os.ReadFile("../../profiles/amcrest-ip4m-1041b.yaml")
	data = []byte(strings.Replace(string(data), "slew_deg_per_s: 118", "slew_deg_per_s: 99", 1))
	if err := os.WriteFile(filepath.Join(dir, "amcrest-ip4m-1041b.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := LoadProfile("amcrest-ip4m-1041b", dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Pan.SlewDegPerS != 99 {
		t.Fatal("profile directory should override the bundled copy")
	}
	if _, err := LoadProfile(filepath.Join(dir, "amcrest-ip4m-1041b.yaml")); err != nil {
		t.Fatalf("load by path: %v", err)
	}
}

func TestProfileRejectsUnknownAndBadValues(t *testing.T) {
	good, _ := os.ReadFile("../../profiles/amcrest-ip4m-1041b.yaml")
	for name, mutate := range map[string]func(string) string{
		"unknown key":    func(s string) string { return s + "\nbogus: 1\n" },
		"schema":         func(s string) string { return strings.Replace(s, "watchful-profile/v1", "v0", 1) },
		"seam at limit":  func(s string) string { return strings.Replace(s, "seam: 0.0", "seam: 1.0", 1) },
		"home off range": func(s string) string { return strings.Replace(s, "tilt: 0.904}", "tilt: 1.5}", 1) },
		"zero slew":      func(s string) string { return strings.Replace(s, "slew_deg_per_s: 118", "slew_deg_per_s: 0", 1) },
		"speed too low":  func(s string) string { return strings.Replace(s, "speed: 1.0 ", "speed: 0.1 ", 1) },
	} {
		if _, err := ParseProfile([]byte(mutate(string(good)))); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := LoadProfile("no-such-camera"); err == nil {
		t.Error("unknown profile name should fail")
	}
	if _, err := LoadProfile("../etc"); err == nil {
		t.Error("a name with dots should fail")
	}
}

// Measured on the Amcrest 2026-12-31 (seconds per move, pan only).
var measured = []struct{ from, to, secs float64 }{
	{-0.60, -0.30, 0.73},
	{-0.60, +0.05, 2.30},
	{-0.30, +0.10, 2.70},
	{-0.10, +0.20, 2.83},
	{-0.90, +0.90, 0.56},
	{+0.30, +0.70, 0.88},
	{-0.05, +0.05, 3.11},
}

func TestSlewTimeMatchesMeasuredMoves(t *testing.T) {
	p := amcrest(t)
	for _, m := range measured {
		got := p.SlewTime(Pose{m.from, 0.9}, Pose{m.to, 0.9}).Seconds()
		if math.Abs(got-m.secs) > 0.15 {
			t.Errorf("%+.2f -> %+.2f: predicted %.2fs, measured %.2fs", m.from, m.to, got, m.secs)
		}
	}
}

func TestPanTravelAndDetour(t *testing.T) {
	p := amcrest(t)
	cases := []struct {
		from, to, travel float64
		detour           bool
	}{
		{-0.9, 0.9, 0.2, false}, // through +/-1: neighbours
		{-0.6, -0.3, 0.3, false},
		{0.3, 0.7, 0.4, false},
		{-0.05, 0.05, 1.9, true}, // across the seam at 0: the long way
		{-0.6, 0.05, 1.35, true},
		{0.0, 0.5, 0.5, false},
	}
	for _, c := range cases {
		if got := p.PanTravel(c.from, c.to); math.Abs(got-c.travel) > 1e-9 {
			t.Errorf("travel %v -> %v = %v, want %v", c.from, c.to, got, c.travel)
		}
		if got := p.Detour(Pose{Pan: c.from}, Pose{Pan: c.to}); got != c.detour {
			t.Errorf("detour %v -> %v = %v, want %v", c.from, c.to, got, c.detour)
		}
	}
}

func TestSlewTime(t *testing.T) {
	p := amcrest(t)
	near := func(d time.Duration, s float64) bool { return math.Abs(d.Seconds()-s) < 0.01 }
	if d := p.SlewTime(Pose{0.2, 0.4}, Pose{0.2, 0.9}); !near(d, 0.33+0.5*0.445) {
		t.Errorf("tilt move = %v", d)
	}
	if d := p.SlewTime(Pose{0.2, 0.9}, Pose{0.2, 0.9}); d != 0 {
		t.Errorf("no move = %v", d)
	}
}

func TestAngleRoundTrip(t *testing.T) {
	p := amcrest(t)
	for _, q := range []Pose{{0, 0.9}, {0.5, 0.5}, {-0.9, 1.0}, {0.99, 0.1}} {
		a := p.ToAngle(q)
		back, clamped := p.FromAngle(a)
		if clamped || math.Abs(back.Pan-q.Pan) > 1e-9 || math.Abs(back.Tilt-q.Tilt) > 1e-9 {
			t.Errorf("%v -> %v -> %v (clamped %v)", q, a, back, clamped)
		}
	}
	if a := p.ToAngle(Pose{0, 0.9}); a.Tilt != 0 {
		t.Errorf("level tilt maps to %v", a.Tilt)
	}
	if a := p.ToAngle(Pose{0, 0.4}); a.Tilt <= 0 {
		t.Errorf("tilt below level unit should look up, got %v", a.Tilt)
	}
}

func TestFromAngleClampsAndWraps(t *testing.T) {
	p := amcrest(t)
	// 179 deg is just past +1 unit (178 deg); the nearest end is +1.
	q, clamped := p.FromAngle(geom.Angle{Pan: 179, Tilt: 0})
	if !clamped || q.Pan != 1 {
		t.Errorf("179 deg -> %v clamped=%v", q, clamped)
	}
	// Straight down is beyond tilt max.
	if _, clamped := p.FromAngle(geom.Angle{Tilt: -80}); !clamped {
		t.Error("tilt -80 should clamp")
	}
}
