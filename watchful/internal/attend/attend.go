// Package attend is the attention lifecycle: Searching, Acquiring, Tracking,
// Lost and Releasing, with every release rule from DESIGN-watchful 6.1. Each
// decision carries the reason it was made.
package attend

import (
	"fmt"
	"time"

	"watchful/internal/policy"
	"watchful/internal/selector"
	"watchful/internal/world"
)

// State is the attention state.
type State string

const (
	Searching State = "searching"
	Acquiring State = "acquiring"
	Tracking  State = "tracking"
	Lost      State = "lost"
)

// Mode is set by the operator.
type Mode string

const (
	Auto   Mode = "auto"   // normal operation
	Search Mode = "search" // release and only patrol
	Hold   Mode = "hold"   // keep the current state but never move the camera
)

// Event is something worth telling the outside world.
type Event struct {
	Kind   string // acquiring, acquired, lost, refound, released, switched
	Key    uint64
	Reason string
	Rule   string // for released: which rule fired
}

// Action is what the controller should do with the camera now.
type Action int

const (
	None   Action = iota
	Frame         // keep Target framed
	Patrol        // search: run the patrol
	Still         // do not move (lost: wait; hold mode)
)

// Decision is one update's result.
type Decision struct {
	State  State
	Target uint64
	Action Action
	Reason string
	Events []Event
}

// Machine is one camera's attention state machine.
type Machine struct {
	pol  *policy.Policy
	sel  *selector.Selector
	mode Mode

	state    State
	target   uint64
	since    time.Time // when the current attention episode started
	stateAt  time.Time // when the current state was entered
	lastMove time.Time // end of the most recent camera move
	release  string    // pending operator release reason
	follow   uint64    // pending operator follow key
	lastWhy  string
}

// New creates a machine in Searching.
func New(pol *policy.Policy, sel *selector.Selector) *Machine {
	return &Machine{pol: pol, sel: sel, mode: Auto, state: Searching}
}

// SetPolicy swaps policy and selector (after a policy reload).
func (m *Machine) SetPolicy(pol *policy.Policy, sel *selector.Selector) { m.pol, m.sel = pol, sel }

// State returns the current state and target.
func (m *Machine) State() (State, uint64) { return m.state, m.target }

// Mode returns the operator mode.
func (m *Machine) Mode() Mode { return m.mode }

// AttendedFor is how long the current target has been watched.
func (m *Machine) AttendedFor(now time.Time) time.Duration {
	if m.target == 0 {
		return 0
	}
	return now.Sub(m.since)
}

// NoteMove records when a camera move finished.
func (m *Machine) NoteMove(end time.Time) { m.lastMove = end }

// Release asks to drop the current target (operator command).
func (m *Machine) Release(reason string) { m.release = reason }

// Follow asks to watch a specific person (operator command).
func (m *Machine) Follow(key uint64) { m.follow = key }

// SetMode changes the operator mode.
func (m *Machine) SetMode(mode Mode) { m.mode = mode }

func (m *Machine) enter(s State, now time.Time) {
	m.state = s
	m.stateAt = now
}

// Update advances the machine with the current world.
func (m *Machine) Update(now time.Time, w *world.World) Decision {
	var ev []Event
	d := m.step(now, w, &ev)
	d.Events = ev
	d.State, d.Target = m.state, m.target
	if d.Reason == "" {
		d.Reason = m.lastWhy
	}
	m.lastWhy = d.Reason
	if m.mode == Hold && d.Action != None {
		d.Action = Still
	}
	return d
}

func (m *Machine) releaseTarget(now time.Time, rule, reason string, ev *[]Event) {
	if m.target != 0 {
		m.sel.Memory().Released(m.target, now, now.Sub(m.since))
		*ev = append(*ev, Event{Kind: "released", Key: m.target, Rule: rule, Reason: reason})
	}
	m.target = 0
	m.enter(Searching, now)
}

func (m *Machine) acquire(now time.Time, key uint64, reason string, ev *[]Event) {
	m.target = key
	m.since = now
	m.enter(Acquiring, now)
	*ev = append(*ev, Event{Kind: "acquiring", Key: key, Reason: reason})
}

// pickNew picks someone (other than the released target) or searches.
func (m *Machine) pickNew(now time.Time, w *world.World, ev *[]Event) Decision {
	if m.mode == Search {
		return Decision{Action: Patrol, Reason: "operator mode: search"}
	}
	ch := m.sel.Pick(now, w.Visible(), 0, 0)
	if !ch.OK {
		return Decision{Action: Patrol, Reason: ch.Reason}
	}
	m.acquire(now, ch.Key, ch.Reason, ev)
	return Decision{Action: Frame, Reason: ch.Reason}
}

func (m *Machine) step(now time.Time, w *world.World, ev *[]Event) Decision {
	// Operator commands first.
	if m.release != "" {
		r := m.release
		m.release = ""
		if m.target != 0 {
			m.releaseTarget(now, "operator", r, ev)
		}
		return m.pickNew(now, w, ev)
	}
	if m.mode == Search && m.target != 0 {
		m.releaseTarget(now, "operator", "operator mode: search", ev)
	}
	if k := m.follow; k != 0 {
		m.follow = 0
		if c := w.Get(k); c != nil && k != m.target {
			if m.target != 0 {
				m.releaseTarget(now, "operator", "operator asked to follow someone else", ev)
			}
			m.acquire(now, k, "operator follow", ev)
			return Decision{Action: Frame, Reason: "operator follow"}
		}
	}

	switch m.state {
	case Searching:
		return m.pickNew(now, w, ev)

	case Acquiring:
		c := w.Get(m.target)
		if c == nil {
			m.releaseTarget(now, "gone", "target forgotten while acquiring", ev)
			return m.pickNew(now, w, ev)
		}
		// Acquired once the target is seen in a frame captured after the
		// acquiring move (or after acquiring began, if no move was needed).
		after := m.stateAt
		if m.lastMove.After(after) {
			after = m.lastMove
		}
		if c.Seen && !c.LastSeen.Before(after) {
			m.enter(Tracking, now)
			*ev = append(*ev, Event{Kind: "acquired", Key: m.target, Reason: "target in view after moving to it"})
			return m.tracking(now, w, c, ev)
		}
		if now.Sub(m.stateAt) >= m.pol.Attention.AcquireTimeout.D() {
			m.releaseTarget(now, "acquire_timeout", fmt.Sprintf("not re-found within %v", m.pol.Attention.AcquireTimeout.D()), ev)
			return m.pickNew(now, w, ev)
		}
		return Decision{Action: Frame, Reason: "acquiring"}

	case Tracking:
		c := w.Get(m.target)
		if c == nil {
			m.releaseTarget(now, "gone", "target forgotten", ev)
			return m.pickNew(now, w, ev)
		}
		return m.tracking(now, w, c, ev)

	case Lost:
		c := w.Get(m.target)
		if c == nil {
			m.releaseTarget(now, "gone", "target forgotten while lost", ev)
			return m.pickNew(now, w, ev)
		}
		if c.Seen {
			m.enter(Tracking, now)
			*ev = append(*ev, Event{Kind: "refound", Key: m.target, Reason: "target seen again"})
			return m.tracking(now, w, c, ev)
		}
		if m.pol.Attention.ExitRelease && c.Exit {
			m.releaseTarget(now, "exit", "argus reported exit and the target was not re-found", ev)
			return m.pickNew(now, w, ev)
		}
		if g := m.pol.Attention.LostGrace.D(); now.Sub(c.LastSeen) >= g {
			m.releaseTarget(now, "gone", fmt.Sprintf("not seen for lost_grace %v", g), ev)
			return m.pickNew(now, w, ev)
		}
		return Decision{Action: Still, Reason: "target lost, waiting"}
	}
	return Decision{}
}

func (m *Machine) tracking(now time.Time, w *world.World, c *world.Candidate, ev *[]Event) Decision {
	a := m.pol.Attention
	if !c.Seen {
		if a.ExitRelease && c.Exit {
			m.releaseTarget(now, "exit", "argus reported exit and the target was not re-found", ev)
			return m.pickNew(now, w, ev)
		}
		m.enter(Lost, now)
		*ev = append(*ev, Event{Kind: "lost", Key: m.target, Reason: "target not in the latest frame"})
		return Decision{Action: Still, Reason: "target lost, waiting"}
	}
	attended := now.Sub(m.since)
	if a.MaxAttend.D() > 0 && attended >= a.MaxAttend.D() {
		m.releaseTarget(now, "max_attend", fmt.Sprintf("max_attend %v reached", a.MaxAttend.D()), ev)
		return m.pickNew(now, w, ev)
	}
	if a.IdleRelease.D() > 0 && !c.StillFrom.IsZero() && !c.Gaze && now.Sub(c.StillFrom) >= a.IdleRelease.D() {
		m.releaseTarget(now, "idle", fmt.Sprintf("stationary and not looking for idle_release %v", a.IdleRelease.D()), ev)
		return m.pickNew(now, w, ev)
	}
	if a.RequireZone && c.HasZone && !c.InZone {
		m.releaseTarget(now, "left_zone", "target left the zone", ev)
		return m.pickNew(now, w, ev)
	}
	ch := m.sel.Pick(now, w.Visible(), m.target, attended)
	if !ch.CurrentEligible {
		m.releaseTarget(now, "filter", "target no longer passes the selector filter", ev)
		if ch.OK {
			m.acquire(now, ch.Key, ch.Reason, ev)
			return Decision{Action: Frame, Reason: ch.Reason}
		}
		return Decision{Action: Patrol, Reason: ch.Reason}
	}
	if ch.Switch {
		old := m.target
		m.releaseTarget(now, "better_candidate", ch.Reason, ev)
		m.acquire(now, ch.Key, ch.Reason, ev)
		*ev = append(*ev, Event{Kind: "switched", Key: ch.Key, Reason: fmt.Sprintf("from %d: %s", old, ch.Reason)})
		return Decision{Action: Frame, Reason: ch.Reason}
	}
	return Decision{Action: Frame, Reason: "tracking"}
}
