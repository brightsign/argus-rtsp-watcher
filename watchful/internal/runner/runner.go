// Package runner wires Watchful to the real world: the watcher's config.json,
// the MQTT broker, and each PTZ camera over ONVIF.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"watchful/internal/clock"
	"watchful/internal/control"
	"watchful/internal/iface"
	"watchful/internal/ingest"
	"watchful/internal/motion"
	"watchful/internal/policy"
	"watchful/internal/ptz"
	"watchful/internal/wconfig"
)

// Options configure a run.
type Options struct {
	Broker      string // host:port
	TopicPrefix string // e.g. bs/argus
	ConfigPath  string
	ProfileDirs []string
	Log         *slog.Logger
	Clock       clock.Clock
	// Dial connects to a camera. Defaults to ONVIF; tests inject a fake.
	Dial func(ctx context.Context, cam wconfig.Camera, prof *ptz.Profile) (ptz.Camera, error)
	// Tick is the decision interval (default 100 ms).
	Tick time.Duration
	// ParkOnExit moves each camera home when Run returns (default true via cmd).
	ParkOnExit bool
}

// Run drives every PTZ stream in the config until ctx is cancelled.
func Run(ctx context.Context, opt Options) error {
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	if opt.Clock == nil {
		opt.Clock = clock.Real{}
	}
	if opt.Dial == nil {
		opt.Dial = DialONVIF
	}
	if opt.Tick <= 0 {
		opt.Tick = 100 * time.Millisecond
	}
	cams, err := wconfig.Load(opt.ConfigPath)
	if err != nil {
		return err
	}
	if len(cams) == 0 {
		return errors.New("no stream in the config has ptz enabled")
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(cams))
	for _, cam := range cams {
		wg.Add(1)
		go func(cam wconfig.Camera) {
			defer wg.Done()
			if err := runCamera(ctx, opt, cam); err != nil && !errors.Is(err, context.Canceled) {
				errs <- fmt.Errorf("stream %s: %w", cam.ID, err)
			}
		}(cam)
	}
	wg.Wait()
	close(errs)
	return errors.Join(drain(errs)...)
}

func drain(ch chan error) []error {
	var out []error
	for e := range ch {
		out = append(out, e)
	}
	return out
}

// DialONVIF connects to a real camera.
func DialONVIF(ctx context.Context, cam wconfig.Camera, prof *ptz.Profile) (ptz.Camera, error) {
	pw, err := cam.Password()
	if err != nil {
		return nil, err
	}
	return ptz.DialONVIF(ctx, cam.PTZ.ONVIF, cam.PTZ.User, pw, prof.ONVIF.ProfileToken)
}

// mqttPub adapts a paho client to motion.Publisher.
type mqttPub struct{ c mqtt.Client }

func (p mqttPub) Publish(topic string, qos byte, retained bool, payload []byte) error {
	if !p.c.IsConnectionOpen() {
		return errors.New("mqtt not connected")
	}
	t := p.c.Publish(topic, qos, retained, payload)
	if !t.WaitTimeout(2 * time.Second) {
		return errors.New("mqtt publish timed out")
	}
	return t.Error()
}

// retry calls fn until it succeeds or ctx ends, backing off to 30 s.
func retry(ctx context.Context, clk clock.Clock, log *slog.Logger, what string, fn func() error) error {
	wait := time.Second
	for {
		err := fn()
		if err == nil {
			return nil
		}
		log.Warn(what+" failed; retrying", "err", err, "in", wait.String())
		if err := clk.Sleep(ctx, wait); err != nil {
			return err
		}
		wait = min(wait*2, 30*time.Second)
	}
}

func runCamera(ctx context.Context, opt Options, cam wconfig.Camera) error {
	log := opt.Log.With("camera", cam.ID)
	clk := opt.Clock
	prof, err := ptz.LoadProfile(cam.PTZ.Profile, opt.ProfileDirs...)
	if err != nil {
		return err
	}
	store, err := policy.NewStore(cam.PTZ.Policy)
	if err != nil {
		return err
	}
	if !cam.Feedback {
		log.Warn("motion_input is off for this stream: the engine will not compensate for camera moves; " +
			"Watchful re-matches people by angle instead")
	}

	var camera ptz.Camera
	if err := retry(ctx, clk, log, "connect to camera", func() error {
		c, err := opt.Dial(ctx, cam, prof)
		camera = c
		return err
	}); err != nil {
		return err
	}
	actor := ptz.NewActor(camera, prof, clk)
	defer actor.Close()
	if err := retry(ctx, clk, log, "read camera position", func() error {
		_, err := actor.Status(ctx)
		return err
	}); err != nil {
		return err
	}

	analyticsTopic := fmt.Sprintf("%s/%s/analytics", opt.TopicPrefix, cam.ID)
	motionTopic := fmt.Sprintf("%s/%s/motion", opt.TopicPrefix, cam.ID)
	ackTopic := fmt.Sprintf("%s/%s/motion_ack", opt.TopicPrefix, cam.ID)
	topics := iface.TopicsFor(cam.ID)

	analytics := make(chan *ingest.Analytics, 64)
	cmds := make(chan iface.Cmd, 8)
	var ann *motion.Announcer

	mo := mqtt.NewClientOptions().
		AddBroker("tcp://" + opt.Broker).
		SetClientID("watchful-" + cam.ID).
		SetCleanSession(true).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(2 * time.Second).
		SetKeepAlive(15 * time.Second).
		SetOrderMatters(false)
	if cam.Feedback {
		// If Watchful dies mid-move, the broker tells the engine to abort.
		mo.SetWill(motionTopic, string(motion.LastWill()), 1, false)
	}
	mo.SetOnConnectHandler(func(c mqtt.Client) {
		log.Info("mqtt connected", "broker", opt.Broker)
		c.Subscribe(analyticsTopic, 0, func(_ mqtt.Client, m mqtt.Message) {
			a, err := ingest.Parse(m.Payload())
			if err != nil {
				log.Debug("bad analytics message", "err", err)
				return
			}
			select {
			case analytics <- a:
			default: // full: drop the oldest, keep the newest
				select {
				case <-analytics:
				default:
				}
				analytics <- a
			}
		})
		if cam.Feedback {
			c.Subscribe(ackTopic, 1, func(_ mqtt.Client, m mqtt.Message) {
				if ann != nil {
					if err := ann.HandleAck(m.Payload()); err != nil {
						log.Warn("bad motion ack", "err", err)
					}
				}
			})
		}
		c.Subscribe(topics.Cmd, 1, func(_ mqtt.Client, m mqtt.Message) {
			cmd, err := iface.ParseCmd(m.Payload())
			if err != nil {
				log.Warn("rejected command", "err", err)
				return
			}
			select {
			case cmds <- cmd:
			default:
				log.Warn("command queue full; dropped", "cmd", cmd.Cmd)
			}
		})
	})
	mo.SetConnectionLostHandler(func(_ mqtt.Client, err error) { log.Warn("mqtt connection lost", "err", err) })
	client := mqtt.NewClient(mo)
	client.Connect() // with ConnectRetry this keeps trying in the background
	defer client.Disconnect(250)

	pub := mqttPub{client}
	if cam.Feedback {
		ann = motion.NewAnnouncer(pub, motionTopic, clk, motion.SeedEpoch(clk.Now()))
		ann.AckTimeout = time.Duration(cam.SettleMS)*time.Millisecond + time.Second
	}
	ccfg := control.Config{
		Camera: cam.ID, Profile: prof, Policy: store.Policy(), Clock: clk, Mover: actor,
		Settle: time.Duration(cam.SettleMS) * time.Millisecond, Log: log,
		Publish: func(topic string, retained bool, payload []byte) {
			if client.IsConnectionOpen() {
				client.Publish(topic, 0, retained, payload)
			}
		},
	}
	if ann != nil {
		ccfg.Announcer = ann
	}
	ctrl, err := control.New(ccfg)
	if err != nil {
		return err
	}
	log.Info("watchful running", "profile", prof.Name, "motion_feedback", cam.Feedback, "policy", cam.PTZ.Policy)

	tick := time.NewTicker(opt.Tick)
	defer tick.Stop()
	lastReload := clk.Now()
	for {
		select {
		case <-ctx.Done():
			if opt.ParkOnExit {
				park(actor, prof, ann, log)
			}
			return ctx.Err()
		case a := <-analytics:
			ctrl.HandleAnalytics(a)
			for more := true; more; {
				select {
				case a := <-analytics:
					ctrl.HandleAnalytics(a)
				default:
					more = false
				}
			}
		case cmd := <-cmds:
			if err := ctrl.HandleCmd(cmd); err != nil {
				log.Warn("command failed", "cmd", cmd.Cmd, "err", err)
			} else {
				log.Info("command applied", "cmd", cmd.Cmd, "argus_id", cmd.ArgusID, "mode", cmd.Mode)
			}
		case <-tick.C:
		}
		if now := clk.Now(); now.Sub(lastReload) > 2*time.Second {
			lastReload = now
			if changed, err := store.Reload(); err != nil {
				log.Error("policy reload failed; keeping the last good policy", "err", err)
			} else if changed {
				if err := ctrl.SetPolicy(store.Policy()); err != nil {
					log.Error("new policy rejected; keeping the last good policy", "err", err)
				} else {
					log.Info("policy reloaded")
				}
			}
		}
		if err := ctrl.Tick(ctx); err != nil {
			if ctx.Err() != nil {
				continue // shutting down; handled at the top of the loop
			}
			log.Warn("move failed", "err", err)
		}
	}
}

// park returns the camera home on shutdown, announcing the move if possible.
func park(actor *ptz.Actor, prof *ptz.Profile, ann *motion.Announcer, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	move := func(ctx context.Context) (ptz.Move, error) { return actor.MoveTo(ctx, prof.Home) }
	var err error
	if ann != nil {
		cur, _ := actor.LastPose()
		ann.AckTimeout = 300 * time.Millisecond
		_, err = ann.Announce(ctx, prof.SlewTime(cur, prof.Home), move, func(ptz.Move) motion.Shift { return motion.Shift{Scale: 1} })
	} else {
		_, err = move(ctx)
	}
	if err != nil {
		log.Warn("could not park the camera", "err", err)
		return
	}
	log.Info("camera parked at home")
}
