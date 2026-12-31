package selector

import (
	"strings"
	"testing"
	"time"

	"watchful/internal/policy"
	"watchful/internal/world"
)

func cand(key uint64, mod func(c *world.Candidate)) *world.Candidate {
	c := &world.Candidate{Key: key, ArgusID: int(key), Score: 0.9, HFrac: 0.3, Seen: true}
	if mod != nil {
		mod(c)
	}
	return c
}

func pol(mod func(p *policy.Policy)) *policy.Policy {
	p := policy.Default()
	if mod != nil {
		mod(p)
	}
	return p
}

var t0 = time.Unix(10_000, 0)

func TestScoringTable(t *testing.T) {
	s, _ := New(pol(func(p *policy.Policy) {
		p.Selector.Weights = policy.Weights{Gaze: 3, Dwell: 1, Near: 1}
	}), nil, nil)
	cases := []struct {
		name string
		c    *world.Candidate
		want float64
	}{
		{"nothing", cand(1, func(c *world.Candidate) { c.HFrac = 0 }), 0},
		{"gazing", cand(2, func(c *world.Candidate) { c.HFrac = 0; c.Gaze = true }), 3},
		{"dwell 15s", cand(3, func(c *world.Candidate) { c.HFrac = 0; c.Dwell = 15 * time.Second }), 0.5},
		{"dwell capped", cand(4, func(c *world.Candidate) { c.HFrac = 0; c.Dwell = time.Hour }), 1},
		{"near half", cand(5, func(c *world.Candidate) { c.HFrac = 0.3 }), 0.5},
		{"all", cand(6, func(c *world.Candidate) { c.HFrac = 0.6; c.Gaze = true; c.Dwell = 30 * time.Second }), 5},
	}
	for _, c := range cases {
		got := s.total(s.Features(t0, c.c, false))
		if got < c.want-1e-9 || got > c.want+1e-9 {
			t.Errorf("%s: score %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPicksHighestScore(t *testing.T) {
	s, _ := New(pol(nil), nil, nil)
	ch := s.Pick(t0, []*world.Candidate{cand(1, nil), cand(2, func(c *world.Candidate) { c.Gaze = true })}, 0, 0)
	if !ch.OK || ch.Key != 2 || ch.Switch {
		t.Fatalf("choice = %+v", ch)
	}
}

func TestFilterExcludes(t *testing.T) {
	s, err := New(pol(func(p *policy.Policy) { p.Selector.Filter = "in_zone && confidence > 0.6" }), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := cand(1, func(c *world.Candidate) { c.Gaze = true }) // great score, outside zone
	in := cand(2, func(c *world.Candidate) { c.InZone = true; c.HasZone = true })
	weak := cand(3, func(c *world.Candidate) { c.InZone = true; c.Score = 0.4; c.Gaze = true })
	ch := s.Pick(t0, []*world.Candidate{out, in, weak}, 0, 0)
	if ch.Key != 2 {
		t.Fatalf("choice = %+v", ch)
	}
	ch = s.Pick(t0, []*world.Candidate{out, weak}, 0, 0)
	if ch.OK || !strings.Contains(ch.Reason, "filter") {
		t.Fatalf("expected nobody, got %+v", ch)
	}
}

func TestFilterUsesPeopleCount(t *testing.T) {
	s, err := New(pol(func(p *policy.Policy) { p.Selector.Filter = "people <= 3 || gaze" }), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var crowd []*world.Candidate
	for k := uint64(1); k <= 4; k++ {
		crowd = append(crowd, cand(k, nil))
	}
	if ch := s.Pick(t0, crowd, 0, 0); ch.OK {
		t.Fatalf("in a crowd only gazers qualify: %+v", ch)
	}
	crowd[2].Gaze = true
	if ch := s.Pick(t0, crowd, 0, 0); ch.Key != 3 {
		t.Fatalf("choice = %+v", ch)
	}
}

func TestHysteresisPreventsFlapping(t *testing.T) {
	s, _ := New(pol(func(p *policy.Policy) {
		p.Selector.Weights = policy.Weights{Dwell: 1, Stickiness: 0}
		p.Selector.SwitchMargin = 0.25
		p.Selector.MinAttend = 0
	}), nil, nil)
	a := cand(1, func(c *world.Candidate) { c.Dwell = 15 * time.Second }) // 0.5
	b := cand(2, func(c *world.Candidate) { c.Dwell = 18 * time.Second }) // 0.6
	cur := uint64(1)
	for i := 0; i < 20; i++ {
		// b and a swap small leads every update.
		if i%2 == 0 {
			b.Dwell, a.Dwell = 18*time.Second, 15*time.Second
		} else {
			b.Dwell, a.Dwell = 15*time.Second, 18*time.Second
		}
		ch := s.Pick(t0, []*world.Candidate{a, b}, cur, time.Minute)
		if ch.Switch {
			t.Fatalf("update %d switched on a %.2f lead: %+v", i, 0.1, ch)
		}
		cur = ch.Key
	}
	b.Dwell = 30 * time.Second // 1.0 vs 0.5: beats the margin
	a.Dwell = 15 * time.Second
	if ch := s.Pick(t0, []*world.Candidate{a, b}, cur, time.Minute); !ch.Switch || ch.Key != 2 {
		t.Fatalf("clear winner not taken: %+v", ch)
	}
}

func TestMinAttendHoldsTarget(t *testing.T) {
	s, _ := New(pol(nil), nil, nil)
	a := cand(1, nil)
	b := cand(2, func(c *world.Candidate) { c.Gaze = true; c.GazeTime = 10 * time.Second })
	if ch := s.Pick(t0, []*world.Candidate{a, b}, 1, 2*time.Second); ch.Key != 1 || ch.Reason != "min_attend not reached" {
		t.Fatalf("choice = %+v", ch)
	}
	if ch := s.Pick(t0, []*world.Candidate{a, b}, 1, 6*time.Second); ch.Key != 2 || !ch.Switch {
		t.Fatalf("choice after min_attend = %+v", ch)
	}
}

func TestCooldownRespected(t *testing.T) {
	mem := NewMemory()
	s, _ := New(pol(nil), nil, mem)
	a := cand(1, func(c *world.Candidate) { c.Gaze = true })
	b := cand(2, nil)
	mem.Released(1, t0, 20*time.Second)
	if ch := s.Pick(t0.Add(10*time.Second), []*world.Candidate{a, b}, 0, 0); ch.Key != 2 {
		t.Fatalf("cooling candidate picked: %+v", ch)
	}
	if ch := s.Pick(t0.Add(31*time.Second), []*world.Candidate{a, b}, 0, 0); ch.Key != 1 {
		t.Fatalf("cooldown over, best not picked: %+v", ch)
	}
	if ch := s.Pick(t0.Add(10*time.Second), []*world.Candidate{a}, 0, 0); ch.OK {
		t.Fatalf("only a cooling candidate: %+v", ch)
	}
}

func TestCentralPrefersCheapTargets(t *testing.T) {
	// A person across the dead zone costs ~2.5 s; one nearby 0.3 s.
	far := cand(1, nil)
	near := cand(2, nil)
	cost := func(c *world.Candidate) time.Duration {
		if c.Key == 1 {
			return 2500 * time.Millisecond
		}
		return 300 * time.Millisecond
	}
	s, _ := New(pol(func(p *policy.Policy) { p.Selector.Weights = policy.Weights{Central: 1} }), cost, nil)
	if ch := s.Pick(t0, []*world.Candidate{far, near}, 0, 0); ch.Key != 2 {
		t.Fatalf("choice = %+v", ch)
	}
}

func TestCurrentFailingFilter(t *testing.T) {
	s, _ := New(pol(func(p *policy.Policy) { p.Selector.Filter = "in_zone" }), nil, nil)
	a := cand(1, nil) // left the zone
	b := cand(2, func(c *world.Candidate) { c.InZone = true })
	ch := s.Pick(t0, []*world.Candidate{a, b}, 1, time.Second)
	if ch.CurrentEligible || ch.Key != 2 || !ch.Switch {
		t.Fatalf("choice = %+v", ch)
	}
}

func TestMalformedFilterRejected(t *testing.T) {
	for _, f := range []string{"in_zone &&", "nosuchvar > 1", "confidence", `len("x") > 0`, `repeat("a", 1000000000) == ""`} {
		if _, err := New(pol(func(p *policy.Policy) { p.Selector.Filter = f }), nil, nil); err == nil {
			t.Errorf("filter %q accepted", f)
		} else if !strings.Contains(err.Error(), "selector.filter") {
			t.Errorf("filter %q: error %q should name selector.filter", f, err)
		}
	}
}

func TestNobodyInView(t *testing.T) {
	s, _ := New(pol(nil), nil, nil)
	if ch := s.Pick(t0, nil, 0, 0); ch.OK || ch.Reason != "nobody in view" {
		t.Fatalf("choice = %+v", ch)
	}
}
