// Package frame keeps the watched person framed: deadband, lead by velocity
// and latency, clamp to the camera, and avoid needless trips the long way round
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
	// LeadBias places a walking person this fraction of the deadband behind
	// the target spot, so they cross the whole comfort box before the next
	// move is needed. 0 aims them at the spot itself.
	LeadBias float64
	// MovingDegPerS: below this angular speed a person counts as still.
	MovingDegPerS float64
}

// New returns a framer with the default lead bias.
func New(pol policy.Frame, prof *ptz.Profile) *Framer {
	return &Framer{Pol: pol, Prof: prof, Lens: prof.Lens, LeadBias: 0.6, MovingDegPerS: 2}
}

// InDeadband reports whether an image point (0..1) sits inside the comfort box.
func (f *Framer) InDeadband(img [2]float64) bool {
	return math.Abs(img[0]-f.Pol.Target[0]) <= f.Pol.Deadband[0] &&
		math.Abs(img[1]-f.Pol.Target[1]) <= f.Pol.Deadband[1]
}

// Image returns where world direction a appears (0..1) from camera pose q.
func (f *Framer) Image(q ptz.Pose, a geom.Angle) ([2]float64, bool) {
	u, v, ok := f.Lens.ToImage(f.Prof.ToAngle(q), a)
	return [2]float64{(u + 1) / 2, (v + 1) / 2}, ok
}

// plan computes the pose that puts c at the (biased) target spot when a move
// starting now ends, and that move's duration.
func (f *Framer) plan(c *world.Candidate, cur ptz.Pose, lead time.Duration) (ptz.Pose, bool, time.Duration) {
	tx, ty := f.Pol.Target[0], f.Pol.Target[1]
	if c.Speed() >= f.MovingDegPerS && f.LeadBias > 0 {
		// Direction of travel in the image, from a short step along the velocity.
		a, okA := f.Image(cur, c.At)
		b, okB := f.Image(cur, c.At.Add(c.Vel.Scale(0.1)))
		if okA && okB {
			dx, dy := b[0]-a[0], b[1]-a[1]
			if n := math.Hypot(dx, dy); n > 1e-9 {
				tx -= f.LeadBias * f.Pol.Deadband[0] * dx / n
				ty -= f.LeadBias * f.Pol.Deadband[1] * dy / n
			}
		}
	}
	var to ptz.Pose
	var clamped bool
	var expect time.Duration
	for i := 0; i < 3; i++ {
		aim := c.Predict(lead + expect)
		to, clamped = f.Prof.FromAngle(f.Lens.AimFor(aim, 2*tx-1, 2*ty-1))
		expect = f.Prof.SlewTime(cur, to)
	}
	return to, clamped, expect
}

// Decide plans a move to frame c. cur is the camera's pose now; the
// controller only feeds the world model frames captured at rest, so c's
// angles are consistent with it.
func (f *Framer) Decide(now time.Time, c *world.Candidate, cur ptz.Pose) Plan {
	age := now.Sub(c.LastSeen)
	if age < 0 {
		age = 0
	}
	lead := age + f.Pol.Latency.D()
	imgNow, okNow := f.Image(cur, c.Predict(age))
	to, clamped, expect := f.plan(c, cur, lead)

	inBand := okNow && f.InDeadband(imgNow)
	if inBand && c.Speed() >= f.MovingDegPerS {
		// Move early if they will have left the box by the time a move
		// started now could react.
		if imgLater, ok := f.Image(cur, c.Predict(lead+expect)); ok && f.InDeadband(imgLater) {
			return Plan{Reason: "target inside the deadband"}
		}
	} else if inBand {
		return Plan{Reason: "target inside the deadband"}
	}

	if math.Abs(to.Pan-cur.Pan) < 0.004 && math.Abs(to.Tilt-cur.Tilt) < 0.004 {
		if clamped {
			return Plan{Reason: "target is beyond the camera's limits"}
		}
		return Plan{Reason: "already aimed"}
	}
	if f.Prof.Detour(cur, to) && okNow && !f.nearEdge(imgNow) {
		return Plan{Reason: fmt.Sprintf("move would go the long way round the pan seam (%.1fs); target still in view", expect.Seconds())}
	}
	why := "target leaving the deadband"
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
	if img, ok := f.Image(cur, c.At); ok && f.InDeadband(img) {
		return 0
	}
	to, _ := f.Prof.FromAngle(f.Lens.AimFor(c.At, 2*f.Pol.Target[0]-1, 2*f.Pol.Target[1]-1))
	return f.Prof.SlewTime(cur, to)
}
