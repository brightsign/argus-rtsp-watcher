// Package world turns argus boxes into people located in the camera's world
// frame (pan/tilt angles), so a person standing still keeps the same position
// while the camera moves. It owns Watchful's own identity for each person.
package world

import (
	"math"
	"sort"
	"time"

	"watchful/internal/geom"
	"watchful/internal/ingest"
)

// Candidate is one person Watchful knows about.
type Candidate struct {
	Key       uint64     // Watchful's identity; survives argus ID changes
	ArgusID   int        // current argus track id (0 = not linked)
	ArgusIDs  []int      // every argus id linked to this person, newest last
	At        geom.Angle // aim point (face if known, else upper body), world degrees
	Size      geom.Angle // angular width (Pan) and height (Tilt) of the person box
	Vel       geom.Angle // degrees per second
	Image     [2]float64 // aim point in the last frame, normalised 0..1 (x right, y down)
	HFrac     float64    // box height / frame height
	Gaze      bool
	GazeTime  time.Duration
	Dwell     time.Duration
	InZone    bool
	HasZone   bool // the stream reports in_zone
	Score     float64
	Enter     bool
	Exit      bool
	SpeedNorm float64
	FirstSeen time.Time
	LastSeen  time.Time
	StillFrom time.Time // when they last became stationary (zero = moving)
	Seen      bool      // present in the most recent accepted message
}

// Speed is the candidate's angular speed in degrees per second.
func (c *Candidate) Speed() float64 { return math.Hypot(c.Vel.Pan, c.Vel.Tilt) }

// Predict returns where the aim point will be after d, assuming constant
// velocity (d is capped at 2 s).
func (c *Candidate) Predict(d time.Duration) geom.Angle {
	s := math.Min(d.Seconds(), 2)
	return c.At.Add(c.Vel.Scale(s))
}

// Config tunes the world model.
type Config struct {
	ForgetAfter  time.Duration // drop a person not seen for this long
	RematchDeg   float64       // max angular distance to re-match a person
	StillDegPerS float64       // below this speed a person is stationary
	VelAlpha     float64       // EMA weight of a new velocity sample
}

// DefaultConfig is used when a field is zero.
var DefaultConfig = Config{ForgetAfter: 10 * time.Second, RematchDeg: 8, StillDegPerS: 2, VelAlpha: 0.5}

// World holds every candidate for one camera.
type World struct {
	cfg     Config
	lens    geom.Lens
	next    uint64
	cands   map[uint64]*Candidate
	byArgus map[int]uint64
	frameW  int
	frameH  int
}

// New creates an empty world for a camera with the given lens.
func New(lens geom.Lens, cfg Config) *World {
	d := DefaultConfig
	if cfg.ForgetAfter > 0 {
		d.ForgetAfter = cfg.ForgetAfter
	}
	if cfg.RematchDeg > 0 {
		d.RematchDeg = cfg.RematchDeg
	}
	if cfg.StillDegPerS > 0 {
		d.StillDegPerS = cfg.StillDegPerS
	}
	if cfg.VelAlpha > 0 {
		d.VelAlpha = cfg.VelAlpha
	}
	return &World{cfg: d, lens: lens, next: 1, cands: map[uint64]*Candidate{}, byArgus: map[int]uint64{}}
}

// Lens returns the lens model the world uses.
func (w *World) Lens() geom.Lens { return w.lens }

// FrameSize returns the most recent frame dimensions.
func (w *World) FrameSize() (int, int) { return w.frameW, w.frameH }

// AimPoint returns a track's aim point in pixels: the centre of the face when
// argus matched one, else a point 20% down from the top of the person box.
func AimPoint(t ingest.Track) (x, y float64) {
	if f, ok := t.Face(); ok {
		return (f[0] + f[2]) / 2, (f[1] + f[3]) / 2
	}
	b := t.BBox
	return (b[0] + b[2]) / 2, b[1] + 0.2*(b[3]-b[1])
}

// ToUV converts pixels to normalised lens coordinates in [-1, 1].
func ToUV(x, y float64, w, h int) (u, v float64) {
	return 2*x/float64(w) - 1, 2*y/float64(h) - 1
}

// FromUV converts normalised lens coordinates back to pixels.
func FromUV(u, v float64, w, h int) (x, y float64) {
	return (u + 1) * float64(w) / 2, (v + 1) * float64(h) / 2
}

type obsTrack struct {
	t    ingest.Track
	at   geom.Angle
	size geom.Angle
	img  [2]float64
	hf   float64
}

// Update folds one accepted analytics message, captured at pose (world
// degrees), into the model.
func (w *World) Update(a *ingest.Analytics, pose geom.Angle) {
	now := a.DetTime()
	w.frameW, w.frameH = a.FrameW, a.FrameH
	obs := make([]obsTrack, 0, len(a.Tracks))
	present := map[int]bool{}
	for _, t := range a.Tracks {
		ax, ay := AimPoint(t)
		u, v := ToUV(ax, ay, a.FrameW, a.FrameH)
		u0, v0 := ToUV(t.BBox[0], t.BBox[1], a.FrameW, a.FrameH)
		u1, v1 := ToUV(t.BBox[2], t.BBox[3], a.FrameW, a.FrameH)
		tl := w.lens.ToWorld(pose, u0, v0)
		br := w.lens.ToWorld(pose, u1, v1)
		obs = append(obs, obsTrack{
			t:    t,
			at:   w.lens.ToWorld(pose, u, v),
			size: geom.Angle{Pan: math.Abs(geom.WrapDeg(br.Pan - tl.Pan)), Tilt: math.Abs(tl.Tilt - br.Tilt)},
			img:  [2]float64{ax / float64(a.FrameW), ay / float64(a.FrameH)},
			hf:   (t.BBox[3] - t.BBox[1]) / float64(a.FrameH),
		})
		present[t.ID] = true
	}
	for _, c := range w.cands {
		c.Seen = false
	}

	// 1. Tracks whose argus id is already linked.
	var unlinked []int
	for i, o := range obs {
		if key, ok := w.byArgus[o.t.ID]; ok {
			if c := w.cands[key]; c != nil {
				w.apply(c, o, now)
				continue
			}
		}
		unlinked = append(unlinked, i)
	}

	// 2. Re-match the rest by predicted angle and size against people who
	// were not seen this frame and whose argus id has vanished.
	type pair struct {
		oi  int
		key uint64
		d   float64
	}
	var pairs []pair
	for _, oi := range unlinked {
		o := obs[oi]
		for key, c := range w.cands {
			if c.Seen || (c.ArgusID != 0 && present[c.ArgusID]) {
				continue
			}
			if r := sizeRatio(c.Size.Tilt, o.size.Tilt); r > 1.6 {
				continue
			}
			d := geom.Dist(c.Predict(now.Sub(c.LastSeen)), o.at)
			gate := math.Max(w.cfg.RematchDeg, 0.5*c.Size.Tilt)
			if d <= gate {
				pairs = append(pairs, pair{oi, key, d})
			}
		}
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].d < pairs[j].d })
	usedObs := map[int]bool{}
	for _, p := range pairs {
		c := w.cands[p.key]
		if usedObs[p.oi] || c.Seen {
			continue
		}
		usedObs[p.oi] = true
		w.apply(c, obs[p.oi], now)
	}

	// 3. Everyone left is new.
	for _, oi := range unlinked {
		if usedObs[oi] {
			continue
		}
		c := &Candidate{Key: w.next, FirstSeen: now, LastSeen: now, At: obs[oi].at}
		w.next++
		w.cands[c.Key] = c
		w.apply(c, obs[oi], now)
	}

	// 4. Forget people gone for too long.
	for key, c := range w.cands {
		if now.Sub(c.LastSeen) > w.cfg.ForgetAfter {
			w.forget(key)
		}
	}
}

func sizeRatio(a, b float64) float64 {
	if a <= 0 || b <= 0 {
		return 1
	}
	return math.Max(a, b) / math.Min(a, b)
}

func (w *World) apply(c *Candidate, o obsTrack, now time.Time) {
	if dt := now.Sub(c.LastSeen).Seconds(); dt > 0.03 && dt < 2 && c.ArgusID != 0 {
		d := o.at.Sub(c.At)
		v := geom.Angle{Pan: d.Pan / dt, Tilt: d.Tilt / dt}
		k := w.cfg.VelAlpha
		c.Vel = geom.Angle{Pan: k*v.Pan + (1-k)*c.Vel.Pan, Tilt: k*v.Tilt + (1-k)*c.Vel.Tilt}
	} else if dt >= 2 {
		c.Vel = geom.Angle{}
	}
	if c.ArgusID != o.t.ID {
		if c.ArgusID != 0 && w.byArgus[c.ArgusID] == c.Key {
			delete(w.byArgus, c.ArgusID)
		}
		if old, ok := w.byArgus[o.t.ID]; ok && old != c.Key {
			if oc := w.cands[old]; oc != nil {
				oc.ArgusID = 0
			}
		}
		c.ArgusID = o.t.ID
		c.ArgusIDs = append(c.ArgusIDs, o.t.ID)
		if len(c.ArgusIDs) > 8 {
			c.ArgusIDs = c.ArgusIDs[len(c.ArgusIDs)-8:]
		}
		w.byArgus[o.t.ID] = c.Key
	}
	c.At = o.at
	c.Size = o.size
	c.Image = o.img
	c.HFrac = o.hf
	c.Gaze = o.t.Gazing()
	if o.t.Gaze != nil {
		c.GazeTime = time.Duration(o.t.Gaze.Time * float64(time.Second))
	}
	c.Dwell = time.Duration(o.t.Dwell * float64(time.Second))
	c.HasZone = o.t.InZone != nil
	c.InZone = o.t.InZone != nil && *o.t.InZone
	c.Score = o.t.Score
	c.Enter = o.t.Enter
	c.Exit = o.t.Exit
	c.SpeedNorm = o.t.SpeedNorm
	c.LastSeen = now
	c.Seen = true
	if c.Speed() < w.cfg.StillDegPerS {
		if c.StillFrom.IsZero() {
			c.StillFrom = now
		}
	} else {
		c.StillFrom = time.Time{}
	}
}

func (w *World) forget(key uint64) {
	if c := w.cands[key]; c != nil && c.ArgusID != 0 && w.byArgus[c.ArgusID] == key {
		delete(w.byArgus, c.ArgusID)
	}
	delete(w.cands, key)
}

// AfterMove tells the model a move finished. When the engine applied the
// move, argus ids carry over. When it did not, ids may have been reset or
// reassigned, so every link is dropped and people are re-matched by angle.
func (w *World) AfterMove(applied bool) {
	if applied {
		return
	}
	for _, c := range w.cands {
		c.ArgusID = 0
	}
	w.byArgus = map[int]uint64{}
}

// Get returns a candidate by key.
func (w *World) Get(key uint64) *Candidate { return w.cands[key] }

// ByArgus returns the candidate currently linked to an argus track id.
func (w *World) ByArgus(id int) *Candidate {
	if key, ok := w.byArgus[id]; ok {
		return w.cands[key]
	}
	return nil
}

// Candidates returns every known person, ordered by key.
func (w *World) Candidates() []*Candidate {
	out := make([]*Candidate, 0, len(w.cands))
	for _, c := range w.cands {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Visible returns the people present in the most recent accepted message.
func (w *World) Visible() []*Candidate {
	var out []*Candidate
	for _, c := range w.Candidates() {
		if c.Seen {
			out = append(out, c)
		}
	}
	return out
}

// ShiftFor returns the image displacement (pixels) a move from one pose to
// another causes, averaged over the given image points (normalised 0..1;
// the frame centre when none are given). Points that leave the frame's
// neighbourhood are ignored.
func ShiftFor(lens geom.Lens, from, to geom.Angle, points [][2]float64, w, h int) (dx, dy float64) {
	if len(points) == 0 {
		points = [][2]float64{{0.5, 0.5}}
	}
	n := 0
	for _, p := range points {
		u, v := 2*p[0]-1, 2*p[1]-1
		world := lens.ToWorld(from, u, v)
		u2, v2, ok := lens.ToImage(to, world)
		if !ok || math.Abs(u2) > 3 || math.Abs(v2) > 3 {
			continue
		}
		dx += (u2 - u) * float64(w) / 2
		dy += (v2 - v) * float64(h) / 2
		n++
	}
	if n == 0 {
		// Everything left view: fall back to the centre's displacement in
		// the linear approximation.
		d := to.Sub(from)
		hfov := lens.HFOV
		vfov := lens.VFOV
		return -d.Pan / hfov * float64(w), d.Tilt / vfov * float64(h)
	}
	return dx / float64(n), dy / float64(n)
}
