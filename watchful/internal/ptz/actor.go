package ptz

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"watchful/internal/clock"
)

// Move is the outcome of one MoveTo.
type Move struct {
	From, To Pose      // pose before, and the pose read back after
	Start    time.Time // when the move was sent
	End      time.Time // when the camera reported it done
}

// Actor owns one camera: every call runs on its goroutine, in order. The
// Amcrest holds GetStatus until a move finishes and misbehaves with
// overlapping requests, so nothing may talk to the camera except through here.
type Actor struct {
	cam  Camera
	prof *Profile
	clk  clock.Clock
	reqs chan func()
	done chan struct{}

	mu   sync.Mutex
	last Pose
	ok   bool // last is known
}

var ErrClosed = errors.New("ptz actor closed")

// NewActor starts the actor goroutine. Close stops it.
func NewActor(cam Camera, prof *Profile, clk clock.Clock) *Actor {
	a := &Actor{cam: cam, prof: prof, clk: clk, reqs: make(chan func()), done: make(chan struct{})}
	go a.loop()
	return a
}

func (a *Actor) loop() {
	for {
		select {
		case fn := <-a.reqs:
			fn()
		case <-a.done:
			return
		}
	}
}

// Close stops accepting calls. A call in progress finishes first.
func (a *Actor) Close() {
	select {
	case <-a.done:
	default:
		close(a.done)
	}
}

// do runs fn on the actor goroutine and waits for it.
func (a *Actor) do(ctx context.Context, fn func(context.Context) error) error {
	errc := make(chan error, 1)
	job := func() {
		if err := ctx.Err(); err != nil {
			errc <- err // cancelled while queued: never touch the camera
			return
		}
		errc <- fn(ctx)
	}
	select {
	case a.reqs <- job:
	case <-ctx.Done():
		return ctx.Err()
	case <-a.done:
		return ErrClosed
	}
	return <-errc
}

// LastPose returns the most recent pose read from the camera.
func (a *Actor) LastPose() (Pose, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last, a.ok
}

func (a *Actor) remember(p Pose) {
	a.mu.Lock()
	a.last, a.ok = p, true
	a.mu.Unlock()
}

// Status reads the camera's position.
func (a *Actor) Status(ctx context.Context) (Status, error) {
	var s Status
	err := a.do(ctx, func(ctx context.Context) error {
		var err error
		s, err = a.cam.Status(ctx)
		if err == nil {
			a.remember(s.Pose)
		}
		return err
	})
	return s, err
}

// MoveTo moves to pose (clamped to the profile's limits) and returns once the
// camera has stopped, with the pose read back.
func (a *Actor) MoveTo(ctx context.Context, to Pose) (Move, error) {
	to = a.prof.Clamp(to)
	var m Move
	err := a.do(ctx, func(ctx context.Context) error {
		from, ok := a.LastPose()
		if !ok {
			s, err := a.cam.Status(ctx)
			if err != nil {
				return fmt.Errorf("status before move: %w", err)
			}
			from = s.Pose
		}
		m.From = from
		m.Start = a.clk.Now()
		if err := a.cam.AbsoluteMove(ctx, to, a.prof.ONVIF.Speed); err != nil {
			return fmt.Errorf("move: %w", err)
		}
		if !a.prof.Behaviour.AbsoluteMoveBlocks {
			if err := a.waitIdle(ctx, a.prof.SlewTime(from, to)); err != nil {
				return err
			}
		}
		s, err := a.cam.Status(ctx)
		if err != nil {
			return fmt.Errorf("status after move: %w", err)
		}
		m.End = a.clk.Now()
		m.To = s.Pose
		a.remember(s.Pose)
		return nil
	})
	return m, err
}

// waitIdle polls a camera whose moves return immediately until it stops.
func (a *Actor) waitIdle(ctx context.Context, expect time.Duration) error {
	deadline := a.clk.Now().Add(2*expect + 2*time.Second)
	for {
		s, err := a.cam.Status(ctx)
		if err != nil {
			return fmt.Errorf("status while moving: %w", err)
		}
		if !s.Moving {
			return nil
		}
		if a.clk.Now().After(deadline) {
			return errors.New("camera still moving past its expected slew time")
		}
		if err := a.clk.Sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

// Stop halts any continuous motion.
func (a *Actor) Stop(ctx context.Context) error {
	return a.do(ctx, func(ctx context.Context) error { return a.cam.Stop(ctx) })
}

// Presets lists the camera's stored positions.
func (a *Actor) Presets(ctx context.Context) ([]Preset, error) {
	var ps []Preset
	err := a.do(ctx, func(ctx context.Context) error {
		var err error
		ps, err = a.cam.Presets(ctx)
		return err
	})
	return ps, err
}

// Profile returns the camera profile the actor was built with.
func (a *Actor) Profile() *Profile { return a.prof }
