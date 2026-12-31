// Package selector chooses which person to watch: an optional filter
// expression, then a weighted score with hysteresis (DESIGN-watchful 7).
package selector

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"

	"watchful/internal/policy"
	"watchful/internal/world"
)

// Memory remembers how much attention each person has had.
type Memory struct {
	attended map[uint64]time.Duration
	released map[uint64]time.Time
}

// NewMemory returns empty attention memory.
func NewMemory() *Memory {
	return &Memory{attended: map[uint64]time.Duration{}, released: map[uint64]time.Time{}}
}

// Released records that attention on key ended at now after lasting d.
func (m *Memory) Released(key uint64, now time.Time, d time.Duration) {
	m.attended[key] += d
	m.released[key] = now
}

// Attended is the total time key has been watched (closed episodes only).
func (m *Memory) Attended(key uint64) time.Duration { return m.attended[key] }

// LastReleased is when attention on key last ended (zero if never).
func (m *Memory) LastReleased(key uint64) time.Time { return m.released[key] }

// Forget drops memory older than horizon.
func (m *Memory) Forget(now time.Time, horizon time.Duration) {
	for k, t := range m.released {
		if now.Sub(t) > horizon {
			delete(m.released, k)
			delete(m.attended, k)
		}
	}
}

// CostFunc returns how long the camera would take to frame a candidate.
type CostFunc func(c *world.Candidate) time.Duration

// Selector picks a candidate under a policy.
type Selector struct {
	pol    *policy.Policy
	filter *vm.Program
	cost   CostFunc
	mem    *Memory
}

// env is the filter expression's view of one candidate. Durations are in
// seconds.
func env(c *world.Candidate, people int, current bool, mem *Memory) map[string]any {
	return map[string]any{
		"in_zone":    c.InZone,
		"has_zone":   c.HasZone,
		"confidence": c.Score,
		"gaze":       c.Gaze,
		"gaze_time":  c.GazeTime.Seconds(),
		"dwell":      c.Dwell.Seconds(),
		"near":       math.Min(c.HFrac/0.6, 1),
		"height":     c.HFrac,
		"speed":      c.Speed(),
		"entering":   c.Enter,
		"exiting":    c.Exit,
		"attended":   mem.Attended(c.Key).Seconds(),
		"people":     people,
		"argus_id":   c.ArgusID,
		"current":    current,
	}
}

// Compile checks a filter expression without building a selector.
func Compile(filter string) (*vm.Program, error) {
	if filter == "" {
		return nil, nil
	}
	sample := env(&world.Candidate{}, 0, false, NewMemory())
	// Builtins are disabled: the filter sees only numbers and booleans, so
	// every expression runs in bounded time and memory.
	prog, err := expr.Compile(filter, expr.Env(sample), expr.AsBool(), expr.DisableAllBuiltins(), expr.MaxNodes(200))
	if err != nil {
		return nil, fmt.Errorf("selector.filter: %w", err)
	}
	return prog, nil
}

// New builds a selector. cost may be nil (every candidate costs the same).
func New(pol *policy.Policy, cost CostFunc, mem *Memory) (*Selector, error) {
	prog, err := Compile(pol.Selector.Filter)
	if err != nil {
		return nil, err
	}
	if mem == nil {
		mem = NewMemory()
	}
	return &Selector{pol: pol, filter: prog, cost: cost, mem: mem}, nil
}

// Memory returns the selector's attention memory.
func (s *Selector) Memory() *Memory { return s.mem }

// Policy returns the selector's policy.
func (s *Selector) Policy() *policy.Policy { return s.pol }

// Score is one candidate's evaluation.
type Score struct {
	Key      uint64
	Passed   bool // passed the filter
	Cooling  bool // released recently and still in cooldown
	Total    float64
	Features map[string]float64
}

// Choice is the selector's decision.
type Choice struct {
	Key             uint64
	OK              bool // somebody is worth watching
	Switch          bool // Key differs from the current target
	CurrentEligible bool // the current target still passes the filter
	Reason          string
	Scores          []Score
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Features returns a candidate's normalised features.
func (s *Selector) Features(now time.Time, c *world.Candidate, current bool) map[string]float64 {
	central := 1.0
	if s.cost != nil {
		central = 1 - math.Min(s.cost(c).Seconds()/3, 1)
	}
	novelty := 1.0
	if t := s.mem.LastReleased(c.Key); !t.IsZero() {
		novelty = math.Min(now.Sub(t).Seconds()/120, 1)
	}
	return map[string]float64{
		"gaze":       b2f(c.Gaze),
		"gaze_time":  math.Min(c.GazeTime.Seconds()/10, 1),
		"dwell":      math.Min(c.Dwell.Seconds()/30, 1),
		"in_zone":    b2f(c.InZone),
		"near":       math.Min(c.HFrac/0.6, 1),
		"central":    central,
		"entering":   b2f(c.Enter),
		"moving":     math.Min(c.Speed()/20, 1),
		"confidence": math.Max(0, math.Min(c.Score, 1)),
		"novelty":    novelty,
		"stickiness": b2f(current),
	}
}

func (s *Selector) total(f map[string]float64) float64 {
	w := s.pol.Selector.Weights
	return w.Gaze*f["gaze"] + w.GazeTime*f["gaze_time"] + w.Dwell*f["dwell"] + w.InZone*f["in_zone"] +
		w.Near*f["near"] + w.Central*f["central"] + w.Entering*f["entering"] + w.Moving*f["moving"] +
		w.Confidence*f["confidence"] + w.Novelty*f["novelty"] + w.Stickiness*f["stickiness"]
}

// Pick chooses among the visible candidates. current is the key being
// watched (0 = nobody) and attendedFor how long the current episode has run.
func (s *Selector) Pick(now time.Time, visible []*world.Candidate, current uint64, attendedFor time.Duration) Choice {
	ch := Choice{}
	var scores []Score
	var cur *Score
	for _, c := range visible {
		isCur := c.Key == current
		sc := Score{Key: c.Key, Passed: true}
		if s.filter != nil {
			out, err := expr.Run(s.filter, env(c, len(visible), isCur, s.mem))
			ok, _ := out.(bool)
			sc.Passed = err == nil && ok
		}
		if t := s.mem.LastReleased(c.Key); !isCur && !t.IsZero() && now.Sub(t) < s.pol.Selector.Cooldown.D() {
			sc.Cooling = true
		}
		sc.Features = s.Features(now, c, isCur)
		sc.Total = s.total(sc.Features)
		scores = append(scores, sc)
	}
	sort.Slice(scores, func(i, j int) bool {
		if scores[i].Total != scores[j].Total {
			return scores[i].Total > scores[j].Total
		}
		return scores[i].Key < scores[j].Key
	})
	ch.Scores = scores
	var best *Score
	for i := range scores {
		sc := &scores[i]
		if sc.Key == current {
			cur = sc
		}
		if best == nil && sc.Passed && !sc.Cooling {
			best = sc
		}
	}
	ch.CurrentEligible = cur != nil && cur.Passed

	switch {
	case ch.CurrentEligible && attendedFor < s.pol.Selector.MinAttend.D():
		ch.Key, ch.OK, ch.Reason = current, true, "min_attend not reached"
	case ch.CurrentEligible && best != nil && best.Key != current &&
		best.Total > cur.Total+s.pol.Selector.SwitchMargin:
		ch.Key, ch.OK, ch.Switch = best.Key, true, true
		ch.Reason = fmt.Sprintf("better candidate (score %.2f > %.2f + margin %.2f)", best.Total, cur.Total, s.pol.Selector.SwitchMargin)
	case ch.CurrentEligible:
		ch.Key, ch.OK, ch.Reason = current, true, "current target still best"
	case best != nil:
		ch.Key, ch.OK, ch.Switch = best.Key, true, current != 0
		ch.Reason = fmt.Sprintf("highest score %.2f", best.Total)
	default:
		ch.Reason = "nobody passes the filter"
		if len(visible) == 0 {
			ch.Reason = "nobody in view"
		}
	}
	return ch
}
