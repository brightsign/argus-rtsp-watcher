// Package control runs Watchful for one PTZ camera: analytics in, attention
// decisions, framing and patrol moves out, each move announced to the engine.
package control

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"time"

	"watchful/internal/attend"
	"watchful/internal/clock"
	"watchful/internal/frame"
	"watchful/internal/iface"
	"watchful/internal/ingest"
	"watchful/internal/motion"
	"watchful/internal/policy"
	"watchful/internal/ptz"
	"watchful/internal/search"
	"watchful/internal/selector"
	"watchful/internal/world"
)

// Mover is the PTZ actor's surface the controller uses.
type Mover interface {
	MoveTo(ctx context.Context, to ptz.Pose) (ptz.Move, error)
	LastPose() (ptz.Pose, bool)
}

// Announcer brackets a move with motion/v1 messages.
type Announcer interface {
	Announce(ctx context.Context, expect time.Duration,
		move func(context.Context) (ptz.Move, error), shift func(ptz.Move) motion.Shift) (motion.Outcome, error)
}

// Publish sends one MQTT message.
type Publish func(topic string, retained bool, payload []byte)

// Config assembles a controller.
type Config struct {
	Camera    string // stream id
	Profile   *ptz.Profile
	Policy    *policy.Policy
	Clock     clock.Clock
	Mover     Mover
	Announcer Announcer // nil when the engine's motion_input is off
	Publish   Publish   // nil to publish nothing
	Settle    time.Duration
	Log       *slog.Logger
}

// Controller is Watchful for one camera. It is not safe for concurrent use:
// the runner calls it from one goroutine.
type Controller struct {
	cfg    Config
	topics iface.Topics
	world  *world.World
	gate   *ingest.Gate
	sel    *selector.Selector
	mach   *attend.Machine
	framer *frame.Framer
	patrol *search.Patrol
	log    *slog.Logger

	lastState    attend.State
	lastStatePub time.Time
	lastStateKey string
	lastMoveEnd  time.Time
	moves        uint64
	applied      uint64
	people       int
}

// New builds a controller.
func New(cfg Config) (*Controller, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	c := &Controller{
		cfg:    cfg,
		topics: iface.TopicsFor(cfg.Camera),
		world:  world.New(cfg.Profile.Lens, world.Config{}),
		gate:   &ingest.Gate{Settle: cfg.Settle},
		log:    cfg.Log.With("camera", cfg.Camera),
	}
	if err := c.SetPolicy(cfg.Policy); err != nil {
		return nil, err
	}
	return c, nil
}

// SetPolicy applies a new policy. Attention memory survives.
func (c *Controller) SetPolicy(pol *policy.Policy) error {
	var mem *selector.Memory
	if c.sel != nil {
		mem = c.sel.Memory()
	}
	framer := frame.New(pol.Frame, c.cfg.Profile)
	sel, err := selector.New(pol, func(cand *world.Candidate) time.Duration {
		return framer.Cost(cand, c.pose())
	}, mem)
	if err != nil {
		return err
	}
	c.cfg.Policy, c.sel, c.framer = pol, sel, framer
	c.patrol = search.NewPatrol(pol.Search, c.cfg.Profile)
	if c.mach == nil {
		c.mach = attend.New(pol, sel)
	} else {
		c.mach.SetPolicy(pol, sel)
	}
	return nil
}

// World exposes the world model (for tests and diagnostics).
func (c *Controller) World() *world.World { return c.world }

// Machine exposes the attention machine (for tests and diagnostics).
func (c *Controller) Machine() *attend.Machine { return c.mach }

// Moves returns how many moves were made and how many the engine applied.
func (c *Controller) Moves() (total, applied uint64) { return c.moves, c.applied }

func (c *Controller) pose() ptz.Pose {
	p, ok := c.cfg.Mover.LastPose()
	if !ok {
		return c.cfg.Profile.Home
	}
	return p
}

// HandleAnalytics folds one analytics message into the world model, if it
// reflects the camera's current pose.
func (c *Controller) HandleAnalytics(a *ingest.Analytics) {
	if v := c.gate.Accept(a); !v.OK {
		c.log.Debug("analytics skipped", "why", v.Reason, "det_seq", a.DetSeq)
		return
	}
	c.people = len(a.Tracks)
	c.world.Update(a, c.cfg.Profile.ToAngle(c.pose()))
}

// HandleCmd applies an operator command.
func (c *Controller) HandleCmd(cmd iface.Cmd) error {
	switch cmd.Cmd {
	case "release":
		c.mach.Release("operator release command")
	case "follow":
		cand := c.world.ByArgus(cmd.ArgusID)
		if cand == nil {
			return fmt.Errorf("argus id %d is not in view", cmd.ArgusID)
		}
		c.mach.Follow(cand.Key)
	case "mode":
		c.mach.SetMode(attend.Mode(cmd.Mode))
	}
	return nil
}

// Tick makes one decision and carries it out. It blocks for the length of
// any move it makes.
func (c *Controller) Tick(ctx context.Context) error {
	now := c.cfg.Clock.Now()
	d := c.mach.Update(now, c.world)
	for _, e := range d.Events {
		c.event(now, e)
	}
	if d.State == attend.Searching && c.lastState != attend.Searching {
		c.patrol.Reset()
	}
	c.lastState = d.State
	c.publishState(now, d)

	switch d.Action {
	case attend.Frame:
		cand := c.world.Get(d.Target)
		if cand == nil || now.Sub(c.lastMoveEnd) < c.cfg.Policy.Frame.MinInterval.D() {
			return nil
		}
		plan := c.framer.Decide(now, cand, c.pose())
		if !plan.Move {
			return nil
		}
		c.log.Info("framing move", "target", cand.Key, "argus_id", cand.ArgusID, "to_pan", plan.To.Pan,
			"to_tilt", plan.To.Tilt, "expect_ms", plan.Expect.Milliseconds(), "why", plan.Reason)
		return c.move(ctx, plan.To, plan.Expect)
	case attend.Patrol:
		stop, ok := c.patrol.Next(now)
		if !ok {
			return nil
		}
		if cur := c.pose(); math.Abs(cur.Pan-stop.Pose.Pan) < 0.004 && math.Abs(cur.Tilt-stop.Pose.Tilt) < 0.004 {
			c.patrol.Arrived(now) // already there
			return nil
		}
		c.log.Info("patrol move", "stop", stop.Name, "to_pan", stop.Pose.Pan, "to_tilt", stop.Pose.Tilt)
		err := c.move(ctx, stop.Pose, c.cfg.Profile.SlewTime(c.pose(), stop.Pose))
		c.patrol.Arrived(c.cfg.Clock.Now())
		return err
	}
	return nil
}

// move runs one camera move, announced to the engine when feedback is on.
func (c *Controller) move(ctx context.Context, to ptz.Pose, expect time.Duration) error {
	from := c.pose()
	var points [][2]float64
	for _, cand := range c.world.Visible() {
		if img, ok := c.framer.Image(from, cand.At); ok {
			points = append(points, img)
		}
	}
	fw, fh := c.world.FrameSize()
	shift := func(m ptz.Move) motion.Shift {
		dx, dy := world.ShiftFor(c.cfg.Profile.Lens, c.cfg.Profile.ToAngle(m.From), c.cfg.Profile.ToAngle(m.To), points, fw, fh)
		return motion.Shift{DX: dx, DY: dy, Scale: 1}
	}
	doMove := func(ctx context.Context) (ptz.Move, error) { return c.cfg.Mover.MoveTo(ctx, to) }

	c.gate.MoveStarted()
	var m ptz.Move
	var err error
	var epoch uint32
	applied := false
	if c.cfg.Announcer != nil {
		var out motion.Outcome
		out, err = c.cfg.Announcer.Announce(ctx, expect, doMove, shift)
		m = out.Move
		if out.Ack != nil {
			epoch = out.Epoch // the engine knows this move: wait for it in analytics
			c.log.Info("motion ack", "epoch", out.Epoch, "result", out.Ack.Result, "tracks_shifted", out.Ack.TracksShifted,
				"paused_ms", out.Ack.PausedMS, "reason", out.Ack.Reason)
		} else if err == nil {
			c.log.Warn("no motion ack from the engine; re-matching people by angle", "epoch", out.Epoch)
		}
		applied = out.Applied()
	} else {
		m, err = doMove(ctx)
	}
	end := m.End
	if end.IsZero() {
		end = c.cfg.Clock.Now()
	}
	c.gate.MoveDone(epoch, end)
	c.world.AfterMove(applied)
	c.mach.NoteMove(end)
	c.lastMoveEnd = end
	if err != nil {
		return fmt.Errorf("move to %+v: %w", to, err)
	}
	c.moves++
	if applied {
		c.applied++
	}
	return nil
}

func (c *Controller) event(now time.Time, e attend.Event) {
	c.log.Info("attention", "event", e.Kind, "key", e.Key, "rule", e.Rule, "reason", e.Reason)
	if c.cfg.Publish == nil {
		return
	}
	ev := iface.NewEvent(c.cfg.Camera, now, e.Kind)
	ev.Key, ev.Rule, ev.Reason = e.Key, e.Rule, e.Reason
	b, _ := json.Marshal(ev)
	c.cfg.Publish(c.topics.Events, false, b)
}

func (c *Controller) publishState(now time.Time, d attend.Decision) {
	if c.cfg.Publish == nil {
		return
	}
	key := fmt.Sprintf("%s|%d|%s|%s", d.State, d.Target, d.Reason, c.mach.Mode())
	if key == c.lastStateKey && now.Sub(c.lastStatePub) < 5*time.Second {
		return
	}
	c.lastStateKey, c.lastStatePub = key, now
	s := iface.NewState(c.cfg.Camera, now)
	s.State, s.Mode, s.Reason, s.People = string(d.State), string(c.mach.Mode()), d.Reason, c.people
	s.MotionFeedback = c.cfg.Announcer != nil
	s.Moves, s.MovesApplied = c.moves, c.applied
	if cand := c.world.Get(d.Target); cand != nil {
		s.Target = &iface.Target{Key: cand.Key, ArgusID: cand.ArgusID, ArgusIDs: cand.ArgusIDs}
	}
	if p, ok := c.cfg.Mover.LastPose(); ok {
		a := c.cfg.Profile.ToAngle(p)
		s.Pose = &iface.Pose{Pan: p.Pan, Tilt: p.Tilt, PanDeg: a.Pan, TiltDeg: a.Tilt}
	}
	b, _ := json.Marshal(s)
	c.cfg.Publish(c.topics.State, true, b)
}
