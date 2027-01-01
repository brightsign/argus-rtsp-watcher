package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"

	"watchful/internal/clock"
	"watchful/internal/ptz"
	"watchful/internal/wconfig"
)

func startBroker(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	srv := mochi.New(&mochi.Options{InlineClient: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_ = srv.AddHook(new(auth.AllowHook), nil)
	if err := srv.AddListener(listeners.NewTCP(listeners.Config{ID: "t", Address: addr})); err != nil {
		t.Fatal(err)
	}
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	time.Sleep(50 * time.Millisecond)
	return addr
}

type collector struct {
	mu   sync.Mutex
	msgs map[string][][]byte
}

func (c *collector) add(topic string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs[topic] = append(c.msgs[topic], append([]byte(nil), b...))
}

func (c *collector) get(topic string) [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]byte(nil), c.msgs[topic]...)
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestRunAgainstBroker runs Watchful against an in-process broker and a fake
// camera, playing the engine: it publishes analytics with one person off to
// the side, expects a framing move announced on the motion topic, acks it,
// and checks Watchful's state and the camera's motion.
func TestRunAgainstBroker(t *testing.T) {
	addr := startBroker(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	os.WriteFile(cfgPath, []byte(`{"streams":[{"id":"ptz","rtsp_url":"rtsp://cam","motion_input":true,
	  "ptz":{"enabled":true,"onvif":"127.0.0.1:1","user":"admin","password":"x"}}]}`), 0o644)

	prof, err := ptz.LoadProfile(wconfig.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	fake := ptz.NewFake(prof, clock.Real{})

	// The test plays the engine.
	col := &collector{msgs: map[string][][]byte{}}
	eng := mqtt.NewClient(mqtt.NewClientOptions().AddBroker("tcp://" + addr).SetClientID("engine"))
	if tok := eng.Connect(); !tok.WaitTimeout(3*time.Second) || tok.Error() != nil {
		t.Fatalf("engine connect: %v", tok.Error())
	}
	defer eng.Disconnect(100)
	eng.Subscribe("bs/argus/ptz/motion", 1, func(_ mqtt.Client, m mqtt.Message) {
		col.add(m.Topic(), m.Payload())
		var msg map[string]any
		json.Unmarshal(m.Payload(), &msg)
		if msg["phase"] == "end" {
			ack := fmt.Sprintf(`{"schema":"motion_ack/v1","epoch":%v,"result":"applied","tracks_shifted":1,"paused_ms":400,"dropped_frames":4,"shift_px":[0,0],"scale":1}`, msg["epoch"])
			eng.Publish("bs/argus/ptz/motion_ack", 1, false, ack)
		}
	}).WaitTimeout(time.Second)
	eng.Subscribe("watchful/ptz/#", 0, func(_ mqtt.Client, m mqtt.Message) { col.add(m.Topic(), m.Payload()) }).WaitTimeout(time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			Broker: addr, TopicPrefix: "bs/argus", ConfigPath: cfgPath, ParkOnExit: true,
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Dial: func(ctx context.Context, cam wconfig.Camera, p *ptz.Profile) (ptz.Camera, error) {
				return fake, nil
			},
		})
	}()

	// Publish analytics at 10 Hz: one person at the right edge, level.
	stop := make(chan struct{})
	go func() {
		seq := 0
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
			}
			seq++
			now := time.Now().UnixMilli()
			motionObj := `"motion":{"state":"idle","epoch":0,"applied_epoch":0,"moves":0},`
			if msgs := col.get("bs/argus/ptz/motion"); len(msgs) > 0 {
				var last map[string]any
				json.Unmarshal(msgs[len(msgs)-1], &last)
				motionObj = fmt.Sprintf(`"motion":{"state":"idle","epoch":%v,"applied_epoch":%v,"moves":1},`, last["epoch"], last["epoch"])
			}
			msg := fmt.Sprintf(`{"schema":"analytics/v7.2","frame_ts":%d,"det_ts":%d,"det_seq":%d,"frame_w":1280,"frame_h":720,%s"tracks":[{"id":7,"bbox":[1000,150,1100,550],"score":0.9,"dwell":3,"enter":false,"exit":false}]}`,
				now, now-50, seq, motionObj)
			eng.Publish("bs/argus/ptz/analytics", 0, false, msg)
		}
	}()
	defer close(stop)

	waitFor(t, "a framing move", 8*time.Second, func() bool {
		for _, m := range fake.Moves() {
			if m.Pan > prof.Home.Pan {
				return true
			}
		}
		return false
	})
	waitFor(t, "motion start and end", 3*time.Second, func() bool { return len(col.get("bs/argus/ptz/motion")) >= 2 })
	phases := []string{}
	for _, b := range col.get("bs/argus/ptz/motion") {
		var m map[string]any
		json.Unmarshal(b, &m)
		phases = append(phases, fmt.Sprint(m["phase"]))
	}
	if phases[0] != "start" || phases[1] != "end" {
		t.Fatalf("motion phases = %v", phases)
	}
	// The camera turned right towards the person (and only towards them).
	if mv := fake.Moves()[0]; mv.Pan <= prof.Home.Pan {
		t.Fatalf("first move %+v did not pan right from home %+v", mv, prof.Home)
	}
	waitFor(t, "a tracking state message", 5*time.Second, func() bool {
		for _, b := range col.get("watchful/ptz/state") {
			if strings.Contains(string(b), `"state":"tracking"`) || strings.Contains(string(b), `"state":"acquiring"`) {
				return true
			}
		}
		return false
	})

	// A rejected and an accepted command.
	eng.Publish("watchful/ptz/cmd", 1, false, `{"cmd":"bogus"}`)
	eng.Publish("watchful/ptz/cmd", 1, false, `{"cmd":"mode","mode":"hold"}`)
	waitFor(t, "hold mode in state", 6*time.Second, func() bool {
		for _, b := range col.get("watchful/ptz/state") {
			if strings.Contains(string(b), `"mode":"hold"`) {
				return true
			}
		}
		return false
	})

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop")
	}
	if last := fake.Pose(); last != prof.Home {
		t.Fatalf("camera not parked at home on exit: %+v", last)
	}
}

func TestRunNeedsAPTZStream(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	os.WriteFile(p, []byte(`{"streams":[{"id":"a"}]}`), 0o644)
	if err := Run(context.Background(), Options{ConfigPath: p}); err == nil {
		t.Fatal("expected an error")
	}
}
