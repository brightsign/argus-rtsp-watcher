package ptz

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"watchful/internal/clock"
)

// Fake is an in-memory camera that moves with the profile's timings on a
// clock. With a clock.Fake a move "takes" its slew time instantly.
type Fake struct {
	prof  *Profile
	clk   clock.Clock
	mu    sync.Mutex
	pose  Pose
	moves []Pose
	fail  error

	inflight    atomic.Int32
	maxInflight atomic.Int32
	// OnMove, if set, is called with the start and end pose of every move
	// while the camera is "moving" (before the clock advances past the end).
	OnMove func(from, to Pose)
}

// NewFake returns a fake camera parked at the profile's home pose.
func NewFake(p *Profile, clk clock.Clock) *Fake { return &Fake{prof: p, clk: clk, pose: p.Home} }

// FailNext makes the next call return err.
func (f *Fake) FailNext(err error) { f.mu.Lock(); f.fail = err; f.mu.Unlock() }

// Pose returns the camera's current pose.
func (f *Fake) Pose() Pose { f.mu.Lock(); defer f.mu.Unlock(); return f.pose }

// Moves returns every pose the camera was asked to move to.
func (f *Fake) Moves() []Pose {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Pose(nil), f.moves...)
}

// MaxConcurrent reports the most calls that were ever in flight at once.
func (f *Fake) MaxConcurrent() int { return int(f.maxInflight.Load()) }

func (f *Fake) enter() func() {
	n := f.inflight.Add(1)
	for {
		m := f.maxInflight.Load()
		if n <= m || f.maxInflight.CompareAndSwap(m, n) {
			break
		}
	}
	return func() { f.inflight.Add(-1) }
}

func (f *Fake) takeFail() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.fail
	f.fail = nil
	return err
}

func (f *Fake) AbsoluteMove(ctx context.Context, to Pose, speed float64) error {
	defer f.enter()()
	if err := f.takeFail(); err != nil {
		return err
	}
	if speed < f.prof.Behaviour.MinSpeed {
		return nil // the real camera silently ignores too-slow moves
	}
	to = f.prof.Clamp(to)
	f.mu.Lock()
	from := f.pose
	f.moves = append(f.moves, to)
	f.mu.Unlock()
	if f.OnMove != nil {
		f.OnMove(from, to)
	}
	if err := f.clk.Sleep(ctx, f.prof.SlewTime(from, to)); err != nil {
		return err
	}
	f.mu.Lock()
	f.pose = to
	f.mu.Unlock()
	return nil
}

func (f *Fake) ContinuousMove(ctx context.Context, panVel, tiltVel float64) error {
	defer f.enter()()
	return f.takeFail()
}

func (f *Fake) Stop(ctx context.Context) error {
	defer f.enter()()
	return f.takeFail()
}

func (f *Fake) Status(ctx context.Context) (Status, error) {
	defer f.enter()()
	if err := f.takeFail(); err != nil {
		return Status{}, err
	}
	return Status{Pose: f.Pose()}, nil
}

func (f *Fake) Presets(ctx context.Context) ([]Preset, error) {
	defer f.enter()()
	return nil, f.takeFail()
}

func (f *Fake) GotoPreset(ctx context.Context, token string, speed float64) error {
	defer f.enter()()
	if err := f.takeFail(); err != nil {
		return err
	}
	return errors.New("fake camera has no presets")
}
