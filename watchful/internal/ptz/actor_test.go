package ptz

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"watchful/internal/clock"
)

func TestActorMoveReportsWindowAndPose(t *testing.T) {
	p := amcrest(t)
	clk := clock.NewFake(time.Unix(1000, 0))
	cam := NewFake(p, clk)
	a := NewActor(cam, p, clk)
	defer a.Close()

	m, err := a.MoveTo(context.Background(), Pose{Pan: -0.9, Tilt: 0.9})
	if err != nil {
		t.Fatal(err)
	}
	if m.From != p.Home || m.To != (Pose{-0.9, 0.9}) {
		t.Fatalf("move = %+v", m)
	}
	if got, want := m.End.Sub(m.Start), p.SlewTime(p.Home, Pose{-0.9, 0.9}); got != want {
		t.Fatalf("move took %v, want %v", got, want)
	}
	if last, ok := a.LastPose(); !ok || last != m.To {
		t.Fatal("last pose not remembered")
	}
}

func TestActorClampsTargets(t *testing.T) {
	p := amcrest(t)
	clk := clock.NewFake(time.Unix(0, 0))
	cam := NewFake(p, clk)
	a := NewActor(cam, p, clk)
	defer a.Close()
	m, err := a.MoveTo(context.Background(), Pose{Pan: 3, Tilt: -2})
	if err != nil {
		t.Fatal(err)
	}
	if m.To != (Pose{1, 0}) {
		t.Fatalf("not clamped: %+v", m.To)
	}
}

func TestActorNeverOverlapsCalls(t *testing.T) {
	p := amcrest(t)
	cam := NewFake(p, clock.Real{})
	// Make moves take real (short) time so overlap would show.
	p2 := *p
	p2.Pan.SlewDegPerS = 20000
	p2.Pan.OverheadS = 0.002
	p2.Tilt.OverheadS = 0.002
	p2.Pan.DeadZonePenaltyS = 0
	cam.prof = &p2
	a := NewActor(cam, &p2, clock.Real{})
	defer a.Close()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			_, _ = a.MoveTo(context.Background(), Pose{Pan: 0.1 + float64(i%5)/10, Tilt: 0.9})
		}(i)
		go func() {
			defer wg.Done()
			_, _ = a.Status(context.Background())
		}()
	}
	wg.Wait()
	if cam.MaxConcurrent() != 1 {
		t.Fatalf("camera saw %d concurrent calls", cam.MaxConcurrent())
	}
}

func TestActorCancelledWhileQueuedNeverReachesCamera(t *testing.T) {
	p := amcrest(t)
	clk := clock.NewFake(time.Unix(0, 0))
	cam := NewFake(p, clk)
	a := NewActor(cam, p, clk)
	defer a.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.MoveTo(ctx, Pose{0.5, 0.9}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(cam.Moves()) != 0 {
		t.Fatal("cancelled move reached the camera")
	}
}

func TestActorPropagatesErrorsAndCloses(t *testing.T) {
	p := amcrest(t)
	clk := clock.NewFake(time.Unix(0, 0))
	cam := NewFake(p, clk)
	a := NewActor(cam, p, clk)
	boom := errors.New("boom")
	cam.FailNext(boom)
	if _, err := a.MoveTo(context.Background(), Pose{0.5, 0.9}); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	a.Close()
	a.Close() // idempotent
	if _, err := a.Status(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("err after close = %v", err)
	}
}

// pollingCam reports Moving for a few polls, like a non-blocking camera.
type pollingCam struct {
	*Fake
	polls int
}

func (c *pollingCam) Status(ctx context.Context) (Status, error) {
	s, err := c.Fake.Status(ctx)
	if c.polls > 0 {
		c.polls--
		s.Moving = true
	}
	return s, err
}

func TestActorPollsNonBlockingCamera(t *testing.T) {
	p := amcrest(t)
	p2 := *p
	p2.Behaviour.AbsoluteMoveBlocks = false
	clk := clock.NewFake(time.Unix(0, 0))
	cam := &pollingCam{Fake: NewFake(&p2, clk)}
	a := NewActor(cam, &p2, clk)
	defer a.Close()
	if _, err := a.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	cam.polls = 3
	if _, err := a.MoveTo(context.Background(), Pose{0.5, 0.9}); err != nil {
		t.Fatal(err)
	}
	if cam.polls != 0 {
		t.Fatal("actor returned before the camera reported idle")
	}
}
