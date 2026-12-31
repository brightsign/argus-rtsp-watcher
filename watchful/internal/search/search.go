// Package search is where the camera looks when nobody is worth watching: a
// patrol of presets, or simply home.
package search

import (
	"fmt"
	"sort"
	"time"

	"watchful/internal/policy"
	"watchful/internal/ptz"
)

// Stop is one patrol position.
type Stop struct {
	Name string
	Pose ptz.Pose
	Hold time.Duration
}

// Patrol cycles through stops, holding each long enough for argus to look.
type Patrol struct {
	route   []Stop
	idx     int
	dir     int
	holdEnd time.Time
	started bool
	Dropped []string // presets left out of the route, with why
}

// NewPatrol builds the route. Stops are ordered by pan and visited back and
// forth, which crosses the dead zone the fewest times. Unless the policy
// allows it, presets on the far side of (or inside) the dead zone from home
// are dropped, so the patrol never crosses it.
func NewPatrol(pol policy.Search, prof *ptz.Profile) *Patrol {
	p := &Patrol{dir: 1}
	home := Stop{Name: "home", Pose: prof.Home, Hold: pol.Hold.D()}
	if pol.Mode == "home" || len(pol.Presets) == 0 {
		p.route = []Stop{home}
		return p
	}
	side := func(q ptz.Pose) int {
		if len(prof.Pan.DeadZone) != 2 {
			return 0
		}
		switch {
		case q.Pan <= prof.Pan.DeadZone[0]:
			return -1
		case q.Pan >= prof.Pan.DeadZone[1]:
			return 1
		}
		return 2 // inside
	}
	homeSide := side(prof.Home)
	for i, pr := range pol.Presets {
		hold := pol.Hold.D()
		if pr.Hold != nil {
			hold = pr.Hold.D()
		}
		name := pr.Name
		if name == "" {
			name = fmt.Sprintf("preset%d", i+1)
		}
		pose := prof.Clamp(ptz.Pose{Pan: pr.Pan, Tilt: pr.Tilt})
		if !pol.AllowDeadZone && homeSide != 2 && side(pose) != homeSide {
			p.Dropped = append(p.Dropped, fmt.Sprintf("%s: across the pan dead zone from home", name))
			continue
		}
		p.route = append(p.route, Stop{Name: name, Pose: pose, Hold: hold})
	}
	if len(p.route) == 0 {
		p.route = []Stop{home}
		return p
	}
	sort.SliceStable(p.route, func(i, j int) bool { return p.route[i].Pose.Pan < p.route[j].Pose.Pan })
	return p
}

// Route returns the stops in visiting order (one sweep).
func (p *Patrol) Route() []Stop { return append([]Stop(nil), p.route...) }

// Next returns the stop to move to, or ok=false while holding the current
// one. Call Arrived after the move.
func (p *Patrol) Next(now time.Time) (Stop, bool) {
	if !p.started {
		p.started = true
		p.idx = 0
		return p.route[p.idx], true
	}
	if now.Before(p.holdEnd) || len(p.route) == 1 {
		return Stop{}, false
	}
	if p.idx+p.dir < 0 || p.idx+p.dir >= len(p.route) {
		p.dir = -p.dir
	}
	p.idx += p.dir
	return p.route[p.idx], true
}

// Arrived starts the hold at the current stop.
func (p *Patrol) Arrived(now time.Time) { p.holdEnd = now.Add(p.route[p.idx].Hold) }

// Reset makes the next call to Next go to the first stop again (after
// attention ends, start the patrol afresh).
func (p *Patrol) Reset() { p.started = false; p.dir = 1 }
