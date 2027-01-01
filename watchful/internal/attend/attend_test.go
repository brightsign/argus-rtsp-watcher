package attend

import (
	"math"
	"strings"
	"testing"
	"time"

	"watchful/internal/geom"
	"watchful/internal/ingest"
	"watchful/internal/policy"
	"watchful/internal/selector"
	"watchful/internal/world"
)

var lens = geom.Lens{HFOV: 90, VFOV: 50}

// scene feeds a world model with people at fixed angles, camera level at pan 0.
type scene struct {
	w   *world.World
	now time.Time
}

type p struct {
	id    int
	pan   float64
	gaze  bool
	exit  bool
	zone  *bool
	still bool
}

func newScene() *scene {
	return &scene{w: world.New(lens, world.Config{}), now: time.Unix(50_000, 0)}
}

// frame advances time by dt and shows the given people.
func (s *scene) frame(dt time.Duration, people ...p) {
	s.now = s.now.Add(dt)
	var tracks []ingest.Track
	for _, q := range people {
		u, v, _ := lens.ToImage(geom.Angle{}, geom.Angle{Pan: q.pan})
		x, y := world.FromUV(u, v, 1280, 720)
		tr := ingest.Track{ID: q.id, BBox: [4]float64{x - 50, y - 60, x + 50, y + 240}, Score: 0.9, Exit: q.exit, InZone: q.zone}
		if q.gaze {
			tr.Gaze = &ingest.Gaze{Detected: 1, Time: 5}
		}
		tracks = append(tracks, tr)
	}
	s.w.Update(&ingest.Analytics{Schema: "analytics/v7.1", FrameW: 1280, FrameH: 720, DetTS: s.now.UnixMilli(), Tracks: tracks}, geom.Angle{})
}

func machine(t *testing.T, mod func(p *policy.Policy)) *Machine {
	t.Helper()
	pol := policy.Default()
	if mod != nil {
		mod(pol)
	}
	sel, err := selector.New(pol, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return New(pol, sel)
}

func hasEvent(d Decision, kind, rule string) bool {
	for _, e := range d.Events {
		if e.Kind == kind && (rule == "" || e.Rule == rule) {
			return true
		}
	}
	return false
}

// acquireOne gets the machine tracking argus id 1.
func acquireOne(t *testing.T, m *Machine, s *scene, people ...p) {
	t.Helper()
	if len(people) == 0 {
		people = []p{{id: 1, pan: 5}}
	}
	s.frame(100*time.Millisecond, people...)
	d := m.Update(s.now, s.w)
	if d.State != Acquiring || !hasEvent(d, "acquiring", "") {
		t.Fatalf("not acquiring: %+v", d)
	}
	m.NoteMove(s.now.Add(500 * time.Millisecond))
	s.frame(600*time.Millisecond, people...)
	d = m.Update(s.now, s.w)
	if d.State != Tracking || !hasEvent(d, "acquired", "") {
		t.Fatalf("not tracking: %+v", d)
	}
}

func TestSearchingWithNobody(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	s.frame(100 * time.Millisecond)
	d := m.Update(s.now, s.w)
	if d.State != Searching || d.Action != Patrol || d.Reason != "nobody in view" {
		t.Fatalf("%+v", d)
	}
}

func TestAcquireWaitsForPostMoveFrame(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	s.frame(100*time.Millisecond, p{id: 1, pan: 5})
	m.Update(s.now, s.w)
	m.NoteMove(s.now.Add(time.Second)) // move ends in the future
	s.frame(100*time.Millisecond, p{id: 1, pan: 5})
	if d := m.Update(s.now, s.w); d.State != Acquiring {
		t.Fatalf("acquired on a frame captured during the move: %+v", d)
	}
	acquireOne(t, machine(t, nil), newScene())
}

func TestAcquireTimeout(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	s.frame(100*time.Millisecond, p{id: 1, pan: 5})
	m.Update(s.now, s.w)
	m.NoteMove(s.now.Add(200 * time.Millisecond))
	s.frame(4100 * time.Millisecond) // nobody
	d := m.Update(s.now, s.w)
	if !hasEvent(d, "released", "acquire_timeout") || d.State != Searching {
		t.Fatalf("%+v", d)
	}
}

func TestLostThenRefound(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	acquireOne(t, m, s)
	s.frame(100 * time.Millisecond)
	d := m.Update(s.now, s.w)
	if d.State != Lost || d.Action != Still || !hasEvent(d, "lost", "") {
		t.Fatalf("%+v", d)
	}
	s.frame(time.Second, p{id: 1, pan: 6})
	d = m.Update(s.now, s.w)
	if d.State != Tracking || !hasEvent(d, "refound", "") {
		t.Fatalf("%+v", d)
	}
}

func TestReleaseGoneAfterLostGrace(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	acquireOne(t, m, s)
	s.frame(100 * time.Millisecond)
	m.Update(s.now, s.w)
	s.frame(2 * time.Second)
	if d := m.Update(s.now, s.w); d.State != Lost {
		t.Fatalf("released before lost_grace: %+v", d)
	}
	s.frame(1100 * time.Millisecond)
	d := m.Update(s.now, s.w)
	if !hasEvent(d, "released", "gone") || d.State != Searching {
		t.Fatalf("%+v", d)
	}
}

func TestReleaseOnExit(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	acquireOne(t, m, s)
	s.frame(100*time.Millisecond, p{id: 1, pan: 5, exit: true})
	m.Update(s.now, s.w)
	s.frame(100 * time.Millisecond) // gone right after the exit flag
	d := m.Update(s.now, s.w)
	if !hasEvent(d, "released", "exit") {
		t.Fatalf("%+v", d)
	}
}

func TestReleaseMaxAttend(t *testing.T) {
	m := machine(t, func(p *policy.Policy) { p.Attention.MaxAttend = policy.Duration(10 * time.Second) })
	s := newScene()
	acquireOne(t, m, s, p{id: 1, pan: 5, gaze: true})
	for i := 0; i < 9; i++ {
		s.frame(time.Second, p{id: 1, pan: 5, gaze: true})
		if d := m.Update(s.now, s.w); d.State != Tracking {
			t.Fatalf("released early at %d: %+v", i, d)
		}
	}
	s.frame(time.Second, p{id: 1, pan: 5, gaze: true})
	d := m.Update(s.now, s.w)
	if !hasEvent(d, "released", "max_attend") {
		t.Fatalf("%+v", d)
	}
	// Alone and in cooldown: back to searching rather than straight back.
	if d.State != Searching {
		t.Fatalf("re-picked the released person during cooldown: %+v", d)
	}
}

func TestReleaseIdle(t *testing.T) {
	m := machine(t, func(p *policy.Policy) { p.Attention.IdleRelease = policy.Duration(5 * time.Second) })
	s := newScene()
	acquireOne(t, m, s)
	var d Decision
	for i := 0; i < 70; i++ {
		s.frame(100*time.Millisecond, p{id: 1, pan: 5})
		d = m.Update(s.now, s.w)
		if hasEvent(d, "released", "idle") {
			return
		}
	}
	t.Fatalf("never released an idle person: %+v", d)
}

func TestIdleNotReleasedWhileGazing(t *testing.T) {
	m := machine(t, func(p *policy.Policy) { p.Attention.IdleRelease = policy.Duration(2 * time.Second) })
	s := newScene()
	acquireOne(t, m, s, p{id: 1, pan: 5, gaze: true})
	for i := 0; i < 50; i++ {
		s.frame(100*time.Millisecond, p{id: 1, pan: 5, gaze: true})
		if d := m.Update(s.now, s.w); d.State != Tracking {
			t.Fatalf("released someone looking at the display: %+v", d)
		}
	}
}

func TestReleaseLeftZone(t *testing.T) {
	in, out := true, false
	m := machine(t, func(p *policy.Policy) { p.Attention.RequireZone = true })
	s := newScene()
	acquireOne(t, m, s, p{id: 1, pan: 5, zone: &in})
	s.frame(100*time.Millisecond, p{id: 1, pan: 5, zone: &out})
	if d := m.Update(s.now, s.w); !hasEvent(d, "released", "left_zone") {
		t.Fatalf("%+v", d)
	}
}

func TestReleaseBetterCandidate(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	acquireOne(t, m, s, p{id: 1, pan: 5})
	s.frame(6*time.Second, p{id: 1, pan: 5}, p{id: 2, pan: -10, gaze: true})
	d := m.Update(s.now, s.w)
	if !hasEvent(d, "released", "better_candidate") || !hasEvent(d, "switched", "") {
		t.Fatalf("%+v", d)
	}
	if d.State != Acquiring || d.Target != s.w.ByArgus(2).Key {
		t.Fatalf("not acquiring the better candidate: %+v", d)
	}
}

func TestOperatorReleaseFollowAndModes(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	acquireOne(t, m, s, p{id: 1, pan: 5}, p{id: 2, pan: -20})
	m.Release("operator said so")
	s.frame(100*time.Millisecond, p{id: 1, pan: 5}, p{id: 2, pan: -20})
	d := m.Update(s.now, s.w)
	if !hasEvent(d, "released", "operator") || d.Target == s.w.ByArgus(1).Key {
		t.Fatalf("%+v", d)
	}

	m.Follow(s.w.ByArgus(1).Key)
	s.frame(100*time.Millisecond, p{id: 1, pan: 5}, p{id: 2, pan: -20})
	d = m.Update(s.now, s.w)
	if d.Target != s.w.ByArgus(1).Key || d.State != Acquiring {
		t.Fatalf("follow ignored: %+v", d)
	}

	m.SetMode(Search)
	s.frame(100*time.Millisecond, p{id: 1, pan: 5}, p{id: 2, pan: -20})
	d = m.Update(s.now, s.w)
	if d.State != Searching || d.Action != Patrol || !strings.Contains(d.Reason, "search") {
		t.Fatalf("search mode: %+v", d)
	}

	m.SetMode(Hold)
	s.frame(100*time.Millisecond, p{id: 1, pan: 5})
	if d = m.Update(s.now, s.w); d.Action != Still {
		t.Fatalf("hold mode moved: %+v", d)
	}
}

func TestReasonsAlwaysPresent(t *testing.T) {
	m := machine(t, nil)
	s := newScene()
	for i := 0; i < 50; i++ {
		var people []p
		if i%7 < 4 {
			people = append(people, p{id: 1 + i/7, pan: math.Mod(float64(i), 20) - 10})
		}
		s.frame(300*time.Millisecond, people...)
		if d := m.Update(s.now, s.w); d.Reason == "" {
			t.Fatalf("decision without a reason at %d: %+v", i, d)
		}
		m.NoteMove(s.now)
	}
}
