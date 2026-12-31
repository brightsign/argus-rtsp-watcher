// Package policy is the watchful/v1 policy: who to watch, when to let go,
// how to frame them, and where to look when nobody is interesting
// (DESIGN-watchful sections 6-8).
package policy

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration written as "5s", "250ms" or "1m".
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(strings.TrimSpace(n.Value))
	if err != nil {
		return fmt.Errorf("line %d: %q is not a duration like 5s or 250ms", n.Line, n.Value)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// Weights scale each normalised selector feature (DESIGN-watchful 7.1).
type Weights struct {
	Gaze       float64 `yaml:"gaze"`
	GazeTime   float64 `yaml:"gaze_time"`
	Dwell      float64 `yaml:"dwell"`
	InZone     float64 `yaml:"in_zone"`
	Near       float64 `yaml:"near"`
	Central    float64 `yaml:"central"`
	Entering   float64 `yaml:"entering"`
	Moving     float64 `yaml:"moving"`
	Confidence float64 `yaml:"confidence"`
	Novelty    float64 `yaml:"novelty"`
	Stickiness float64 `yaml:"stickiness"`
}

type Selector struct {
	Filter       string   `yaml:"filter"`
	Weights      Weights  `yaml:"weights"`
	SwitchMargin float64  `yaml:"switch_margin"`
	MinAttend    Duration `yaml:"min_attend"`
	Cooldown     Duration `yaml:"cooldown"`
}

type Attention struct {
	AcquireTimeout Duration `yaml:"acquire_timeout"`
	LostGrace      Duration `yaml:"lost_grace"`
	MaxAttend      Duration `yaml:"max_attend"`   // 0 = no limit
	IdleRelease    Duration `yaml:"idle_release"` // 0 = never
	ExitRelease    bool     `yaml:"exit_release"`
	RequireZone    bool     `yaml:"require_zone"`
}

type Frame struct {
	Target      [2]float64 `yaml:"target"`   // where the aim point should sit, 0..1 (x, y)
	Deadband    [2]float64 `yaml:"deadband"` // half-size of the comfort box, fraction of frame
	Latency     Duration   `yaml:"latency"`  // capture-to-command delay to lead by
	EdgeMargin  float64    `yaml:"edge_margin"`
	MinInterval Duration   `yaml:"min_interval"` // least time between two framing moves
}

// Preset is a search position in camera units.
type Preset struct {
	Name string    `yaml:"name"`
	Pan  float64   `yaml:"pan"`
	Tilt float64   `yaml:"tilt"`
	Hold *Duration `yaml:"hold"`
}

type Search struct {
	Mode          string   `yaml:"mode"` // "patrol" or "home"
	Hold          Duration `yaml:"hold"`
	Presets       []Preset `yaml:"presets"`
	AllowDeadZone bool     `yaml:"allow_dead_zone"`
}

// Policy is a complete, validated watchful/v1 policy.
type Policy struct {
	Schema    string    `yaml:"schema"`
	Selector  Selector  `yaml:"selector"`
	Attention Attention `yaml:"attention"`
	Frame     Frame     `yaml:"frame"`
	Search    Search    `yaml:"search"`
}

const Schema = "watchful/v1"

// Default returns the built-in policy: prefer people looking at the display,
// then people staying, then people close by.
func Default() *Policy {
	return &Policy{
		Schema: Schema,
		Selector: Selector{
			Weights: Weights{Gaze: 3, GazeTime: 1, Dwell: 1, Near: 0.5, Central: 0.5,
				Confidence: 0.5, Novelty: 1.5, Stickiness: 2},
			SwitchMargin: 0.25,
			MinAttend:    Duration(5 * time.Second),
			Cooldown:     Duration(30 * time.Second),
		},
		Attention: Attention{
			AcquireTimeout: Duration(4 * time.Second),
			LostGrace:      Duration(3 * time.Second),
			MaxAttend:      Duration(60 * time.Second),
			IdleRelease:    Duration(20 * time.Second),
			ExitRelease:    true,
		},
		Frame: Frame{
			Target:      [2]float64{0.5, 0.33},
			Deadband:    [2]float64{0.12, 0.10},
			Latency:     Duration(400 * time.Millisecond),
			EdgeMargin:  0.12,
			MinInterval: Duration(300 * time.Millisecond),
		},
		Search: Search{Mode: "patrol", Hold: Duration(5 * time.Second)},
	}
}

// Parse decodes a policy over the defaults: keys left out keep their default
// value; unknown keys are errors.
func Parse(data []byte) (*Policy, error) {
	p := Default()
	p.Schema = "" // a policy file must say which schema it is written for
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(p); err != nil {
		return nil, fmt.Errorf("policy: %w", err)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func inRange(name string, v, lo, hi float64) error {
	if math.IsNaN(v) || v < lo || v > hi {
		return fmt.Errorf("policy: %s = %g is out of range [%g, %g]", name, v, lo, hi)
	}
	return nil
}

func durRange(name string, d Duration, lo, hi time.Duration) error {
	if d.D() < lo || d.D() > hi {
		return fmt.Errorf("policy: %s = %v is out of range [%v, %v]", name, d.D(), lo, hi)
	}
	return nil
}

// Validate checks every bound. The filter expression is compiled by the
// selector, which reports its errors.
func (p *Policy) Validate() error {
	if p.Schema != Schema {
		return fmt.Errorf("policy: schema = %q, want %q", p.Schema, Schema)
	}
	w := p.Selector.Weights
	for name, v := range map[string]float64{
		"gaze": w.Gaze, "gaze_time": w.GazeTime, "dwell": w.Dwell, "in_zone": w.InZone, "near": w.Near,
		"central": w.Central, "entering": w.Entering, "moving": w.Moving, "confidence": w.Confidence,
		"novelty": w.Novelty, "stickiness": w.Stickiness,
	} {
		if err := inRange("selector.weights."+name, v, -10, 10); err != nil {
			return err
		}
	}
	if len(p.Selector.Filter) > 1000 {
		return errors.New("policy: selector.filter is longer than 1000 characters")
	}
	checks := []error{
		inRange("selector.switch_margin", p.Selector.SwitchMargin, 0, 10),
		durRange("selector.min_attend", p.Selector.MinAttend, 0, 10*time.Minute),
		durRange("selector.cooldown", p.Selector.Cooldown, 0, time.Hour),
		durRange("attention.acquire_timeout", p.Attention.AcquireTimeout, 500*time.Millisecond, 30*time.Second),
		durRange("attention.lost_grace", p.Attention.LostGrace, 200*time.Millisecond, time.Minute),
		durRange("attention.max_attend", p.Attention.MaxAttend, 0, time.Hour),
		durRange("attention.idle_release", p.Attention.IdleRelease, 0, time.Hour),
		inRange("frame.target[0]", p.Frame.Target[0], 0.1, 0.9),
		inRange("frame.target[1]", p.Frame.Target[1], 0.1, 0.9),
		inRange("frame.deadband[0]", p.Frame.Deadband[0], 0.02, 0.45),
		inRange("frame.deadband[1]", p.Frame.Deadband[1], 0.02, 0.45),
		durRange("frame.latency", p.Frame.Latency, 0, 3*time.Second),
		inRange("frame.edge_margin", p.Frame.EdgeMargin, 0, 0.45),
		durRange("frame.min_interval", p.Frame.MinInterval, 0, 10*time.Second),
		durRange("search.hold", p.Search.Hold, time.Second, 10*time.Minute),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	if p.Attention.MaxAttend != 0 && p.Attention.MaxAttend < p.Selector.MinAttend {
		return errors.New("policy: attention.max_attend must not be shorter than selector.min_attend")
	}
	if p.Search.Mode != "patrol" && p.Search.Mode != "home" {
		return fmt.Errorf("policy: search.mode = %q, want patrol or home", p.Search.Mode)
	}
	if len(p.Search.Presets) > 32 {
		return errors.New("policy: at most 32 search presets")
	}
	for i, pr := range p.Search.Presets {
		if err := inRange(fmt.Sprintf("search.presets[%d].pan", i), pr.Pan, -1, 1); err != nil {
			return err
		}
		if err := inRange(fmt.Sprintf("search.presets[%d].tilt", i), pr.Tilt, -1, 1); err != nil {
			return err
		}
		if pr.Hold != nil {
			if err := durRange(fmt.Sprintf("search.presets[%d].hold", i), *pr.Hold, time.Second, 10*time.Minute); err != nil {
				return err
			}
		}
	}
	return nil
}

// Store holds the active policy and reloads it from a file, keeping the last
// good policy when a reload fails.
type Store struct {
	path    string
	mu      sync.Mutex
	cur     *Policy
	lastErr error
	modTime time.Time
	size    int64
}

// NewStore loads path (or the default policy when path is empty). A broken
// file at startup is an error: there is no last good policy yet.
func NewStore(path string) (*Store, error) {
	s := &Store{path: path, cur: Default()}
	if path == "" {
		return s, nil
	}
	if _, err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Policy returns the active policy.
func (s *Store) Policy() *Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur
}

// Reload re-reads the file if it changed. On error the previous policy stays
// active and the error is returned.
func (s *Store) Reload() (changed bool, err error) {
	if s.path == "" {
		return false, nil
	}
	st, err := os.Stat(s.path)
	if err != nil {
		return false, s.fail(err)
	}
	s.mu.Lock()
	same := st.ModTime().Equal(s.modTime) && st.Size() == s.size
	s.mu.Unlock()
	if same {
		return false, nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return false, s.fail(err)
	}
	p, err := Parse(data)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modTime, s.size = st.ModTime(), st.Size()
	if err != nil {
		s.lastErr = err
		return false, err
	}
	s.cur, s.lastErr = p, nil
	return true, nil
}

func (s *Store) fail(err error) error {
	s.mu.Lock()
	s.lastErr = err
	s.mu.Unlock()
	return err
}
