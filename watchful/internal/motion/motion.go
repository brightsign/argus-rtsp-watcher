// Package motion announces camera moves to the argus engine (motion/v1) and
// collects its acknowledgements (motion_ack/v1). See
// docs/DESIGN-motion-feedback.md.
package motion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"watchful/internal/clock"
	"watchful/internal/ptz"
)

// Publisher sends one MQTT message.
type Publisher interface {
	Publish(topic string, qos byte, retained bool, payload []byte) error
}

// Result is the engine's verdict on a move.
type Result string

const (
	Applied  Result = "applied"
	Timeout  Result = "timeout"
	Aborted  Result = "aborted"
	Ignored  Result = "ignored"
	Rejected Result = "rejected"
)

// Ack is a parsed motion_ack/v1 message.
type Ack struct {
	Epoch         uint32     `json:"epoch"`
	Result        Result     `json:"result"`
	TracksShifted int        `json:"tracks_shifted"`
	PausedMS      int64      `json:"paused_ms"`
	DroppedFrames int        `json:"dropped_frames"`
	ShiftPx       [2]float64 `json:"shift_px"`
	Scale         float64    `json:"scale"`
	Reason        string     `json:"reason"`
}

// ParseAck decodes a motion_ack/v1 message.
func ParseAck(b []byte) (Ack, error) {
	var a struct {
		Schema string `json:"schema"`
		Ack
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return Ack{}, fmt.Errorf("motion ack: %w", err)
	}
	if a.Schema != "motion_ack/v1" {
		return Ack{}, fmt.Errorf("motion ack: schema %q", a.Schema)
	}
	switch a.Result {
	case Applied, Timeout, Aborted, Ignored, Rejected:
	default:
		return Ack{}, fmt.Errorf("motion ack: unknown result %q", a.Result)
	}
	return a.Ack, nil
}

// Shift is the image displacement a move causes, for the engine's tracker.
type Shift struct{ DX, DY, Scale float64 }

// Outcome is what happened to one announced move.
type Outcome struct {
	Epoch uint32
	Move  ptz.Move
	Shift Shift
	Ack   *Ack // nil when no ack arrived in time
}

// Applied reports whether the engine shifted its tracks for this move, so
// argus track IDs can be trusted across it.
func (o Outcome) Applied() bool { return o.Ack != nil && o.Ack.Result == Applied }

// Announcer publishes start/end/abort around each move of one camera.
type Announcer struct {
	pub        Publisher
	topic      string
	clk        clock.Clock
	AckTimeout time.Duration

	mu    sync.Mutex
	epoch uint32
	acks  map[uint32]chan Ack
}

// SeedEpoch returns a starting epoch derived from the clock, so a restarted
// Watchful does not reuse epochs the engine has just seen.
func SeedEpoch(now time.Time) uint32 {
	return uint32((now.UnixMilli()/100)%(1<<31)) + 1
}

// NewAnnouncer announces on topic, starting after epoch seed-1.
func NewAnnouncer(pub Publisher, topic string, clk clock.Clock, seed uint32) *Announcer {
	if seed == 0 {
		seed = 1
	}
	return &Announcer{pub: pub, topic: topic, clk: clk, AckTimeout: 1150 * time.Millisecond,
		epoch: seed - 1, acks: map[uint32]chan Ack{}}
}

// LastWill is the payload to register as the MQTT last will on the motion
// topic: an abort of whatever move is active (epoch 0 is a wildcard).
func LastWill() []byte {
	b, _ := json.Marshal(map[string]any{"schema": "motion/v1", "phase": "abort", "reason": "watchful disconnected"})
	return b
}

// HandleAck delivers an ack from the motion_ack topic. Unknown epochs are
// dropped.
func (a *Announcer) HandleAck(payload []byte) error {
	ack, err := ParseAck(payload)
	if err != nil {
		return err
	}
	a.mu.Lock()
	ch := a.acks[ack.Epoch]
	a.mu.Unlock()
	if ch != nil {
		select {
		case ch <- ack:
		default:
		}
	}
	return nil
}

func (a *Announcer) publish(m map[string]any) error {
	m["schema"] = "motion/v1"
	m["source"] = "watchful"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return a.pub.Publish(a.topic, 1, false, b)
}

// Announce runs one camera move bracketed by motion messages:
//  1. publish start with the next epoch and the expected duration;
//  2. run move;
//  3. compute the image shift from the move with shift;
//  4. publish end and wait up to AckTimeout for the engine's ack.
//
// If move fails, an abort is published and the move's error returned. A
// missing ack is not an error: Outcome.Ack is nil and the caller falls back
// to re-matching people by angle.
func (a *Announcer) Announce(ctx context.Context, expect time.Duration,
	move func(context.Context) (ptz.Move, error), shift func(ptz.Move) Shift) (Outcome, error) {

	a.mu.Lock()
	a.epoch++
	if a.epoch == 0 {
		a.epoch = 1
	}
	epoch := a.epoch
	ch := make(chan Ack, 1)
	a.acks[epoch] = ch
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.acks, epoch)
		a.mu.Unlock()
	}()

	out := Outcome{Epoch: epoch}
	if err := a.publish(map[string]any{
		"epoch": epoch, "phase": "start", "t_ms": a.clk.Now().UnixMilli(),
		"expect_ms": max(expect.Milliseconds(), 1),
	}); err != nil {
		return out, fmt.Errorf("motion start: %w", err)
	}

	m, err := move(ctx)
	out.Move = m
	if err != nil {
		reason := err.Error()
		if len(reason) > 200 {
			reason = reason[:200]
		}
		if perr := a.publish(map[string]any{"epoch": epoch, "phase": "abort",
			"t_ms": a.clk.Now().UnixMilli(), "reason": reason}); perr != nil {
			err = errors.Join(err, fmt.Errorf("motion abort: %w", perr))
		}
		return out, err
	}

	out.Shift = shift(m)
	end := m.End
	if end.IsZero() {
		end = a.clk.Now()
	}
	if err := a.publish(map[string]any{
		"epoch": epoch, "phase": "end", "t_ms": end.UnixMilli(),
		"shift_px": []float64{round1(out.Shift.DX), round1(out.Shift.DY)}, "scale": out.Shift.Scale,
	}); err != nil {
		return out, fmt.Errorf("motion end: %w", err)
	}

	timer := time.NewTimer(a.AckTimeout)
	defer timer.Stop()
	select {
	case ack := <-ch:
		out.Ack = &ack
	case <-timer.C:
	case <-ctx.Done():
	}
	return out, nil
}

func round1(v float64) float64 {
	if v < 0 {
		return -float64(int64(-v*10+0.5)) / 10
	}
	return float64(int64(v*10+0.5)) / 10
}
