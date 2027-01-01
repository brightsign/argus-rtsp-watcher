// Command watchful follows people with a PTZ camera, driven by argus
// analytics over MQTT. See docs/DESIGN-watchful.md.
//
//	watchful run             --config config.json [--profiles dir] [--mqtt host:port] [--topic-prefix bs/argus]
//	watchful probe           --config config.json --stream ID
//	watchful calibrate       --config config.json --stream ID [--write profile.yaml]
//	watchful validate-policy POLICY.yaml [--replay capture.txt] [--profile NAME]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"gopkg.in/yaml.v3"

	"watchful/internal/calib"
	"watchful/internal/clock"
	"watchful/internal/ingest"
	"watchful/internal/policy"
	"watchful/internal/probe"
	"watchful/internal/ptz"
	"watchful/internal/replay"
	"watchful/internal/runner"
	"watchful/internal/selector"
	"watchful/internal/wconfig"
)

const usage = `usage:
  watchful run             --config config.json [--profiles DIR] [--mqtt host:port] [--topic-prefix bs/argus] [--log-level info]
  watchful probe           --config config.json --stream ID [--profiles DIR]
  watchful calibrate       --config config.json --stream ID [--profiles DIR] [--mqtt host:port] [--topic-prefix bs/argus] [--write FILE]
  watchful validate-policy POLICY.yaml [--replay CAPTURE] [--profile NAME] [--profiles DIR]
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "probe":
		err = cmdProbe(ctx, os.Args[2:])
	case "calibrate":
		err = cmdCalibrate(ctx, os.Args[2:])
	case "validate-policy":
		err = cmdValidate(os.Args[2:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "watchful:", err)
		os.Exit(1)
	}
}

type common struct {
	config, profiles, broker, prefix, stream, logLevel string
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.config, "config", "", "the watcher's config.json")
	fs.StringVar(&c.profiles, "profiles", "", "directory of camera profiles (bundled profiles are the fallback)")
	fs.StringVar(&c.broker, "mqtt", "127.0.0.1:1883", "MQTT broker host:port")
	fs.StringVar(&c.prefix, "topic-prefix", "bs/argus", "argus topic prefix")
	fs.StringVar(&c.stream, "stream", "", "stream id with a ptz block")
	fs.StringVar(&c.logLevel, "log-level", "info", "debug, info, warn or error")
}

func (c *common) camera() (wconfig.Camera, *ptz.Profile, error) {
	if c.config == "" || c.stream == "" {
		return wconfig.Camera{}, nil, errors.New("--config and --stream are required")
	}
	cams, err := wconfig.Load(c.config)
	if err != nil {
		return wconfig.Camera{}, nil, err
	}
	for _, cam := range cams {
		if cam.ID == c.stream {
			prof, err := ptz.LoadProfile(cam.PTZ.Profile, c.profiles)
			return cam, prof, err
		}
	}
	return wconfig.Camera{}, nil, fmt.Errorf("stream %q has no enabled ptz block in %s", c.stream, c.config)
}

func logger(level string) *slog.Logger {
	var l slog.Level
	if err := l.UnmarshalText([]byte(level)); err != nil {
		l = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: l}))
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	var c common
	c.register(fs)
	fs.Parse(args)
	if c.config == "" {
		return errors.New("--config is required")
	}
	log := logger(c.logLevel)
	slog.SetDefault(log)
	return runner.Run(ctx, runner.Options{
		Broker: c.broker, TopicPrefix: c.prefix, ConfigPath: c.config,
		ProfileDirs: []string{c.profiles}, Log: log, ParkOnExit: true,
	})
}

func cmdProbe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	var c common
	c.register(fs)
	fs.Parse(args)
	cam, prof, err := c.camera()
	if err != nil {
		return err
	}
	dev, err := runner.DialONVIF(ctx, cam, prof)
	if err != nil {
		return err
	}
	fmt.Printf("probing %s (%s) at %s; the camera will move and then return\n", cam.ID, prof.Name, cam.PTZ.ONVIF)
	r, err := probe.Run(ctx, dev, prof, clock.Real{}, os.Stdout)
	if err != nil {
		return err
	}
	probe.Report(os.Stdout, r, prof)
	return nil
}

func cmdCalibrate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("calibrate", flag.ExitOnError)
	var c common
	c.register(fs)
	write := fs.String("write", "", "write the calibrated profile to this file")
	fs.Parse(args)
	cam, prof, err := c.camera()
	if err != nil {
		return err
	}
	if cam.Feedback {
		fmt.Println("warning: motion_input is on for this stream; turn it off while calibrating so the engine does not shift boxes")
	}
	dev, err := runner.DialONVIF(ctx, cam, prof)
	if err != nil {
		return err
	}
	actor := ptz.NewActor(dev, prof, clock.Real{})
	defer actor.Close()
	st, err := actor.Status(ctx)
	if err != nil {
		return err
	}

	msgs := make(chan *ingest.Analytics, 64)
	cl := mqtt.NewClient(mqtt.NewClientOptions().AddBroker("tcp://" + c.broker).SetClientID("watchful-calibrate-" + cam.ID))
	if t := cl.Connect(); !t.WaitTimeout(5*time.Second) || t.Error() != nil {
		return fmt.Errorf("mqtt connect: %v", t.Error())
	}
	defer cl.Disconnect(100)
	cl.Subscribe(fmt.Sprintf("%s/%s/analytics", c.prefix, cam.ID), 0, func(_ mqtt.Client, m mqtt.Message) {
		if a, err := ingest.Parse(m.Payload()); err == nil {
			select {
			case msgs <- a:
			default:
			}
		}
	}).WaitTimeout(2 * time.Second)

	observe := func(ctx context.Context) (float64, float64, error) {
		since := time.Now()
		var su, sv float64
		n := 0
		deadline := time.After(6 * time.Second)
		for n < 5 {
			select {
			case <-ctx.Done():
				return 0, 0, ctx.Err()
			case <-deadline:
				return 0, 0, calib.ErrNoPerson
			case a := <-msgs:
				if a.DetTime().Before(since) || len(a.Tracks) != 1 {
					continue
				}
				b := a.Tracks[0].BBox
				su += 2*((b[0]+b[2])/2)/float64(a.FrameW) - 1
				sv += 2*((b[1]+b[3])/2)/float64(a.FrameH) - 1
				n++
			}
		}
		return su / 5, sv / 5, nil
	}
	fmt.Println("calibrating: one person must stand still in view for about a minute")
	lens, err := calib.Run(ctx, actor, observe, prof, st.Pose, clock.Real{}, 1500*time.Millisecond, os.Stdout)
	if err != nil {
		return err
	}
	prof.Lens = lens
	out, _ := yaml.Marshal(map[string]any{"lens": lens})
	fmt.Printf("\nfitted lens:\n%s", out)
	if *write != "" {
		full, err := yaml.Marshal(prof)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*write, full, 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", *write)
	}
	return nil
}

func cmdValidate(args []string) error {
	fs := flag.NewFlagSet("validate-policy", flag.ExitOnError)
	rep := fs.String("replay", "", "recorded MQTT (mosquitto_sub -v output or JSON lines) to replay")
	profName := fs.String("profile", wconfig.DefaultProfile, "camera profile name or file")
	profDir := fs.String("profiles", "", "directory of camera profiles")
	// Accept the policy file before or after the flags.
	var file string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		file, args = args[0], args[1:]
	}
	fs.Parse(args)
	if file == "" && fs.NArg() > 0 {
		file = fs.Arg(0)
	}
	if file == "" {
		return errors.New("usage: watchful validate-policy POLICY.yaml [--replay CAPTURE]")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	pol, err := policy.Parse(data)
	if err != nil {
		return err
	}
	if _, err := selector.Compile(pol.Selector.Filter); err != nil {
		return err
	}
	prof, err := ptz.LoadProfile(*profName, *profDir)
	if err != nil {
		return err
	}
	fmt.Printf("%s: valid (%s)\n", file, policy.Schema)
	if *rep == "" {
		return nil
	}
	f, err := os.Open(*rep)
	if err != nil {
		return err
	}
	defer f.Close()
	sum, err := replay.Run(f, os.Stdout, pol, prof, prof.Home)
	if err != nil {
		return err
	}
	fmt.Printf("\nreplayed %d analytics messages (%d unreadable), %d decisions, events %v\n",
		sum.Messages, sum.Skipped, sum.Decisions, sum.Events)
	return nil
}
