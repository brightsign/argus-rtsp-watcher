// Package frame keeps the watched person framed: deadband, lead by velocity
// and latency, clamp to the camera, and avoid needless dead-zone crossings
// (DESIGN-watchful 8).
package frame

import (
	"fmt"
	"math"
	"time"

	"watchful/internal/geom"
	"watchful/internal/policy"
	"watchful/internal/ptz"
	"watchful/internal/world"
)

// Plan is the framer's decision.
type Plan struct {
	Move   bool
	To     ptz.Pose
	Expect time.Duration // predicted slew time
	Reason string
}

// Framer decides corrective moves for one camera.
type Framer struct {
	Pol  policy.Frame
	Prof *ptz.Profile
	Lens geom.Lens
}

// InDeadband reports whether an image point (0..1) sits inside the comfort box.
func (f *Framer) InDeadband(img [2]float64) bool {
	return math.Abs(img[0]-f.Pol.Target[0]) <= f.Pol.Deadband[0] &&
		math.Abs(img[1]-f.Pol.Target[1]) <= f.Pol.Deadband[1]
}

// Decide plans a move to frame c. cur is the camera's pose now (and when c
// was last seen; the controller only uses frames captured at rest).
func (f *Framer) Decide(now time.Time, c *world.Candidate, cur ptz.Pose) Plan {
	if f.InDeadband(c.Image) {
		return Plan{Reason: "target inside the deadband"}
	}
	tu, tv := 2*f.Pol.Target[0]-1, 2*f.Pol.Target[1]-1
	age := now.Sub(c.LastSeen)
	if age < 0 {
		age = 0
	}
	// Lead: where will the person be when the move ends? The move time
	// depends on the destination, so refine once.
	lead := age + f.Pol.Latency.D()
	var to ptz.Pose
	var clamped bool
	var expect time.Duration
	for i := 0; i < 2; i++ {
		aim := c.Predict(lead + expect)
		to, clamped = f.Prof.FromAngle(f.Lens.AimFor(aim, tu, tv))
		expect = f.Prof.SlewTime(cur, to)
	}
	if math.Abs(to.Pan-cur.Pan) < 0.004 && math.Abs(to.Tilt-cur.Tilt) < 0.004 {
		if clamped {
			return Plan{Reason: "target is beyond the camera's limits"}
		}
		return Plan{Reason: "already aimed"}
	}
	if f.Prof.CrossesDeadZone(cur, to) && !f.nearEdge(c.Image) {
		return Plan{Reason: fmt.Sprintf("move would cross the pan dead zone (%.1fs); target still in view", expect.Seconds())}
	}
	why := "target left the deadband"
	if clamped {
		why += " (clamped to the camera's limits)"
	}
	return Plan{Move: true, To: to, Expect: expect, Reason: why}
}

func (f *Framer) nearEdge(img [2]float64) bool {
	m := f.Pol.EdgeMargin
	return img[0] < m || img[0] > 1-m || img[1] < m || img[1] > 1-m
}

// Cost returns how long it would take to frame c from cur: used by the
// selector's "central" feature.
func (f *Framer) Cost(c *world.Candidate, cur ptz.Pose) time.Duration {
	if f.InDeadband(c.Image) {
		return 0
	}
	to, _ := f.Prof.FromAngle(f.Lens.AimFor(c.At, 2*f.Pol.Target[0]-1, 2*f.Pol.Target[1]-1))
	return f.Prof.SlewTime(cur, to)
}
