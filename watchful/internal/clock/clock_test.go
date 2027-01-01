package clock

import (
	"context"
	"testing"
	"time"
)

func TestFakeSleepAdvances(t *testing.T) {
	t0 := time.Unix(1000, 0)
	f := NewFake(t0)
	if err := f.Sleep(context.Background(), 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := f.Now().Sub(t0); got != 1500*time.Millisecond {
		t.Fatalf("advanced %v", got)
	}
	f.Advance(-time.Second)
	f.Set(t0)
	if got := f.Now().Sub(t0); got != 1500*time.Millisecond {
		t.Fatalf("clock went backwards: %v", got)
	}
}

func TestFakeSleepHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := NewFake(time.Unix(0, 0))
	if err := f.Sleep(ctx, time.Second); err == nil {
		t.Fatal("expected context error")
	}
	if !f.Now().Equal(time.Unix(0, 0)) {
		t.Fatal("cancelled sleep must not advance")
	}
}

func TestRealSleepHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := (Real{}).Sleep(ctx, time.Hour); err == nil {
		t.Fatal("expected context error")
	}
	if time.Since(start) > time.Second {
		t.Fatal("cancelled sleep blocked")
	}
}
