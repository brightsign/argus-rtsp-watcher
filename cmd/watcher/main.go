package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"argus-rtsp-watcher/internal/broker"
	"argus-rtsp-watcher/internal/config"
	"argus-rtsp-watcher/internal/configgen"
	"argus-rtsp-watcher/internal/configwatch"
	"argus-rtsp-watcher/internal/health"
	"argus-rtsp-watcher/internal/linewriter"
	"argus-rtsp-watcher/internal/platform"
	"argus-rtsp-watcher/internal/rotatelog"
	"argus-rtsp-watcher/internal/supervisor"
)

const (
	topicPrefix       = "bs/argus"
	mqttHost          = "localhost"
	mqttPort          = 1883
	runtimeDir        = "/tmp/argus-watcher"
	healthAddr        = ":9200"
	brokerTimeout     = 15 * time.Second
	reconcileInterval = 3 * time.Second

	// previewBasePort is the first port handed to a stream's
	// image-stream-server; each subsequent stream gets the next port.
	previewBasePort = 20200
	previewBinary   = "image-stream-server"
	previewIDSuffix = ":preview"

	// mediamtxBinary is the bundled MediaMTX, staged next to the watcher; it is
	// supervised as a single process (ID mediamtxID) when config.json enables it.
	mediamtxBinary = "mediamtx"
	mediamtxID     = "mediamtx"

	// The main log collects everything that is not one stream's engine log: the
	// watcher's own lines and the output of every child process (MediaMTX, the
	// broker, the dashboard, the preview servers, and each engine's raw stderr).
	// Each engine writes its own per-stream log itself. Sizes match the engine's.
	mainLogName     = "main.log"
	mainLogMaxBytes = 5 << 20
	mainLogMaxFiles = 5

	// configServerID is the on-player dashboard. A global restart leaves it
	// running so the page that requested the restart still gets its response.
	configServerID = "config-server"

	// nightlightsID is the supervised argus-mqtt-nightlights consumer: it reads
	// the same config.json and drives a Kauf/ESPHome bulb per stream whose
	// nightlight block is enabled. Included only when at least one stream enables
	// it; a global restart restarts it so edits apply.
	nightlightsID     = "nightlights"
	nightlightsBinary = "nightlights"

	// watchfulID is the supervised PTZ controller: it reads the same
	// config.json, follows people on every stream whose ptz block is enabled,
	// and tells that stream's engine when the camera moves. Included only when
	// at least one stream enables ptz.
	watchfulID     = "watchful"
	watchfulBinary = "watchful"
)

func main() {
	// UTC with microseconds, the same layout linewriter gives child output, so
	// main.log reads as one timeline and lines up with the engines' UTC logs.
	log.SetFlags(log.LstdFlags | log.Lmicroseconds | log.LUTC | log.Lmsgprefix)
	log.SetPrefix("[watcher] ")

	extDir, err := os.Executable()
	if err != nil {
		log.Fatalf("locate executable: %v", err)
	}
	extDir = filepath.Dir(extDir)

	pkgDefault := filepath.Join(extDir, "config.json")
	// Bounded wait for an SD/SSD override before accepting the packaged default:
	// at boot the removable card may not be mounted for the first seconds, and a
	// plain first-found Discover would otherwise race the mount and load the stale
	// baked-in config (the "no feeds after reboot" failure).
	searchPaths := config.ConfigSearchPaths(pkgDefault)
	if !config.Discoverable(searchPaths[:len(searchPaths)-1]) {
		log.Printf("config: no SD/SSD override present yet; waiting up to %s for the card to mount", config.DefaultConfigWaitTimeout)
	}
	cfgPath, err := config.DiscoverWait(searchPaths, config.DefaultConfigWaitTimeout, config.DefaultConfigWaitPoll, time.Now, time.Sleep)
	if err != nil {
		log.Fatalf("config discovery: %v", err)
	}
	w, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("config load: %v", err)
	}
	for _, warn := range w.Warnings() {
		log.Printf("config warning: %s", warn)
	}

	tpl, err := config.EngineTemplate(w, pkgDefault)
	if err != nil {
		log.Fatalf("engine template: %v", err)
	}
	mainLog := openMainLog(tpl)
	log.Printf("using config %s", cfgPath)

	tier := platform.TierFor(platform.DetectPlayerSoC())
	log.Printf("SoC=%s model=%s safe_streams=%d configured=%d",
		tier.SoC, tier.Model, tier.SafeStreams, len(w.Streams))
	if len(w.Streams) > tier.SafeStreams {
		log.Printf("WARNING: %d streams exceeds safe capacity %d for %s",
			len(w.Streams), tier.SafeStreams, tier.Model)
	}

	opts := configgen.Options{TemplateJSON: tpl, TopicPrefix: topicPrefix, MQTTHost: mqttHost, MQTTPort: mqttPort, LogLevel: w.LogLevel, PreviewStride: w.PreviewStride}

	engineBin := filepath.Join(extDir, "argus-engine")
	engineEnv := engineEnviron(extDir)

	initialSpecs, err := buildSpecs(w, opts, engineBin, extDir, cfgPath, engineEnv)
	if err != nil {
		log.Fatalf("build specs: %v", err)
	}
	initialSpecs = withOutputs(initialSpecs, mainLog)

	brokerCmd, err := startBroker(extDir, mainLog)
	if err != nil {
		log.Fatalf("broker: %v", err)
	}

	sup := supervisor.New(supervisor.ExecLauncher{WorkDir: extDir},
		supervisor.Backoff{Min: 250 * time.Millisecond, Max: 8 * time.Second})

	mux := http.NewServeMux()
	mux.Handle("/healthz", health.Handler(tier, len(w.Streams), sup.Status))
	go func() {
		if err := http.ListenAndServe(healthAddr, mux); err != nil {
			log.Printf("healthz server exited: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Live reconciliation: re-read config.json on file change or SIGHUP and
	// drive the supervisor toward the new desired stream set. A non-nil
	// restartID additionally forces a restart of every process it selects, so
	// edits that leave a process's spec fingerprint unchanged still take effect.
	reconcileFromConfig := func(restartID func(id string) bool) {
		nw, err := config.Load(cfgPath)
		if err != nil {
			log.Printf("reload skipped, invalid config: %v", err)
			return
		}
		ntpl, err := config.EngineTemplate(nw, pkgDefault)
		if err != nil {
			log.Printf("reload skipped, engine template: %v", err)
			return
		}
		nopts := configgen.Options{TemplateJSON: ntpl, TopicPrefix: topicPrefix, MQTTHost: mqttHost, MQTTPort: mqttPort, LogLevel: nw.LogLevel, PreviewStride: nw.PreviewStride}
		specs, err := buildSpecs(nw, nopts, engineBin, extDir, cfgPath, engineEnv)
		if err != nil {
			log.Printf("reload skipped, build specs: %v", err)
			return
		}
		specs = withOutputs(specs, mainLog)
		log.Printf("reconciling to %d streams", len(specs))
		if restartID == nil {
			sup.Reconcile(specs)
			return
		}
		sup.ReconcileAndRestart(specs, restartID)
	}
	reload := func() { reconcileFromConfig(nil) }
	// restartAll re-reads config.json and mediamtx.yml and restarts mediamtx and
	// every engine and preview, so changes the file watch cannot see (such as an
	// edited mediamtx.yml) apply without a reboot.
	restartAll := func() {
		log.Printf("restart requested: restarting mediamtx and all engines")
		reconcileFromConfig(func(id string) bool { return id != configServerID })
	}
	go configwatch.Watch(ctx, cfgPath, reconcileInterval, reload)
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	restart := make(chan os.Signal, 1)
	signal.Notify(restart, syscall.SIGUSR1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				reload()
			case <-restart:
				restartAll()
			}
		}
	}()

	sup.Run(ctx, initialSpecs)
	if err := broker.Stop(brokerCmd); err != nil {
		log.Printf("broker stop: %v", err)
	}
	log.Printf("shutdown complete")
}

// openMainLog opens the main log beside the engines' stream logs and makes the
// watcher's own log lines go to it as well as to stderr (so a startup failure is
// still visible in the init script's redirect). It returns nil, after saying why,
// when the file cannot be opened: logging to stderr alone beats not starting.
func openMainLog(template json.RawMessage) io.Writer {
	dir, err := config.EngineLogDir(template)
	if err != nil {
		log.Printf("main log disabled: %v", err)
		return nil
	}
	mainLog, err := rotatelog.New(filepath.Join(dir, mainLogName), mainLogMaxBytes, mainLogMaxFiles)
	if err != nil {
		log.Printf("main log disabled: %v", err)
		return nil
	}
	log.SetOutput(io.MultiWriter(os.Stderr, mainLog))
	return mainLog
}

// withOutputs returns specs whose child output goes to the main log, each line
// timestamped and tagged with the process id ("[reo1]", "[reo1:preview]",
// "[mediamtx]", ...). With no main log the specs are returned unchanged and the
// children keep inheriting the watcher's stderr.
func withOutputs(specs []supervisor.Spec, mainLog io.Writer) []supervisor.Spec {
	if mainLog == nil {
		return specs
	}
	tagged := make([]supervisor.Spec, len(specs))
	for i, spec := range specs {
		spec.Output = linewriter.NewPrefixer("["+spec.ID+"]", mainLog)
		tagged[i] = spec
	}
	return tagged
}

// previewPort returns the port assigned to the preview server of the
// stream at the given 0-based position in the configured stream list.
func previewPort(index int) int {
	return previewBasePort + index
}

// buildSpecs renders one engine config per stream, writes it to the runtime
// directory, and returns two supervisor Specs per stream: the engine itself
// and its MJPEG preview server. The engine's Fingerprint is a hash of its
// rendered config, and the preview server's is a hash of its arguments, so
// the supervisor restarts only the process whose effective config changed.
func buildSpecs(w config.Watcher, opts configgen.Options, engineBin, extDir, cfgPath string, engineEnv []string) ([]supervisor.Spec, error) {
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return nil, err
	}
	previewBin := filepath.Join(extDir, previewBinary)
	specs := make([]supervisor.Spec, 0, len(w.Streams)*2)
	for index, s := range w.Streams {
		rendered, err := configgen.Render(s, opts)
		if err != nil {
			return nil, err
		}
		outPath := filepath.Join(runtimeDir, s.ID+".json")
		if err := os.WriteFile(outPath, rendered, 0o644); err != nil {
			return nil, err
		}
		framesDir := configgen.FramesDir(opts, s.ID)
		if err := os.MkdirAll(framesDir, 0o755); err != nil {
			return nil, err
		}
		outputFrame := filepath.Join(framesDir, "output.jpg")

		sum := sha256.Sum256(rendered)
		env := append([]string{}, engineEnv...)
		env = append(env, "GST_REGISTRY=/tmp/gst-"+s.ID+".bin")
		specs = append(specs, supervisor.Spec{
			ID:          s.ID,
			Bin:         engineBin,
			Args:        []string{"--config", outPath},
			Env:         env,
			Fingerprint: hex.EncodeToString(sum[:]),
			// The engine rewrites outputFrame every frame; the supervisor's
			// liveness watchdog restarts it if that stops while it is alive.
			LivenessFile: outputFrame,
		})

		previewArgs := []string{
			"-file", outputFrame,
			"-port", strconv.Itoa(previewPort(index)),
		}
		previewSum := sha256.Sum256([]byte(strings.Join(previewArgs, "\x00")))
		specs = append(specs, supervisor.Spec{
			ID:          s.ID + previewIDSuffix,
			Bin:         previewBin,
			Args:        previewArgs,
			Env:         engineEnv,
			Fingerprint: hex.EncodeToString(previewSum[:]),
		})
	}

	if spec, ok := mediamtxSpec(w, extDir); ok {
		specs = append(specs, spec)
	}

	// Always-on on-player zone dashboard (config-server) on :20300. It serves the
	// zone-drawing page and edits the SAME config.json the watcher discovered; a
	// Save signals this watcher (SIGHUP) to reload, and the dashboard's Restart
	// signals it (SIGUSR1), so it is handed our pid. Its fingerprint is only the
	// bin+config path (not the pid), so reconciling streams never needlessly
	// restarts it; it lives and dies with this watcher, which keeps the pid valid.
	cfgSum := sha256.Sum256([]byte(configServerID + "|" + cfgPath))
	specs = append(specs, supervisor.Spec{
		ID:  configServerID,
		Bin: filepath.Join(extDir, "config-server"),
		Args: []string{"--port", "20300", "--config", cfgPath,
			"--watcher-pid", strconv.Itoa(os.Getpid())},
		Fingerprint: hex.EncodeToString(cfgSum[:]),
	})

	if spec, ok := nightlightsSpec(w, extDir, cfgPath); ok {
		specs = append(specs, spec)
	}
	if spec, ok := watchfulSpec(w, opts, extDir, cfgPath); ok {
		specs = append(specs, spec)
	}
	return specs, nil
}

// nightlightsSpec returns a supervised argus-mqtt-nightlights process when at
// least one stream enables its nightlight block. It reads the SAME config.json
// the watcher discovered (the resolved cfgPath), so the dashboard is the single
// place to configure per-feed bulb control. Like config-server, its Fingerprint
// is only bin+config-path, so reconciling streams never needlessly restarts it;
// the dashboard's "Restart services" (which force-restarts every child but
// config-server) is what applies a nightlight edit. Omitted entirely when no
// stream enables it, so the process never runs with nothing to do.
func nightlightsSpec(w config.Watcher, extDir, cfgPath string) (supervisor.Spec, bool) {
	enabled := false
	for _, s := range w.Streams {
		if s.Nightlight != nil && s.Nightlight.Enabled {
			enabled = true
			break
		}
	}
	if !enabled {
		return supervisor.Spec{}, false
	}
	sum := sha256.Sum256([]byte(nightlightsID + "|" + cfgPath))
	return supervisor.Spec{
		ID:          nightlightsID,
		Bin:         filepath.Join(extDir, nightlightsBinary),
		Args:        []string{"--config", cfgPath},
		Env:         []string{"PATH=" + extDir + "/bin:/usr/bin:/bin"},
		Fingerprint: hex.EncodeToString(sum[:]),
	}, true
}

// watchfulSpec returns a supervised Watchful process when at least one stream
// enables its ptz block. Watchful reads the same config.json; the broker and
// topic prefix come from the options the engines are rendered with, so both
// sides agree on topics. The fingerprint covers the ptz-enabled streams' ptz
// and motion_input blocks (minus the password) and the contents of any policy
// or profile file they name, so editing those restarts Watchful and nothing
// else does.
func watchfulSpec(w config.Watcher, opts configgen.Options, extDir, cfgPath string) (supervisor.Spec, bool) {
	streams := w.PTZStreams()
	if len(streams) == 0 {
		return supervisor.Spec{}, false
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%s:%d|%s\n", watchfulID, cfgPath, opts.MQTTHost, opts.MQTTPort, opts.TopicPrefix)
	for _, s := range streams {
		// Secrets stay out of the fingerprint (fingerprints can end up in
		// logs); a password change is applied by "Restart services".
		ptz := *s.PTZ
		ptz.Password = ""
		b, _ := json.Marshal(struct {
			ID     string
			PTZ    config.PTZConfig
			Motion *config.MotionInputConfig
			Period int
		}{s.ID, ptz, s.MotionInput, s.AnalyticsPeriodMS})
		h.Write(b)
		for _, f := range []string{s.PTZ.Policy, s.PTZ.Profile} {
			if f == "" || !filepath.IsAbs(f) {
				continue
			}
			if data, err := os.ReadFile(f); err == nil {
				fmt.Fprintf(h, "\x00%s\x00", f)
				h.Write(data)
			}
		}
	}
	return supervisor.Spec{
		ID:  watchfulID,
		Bin: filepath.Join(extDir, watchfulBinary),
		Args: []string{"run", "--config", cfgPath, "--profiles", filepath.Join(extDir, "profiles"),
			"--mqtt", fmt.Sprintf("%s:%d", opts.MQTTHost, opts.MQTTPort), "--topic-prefix", opts.TopicPrefix},
		Env:         []string{"PATH=" + extDir + "/bin:/usr/bin:/bin"},
		Fingerprint: hex.EncodeToString(h.Sum(nil)),
	}, true
}

// mediamtxSpec returns a supervised MediaMTX process spec when config.json
// opts in (mediamtx.enabled). It resolves the mediamtx.yml (SD override or the
// packaged default) and fingerprints its contents, so a config edit restarts
// only MediaMTX on the next reconcile. A misconfiguration (enabled but no yml)
// is logged and skipped rather than failing the whole reconcile, so a bad
// MediaMTX setup never takes the engines down.
func mediamtxSpec(w config.Watcher, extDir string) (supervisor.Spec, bool) {
	if !w.Mediamtx.Enabled {
		return supervisor.Spec{}, false
	}
	pkgDefault := filepath.Join(extDir, "mediamtx.yml")
	ymlPath, err := config.ResolveMediamtxConfig(w.Mediamtx.Config, pkgDefault)
	if err != nil {
		log.Printf("mediamtx enabled but config not found: %v (skipping mediamtx)", err)
		return supervisor.Spec{}, false
	}
	ymlData, err := os.ReadFile(ymlPath)
	if err != nil {
		log.Printf("mediamtx enabled but cannot read %s: %v (skipping mediamtx)", ymlPath, err)
		return supervisor.Spec{}, false
	}
	sum := sha256.Sum256(append([]byte(ymlPath+"\x00"), ymlData...))
	return supervisor.Spec{
		ID:   mediamtxID,
		Bin:  filepath.Join(extDir, mediamtxBinary),
		Args: []string{ymlPath},
		// MediaMTX needs no engine env; give it a PATH so a runOnInit in the
		// yml can find bundled client tools (e.g. mosquitto utilities in bin/).
		Env:         []string{"PATH=" + extDir + "/bin:/usr/bin:/bin"},
		Fingerprint: hex.EncodeToString(sum[:]),
	}, true
}

func startBroker(extDir string, mainLog io.Writer) (*exec.Cmd, error) {
	confPath := "/tmp/argus-watcher-mosquitto.conf"
	// Two listeners: plain MQTT on 1883 (engines publish here) and MQTT over
	// WebSockets on 9001 so browser JS (the on-player presentation) can subscribe
	// -- raw TCP MQTT is unreachable from a browser. allow_anonymous applies to both.
	conf := "allow_anonymous true\n" +
		"persistence false\n" +
		"log_dest stdout\n" +
		"listener 1883 0.0.0.0\n" +
		"listener 9001 0.0.0.0\n" +
		"protocol websockets\n"
	if err := os.WriteFile(confPath, []byte(conf), 0o644); err != nil {
		return nil, err
	}
	var brokerOutput io.Writer
	if mainLog != nil {
		brokerOutput = linewriter.NewPrefixer("[mosquitto]", mainLog)
	}
	cmd, err := broker.Start(filepath.Join(extDir, "bin", "mosquitto"), confPath, brokerOutput)
	if err != nil {
		return nil, err
	}
	return cmd, broker.WaitForBroker("127.0.0.1:1883", brokerTimeout)
}

// engineEnviron returns the shared library/GStreamer environment the
// engine needs, mirroring the current bsext_init setup.
func engineEnviron(extDir string) []string {
	return []string{
		"LD_LIBRARY_PATH=" + extDir + "/bin:" + extDir + "/lib:/usr/lib",
		"GST_PLUGIN_PATH=" + extDir + "/lib/gstreamer-1.0:/usr/lib/gstreamer-1.0",
		"GST_PLUGIN_SYSTEM_PATH=" + extDir + "/lib/gstreamer-1.0:/usr/lib/gstreamer-1.0",
		"GST_PLUGIN_SCANNER=/usr/libexec/gstreamer-1.0/gst-plugin-scanner",
		"GST_REGISTRY_REUSE_PLUGIN_SCANNER=1",
		"GST_DEBUG_NO_COLOR=1",
	}
}
