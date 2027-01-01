//go:build integration

package test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"argus-rtsp-watcher/internal/broker"
	"argus-rtsp-watcher/internal/config"
	"argus-rtsp-watcher/internal/configgen"
	"argus-rtsp-watcher/internal/supervisor"
)

// Camera-motion feedback against a live engine (Task 2.6): Watchful's side
// of the motion/v1 protocol is played by the test. Preconditions as in
// smoke_single_test.go; off-target the tests skip.

const (
	motionMQTTPort    = 18832
	motionSettleMS    = 150
	motionOverrunMS   = 500
	motionObserveTime = 60 * time.Second
)

type motionAck struct {
	Schema string `json:"schema"`
	Epoch  uint32 `json:"epoch"`
	Result string `json:"result"`
}

type motionAnalytics struct {
	Schema string `json:"schema"`
	Motion *struct {
		State        string `json:"state"`
		Epoch        uint32 `json:"epoch"`
		AppliedEpoch uint32 `json:"applied_epoch"`
		Moves        uint64 `json:"moves"`
	} `json:"motion"`
}

type motionSession struct {
	brokerAddr                  string
	motionTopic, ackTopic, anaT string
}

func TestMotionFeedbackStartEndApplied(t *testing.T) {
	s := startMotionSession(t, "motion")
	sub := s.subscribe(t)
	s.waitAnalytics(t, sub, func(a motionAnalytics) bool { return a.Motion != nil && a.Motion.State == "idle" })

	now := time.Now().UnixMilli()
	s.publish(t, fmt.Sprintf(`{"schema":"motion/v1","source":"test","epoch":7,"phase":"start","t_ms":%d,"expect_ms":800}`, now))
	s.waitAnalytics(t, sub, func(a motionAnalytics) bool { return a.Motion.State == "moving" && a.Motion.Epoch == 7 })
	time.Sleep(800 * time.Millisecond)
	s.publish(t, fmt.Sprintf(`{"schema":"motion/v1","source":"test","epoch":7,"phase":"end","t_ms":%d,"shift_px":[-120,0],"scale":1}`, time.Now().UnixMilli()))

	ack := s.waitAck(t, sub, 7)
	if ack.Result != "applied" {
		t.Fatalf("ack result %q, want applied", ack.Result)
	}
	s.waitAnalytics(t, sub, func(a motionAnalytics) bool {
		return a.Motion.State == "idle" && a.Motion.AppliedEpoch == 7 && a.Motion.Moves >= 1
	})
}

func TestMotionFeedbackStartWithoutEndTimesOut(t *testing.T) {
	s := startMotionSession(t, "motionto")
	sub := s.subscribe(t)
	s.waitAnalytics(t, sub, func(a motionAnalytics) bool { return a.Motion != nil })

	const expect = 400
	start := time.Now()
	s.publish(t, fmt.Sprintf(`{"schema":"motion/v1","source":"test","epoch":3,"phase":"start","t_ms":%d,"expect_ms":%d}`, start.UnixMilli(), expect))
	ack := s.waitAck(t, sub, 3)
	if ack.Result != "timeout" {
		t.Fatalf("ack result %q, want timeout", ack.Result)
	}
	// Allow one analytics period of slack on top of expect + overrun.
	if took, limit := time.Since(start), time.Duration(expect+motionOverrunMS)*time.Millisecond+2*time.Second; took > limit {
		t.Fatalf("timeout ack after %v, want within %v", took, limit)
	}
}

func startMotionSession(t *testing.T, streamID string) motionSession {
	t.Helper()
	repoRoot := repoRootDir(t)
	stagingDir := resolveStagingDir(repoRoot)
	engineBin := filepath.Join(stagingDir, "argus-engine")
	mosquittoBin := filepath.Join(stagingDir, "bin", "mosquitto")
	testVideo := filepath.Join(repoRoot, "test", "testdata", "smoke.mp4")
	requireFile(t, engineBin, "argus-engine binary",
		fmt.Sprintf("run `make build` (TARGET_SOC=%s) to produce %s", targetSOC(), stagingDir))
	requireFile(t, mosquittoBin, "bundled mosquitto broker", "run `make build` to stage per-SoC runtime assets")
	requireFile(t, testVideo, "smoke clip", "see smoke_single_test.go for how to generate it")
	if runtime.GOARCH != "arm64" {
		t.Skipf("argus-engine at %s is an aarch64 binary; this host is GOARCH=%s and cannot execute it "+
			"(environmental precondition, ruling P1)", engineBin, runtime.GOARCH)
	}

	baseConfig := filepath.Join(repoRoot, "configs", "config.json")
	base, err := config.Load(baseConfig)
	if err != nil {
		t.Fatalf("load %s: %v", baseConfig, err)
	}
	template, err := config.EngineTemplate(base, baseConfig)
	if err != nil {
		t.Fatalf("engine template: %v", err)
	}
	settle, overrun := motionSettleMS, motionOverrunMS
	stream := config.Stream{
		ID: streamID, FilePath: testVideo, TargetFPS: smokeTargetFPS,
		AnalyticsPeriodMS: 200,
		MotionInput:       &config.MotionInputConfig{Enabled: true, SettleMS: &settle, MaxOverrunMS: &overrun},
	}
	rendered, err := configgen.Render(stream, configgen.Options{
		TemplateJSON: template, TopicPrefix: smokeTopicPrefix, MQTTHost: smokeMQTTHost, MQTTPort: motionMQTTPort,
	})
	if err != nil {
		t.Fatalf("render engine config: %v", err)
	}
	work := t.TempDir()
	cfgPath := filepath.Join(work, streamID+".json")
	if err := os.WriteFile(cfgPath, rendered, 0o644); err != nil {
		t.Fatal(err)
	}
	confPath := filepath.Join(work, "mosquitto.conf")
	conf := fmt.Sprintf("listener %d %s\nallow_anonymous true\npersistence false\nlog_dest stdout\n", motionMQTTPort, smokeMQTTHost)
	if err := os.WriteFile(confPath, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	brokerCmd, err := broker.Start(mosquittoBin, confPath, nil)
	if err != nil {
		t.Fatalf("start mosquitto: %v", err)
	}
	t.Cleanup(func() { _ = broker.Stop(brokerCmd) })
	addr := fmt.Sprintf("%s:%d", smokeMQTTHost, motionMQTTPort)
	if err := broker.WaitForBroker(addr, brokerReadyTimeout); err != nil {
		t.Fatalf("mosquitto never became ready: %v", err)
	}
	proc, err := supervisor.ExecLauncher{WorkDir: stagingDir}.Start(supervisor.Spec{
		ID: streamID, Bin: engineBin, Args: []string{"--config", cfgPath},
		Env: engineEnviron(stagingDir, filepath.Join(work, "gst-registry.bin")), Fingerprint: streamID,
	})
	if isExecFormatError(err) {
		t.Skipf("argus-engine cannot execute on this host (%v)", err)
	}
	if err != nil {
		t.Fatalf("start argus-engine: %v", err)
	}
	t.Cleanup(func() { stopProcess(t, proc) })
	p := fmt.Sprintf("%s/%s", smokeTopicPrefix, streamID)
	return motionSession{brokerAddr: addr, motionTopic: p + "/motion", ackTopic: p + "/motion_ack", anaT: p + "/analytics"}
}

func (s motionSession) subscribe(t *testing.T) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", s.brokerAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := mqttConnect(conn); err != nil {
		t.Fatal(err)
	}
	for _, topic := range []string{s.anaT, s.ackTopic} {
		if err := mqttSubscribe(conn, topic); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

// publish sends one QoS 0 PUBLISH on the motion topic over its own connection.
func (s motionSession) publish(t *testing.T, payload string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", s.brokerAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := mqttConnect(conn); err != nil {
		t.Fatal(err)
	}
	body := append(mqttEncodeString(s.motionTopic), payload...)
	if err := mqttWritePacket(conn, 0x30, body); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // let the broker take it before DISCONNECT-by-close
}

func (s motionSession) next(t *testing.T, conn net.Conn, deadline time.Time) mqttMessage {
	t.Helper()
	_ = conn.SetReadDeadline(deadline)
	m, err := mqttReadPublish(conn)
	if err != nil {
		t.Fatalf("waiting for MQTT: %v", err)
	}
	return m
}

func (s motionSession) waitAnalytics(t *testing.T, conn net.Conn, ok func(motionAnalytics) bool) {
	t.Helper()
	deadline := time.Now().Add(motionObserveTime)
	for {
		m := s.next(t, conn, deadline)
		if m.topic != s.anaT {
			continue
		}
		var a motionAnalytics
		if err := json.Unmarshal(m.payload, &a); err != nil {
			t.Fatalf("bad analytics: %v", err)
		}
		if a.Motion == nil {
			t.Fatalf("analytics without a motion object (schema %s) with motion_input on", a.Schema)
		}
		if a.Schema != "analytics/v7.2" {
			t.Fatalf("schema %q, want analytics/v7.2", a.Schema)
		}
		if ok(a) {
			return
		}
	}
}

func (s motionSession) waitAck(t *testing.T, conn net.Conn, epoch uint32) motionAck {
	t.Helper()
	deadline := time.Now().Add(motionObserveTime)
	for {
		m := s.next(t, conn, deadline)
		if m.topic != s.ackTopic {
			continue
		}
		var a motionAck
		if err := json.Unmarshal(m.payload, &a); err != nil {
			t.Fatalf("bad ack: %v", err)
		}
		if a.Epoch == epoch {
			return a
		}
	}
}
