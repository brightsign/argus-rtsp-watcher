package world

import (
	"math"
	"testing"
	"time"

	"watchful/internal/geom"
	"watchful/internal/ingest"
)

var lens = geom.Lens{HFOV: 90, VFOV: 50}

const W, H = 1280, 720

// person renders a person whose aim point sits at world angle at, seen from
// pose, as an argus track with the given id. Box height is fixed at 300 px.
func person(id int, at, pose geom.Angle) (ingest.Track, bool) {
	u, v, ok := lens.ToImage(pose, at)
	if !ok || math.Abs(u) > 1 || math.Abs(v) > 1 {
		return ingest.Track{}, false
	}
	x, y := FromUV(u, v, W, H)
	// Aim point is 20% down a 300 px box, 120 px wide.
	top := y - 60
	return ingest.Track{ID: id, BBox: [4]float64{x - 60, top, x + 60, top + 300}, Score: 0.9}, true
}

func msg(t time.Time, tracks ...ingest.Track) *ingest.Analytics {
	return &ingest.Analytics{Schema: "analytics/v7.1", FrameW: W, FrameH: H, DetTS: t.UnixMilli(), Tracks: tracks}
}

func TestStationaryPersonKeepsAngleAcrossMoves(t *testing.T) {
	w := New(lens, Config{})
	at := geom.Angle{Pan: 20, Tilt: -5}
	t0 := time.Unix(1000, 0)
	for i, pose := range []geom.Angle{{Pan: 0, Tilt: 0}, {Pan: 15, Tilt: -3}, {Pan: 30, Tilt: 5}, {Pan: -10, Tilt: 0}} {
		tr, ok := person(5, at, pose)
		if !ok {
			t.Fatalf("pose %v: person out of view", pose)
		}
		w.Update(msg(t0.Add(time.Duration(i)*time.Second), tr), pose)
		c := w.ByArgus(5)
		if c == nil || geom.Dist(c.At, at) > 0.01 {
			t.Fatalf("pose %v: candidate %+v, want at %v", pose, c, at)
		}
	}
	if n := len(w.Candidates()); n != 1 {
		t.Fatalf("%d candidates, want 1", n)
	}
}

func TestRematchAfterIDChange(t *testing.T) {
	w := New(lens, Config{})
	people := []geom.Angle{{Pan: -15, Tilt: 0}, {Pan: 0, Tilt: -2}, {Pan: 18, Tilt: 1}}
	t0 := time.Unix(2000, 0)
	pose := geom.Angle{}
	var tracks []ingest.Track
	for i, at := range people {
		tr, _ := person(10+i, at, pose)
		tracks = append(tracks, tr)
	}
	w.Update(msg(t0, tracks...), pose)
	keys := map[int]uint64{}
	for i := range people {
		keys[i] = w.ByArgus(10 + i).Key
	}

	// The camera pans, the engine could not apply the move, and argus
	// renumbers everyone (and shuffles the order).
	w.AfterMove(false)
	pose = geom.Angle{Pan: 10}
	var renumbered []ingest.Track
	for _, i := range []int{2, 0, 1} {
		tr, _ := person(50+i, people[i], pose)
		renumbered = append(renumbered, tr)
	}
	w.Update(msg(t0.Add(1500*time.Millisecond), renumbered...), pose)

	for i := range people {
		c := w.ByArgus(50 + i)
		if c == nil || c.Key != keys[i] {
			t.Fatalf("person %d: new id 50+%d linked to %+v, want key %d", i, i, c, keys[i])
		}
		if len(c.ArgusIDs) != 2 || c.ArgusIDs[0] != 10+i {
			t.Fatalf("person %d: id history %v", i, c.ArgusIDs)
		}
	}
	if n := len(w.Candidates()); n != 3 {
		t.Fatalf("%d candidates, want 3", n)
	}
}

func TestNewPersonFarAwayIsNew(t *testing.T) {
	w := New(lens, Config{})
	t0 := time.Unix(0, 0)
	a, _ := person(1, geom.Angle{Pan: -20}, geom.Angle{})
	w.Update(msg(t0, a), geom.Angle{})
	b, _ := person(2, geom.Angle{Pan: 25}, geom.Angle{})
	w.Update(msg(t0.Add(time.Second), b), geom.Angle{})
	if w.ByArgus(1).Key == w.ByArgus(2).Key {
		t.Fatal("a person 45 degrees away must not inherit the old identity")
	}
}

func TestLinkedIDNotStolenWhilePresent(t *testing.T) {
	// Two people close together: a new id must not take over someone whose
	// own id is still present this frame.
	w := New(lens, Config{})
	t0 := time.Unix(0, 0)
	a, _ := person(1, geom.Angle{Pan: 0}, geom.Angle{})
	w.Update(msg(t0, a), geom.Angle{})
	a2, _ := person(1, geom.Angle{Pan: 0.5}, geom.Angle{})
	b, _ := person(2, geom.Angle{Pan: 2}, geom.Angle{})
	w.Update(msg(t0.Add(100*time.Millisecond), a2, b), geom.Angle{})
	if w.ByArgus(1).Key == w.ByArgus(2).Key || len(w.Candidates()) != 2 {
		t.Fatal("second person merged into the first")
	}
}

func TestVelocityAndStillness(t *testing.T) {
	w := New(lens, Config{})
	t0 := time.Unix(0, 0)
	for i := 0; i < 10; i++ {
		at := geom.Angle{Pan: float64(i) * 1.0} // 10 deg/s at 10 Hz
		tr, _ := person(3, at, geom.Angle{})
		w.Update(msg(t0.Add(time.Duration(i)*100*time.Millisecond), tr), geom.Angle{})
	}
	c := w.ByArgus(3)
	if math.Abs(c.Vel.Pan-10) > 0.5 || !c.StillFrom.IsZero() {
		t.Fatalf("vel = %v still = %v", c.Vel, c.StillFrom)
	}
	for i := 10; i < 20; i++ {
		tr, _ := person(3, geom.Angle{Pan: 9}, geom.Angle{})
		w.Update(msg(t0.Add(time.Duration(i)*100*time.Millisecond), tr), geom.Angle{})
	}
	if c.StillFrom.IsZero() {
		t.Fatal("stationary person not marked still")
	}
}

func TestForget(t *testing.T) {
	w := New(lens, Config{ForgetAfter: 5 * time.Second})
	t0 := time.Unix(0, 0)
	a, _ := person(1, geom.Angle{}, geom.Angle{})
	w.Update(msg(t0, a), geom.Angle{})
	w.Update(msg(t0.Add(6*time.Second)), geom.Angle{})
	if len(w.Candidates()) != 0 || w.ByArgus(1) != nil {
		t.Fatal("person not forgotten")
	}
}

func TestAimPointPrefersFace(t *testing.T) {
	tr := ingest.Track{BBox: [4]float64{100, 100, 200, 500}}
	if x, y := AimPoint(tr); x != 150 || y != 180 {
		t.Fatalf("body aim = %v,%v", x, y)
	}
	tr.Gaze = &ingest.Gaze{Detected: 1, FaceBBox: [4]float64{140, 110, 160, 140}}
	if x, y := AimPoint(tr); x != 150 || y != 125 {
		t.Fatalf("face aim = %v,%v", x, y)
	}
}

func TestShiftForPan(t *testing.T) {
	// Panning right by 10 degrees moves the scene left by ~10/90 of the frame
	// at the centre (the linear lens makes this exact at the centre).
	dx, dy := ShiftFor(lens, geom.Angle{}, geom.Angle{Pan: 10}, nil, W, H)
	if math.Abs(dx+float64(W)*10/90) > 1 || math.Abs(dy) > 0.5 {
		t.Fatalf("shift = %v,%v", dx, dy)
	}
	// Tilting up moves the scene down.
	_, dy = ShiftFor(lens, geom.Angle{}, geom.Angle{Tilt: 5}, nil, W, H)
	if dy <= 0 {
		t.Fatalf("tilt up shift dy = %v", dy)
	}
	// Shift computed at a tracked person: they land where the new pose puts them.
	at := geom.Angle{Pan: 30, Tilt: -4}
	u0, v0, _ := lens.ToImage(geom.Angle{}, at)
	u1, v1, _ := lens.ToImage(geom.Angle{Pan: 20}, at)
	p := [2]float64{(u0 + 1) / 2, (v0 + 1) / 2}
	dx, dy = ShiftFor(lens, geom.Angle{}, geom.Angle{Pan: 20}, [][2]float64{p}, W, H)
	if math.Abs(dx-(u1-u0)*W/2) > 1e-6 || math.Abs(dy-(v1-v0)*H/2) > 1e-6 {
		t.Fatalf("shift at person = %v,%v", dx, dy)
	}
}
