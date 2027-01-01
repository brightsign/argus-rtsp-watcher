package ptz

import "context"

// Status is what the camera reports about its position.
type Status struct {
	Pose   Pose
	Zoom   float64
	Moving bool
}

// Preset is a stored camera position.
type Preset struct {
	Token string
	Name  string
	Pose  Pose
}

// Camera is the low-level PTZ API. Implementations need not be safe for
// concurrent use: the Actor serialises every call.
type Camera interface {
	AbsoluteMove(ctx context.Context, to Pose, speed float64) error
	ContinuousMove(ctx context.Context, panVel, tiltVel float64) error
	Stop(ctx context.Context) error
	Status(ctx context.Context) (Status, error)
	Presets(ctx context.Context) ([]Preset, error)
	GotoPreset(ctx context.Context, token string, speed float64) error
}
