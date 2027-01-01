package search

import (
	"strings"
	"testing"
	"time"

	"watchful/internal/policy"
	"watchful/internal/ptz"
)

func prof(t *testing.T) *ptz.Profile {
	t.Helper()
	p, err := ptz.LoadProfile("amcrest-ip4m-1041b")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func dur(d time.Duration) *policy.Duration { v := policy.Duration(d); return &v }

func TestRouteNeverGoesTheLongWay(t *testing.T) {
	pr := prof(t)
	pol := policy.Default().Search
	pol.Presets = []policy.Preset{
		{Name: "a", Pan: -0.6, Tilt: 0.9}, {Name: "b", Pan: 0.4, Tilt: 0.9},
		{Name: "c", Pan: -0.95, Tilt: 0.85}, {Name: "d", Pan: 0.9, Tilt: 0.9}, {Name: "e", Pan: -0.2, Tilt: 0.9},
	}
	p := NewPatrol(pol, pr)
	var names []string
	for _, s := range p.Route() {
		names = append(names, s.Name)
	}
	// Physical order from the seam at 0: +0.4, +0.9, then through +/-1 to -0.95, -0.6, -0.2.
	if got := strings.Join(names, ","); got != "b,d,c,a,e" {
		t.Fatalf("route = %s", got)
	}
	now := time.Unix(0, 0)
	prev := p.Route()[0].Pose
	for i := 0; i < 20; i++ {
		s, ok := p.Next(now)
		if !ok {
			now = now.Add(time.Second)
			continue
		}
		if pr.Detour(prev, s.Pose) {
			t.Fatalf("leg %v -> %v goes the long way round", prev, s.Pose)
		}
		prev = s.Pose
		p.Arrived(now)
		now = now.Add(6 * time.Second)
	}
}

func TestHoldAndPingPong(t *testing.T) {
	pol := policy.Default().Search
	pol.Hold = policy.Duration(5 * time.Second)
	pol.Presets = []policy.Preset{{Name: "x", Pan: -0.9, Tilt: 0.9}, {Name: "y", Pan: -0.8, Tilt: 0.9, Hold: dur(2 * time.Second)}, {Name: "z", Pan: -0.7, Tilt: 0.9}}
	p := NewPatrol(pol, prof(t))
	now := time.Unix(0, 0)
	var visited []string
	for i := 0; i < 400 && len(visited) < 6; i++ {
		if s, ok := p.Next(now); ok {
			visited = append(visited, s.Name)
			p.Arrived(now)
		}
		now = now.Add(100 * time.Millisecond)
	}
	if got := strings.Join(visited, ","); got != "x,y,z,y,x,y" {
		t.Fatalf("visited %s", got)
	}
}

func TestHomeMode(t *testing.T) {
	pol := policy.Default().Search
	pol.Mode = "home"
	pol.Presets = []policy.Preset{{Pan: -0.9, Tilt: 0.9}}
	pr := prof(t)
	p := NewPatrol(pol, pr)
	s, ok := p.Next(time.Unix(0, 0))
	if !ok || s.Pose != pr.Home {
		t.Fatalf("home mode first stop = %+v", s)
	}
	p.Arrived(time.Unix(0, 0))
	if _, ok := p.Next(time.Unix(3600, 0)); ok {
		t.Fatal("home mode should stay put")
	}
}
