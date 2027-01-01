// Package sim simulates a scene, a PTZ camera and the argus engine, so the
// whole Watchful loop can run in a unit test without hardware.
package sim

import (
	"encoding/json"
	"math"
	"sync"
	"time"

	"watchful/internal/clock"
	"watchful/internal/geom"
	"watchful/internal/ingest"
	"watchful/internal/motion"
	"watchful/internal/ptz"
)

// Person moves in world angles at constant velocity.
type Person struct {
	ID        int           // ground-truth identity
	Start     geom.Angle    // aim point at Appear
	Vel       geom.Angle    // degrees per second
	Appear    time.Duration // since the start of the simulation
	Leave     time.Duration // 0 = never
	Gaze      bool
	GazeFrom  time.Duration // gaze only after this (with Gaze)
	GazeUntil time.Duration // 0 = forever
	HeightDeg float64       // angular height of the person box (default 30)
}

// At returns the person's aim point at simulation time t.
func (p *Person) At(t time.Duration) geom.Angle {
	s := (t - p.Appear).Seconds()
	return p.Start.Add(p.Vel.Scale(s))
}

// Present reports whether the person is in the scene at t.
func (p *Person) Present(t time.Duration) bool {
	return t >= p.Appear && (p.Leave == 0 || t < p.Leave)
}

func (p *Person) gazing(t time.Duration) bool {
	return p.Gaze && t >= p.GazeFrom && (p.GazeUntil == 0 || t < p.GazeUntil)
}

type moveRec struct {
	start, end time.Time
	from, to   geom.Angle
}

// Engine is a fake argus engine plus the camera's pose timeline. It is the
// motion announcer's Publisher.
type Engine struct {
	Clk      *clock.Fake
	Prof     *ptz.Profile
	Start    time.Time
	People   []*Person
	FrameW   int
	FrameH   int
	Latency  time.Duration // capture to publish
	Settle   time.Duration
	Feedback bool // engine compensates for announced moves
	// CrashOnEpoch: the engine dies during this move: no ack, its tracker
	// restarts (every argus id changes) and it publishes nothing for
	// CrashGap.
	CrashOnEpoch uint32
	CrashGap     time.Duration
	// Ack receives the engine's acks.
	Ack func(payload []byte) error

	mu         sync.Mutex
	moves      []moveRec
	argus      map[int]int
	nextArgus  int
	epoch      uint32
	applied    uint32
	appliedAt  time.Time
	frames     int
	deadUntil  time.Time
	pending    []func()
	churnAfter time.Time
}

// NewEngine builds an engine over a fake clock.
func NewEngine(clk *clock.Fake, prof *ptz.Profile, people ...*Person) *Engine {
	return &Engine{Clk: clk, Prof: prof, Start: clk.Now(), People: people, FrameW: 1280, FrameH: 720,
		Latency: 300 * time.Millisecond, Settle: 150 * time.Millisecond, Feedback: true,
		CrashGap: time.Second, argus: map[int]int{}, nextArgus: 1}
}

// CameraMoved records a move (hook it to ptz.Fake.OnMove).
func (e *Engine) CameraMoved(from, to ptz.Pose) {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.Clk.Now()
	e.moves = append(e.moves, moveRec{start: now, end: now.Add(e.Prof.SlewTime(from, to)),
		from: e.Prof.ToAngle(from), to: e.Prof.ToAngle(to)})
}

// PoseAt returns the camera's world pose at time t (interpolated mid-move).
func (e *Engine) PoseAt(t time.Time) geom.Angle {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.poseAtLocked(t)
}

func (e *Engine) poseAtLocked(t time.Time) geom.Angle {
	pose := e.Prof.ToAngle(e.Prof.Home)
	for _, m := range e.moves {
		switch {
		case !t.Before(m.end):
			pose = m.to
		case !t.Before(m.start):
			k := float64(t.Sub(m.start)) / float64(m.end.Sub(m.start))
			d := m.to.Sub(m.from)
			return m.from.Add(d.Scale(k))
		default:
			return pose
		}
	}
	return pose
}

func (e *Engine) movingAt(t time.Time) bool {
	for _, m := range e.moves {
		if !t.Before(m.start) && t.Before(m.end.Add(e.Settle)) {
			return true
		}
	}
	return false
}

// Publish receives motion/v1 messages from Watchful.
func (e *Engine) Publish(topic string, qos byte, retained bool, payload []byte) error {
	var m struct {
		Epoch uint32     `json:"epoch"`
		Phase string     `json:"phase"`
		Shift [2]float64 `json:"shift_px"`
	}
	if err := json.Unmarshal(payload, &m); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	switch m.Phase {
	case "start":
		e.epoch = m.Epoch
	case "end":
		if m.Epoch == e.CrashOnEpoch {
			e.deadUntil = e.Clk.Now().Add(e.CrashGap)
			e.argus = map[int]int{} // tracker restarts: everyone gets a new id
			e.applied = 0
			return nil
		}
		if !e.Feedback {
			e.churnAfter = e.Clk.Now()
			return nil
		}
		e.applied = m.Epoch
		e.appliedAt = e.Clk.Now().Add(e.Settle)
		ack, _ := json.Marshal(map[string]any{"schema": "motion_ack/v1", "epoch": m.Epoch, "result": "applied",
			"tracks_shifted": len(e.argus), "paused_ms": 500, "dropped_frames": 5, "shift_px": m.Shift, "scale": 1})
		if e.Ack != nil {
			go e.Ack(ack)
		}
	case "abort":
		e.churnAfter = e.Clk.Now()
	}
	return nil
}

// Render produces the analytics message for a frame captured at t, or nil
// when the engine is down.
func (e *Engine) Render(t time.Time) *ingest.Analytics {
	e.mu.Lock()
	defer e.mu.Unlock()
	if t.Before(e.deadUntil) {
		return nil
	}
	if !e.churnAfter.IsZero() && !t.Before(e.churnAfter) {
		// An uncompensated move: the tracker loses everyone.
		e.argus = map[int]int{}
		e.churnAfter = time.Time{}
	}
	e.frames++
	pose := e.poseAtLocked(t)
	st := t.Sub(e.Start)
	a := &ingest.Analytics{Schema: "analytics/v7.1", FrameW: e.FrameW, FrameH: e.FrameH,
		DetTS: t.UnixMilli(), FrameTS: t.UnixMilli(), DetSeq: uint64(e.frames)}
	if e.Feedback {
		a.Schema = "analytics/v7.2"
		state := "idle"
		if e.movingAt(t) {
			state = "moving"
		}
		applied := e.applied
		if t.Before(e.appliedAt) {
			applied = e.applied - 1
		}
		a.Motion = &ingest.Motion{State: state, Epoch: e.epoch, AppliedEpoch: applied}
	}
	for _, p := range e.People {
		if !p.Present(st) {
			continue
		}
		u, v, ok := e.Prof.Lens.ToImage(pose, p.At(st))
		if !ok || math.Abs(u) > 1 || math.Abs(v) > 1 {
			continue
		}
		id, ok := e.argus[p.ID]
		if !ok {
			id = e.nextArgus
			e.nextArgus++
			e.argus[p.ID] = id
		}
		x, y := (u+1)*float64(e.FrameW)/2, (v+1)*float64(e.FrameH)/2
		hdeg := p.HeightDeg
		if hdeg == 0 {
			hdeg = 30
		}
		h := hdeg / e.Prof.Lens.VFOV * float64(e.FrameH)
		top := y - 0.2*h
		tr := ingest.Track{ID: id, BBox: [4]float64{x - 0.2*h, top, x + 0.2*h, top + h}, Score: 0.9,
			Dwell: (st - p.Appear).Seconds()}
		if p.gazing(st) {
			tr.Gaze = &ingest.Gaze{Detected: 1, Time: (st - p.GazeFrom).Seconds()}
		}
		a.Tracks = append(a.Tracks, tr)
	}
	return a
}

// TrueImage returns where person p is in the image (0..1) at time t with the
// camera at rest.
func (e *Engine) TrueImage(p *Person, t time.Time) ([2]float64, bool) {
	pose := e.PoseAt(t)
	u, v, ok := e.Prof.Lens.ToImage(pose, p.At(t.Sub(e.Start)))
	return [2]float64{(u + 1) / 2, (v + 1) / 2}, ok && math.Abs(u) <= 1 && math.Abs(v) <= 1
}

// Announcer returns a motion announcer wired to this engine.
func (e *Engine) Announcer() *motion.Announcer {
	a := motion.NewAnnouncer(e, "bs/argus/ptz/motion", e.Clk, 100)
	a.AckTimeout = 200 * time.Millisecond
	e.Ack = a.HandleAck
	return a
}
