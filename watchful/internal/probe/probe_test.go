package probe

import (
	"bytes"
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"watchful/internal/clock"
	"watchful/internal/ptz"
)

func TestFitLine(t *testing.T) {
	a, b, err := FitLine([]Sample{{0.1, 0.4}, {0.2, 0.5}, {0.4, 0.7}})
	if err != nil || math.Abs(a-0.3) > 1e-9 || math.Abs(b-1) > 1e-9 {
		t.Fatalf("a=%v b=%v err=%v", a, b, err)
	}
	if _, _, err := FitLine([]Sample{{0.1, 1}, {0.1, 2}}); err == nil {
		t.Fatal("same-length samples must fail")
	}
}

// The fake camera moves with the profile's own timings, so a probe of it
// must recover the profile.
func TestProbeRecoversProfile(t *testing.T) {
	prof, _ := ptz.LoadProfile("amcrest-ip4m-1041b")
	clk := clock.NewFake(time.Unix(0, 0))
	cam := ptz.NewFake(prof, clk)
	var log bytes.Buffer
	r, err := Run(context.Background(), cam, prof, clk, &log)
	if err != nil {
		t.Fatal(err)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.01*math.Max(1, math.Abs(b)) }
	if !near(r.PanSlewDegPerS, prof.Pan.SlewDegPerS) || !near(r.PanOverheadS, prof.Pan.OverheadS) {
		t.Fatalf("pan fit %.3f deg/s + %.3f s", r.PanSlewDegPerS, r.PanOverheadS)
	}
	if !near(r.TiltSPerUnit, prof.Tilt.SPerUnit) || !near(r.TiltOverheadS, prof.Tilt.OverheadS) {
		t.Fatalf("tilt fit %.3f s/unit + %.3f s", r.TiltSPerUnit, r.TiltOverheadS)
	}
	if !r.SeamTested || !near(r.SeamHopS, r.SeamHopPredictedS) || r.SeamHopS < 2.5 {
		t.Fatalf("seam hop %.3fs, predicted %.3fs", r.SeamHopS, r.SeamHopPredictedS)
	}
	if cam.Pose() != prof.Home {
		t.Fatalf("camera not returned to its start: %+v", cam.Pose())
	}
	for _, m := range cam.Moves() {
		if m.Pan < prof.Pan.Min || m.Pan > prof.Pan.Max || m.Tilt < prof.Tilt.Min || m.Tilt > prof.Tilt.Max {
			t.Fatalf("probe asked for an out-of-range pose %+v", m)
		}
	}
	var rep bytes.Buffer
	Report(&rep, r, prof)
	if !strings.Contains(rep.String(), "pan.slew_deg_per_s") || strings.Contains(rep.String(), "differs") {
		t.Fatalf("report:\n%s", rep.String())
	}
}
