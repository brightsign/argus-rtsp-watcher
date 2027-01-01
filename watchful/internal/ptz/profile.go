// Package ptz talks to pan/tilt cameras: the camera profile (measured limits
// and timings), the ONVIF driver, a serialising actor, and a fake camera.
package ptz

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"watchful/internal/geom"
	"watchful/profiles"
)

// Pose is a camera position in its own normalised ONVIF units.
type Pose struct {
	Pan  float64 `yaml:"pan" json:"pan"`
	Tilt float64 `yaml:"tilt" json:"tilt"`
}

// Profile is everything Watchful knows about one camera model.
type Profile struct {
	Schema string `yaml:"schema"`
	Name   string `yaml:"name"`
	Model  string `yaml:"model"`
	ONVIF  struct {
		ProfileToken string  `yaml:"profile_token"`
		Speed        float64 `yaml:"speed"`
	} `yaml:"onvif"`
	Pan struct {
		Min         float64 `yaml:"min"`
		Max         float64 `yaml:"max"`
		DegPerUnit  float64 `yaml:"deg_per_unit"`
		Ref         float64 `yaml:"ref"`
		SlewDegPerS float64 `yaml:"slew_deg_per_s"`
		OverheadS   float64 `yaml:"overhead_s"`
		// Seam is the mechanical stop: moves never pass it, so a move across
		// it goes the long way round. Nil = no seam (travel is a plain line
		// from Min to Max). With a seam, Min and Max are adjacent headings.
		Seam *float64 `yaml:"seam"`
	} `yaml:"pan"`
	Tilt struct {
		Min        float64 `yaml:"min"`
		Max        float64 `yaml:"max"`
		Level      float64 `yaml:"level"`
		DegPerUnit float64 `yaml:"deg_per_unit"`
		SPerUnit   float64 `yaml:"s_per_unit"`
		OverheadS  float64 `yaml:"overhead_s"`
	} `yaml:"tilt"`
	Behaviour struct {
		AbsoluteMoveBlocks     bool    `yaml:"absolute_move_blocks"`
		StatusBlocksDuringMove bool    `yaml:"status_blocks_during_move"`
		MinSpeed               float64 `yaml:"min_speed"`
	} `yaml:"behaviour"`
	Home Pose      `yaml:"home"`
	Lens geom.Lens `yaml:"lens"`
}

const profileSchema = "watchful-profile/v1"

// ParseProfile decodes and validates a profile. Unknown keys are errors.
func ParseProfile(data []byte) (*Profile, error) {
	var p Profile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("profile: %w", err)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// LoadProfile resolves name as a file path (if it contains a slash or ends in
// .yaml) or as a profile name looked up in dirs and then in the profiles
// bundled with the binary.
func LoadProfile(name string, dirs ...string) (*Profile, error) {
	if name == "" {
		return nil, errors.New("profile: empty name")
	}
	if strings.ContainsRune(name, '/') || strings.HasSuffix(name, ".yaml") {
		data, err := os.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("profile: %w", err)
		}
		return ParseProfile(data)
	}
	if strings.ContainsAny(name, `\.`) {
		return nil, fmt.Errorf("profile: bad name %q", name)
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(d, name+".yaml"))
		if err == nil {
			return ParseProfile(data)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("profile: %w", err)
		}
	}
	data, err := profiles.FS.ReadFile(name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("profile %q not found", name)
	}
	return ParseProfile(data)
}

// Validate checks every field Watchful relies on.
func (p *Profile) Validate() error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("profile %q: "+format, append([]any{p.Name}, a...)...)
	}
	if p.Schema != profileSchema {
		return bad("schema = %q, want %q", p.Schema, profileSchema)
	}
	if p.Name == "" {
		return errors.New("profile: name is required")
	}
	if !(p.Pan.Min < p.Pan.Max) || !(p.Tilt.Min < p.Tilt.Max) {
		return bad("min must be below max on both axes")
	}
	if !(p.Pan.DegPerUnit > 0) || !(p.Tilt.DegPerUnit > 0) {
		return bad("deg_per_unit must be positive")
	}
	if span := (p.Pan.Max - p.Pan.Min) * p.Pan.DegPerUnit; span > 360.5 {
		return bad("pan covers %.0f degrees, more than a full turn", span)
	}
	if !(p.Pan.SlewDegPerS > 0) || !(p.Tilt.SPerUnit > 0) {
		return bad("slew rates must be positive")
	}
	if p.Pan.OverheadS < 0 || p.Tilt.OverheadS < 0 {
		return bad("overheads must not be negative")
	}
	if s := p.Pan.Seam; s != nil && (*s <= p.Pan.Min || *s >= p.Pan.Max) {
		return bad("pan.seam must lie strictly inside pan min..max")
	}
	if p.Tilt.Level < p.Tilt.Min || p.Tilt.Level > p.Tilt.Max {
		return bad("tilt.level must be within tilt min..max")
	}
	if p.ONVIF.Speed <= 0 || p.ONVIF.Speed > 1 || p.Behaviour.MinSpeed < 0 || p.Behaviour.MinSpeed > 1 {
		return bad("speeds must be in (0, 1]")
	}
	if p.ONVIF.Speed < p.Behaviour.MinSpeed {
		return bad("onvif.speed %.2f is below behaviour.min_speed %.2f", p.ONVIF.Speed, p.Behaviour.MinSpeed)
	}
	if p.Clamp(p.Home) != p.Home {
		return bad("home is outside the pan/tilt limits")
	}
	if err := p.Lens.Validate(); err != nil {
		return bad("%v", err)
	}
	return nil
}

// Clamp limits a pose to the camera's range.
func (p *Profile) Clamp(q Pose) Pose {
	return Pose{
		Pan:  math.Max(p.Pan.Min, math.Min(p.Pan.Max, q.Pan)),
		Tilt: math.Max(p.Tilt.Min, math.Min(p.Tilt.Max, q.Tilt)),
	}
}

// ToAngle converts camera units to a world direction.
func (p *Profile) ToAngle(q Pose) geom.Angle {
	return geom.Angle{
		Pan:  geom.WrapDeg((q.Pan - p.Pan.Ref) * p.Pan.DegPerUnit),
		Tilt: (p.Tilt.Level - q.Tilt) * p.Tilt.DegPerUnit,
	}
}

// FromAngle converts a world direction to camera units, clamped to the
// camera's range. clamped reports whether the direction was out of reach.
func (p *Profile) FromAngle(a geom.Angle) (q Pose, clamped bool) {
	pan := p.Pan.Ref + geom.WrapDeg(a.Pan)/p.Pan.DegPerUnit
	// A heading just past one end may be reachable from the other end.
	full := 360 / p.Pan.DegPerUnit
	if pan > p.Pan.Max && pan-full >= p.Pan.Min {
		pan -= full
	} else if pan < p.Pan.Min && pan+full <= p.Pan.Max {
		pan += full
	}
	raw := Pose{Pan: pan, Tilt: p.Tilt.Level - a.Tilt/p.Tilt.DegPerUnit}
	q = p.Clamp(raw)
	const eps = 1e-9
	return q, math.Abs(q.Pan-raw.Pan) > eps || math.Abs(q.Tilt-raw.Tilt) > eps
}

// PhysPan maps a pan value to its position along the camera's physical
// travel, which runs from the seam, through Max = Min, back to the seam.
// Distances along it are what the motor actually turns.
func (p *Profile) PhysPan(pan float64) float64 {
	if p.Pan.Seam == nil {
		return pan
	}
	s := *p.Pan.Seam
	if pan >= s {
		return pan - s
	}
	return pan - s + (p.Pan.Max - p.Pan.Min)
}

// PanTravel is how far, in units, the motor turns between two pan values.
func (p *Profile) PanTravel(from, to float64) float64 {
	return math.Abs(p.PhysPan(to) - p.PhysPan(from))
}

// Detour reports whether a move goes the long way round: its travel exceeds
// the angle between the two headings by more than 20 degrees, because the
// short way passes the seam.
func (p *Profile) Detour(from, to Pose) bool {
	travel := p.PanTravel(from.Pan, to.Pan) * p.Pan.DegPerUnit
	direct := math.Abs(geom.WrapDeg((to.Pan - from.Pan) * p.Pan.DegPerUnit))
	return travel-direct > 20
}

// SlewTime predicts how long a move takes, end to end.
func (p *Profile) SlewTime(from, to Pose) time.Duration {
	const eps = 1e-4
	var panS, tiltS float64
	if d := p.PanTravel(from.Pan, to.Pan); d > eps {
		panS = p.Pan.OverheadS + d*p.Pan.DegPerUnit/p.Pan.SlewDegPerS
	}
	if d := math.Abs(to.Tilt - from.Tilt); d > eps {
		tiltS = p.Tilt.OverheadS + d*p.Tilt.SPerUnit
	}
	return time.Duration(math.Max(panS, tiltS) * float64(time.Second))
}
