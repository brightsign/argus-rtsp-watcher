package motion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"watchful/internal/clock"
	"watchful/internal/ptz"
)

type rec struct {
	mu   sync.Mutex
	msgs []map[string]any
	// onPublish runs after each publish (outside the lock).
	onPublish func(m map[string]any)
	fail      bool
}

func (r *rec) Publish(topic string, qos byte, retained bool, payload []byte) error {
	if r.fail {
		return errors.New("broker down")
	}
	if topic != "bs/argus/ptz/motion" || qos != 1 || retained {
		return fmt.Errorf("bad publish %s qos=%d retained=%v", topic, qos, retained)
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return err
	}
	r.mu.Lock()
	r.msgs = append(r.msgs, m)
	r.mu.Unlock()
	if r.onPublish != nil {
		r.onPublish(m)
	}
	return nil
}

func (r *rec) phases() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, m := range r.msgs {
		out = append(out, fmt.Sprint(m["phase"]))
	}
	return out
}

func okMove(clk *clock.Fake) func(context.Context) (ptz.Move, error) {
	return func(ctx context.Context) (ptz.Move, error) {
		start := clk.Now()
		clk.Advance(800 * time.Millisecond)
		return ptz.Move{From: ptz.Pose{Pan: 0}, To: ptz.Pose{Pan: 0.1}, Start: start, End: clk.Now()}, nil
	}
}

func fixedShift(ptz.Move) Shift { return Shift{DX: -123.46, DY: 4, Scale: 1} }

func ackJSON(epoch uint32, result string) []byte {
	return []byte(fmt.Sprintf(`{"schema":"motion_ack/v1","epoch":%d,"result":"%s","tracks_shifted":2,"paused_ms":900,"dropped_frames":8,"shift_px":[-123.5,4],"scale":1}`, epoch, result))
}

func TestAnnounceOrderAndContent(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
	r := &rec{}
	a := NewAnnouncer(r, "bs/argus/ptz/motion", clk, 41)
	r.onPublish = func(m map[string]any) {
		if m["phase"] == "end" {
			go a.HandleAck(ackJSON(uint32(m["epoch"].(float64)), "applied"))
		}
	}
	out, err := a.Announce(context.Background(), 900*time.Millisecond, okMove(clk), fixedShift)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.phases(); len(got) != 2 || got[0] != "start" || got[1] != "end" {
		t.Fatalf("phases = %v", got)
	}
	start, end := r.msgs[0], r.msgs[1]
	if start["epoch"] != 41.0 || end["epoch"] != 41.0 || out.Epoch != 41 {
		t.Fatalf("epochs: start %v end %v out %v", start["epoch"], end["epoch"], out.Epoch)
	}
	if start["schema"] != "motion/v1" || start["expect_ms"] != 900.0 || start["t_ms"] != 1_700_000_000_000.0 {
		t.Fatalf("start = %v", start)
	}
	if end["t_ms"] != 1_700_000_000_800.0 {
		t.Fatalf("end t_ms = %v (must be when the camera stopped)", end["t_ms"])
	}
	sh := end["shift_px"].([]any)
	if sh[0] != -123.5 || sh[1] != 4.0 || end["scale"] != 1.0 {
		t.Fatalf("end shift = %v scale %v", sh, end["scale"])
	}
	if !out.Applied() || out.Ack.TracksShifted != 2 {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestEpochsIncrement(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	r := &rec{}
	a := NewAnnouncer(r, "bs/argus/ptz/motion", clk, 7)
	a.AckTimeout = time.Millisecond
	for want := uint32(7); want < 10; want++ {
		out, err := a.Announce(context.Background(), time.Second, okMove(clk), fixedShift)
		if err != nil || out.Epoch != want {
			t.Fatalf("epoch = %d err %v, want %d", out.Epoch, err, want)
		}
	}
}

func TestMoveFailurePublishesAbort(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	r := &rec{}
	a := NewAnnouncer(r, "bs/argus/ptz/motion", clk, 1)
	boom := errors.New("camera said no")
	_, err := a.Announce(context.Background(), time.Second,
		func(context.Context) (ptz.Move, error) { return ptz.Move{}, boom }, fixedShift)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if got := r.phases(); len(got) != 2 || got[1] != "abort" {
		t.Fatalf("phases = %v", got)
	}
	if r.msgs[1]["reason"] != "camera said no" || r.msgs[1]["epoch"] != 1.0 {
		t.Fatalf("abort = %v", r.msgs[1])
	}
}

func TestNoAckIsNotAnError(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	a := NewAnnouncer(&rec{}, "bs/argus/ptz/motion", clk, 1)
	a.AckTimeout = 5 * time.Millisecond
	out, err := a.Announce(context.Background(), time.Second, okMove(clk), fixedShift)
	if err != nil || out.Ack != nil || out.Applied() {
		t.Fatalf("out = %+v err = %v", out, err)
	}
}

func TestEachAckResult(t *testing.T) {
	for _, res := range []Result{Applied, Timeout, Aborted, Ignored, Rejected} {
		clk := clock.NewFake(time.Unix(0, 0))
		r := &rec{}
		a := NewAnnouncer(r, "bs/argus/ptz/motion", clk, 1)
		r.onPublish = func(m map[string]any) {
			if m["phase"] == "end" {
				go a.HandleAck(ackJSON(1, string(res)))
			}
		}
		out, err := a.Announce(context.Background(), time.Second, okMove(clk), fixedShift)
		if err != nil || out.Ack == nil || out.Ack.Result != res {
			t.Fatalf("%s: out=%+v err=%v", res, out, err)
		}
		if out.Applied() != (res == Applied) {
			t.Fatalf("%s: Applied() = %v", res, out.Applied())
		}
	}
}

func TestStaleAckIgnored(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	r := &rec{}
	a := NewAnnouncer(r, "bs/argus/ptz/motion", clk, 5)
	a.AckTimeout = 20 * time.Millisecond
	r.onPublish = func(m map[string]any) {
		if m["phase"] == "end" {
			go a.HandleAck(ackJSON(4, "applied")) // previous move's ack
		}
	}
	out, _ := a.Announce(context.Background(), time.Second, okMove(clk), fixedShift)
	if out.Ack != nil {
		t.Fatalf("stale ack accepted: %+v", out.Ack)
	}
}

func TestPublishFailure(t *testing.T) {
	clk := clock.NewFake(time.Unix(0, 0))
	a := NewAnnouncer(&rec{fail: true}, "bs/argus/ptz/motion", clk, 1)
	moved := false
	_, err := a.Announce(context.Background(), time.Second, func(context.Context) (ptz.Move, error) {
		moved = true
		return ptz.Move{}, nil
	}, fixedShift)
	if err == nil || moved {
		t.Fatalf("a failed start must not move the camera (err=%v moved=%v)", err, moved)
	}
}

func TestParseAckRejects(t *testing.T) {
	for _, b := range []string{`{`, `{"schema":"x","epoch":1,"result":"applied"}`, `{"schema":"motion_ack/v1","epoch":1,"result":"maybe"}`} {
		if _, err := ParseAck([]byte(b)); err == nil {
			t.Errorf("%s accepted", b)
		}
	}
}

func TestLastWillIsWildcardAbort(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal(LastWill(), &m); err != nil {
		t.Fatal(err)
	}
	if m["phase"] != "abort" || m["schema"] != "motion/v1" {
		t.Fatalf("will = %v", m)
	}
	if _, has := m["epoch"]; has {
		t.Fatal("will must not name an epoch")
	}
}

func TestSeedEpoch(t *testing.T) {
	a := SeedEpoch(time.UnixMilli(1_800_000_000_000))
	b := SeedEpoch(time.UnixMilli(1_800_000_001_000))
	if a == 0 || b <= a || b-a != 10 {
		t.Fatalf("seeds %d %d", a, b)
	}
}
