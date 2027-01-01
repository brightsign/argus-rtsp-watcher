package calib

import (
	"context"
	"io"
	"math"
	"testing"
	"time"

	"watchful/internal/clock"
	"watchful/internal/geom"
	"watchful/internal/ptz"
)

// A camera whose real lens has barrel distortion; the profile starts with
// the linear guess. Calibration must recover the real lens.
func TestCalibrateRecoversLens(t *testing.T) {
	prof, _ := ptz.LoadProfile("amcrest-ip4m-1041b")
	real := geom.Lens{HFOV: 90, VFOV: 50, X: []float64{40, 5}, Y: []float64{23, 2}}
	clk := clock.NewFake(time.Unix(0, 0))
	cam := ptz.NewFake(prof, clk)
	actor := ptz.NewActor(cam, prof, clk)
	defer actor.Close()

	start := ptz.Pose{Pan: 0.4, Tilt: 0.9}
	person := prof.ToAngle(start).Add(geom.Angle{Pan: 4, Tilt: 2}) // stands near the centre
	observe := func(ctx context.Context) (float64, float64, error) {
		u, v, ok := real.ToImage(prof.ToAngle(cam.Pose()), person)
		if !ok || math.Abs(u) > 1 || math.Abs(v) > 1 {
			return 0, 0, ErrNoPerson
		}
		return u, v, nil
	}
	if _, err := actor.MoveTo(context.Background(), start); err != nil {
		t.Fatal(err)
	}
	lens, err := Run(context.Background(), actor, observe, prof, start, clk, 500*time.Millisecond, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	// The fit is per axis around a level camera, so allow a little slack.
	for _, u := range []float64{-0.9, -0.5, 0, 0.5, 0.9} {
		ax, ay := lens.Offset(u, u)
		rx, ry := real.Offset(u, u)
		if math.Abs(ax-rx) > 0.5 || math.Abs(ay-ry) > 0.5 {
			t.Fatalf("at %.1f: fitted (%.2f,%.2f) real (%.2f,%.2f)", u, ax, ay, rx, ry)
		}
	}
	if cam.Pose() != start {
		t.Fatal("camera not returned to start")
	}
}

func TestCalibrateFailsWithoutPerson(t *testing.T) {
	prof, _ := ptz.LoadProfile("amcrest-ip4m-1041b")
	clk := clock.NewFake(time.Unix(0, 0))
	actor := ptz.NewActor(ptz.NewFake(prof, clk), prof, clk)
	defer actor.Close()
	none := func(context.Context) (float64, float64, error) { return 0, 0, ErrNoPerson }
	if _, err := Run(context.Background(), actor, none, prof, ptz.Pose{Pan: 0.4, Tilt: 0.9}, clk, 0, io.Discard); err == nil {
		t.Fatal("expected failure with nobody in view")
	}
}
