package sim

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"watchful/internal/attend"
	"watchful/internal/clock"
	"watchful/internal/control"
	"watchful/internal/geom"
	"watchful/internal/policy"
	"watchful/internal/ptz"
)

type rig struct {
	t      *testing.T
	clk    *clock.Fake
	prof   *ptz.Profile
	cam    *ptz.Fake
	actor  *ptz.Actor
	eng    *Engine
	ctrl   *control.Controller
	events []map[string]string
}

func newRig(t *testing.T, feedback bool, pol *policy.Policy, people ...*Person) *rig {
	t.Helper()
	prof, err := ptz.LoadProfile("amcrest-ip4m-1041b")
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.UnixMilli(1_767_225_600_000))
	r := &rig{t: t, clk: clk, prof: prof}
	r.cam = ptz.NewFake(prof, clk)
	r.eng = NewEngine(clk, prof, people...)
	r.eng.Feedback = feedback
	r.cam.OnMove = r.eng.CameraMoved
	r.actor = ptz.NewActor(r.cam, prof, clk)
	t.Cleanup(r.actor.Close)
	if pol == nil {
		pol = policy.Default()
	}
	cfg := control.Config{Camera: "ptz", Profile: prof, Policy: pol, Clock: clk, Mover: r.actor,
		Settle: r.eng.Settle, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if feedback {
		cfg.Announcer = r.eng.Announcer()
	} else {
		// Announce anyway (Watchful does not know the engine ignores it).
		cfg.Announcer = r.eng.Announcer()
	}
	r.ctrl, err = control.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.actor.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r
}

// run steps the loop for d, calling observe after every tick.
func (r *rig) run(d time.Duration, observe func(now time.Time)) {
	end := r.clk.Now().Add(d)
	for r.clk.Now().Before(end) {
		r.clk.Advance(100 * time.Millisecond)
		if a := r.eng.Render(r.clk.Now().Add(-r.eng.Latency)); a != nil {
			r.ctrl.HandleAnalytics(a)
		}
		if err := r.ctrl.Tick(context.Background()); err != nil {
			r.t.Fatal(err)
		}
		if observe != nil {
			observe(r.clk.Now())
		}
	}
}

func (r *rig) state() (attend.State, uint64) { return r.ctrl.Machine().State() }

// keyOf returns Watchful's key for a ground-truth person (via its argus id).
func (r *rig) keyOf(p *Person) uint64 {
	r.eng.mu.Lock()
	id, ok := r.eng.argus[p.ID]
	r.eng.mu.Unlock()
	if !ok {
		return 0
	}
	if c := r.ctrl.World().ByArgus(id); c != nil {
		return c.Key
	}
	return 0
}

// home direction of the Amcrest profile is pan -138.7 degrees, level.
var home = geom.Angle{Pan: -138.7, Tilt: -0.4}

func TestFollowsOneWalker(t *testing.T) {
	// Walks 75 degrees in 25 s, staying clear of the pan seam at 0.
	walker := &Person{ID: 1, Start: home.Add(geom.Angle{Pan: -30, Tilt: 6}), Vel: geom.Angle{Pan: 3}}
	r := newRig(t, true, nil, walker)
	inBand, tracked := 0, 0
	db := policy.Default().Frame
	r.run(25*time.Second, func(now time.Time) {
		st, key := r.state()
		if st != attend.Tracking || key != r.keyOf(walker) {
			return
		}
		img, ok := r.eng.TrueImage(walker, now)
		tracked++
		if ok && abs(img[0]-db.Target[0]) <= db.Deadband[0] && abs(img[1]-db.Target[1]) <= db.Deadband[1] {
			inBand++
		}
	})
	if tracked < 150 {
		t.Fatalf("tracked the walker for only %d of 250 ticks", tracked)
	}
	frac := float64(inBand) / float64(tracked)
	t.Logf("walker inside the deadband %.0f%% of %d tracked ticks; moves %v", 100*frac, tracked, len(r.cam.Moves()))
	if frac < 0.9 {
		t.Fatalf("walker inside the deadband only %.0f%% of the time", 100*frac)
	}
	if total, applied := r.ctrl.Moves(); total == 0 || applied != total {
		t.Fatalf("moves %d, applied %d", total, applied)
	}
	if c := r.ctrl.World().Get(r.keyOf(walker)); len(c.ArgusIDs) != 1 {
		t.Fatalf("argus id changed despite motion feedback: %v", c.ArgusIDs)
	}
}

func TestPolicyChoiceAmongThree(t *testing.T) {
	a := &Person{ID: 1, Start: home.Add(geom.Angle{Pan: 0, Tilt: 6}), Gaze: true, GazeUntil: 12 * time.Second}
	b := &Person{ID: 2, Start: home.Add(geom.Angle{Pan: 18, Tilt: 6}), Gaze: true, GazeFrom: 12 * time.Second}
	c := &Person{ID: 3, Start: home.Add(geom.Angle{Pan: -18, Tilt: 6})}
	pol := policy.Default()
	pol.Attention.IdleRelease = 0 // people stand still in this test
	r := newRig(t, true, pol, a, b, c)
	var switches int
	var lastTarget uint64
	firstTarget := uint64(0)
	r.run(20*time.Second, func(now time.Time) {
		_, key := r.state()
		if key != 0 && firstTarget == 0 {
			firstTarget = key
		}
		if key != 0 && lastTarget != 0 && key != lastTarget {
			switches++
		}
		if key != 0 {
			lastTarget = key
		}
		if st, key := r.state(); now.Sub(r.eng.Start) < 12*time.Second && st == attend.Tracking && key != r.keyOf(a) {
			t.Fatalf("at %v tracking %d, want the gazing person %d", now.Sub(r.eng.Start), key, r.keyOf(a))
		}
	})
	if firstTarget != r.keyOf(a) {
		t.Fatalf("first target %d, want %d", firstTarget, r.keyOf(a))
	}
	if switches != 1 || lastTarget != r.keyOf(b) {
		t.Fatalf("switches %d, ended on %d (want 1 switch to %d)", switches, lastTarget, r.keyOf(b))
	}
}

func TestReleasedWhenWalkerLeavesThenPatrols(t *testing.T) {
	walker := &Person{ID: 1, Start: home.Add(geom.Angle{Pan: -30, Tilt: 6}), Leave: 8 * time.Second}
	r := newRig(t, true, nil, walker)
	var releasedAt time.Duration
	r.run(15*time.Second, func(now time.Time) {
		st, _ := r.state()
		if releasedAt == 0 && st == attend.Searching && now.Sub(r.eng.Start) > 8*time.Second {
			releasedAt = now.Sub(r.eng.Start)
		}
	})
	if releasedAt == 0 {
		t.Fatal("never released")
	}
	if len(r.cam.Moves()) < 2 {
		t.Fatalf("expected a framing move and a return to patrol, moves %v", r.cam.Moves())
	}
	// lost_grace 3 s after the last frame showing them (~7.7 s captured).
	if releasedAt < 10*time.Second || releasedAt > 12*time.Second {
		t.Fatalf("released at %v, want ~lost_grace after leaving", releasedAt)
	}
	if pose := r.cam.Pose(); pose != r.prof.Home {
		t.Fatalf("camera did not return to its patrol (home): at %v", pose)
	}
}

func TestEngineCrashMidMoveRematchesByAngle(t *testing.T) {
	walker := &Person{ID: 1, Start: home.Add(geom.Angle{Pan: -25, Tilt: 6}), Vel: geom.Angle{Pan: 4}}
	r := newRig(t, true, nil, walker)
	r.run(3*time.Second, nil)
	st, key := r.state()
	if st != attend.Tracking {
		t.Fatalf("not tracking after 3 s: %v", st)
	}
	total, _ := r.ctrl.Moves()
	r.eng.CrashOnEpoch = 100 + uint32(total) // the next move's epoch
	r.run(15*time.Second, nil)
	st2, key2 := r.state()
	if st2 != attend.Tracking || key2 != key {
		t.Fatalf("after the crash: state %v key %d, want tracking %d", st2, key2, key)
	}
	c := r.ctrl.World().Get(key)
	if len(c.ArgusIDs) < 2 {
		t.Fatalf("expected a new argus id after the crash, history %v", c.ArgusIDs)
	}
	if total, applied := r.ctrl.Moves(); applied >= total {
		t.Fatalf("the crashed move should not count as applied (%d/%d)", applied, total)
	}
}

func TestWithoutFeedbackIdentitySurvivesByRematching(t *testing.T) {
	walker := &Person{ID: 1, Start: home.Add(geom.Angle{Pan: -25, Tilt: 6}), Vel: geom.Angle{Pan: 4}}
	r := newRig(t, false, nil, walker)
	var keys = map[uint64]bool{}
	r.run(20*time.Second, func(now time.Time) {
		if st, key := r.state(); st == attend.Tracking {
			keys[key] = true
		}
	})
	if len(keys) != 1 {
		t.Fatalf("Watchful identity changed without engine feedback: %v", keys)
	}
	_, key := r.state()
	if c := r.ctrl.World().Get(key); c == nil || len(c.ArgusIDs) < 2 {
		t.Fatalf("expected argus ids to churn without feedback: %+v", c)
	}
	if _, applied := r.ctrl.Moves(); applied != 0 {
		t.Fatalf("no move can be applied without feedback, got %d", applied)
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func TestFollowsBriskWalker(t *testing.T) {
	walker := &Person{ID: 1, Start: home.Add(geom.Angle{Pan: -30, Tilt: 6}), Vel: geom.Angle{Pan: 8, Tilt: 0.5}}
	r := newRig(t, true, nil, walker)
	inBand, tracked := 0, 0
	db := policy.Default().Frame
	r.run(9*time.Second, func(now time.Time) {
		if st, key := r.state(); st != attend.Tracking || key != r.keyOf(walker) {
			return
		}
		img, ok := r.eng.TrueImage(walker, now)
		tracked++
		if ok && abs(img[0]-db.Target[0]) <= db.Deadband[0] && abs(img[1]-db.Target[1]) <= db.Deadband[1] {
			inBand++
		}
	})
	frac := float64(inBand) / float64(tracked)
	t.Logf("brisk walker inside the deadband %.0f%% of %d tracked ticks", 100*frac, tracked)
	if tracked < 50 || frac < 0.9 {
		t.Fatalf("tracked %d ticks, in band %.0f%%", tracked, 100*frac)
	}
}
