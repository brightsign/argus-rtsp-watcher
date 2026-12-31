package geom

import (
	"math"
	"testing"
)

var amcrest = Lens{HFOV: 90, VFOV: 50}

func near(a, b, tol float64) bool { return math.Abs(a-b) <= tol }

func TestWrapDeg(t *testing.T) {
	for _, c := range [][2]float64{{0, 0}, {180, -180}, {-180, -180}, {190, -170}, {-190, 170}, {720 + 5, 5}} {
		if got := WrapDeg(c[0]); !near(got, c[1], 1e-9) {
			t.Errorf("WrapDeg(%v) = %v, want %v", c[0], got, c[1])
		}
	}
}

func TestCentreIsPose(t *testing.T) {
	for _, pose := range []Angle{{0, 0}, {30, -10}, {-170, 20}, {90, 60}} {
		got := amcrest.ToWorld(pose, 0, 0)
		if !near(got.Pan, pose.Pan, 1e-9) || !near(got.Tilt, pose.Tilt, 1e-9) {
			t.Errorf("centre of %v maps to %v", pose, got)
		}
	}
}

func TestLevelEdgesAreHalfFOV(t *testing.T) {
	// Level camera, linear lens: the right edge is HFOV/2 to the right.
	w := amcrest.ToWorld(Angle{}, 1, 0)
	if !near(w.Pan, 45, 1e-9) || !near(w.Tilt, 0, 1e-9) {
		t.Fatalf("right edge = %v", w)
	}
	w = amcrest.ToWorld(Angle{}, 0, 1) // bottom edge
	if !near(w.Tilt, -25, 1e-9) {
		t.Fatalf("bottom edge = %v", w)
	}
}

func TestRoundTripPixelAngle(t *testing.T) {
	l := Lens{HFOV: 90, VFOV: 50, X: []float64{40, 5}, Y: []float64{23, 2}}
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, pose := range []Angle{{0, 0}, {120, 15}, {-60, -20}, {179, 40}} {
		for _, uv := range [][2]float64{{0, 0}, {0.9, -0.9}, {-1, 1}, {0.3, 0.6}} {
			w := l.ToWorld(pose, uv[0], uv[1])
			u, v, ok := l.ToImage(pose, w)
			if !ok || !near(u, uv[0], 1e-6) || !near(v, uv[1], 1e-6) {
				t.Errorf("pose %v uv %v -> %v -> (%v,%v,%v)", pose, uv, w, u, v, ok)
			}
		}
	}
}

func TestBehindCameraNotVisible(t *testing.T) {
	if _, _, ok := amcrest.ToImage(Angle{}, Angle{Pan: 180}); ok {
		t.Fatal("a direction behind the camera must not be visible")
	}
}

func TestStationaryPointMovesOppositeToPan(t *testing.T) {
	w := Angle{Pan: 10, Tilt: 0}
	u0, _, _ := amcrest.ToImage(Angle{}, w)
	u1, _, _ := amcrest.ToImage(Angle{Pan: 10}, w)
	if !(u0 > 0 && near(u1, 0, 1e-9)) {
		t.Fatalf("u0=%v u1=%v", u0, u1)
	}
}

func TestAimFor(t *testing.T) {
	w := Angle{Pan: 37, Tilt: -12}
	for _, uv := range [][2]float64{{0, 0}, {0, -1.0 / 3}, {0.2, 0.1}} {
		pose := amcrest.AimFor(w, uv[0], uv[1])
		u, v, ok := amcrest.ToImage(pose, w)
		if !ok || !near(u, uv[0], 1e-6) || !near(v, uv[1], 1e-6) {
			t.Errorf("AimFor %v at %v gave pose %v, lands at (%v,%v)", w, uv, pose, u, v)
		}
	}
}

func TestDist(t *testing.T) {
	if d := Dist(Angle{170, 0}, Angle{-170, 0}); !near(d, 20, 1e-9) {
		t.Fatalf("across the seam = %v", d)
	}
}

func TestFitRecoversPolynomial(t *testing.T) {
	want := []float64{41.5, 4.2}
	var s []Sample
	for i := -10; i <= 10; i++ {
		u := float64(i) / 10
		s = append(s, Sample{u, poly(want, u)})
	}
	got, err := FitOdd(s, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !near(got[0], want[0], 1e-9) || !near(got[1], want[1], 1e-9) {
		t.Fatalf("fit = %v, want %v", got, want)
	}
	if _, err := FitOdd([]Sample{{0, 0}, {0, 0}}, 2); err == nil {
		t.Fatal("degenerate samples must fail")
	}
}

func TestValidateRejectsBadLens(t *testing.T) {
	for _, l := range []Lens{
		{HFOV: 0, VFOV: 50},
		{HFOV: 90, VFOV: 50, X: []float64{45, -40}}, // folds over
		{HFOV: 90, VFOV: 50, X: []float64{80}},      // 96 deg at the edge
		{HFOV: 90, VFOV: 50, X: []float64{1, 1, 1, 1}},
	} {
		if err := l.Validate(); err == nil {
			t.Errorf("lens %+v should be invalid", l)
		}
	}
}

func TestFitWithOffset(t *testing.T) {
	want := []float64{43, 3.5}
	theta := 27.0
	var s []OffsetSample
	for _, pose := range []float64{-10, 0, 8, 15, 22, 30, 38, 50, 60} {
		a := theta - pose // angle from the optical axis
		u := invPoly(want, a)
		if math.Abs(u) <= 1 {
			s = append(s, OffsetSample{Pose: pose, U: u})
		}
	}
	got, th, err := FitWithOffset(s)
	if err != nil {
		t.Fatal(err)
	}
	if !near(got[0], want[0], 1e-6) || !near(got[1], want[1], 1e-6) || !near(th, theta, 1e-6) {
		t.Fatalf("fit %v theta %v", got, th)
	}
	if _, _, err := FitWithOffset(s[:3]); err == nil {
		t.Fatal("too few samples accepted")
	}
}
