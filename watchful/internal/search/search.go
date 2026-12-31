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
}

// NewPatrol builds the route. Stops are ordered along the camera's physical
// pan travel and visited back and forth, so no leg ever goes the long way
// round the pan seam.
func NewPatrol(pol policy.Search, prof *ptz.Profile) *Patrol {
	p := &Patrol{dir: 1}
	home := Stop{Name: "home", Pose: prof.Home, Hold: pol.Hold.D()}
	if pol.Mode == "home" || len(pol.Presets) == 0 {
		p.route = []Stop{home}
		return p
	}
	for i, pr := range pol.Presets {
		hold := pol.Hold.D()
		if pr.Hold != nil {
			hold = pr.Hold.D()
		}
		name := pr.Name
		if name == "" {
			name = fmt.Sprintf("preset%d", i+1)
		}
		p.route = append(p.route, Stop{Name: name, Pose: prof.Clamp(ptz.Pose{Pan: pr.Pan, Tilt: pr.Tilt}), Hold: hold})
	}
	sort.SliceStable(p.route, func(i, j int) bool {
		return prof.PhysPan(p.route[i].Pose.Pan) < prof.PhysPan(p.route[j].Pose.Pan)
	})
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
