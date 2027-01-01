package frame

import (
	"math"
	"strings"
	"testing"
	"time"

	"watchful/internal/geom"
	"watchful/internal/policy"
	"watchful/internal/ptz"
	"watchful/internal/world"
)

func framer(t *testing.T) *Framer {
	t.Helper()
	prof, err := ptz.LoadProfile("amcrest-ip4m-1041b")
	if err != nil {
		t.Fatal(err)
	}
	return New(policy.Default().Frame, prof)
}

var t0 = time.Unix(80_000, 0)

// seen places a candidate at world angle at as seen from pose cur.
func seen(f *Framer, at geom.Angle, cur ptz.Pose, vel geom.Angle) *world.Candidate {
	u, v, _ := f.Lens.ToImage(f.Prof.ToAngle(cur), at)
	return &world.Candidate{Key: 1, At: at, Vel: vel, Image: [2]float64{(u + 1) / 2, (v + 1) / 2}, LastSeen: t0, Seen: true}
}

func TestNoMoveInsideDeadband(t *testing.T) {
	f := framer(t)
	cur := ptz.Pose{Pan: 0.3, Tilt: 0.9}
	// A point slightly right of the target spot.
	pose := f.Prof.ToAngle(cur)
	at := f.Lens.ToWorld(pose, 2*(0.5+0.08)-1, 2*0.33-1)
	if p := f.Decide(t0, seen(f, at, cur, geom.Angle{}), cur); p.Move || !strings.Contains(p.Reason, "deadband") {
		t.Fatalf("%+v", p)
	}
}

func TestOneMoveRecentresStillTarget(t *testing.T) {
	f := framer(t)
	f.Pol.Latency = 0
	cur := ptz.Pose{Pan: 0.3, Tilt: 0.9}
	at := f.Lens.ToWorld(f.Prof.ToAngle(cur), 0.8, -0.8) // far right, high
	p := f.Decide(t0, seen(f, at, cur, geom.Angle{}), cur)
	if !p.Move {
		t.Fatalf("%+v", p)
	}
	u, v, ok := f.Lens.ToImage(f.Prof.ToAngle(p.To), at)
	x, y := (u+1)/2, (v+1)/2
	if !ok || math.Abs(x-0.5) > 0.01 || math.Abs(y-0.33) > 0.01 {
		t.Fatalf("after the move the target sits at %.3f,%.3f", x, y)
	}
	if p.Expect <= 0 {
		t.Fatal("no expected move time")
	}
}

func TestLeadsMovingTarget(t *testing.T) {
	f := framer(t)
	f.LeadBias = 0
	cur := ptz.Pose{Pan: 0.3, Tilt: 0.9}
	pose := f.Prof.ToAngle(cur)
	at := f.Lens.ToWorld(pose, 0.6, -1.0/3)
	vel := geom.Angle{Pan: 20} // walking right at 20 deg/s
	p := f.Decide(t0, seen(f, at, cur, vel), cur)
	if !p.Move {
		t.Fatalf("%+v", p)
	}
	// Where the person will be when the move ends must land near the target spot.
	arrive := at.Add(vel.Scale((f.Pol.Latency.D() + p.Expect).Seconds()))
	u, _, _ := f.Lens.ToImage(f.Prof.ToAngle(p.To), arrive)
	if x := (u + 1) / 2; math.Abs(x-0.5) > 0.03 {
		t.Fatalf("lead wrong: person arrives at x=%.3f", x)
	}
	// Without lead the camera would aim behind them.
	noLead := f.Lens.AimFor(at, 0, -1.0/3)
	if got := f.Prof.ToAngle(p.To).Pan; got <= noLead.Pan {
		t.Fatalf("did not lead: pan %.2f vs unled %.2f", got, noLead.Pan)
	}
}

func TestClampAtLimits(t *testing.T) {
	f := framer(t)
	f.Pol.Latency = 0
	cur := ptz.Pose{Pan: 0.3, Tilt: 1.0} // already at the lowest tilt
	// Someone far below the frame centre: tilt cannot go further down.
	at := f.Lens.ToWorld(f.Prof.ToAngle(cur), 0, 0.95)
	p := f.Decide(t0, seen(f, at, cur, geom.Angle{}), cur)
	if p.Move {
		t.Fatalf("moved past the tilt limit: %+v", p)
	}
	if !strings.Contains(p.Reason, "limits") {
		t.Fatalf("reason = %q", p.Reason)
	}
}

func TestSeamNotCrossedWhileInView(t *testing.T) {
	f := framer(t)
	f.Pol.Latency = 0
	cur := ptz.Pose{Pan: -0.04, Tilt: 0.9} // just short of the seam at 0
	// Person a little to the right: centring them means crossing the seam,
	// which goes the long way round (~3 s).
	at := f.Lens.ToWorld(f.Prof.ToAngle(cur), 0.4, -1.0/3)
	p := f.Decide(t0, seen(f, at, cur, geom.Angle{}), cur)
	if p.Move || !strings.Contains(p.Reason, "long way") {
		t.Fatalf("%+v", p)
	}
	// About to leave the frame: worth the trip.
	at = f.Lens.ToWorld(f.Prof.ToAngle(cur), 0.85, -1.0/3)
	if p := f.Decide(t0, seen(f, at, cur, geom.Angle{}), cur); !p.Move {
		t.Fatalf("target at the edge not followed: %+v", p)
	}
}

func TestFollowsAcrossTheWrap(t *testing.T) {
	f := framer(t)
	f.Pol.Latency = 0
	cur := ptz.Pose{Pan: 0.97, Tilt: 0.9} // near +1, which neighbours -1
	at := f.Lens.ToWorld(f.Prof.ToAngle(cur), 0.7, -1.0/3)
	p := f.Decide(t0, seen(f, at, cur, geom.Angle{}), cur)
	if !p.Move || p.To.Pan > -0.8 || p.Expect > time.Second {
		t.Fatalf("should hop through +/-1 cheaply: %+v", p)
	}
}

func TestCost(t *testing.T) {
	f := framer(t)
	cur := ptz.Pose{Pan: 0.3, Tilt: 0.9}
	centred := seen(f, f.Lens.ToWorld(f.Prof.ToAngle(cur), 0, -1.0/3), cur, geom.Angle{})
	if c := f.Cost(centred, cur); c != 0 {
		t.Fatalf("centred cost = %v", c)
	}
	far := seen(f, geom.Angle{Pan: -30, Tilt: 0}, cur, geom.Angle{})
	if c := f.Cost(far, cur); c < 2*time.Second {
		t.Fatalf("cost across the seam = %v", c)
	}
}

func TestLeadBiasParksWalkerBehindSpot(t *testing.T) {
	f := framer(t)
	cur := ptz.Pose{Pan: 0.3, Tilt: 0.9}
	at := f.Lens.ToWorld(f.Prof.ToAngle(cur), 0.6, -1.0/3)
	vel := geom.Angle{Pan: 20}
	p := f.Decide(t0, seen(f, at, cur, vel), cur)
	arrive := at.Add(vel.Scale((f.Pol.Latency.D() + p.Expect).Seconds()))
	img, _ := f.Image(p.To, arrive)
	want := 0.5 - f.LeadBias*f.Pol.Deadband[0]
	if !p.Move || math.Abs(img[0]-want) > 0.03 {
		t.Fatalf("walker arrives at x=%.3f, want %.3f (%+v)", img[0], want, p)
	}
}

func TestMovesEarlyForWalkerAboutToLeave(t *testing.T) {
	f := framer(t)
	cur := ptz.Pose{Pan: 0.3, Tilt: 0.9}
	// Inside the box but near its right edge, walking right fast.
	at := f.Lens.ToWorld(f.Prof.ToAngle(cur), 2*(0.5+0.10)-1, 2*0.33-1)
	if p := f.Decide(t0, seen(f, at, cur, geom.Angle{Pan: 25}), cur); !p.Move {
		t.Fatalf("waited for the walker to leave the box: %+v", p)
	}
	if p := f.Decide(t0, seen(f, at, cur, geom.Angle{}), cur); p.Move {
		t.Fatalf("moved for a still person inside the box: %+v", p)
	}
}
