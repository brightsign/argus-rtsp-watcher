# Watchful — PTZ follow controller: design (exploration)

Status: **draft for discussion**, 2026-12-31. Nothing here is built yet.

Watchful points a PTZ camera at a person and keeps watching them. It reads the
person tracks that this repo's argus engine ([README](../README.md))
publishes over MQTT, picks one person to attend to, drives the camera to keep
that person framed, decides when they are no longer worth watching, and then
either picks someone else or goes back to searching.

The name comes from Argus Panoptes, the hundred-eyed giant who never slept
with all his eyes closed.

---

## 1. Goals and non-goals

**Goals**

- Choose one person of interest when several are visible, using a policy that
  can be changed without recompiling.
- Keep that person framed while they move, without jitter or overshoot.
- Decide when attention should end, and then choose again or resume searching.
- Run locally on the Rockchip player next to argus, with no cloud.
- Leave room for an "agent" to make or shape the decisions, but never let it
  sit in the real-time control loop.

**Non-goals (for now)**

- Identifying who a person is. Argus gives anonymous track IDs; Watchful keeps it that way.
- Driving more than one PTZ camera. The design allows it later (one controller per camera).
- Recording video. Other tools do that.

---

## 2. What we start from

### 2.1 The argus feed

From [bounding-boxes.md](bounding-boxes.md):

- Broker on the player, `:1883`, anonymous, QoS 0, not retained.
- One topic per stream: `bs/argus/<stream-id>/analytics`, schema `analytics/v7.x`.
- Each message has `frame_w`/`frame_h` and a `tracks[]` array. Each track has a
  stable `id`, a person `bbox` `[x0,y0,x1,y1]` in pixels, `score`, `dwell`,
  `speed`, `dir`, `enter`/`exit`, optional `in_zone`, and an optional `gaze`
  object with `detected` and `face_bbox`.
- Timing fields: `det_ts` (when the frame the boxes came from was captured,
  epoch ms) and `source_ts` (the camera's own capture time, when known).

**The default publish rate is 1 Hz, which is too slow to follow a walking
person.** The engine allows `period_ms` down to 100 ms
([`engine/src/output/mqtt_publisher.cpp`](../engine/src/output/mqtt_publisher.cpp): `std::max(100, cfg_.period_ms)`).
Watchful needs the PTZ camera's stream set to 100–200 ms. That is a per-stream
config change in argus, not a code change.

### 2.2 The camera (Amcrest IP4M-1041B)

Measured on 2026-12-30 with `gonvif` against `192.168.4.163`:

| Property | Value |
|---|---|
| Control | ONVIF over HTTP Digest auth (not WS-Security) |
| Zoom | None to speak of (fixed lens; zoom reads 0.008) |
| Pan range | About 355° over the -1..1 range, so about 178° per unit. -1 and +1 are a few degrees apart. |
| Pan slew | About 118°/s, plus about 0.24 s fixed cost per move (`watchful probe`, 2026-12-31) |
| Tilt slew | About 0.45 s per tilt unit, plus about 0.33 s fixed cost |
| Tilt mapping | Tilt 0 looks at the ceiling; level is about +0.9 |
| `AbsoluteMove` | Does not return until the move finishes |
| `GetStatus` | Held by the camera until any move in progress finishes |
| Speed parameter | Barely changes the slew rate; speed 0.1 is ignored silently |
| Pan seam | The mechanical stop is at pan 0. Travel is continuous through ±1 but never through 0, so a move whose short way crosses 0 goes the long way round: -0.05 → +0.05 takes 3.1 s, while -0.9 → +0.9 takes 0.56 s. |

**Correction, 2026-12-31.** The first survey reported a "dead zone" at pan
-0.5..0. Timing moves pair by pair with the Watchful driver showed that was
wrong: there is one seam at pan 0, and slew time follows the motor's physical
travel around it.

| Move (pan) | Measured | Profile predicts |
|---|---|---|
| -0.60 → -0.30 | 0.73 s | 0.70 s |
| -0.60 → +0.05 | 2.30 s | 2.28 s |
| -0.30 → +0.10 | 2.70 s | 2.70 s |
| -0.10 → +0.20 | 2.83 s | 2.80 s |
| -0.90 → +0.90 | 0.56 s | 0.54 s |
| +0.30 → +0.70 | 0.88 s | 0.84 s |
| -0.05 → +0.05 | 3.11 s | 3.10 s |

These quirks drive several decisions below, so they belong in a per-camera
profile, not in code.

---

## 3. The two hard problems

### 3.1 The camera moving breaks the tracker

If argus runs on the PTZ camera's own stream, every move shifts the whole
image. The tracker predicts each person's box from its recent motion, so a pan
looks like everyone jumped sideways at once. Expect track IDs to break or swap
during and just after a move.

Watchful has to own target identity itself, and not trust argus IDs across a
move. It does this in two ways:

1. **World coordinates.** Convert every box from pixels into pan/tilt angles
   using the camera pose *at the time that frame was captured*. A person
   standing still keeps the same angle while the camera moves. Re-associate
   the target after a move by angle, box size and recent velocity, not by ID.
2. **Blind window.** Throw away detections whose `det_ts` falls between the
   start of a move and the end of its settle time. The camera blocks during a
   move anyway, so a move-then-look rhythm costs little.

This needs Watchful and argus to agree on time. Running both on the player
gives that for free.

**Better: fix it inside argus.** [DESIGN-motion-feedback.md](DESIGN-motion-feedback.md)
adds an MQTT link back from Watchful to the engine. Watchful announces each move,
and the engine pauses its tracker and then shifts every track by the known
amount, so IDs survive the move. With that in place, the two steps above become
the fallback for when the engine can't apply a move.

### 3.2 Latency

The delay is a chain: camera capture → network → decode → inference → MQTT
publish period → Watchful → ONVIF call → motor. Expect a few hundred
milliseconds even at a 100 ms publish period. A controller that reacts to
where the person *was* will chase them and overshoot.

Two rules handle this:

- **Lead the target.** Aim at the predicted position: `angle + velocity × latency`.
- **Deadband and discrete moves.** Do not move while the person is inside a
  comfort box in the middle of the frame. When they leave it, make one
  decisive move to re-centre them, then settle. This is how a human camera
  operator works, and it fits a camera whose moves block.

---

## 4. Camera topologies

| | A: Single PTZ (closed loop) | B: Fixed wide camera + PTZ (handoff) |
|---|---|---|
| Argus watches | The PTZ camera's own stream | A fixed wide camera (e.g. `reo1`) |
| PTZ camera | Searches and tracks | Only points; argus need not watch it |
| Tracker breaks during moves | Yes, see 3.1 | No. The wide view never moves. |
| Calibration needed | Pixel → angle for one lens | Map wide-camera pixels to PTZ pan/tilt (a homography per area, or a lookup table) |
| Searching for people | The PTZ camera has to patrol | Free. The wide camera always sees the room. |
| Cost | One camera | Two cameras, and they must overlap |

**Recommendation: build A first, and keep B possible.** A needs no new
hardware and exercises everything hard. B is the better product, because
the wide camera never stops watching and the tracker never breaks. The core
of Watchful does not care which: both produce "people in world angles" and
need "point the PTZ at angle X". Only the ingest and calibration change.

---

## 5. Architecture

```mermaid
flowchart LR
    subgraph Player["Rockchip player (RK3588 / RK3576)"]
        ARGUS["argus engine\n(one per stream)"]
        BRK["mosquitto :1883"]
        subgraph W["watchful"]
            ING["Ingest\nMQTT → Observations"]
            WM["World model\npixels → angles,\nown target identity"]
            ATT["Attention\nstate machine"]
            SEL["Selector\n(policy)"]
            CTL["Framing controller"]
            DRV["PTZ driver\n(ONVIF + camera profile)"]
            AG["Director agent\n(optional, slow)"]
        end
    end
    CAM["PTZ camera"]

    CAM -- RTSP --> ARGUS
    ARGUS -- analytics --> BRK --> ING --> WM --> ATT
    ATT <--> SEL
    AG -. "policy, hints\n(seconds)" .-> SEL
    AG -. "reads summary" .-> WM
    ATT --> CTL --> DRV -- ONVIF --> CAM
    DRV -- "pose + move windows" --> WM
    ATT -- "watchful/<cam>/state" --> BRK
    BRK -- "watchful/<cam>/cmd" --> ATT
```

The data flows one way, from the left to the camera. The only path back is
the driver reporting the camera's pose and when it was moving, which the world
model needs to turn pixels into angles.

### 5.1 Components

**Ingest.** Subscribes to `bs/argus/<stream>/analytics`, parses one message
into an `Observation` (frame size, `det_ts`, list of tracks), and drops
anything stale or captured while the camera was moving.

**World model.** Keeps a short history of each candidate in world angles:
position, angular size, velocity, gaze, dwell, zone. It owns the **target
identity**. When argus hands out a new ID near where the target was predicted
to be, with a similar size, the world model treats it as the same person.

**Attention state machine.** Decides what Watchful is doing (section 6). It
asks the selector which person to attend to, and when.

**Selector.** Scores candidates using a policy from config (section 7).
Deterministic, fast, and easy to test.

**Framing controller.** Turns "keep target T framed" into PTZ commands, using
a deadband, lead and settle time (section 8).

**PTZ driver.** An interface with an ONVIF implementation, ported from
`gonvif`, and a fake implementation for simulation. It loads a camera profile
holding the measured quirks from section 2.2.

**Director agent (optional).** Reads a summary of the scene and adjusts the
policy or suggests a target. It runs every few seconds at most, and nothing
waits on it (section 9).

### 5.2 Core types (Go sketch)

```go
// Angle is a direction in the camera's world frame, in degrees.
// Pan 0 = the profile's reference heading; tilt 0 = level.
type Angle struct{ Pan, Tilt float64 }

type Candidate struct {
	Key        uint64        // Watchful's own identity; survives argus ID changes
	ArgusIDs   []int         // argus track IDs linked to this person, newest last
	At         Angle         // aim point (face if known, else upper body)
	Size       Angle         // angular width/height of the person box
	Vel        Angle         // degrees per second
	Gaze       bool          // looking at the display this frame
	GazeTime   time.Duration
	Dwell      time.Duration
	InZone     bool
	Score      float64       // detection confidence
	LastSeen   time.Time
	Attended   time.Duration // how long Watchful has watched them in total
}

type Selector interface {
	// Pick returns the candidate to attend to, or ok=false for "nobody".
	// current is the target being watched now (nil if none).
	Pick(now time.Time, cands []Candidate, current *Candidate) (key uint64, ok bool)
}

type PTZ interface {
	Pose(ctx context.Context) (Angle, error)
	MoveTo(ctx context.Context, a Angle) (MoveWindow, error) // blocks on Amcrest
	Stop(ctx context.Context) error
}

type MoveWindow struct{ Start, End time.Time } // world model discards frames in here
```

---

## 6. Attention lifecycle

```mermaid
stateDiagram-v2
    [*] --> Searching
    Searching --> Acquiring: selector picks a candidate
    Acquiring --> Tracking: target re-found after the first move
    Acquiring --> Searching: not re-found within acquire_timeout
    Tracking --> Tracking: re-centre when target leaves the deadband
    Tracking --> Lost: target not seen
    Lost --> Tracking: re-associated within lost_grace
    Lost --> Releasing: grace expired
    Tracking --> Releasing: no longer of interest
    Releasing --> Acquiring: selector picks someone else
    Releasing --> Searching: nobody worth watching
    Searching --> Searching: patrol to next preset
```

**Searching** is the default "look for people" behaviour. With topology A the
camera patrols a list of presets, holding each one for a few seconds so argus
can detect people. The patrol orders its stops along the camera's physical
pan travel and visits them back and forth, so no leg crosses the pan seam. With topology B the PTZ camera just
parks at home.

**Acquiring** makes one move to the chosen person and waits for the blind
window to pass. Then it confirms the person is where they were predicted to be.

**Tracking** keeps the person framed (section 8) and checks the release rules
on every update.

**Lost** covers short gaps: someone walks behind a pillar, the detector misses
a few frames, or argus re-assigns an ID. It holds the camera still for
`lost_grace` before giving up.

### 6.1 When is a person "no longer of interest"?

Any of these ends attention. Each one is a config value, so different sites
can tune them:

| Rule | Example setting | Why |
|---|---|---|
| Gone | not seen for `lost_grace` (3 s) | They left, or are hidden for good |
| Exit | argus sets `exit: true` and they are not re-found | Faster than waiting out the grace period |
| Attention budget | watched for more than `max_attend` (60 s) | Don't fixate on one person |
| Boredom | stationary, not looking, for `idle_release` (20 s) | Someone sitting still is not news |
| Better candidate | another person scores higher by more than `switch_margin` | Someone more interesting arrived |
| Left the zone | `in_zone` went false, when the policy requires a zone | Only people in the area matter |
| Operator | a release command on `watchful/<cam>/cmd` | A person said so |

Two guards stop the camera from flapping between people: a **minimum attend
time** (`min_attend`, e.g. 5 s) before any switch, and the **switch margin**,
so a challenger has to beat the current target clearly, not just barely.
After release, a person gets a **cool-down** before they can be picked again,
so the camera doesn't bounce back to the same person.

---

## 7. Choosing a person: the selector

Start with a weighted score that is easy to explain and to tune, and allow a
rule expression for the cases weights can't express.

### 7.1 Weighted score

Each feature is normalised to 0..1, multiplied by its weight, and summed:

| Feature | From argus | Typical use |
|---|---|---|
| `gaze` | `gaze.detected` | Prefer people looking at the display |
| `gaze_time` | `gaze.time` | Prefer people who have been looking a while |
| `dwell` | `dwell` | Prefer people who are staying |
| `in_zone` | `in_zone` | Prefer people in the area of interest |
| `near` | box height (bigger = closer) | Prefer people close to the camera |
| `central` | distance from current aim | Prefer people the camera can reach cheaply |
| `entering` | `enter`, `dir` toward the camera | Greet new arrivals |
| `moving` | `speed_norm` | Prefer, or avoid, people in motion |
| `confidence` | `score` | Avoid false detections |
| `novelty` | time since Watchful last watched them | Spread attention around |
| `stickiness` | is the current target | Hysteresis: keep watching unless clearly beaten |

Moving the camera has a cost, so `central` includes the slew time from the
camera profile. A person just across the pan seam costs about 3 s, not 0.3 s.

### 7.2 Rules

Weights can't say "never pick someone outside the zone" or "only people
looking at the display when more than three people are present". Add an
optional filter expression, evaluated per candidate before scoring. In Go,
[expr-lang/expr](https://github.com/expr-lang/expr) or Google's CEL fit;
both are sandboxed and fast.

```yaml
selector:
  filter: "in_zone && confidence > 0.6"
  weights:
    gaze: 3.0
    gaze_time: 1.0
    dwell: 1.0
    near: 0.5
    central: 0.5
    novelty: 1.5
    stickiness: 2.0
  switch_margin: 0.25
  min_attend: 5s
  cooldown: 30s
attention:
  lost_grace: 3s
  max_attend: 60s
  idle_release: 20s
```

The `Selector` interface hides all of this, so a different strategy, such as
the agent in section 9, can replace it without touching the rest.

---

## 8. Keeping the person framed

**Aim point.** Use the centre of `face_bbox` when argus has one. Otherwise use
a point 20% down from the top of the person box. Framing the head and
shoulders is what "properly in view" usually means.

**Where in the frame.** Put the aim point at the horizontal centre and about a
third of the way down. That leaves room below for the body.

**Deadband.** Do nothing while the aim point is inside a box around that spot
(e.g. ±12% of width, ±10% of height). Most small movements never move the
camera.

**Correction.** When the aim point leaves the deadband:

1. Predict where the person will be when the move finishes:
   `aim + vel × (latency + expected_move_time)`.
2. Convert the frame error to an angle using the lens calibration, add it to
   the pose at capture time, and clamp to the camera's limits.
3. If the move would go the long way round the pan seam, make it only when
   the person is about to leave the frame; otherwise wait.
4. Call `MoveTo`, record the `MoveWindow`, and ignore detections in it.

**Lens calibration.** This camera has strong barrel distortion (see the
snapshots from 2026-12-30), so "pixels × degrees-per-pixel" is wrong near the
edges. Measure it once: point the camera at something distinct, pan by known
amounts, and record where it lands in the frame. Store the fitted curve in the
camera profile. A `watchful calibrate` command can do this automatically.

**Zoom.** This camera has none. On a camera with optical zoom, add a third
loop that holds the person's angular height near a target value, with its own
deadband. The interfaces above already carry `Size`.

---

## 9. Where an agent fits

"Agent" can mean several things here. They have very different costs.

| Option | What decides | Speed | Runs on the player? | Good for |
|---|---|---|---|---|
| Weighted score + rules (section 7) | Config | Microseconds | Yes | The baseline. Always present. |
| Utility AI / behaviour tree | Code + config | Microseconds | Yes | Richer behaviour: "greet arrivals, then return to whoever is looking" |
| Local LLM as **director** | A small model | Seconds per decision | Maybe, see below | Turning plain-language intent into policy; unusual situations |
| Local LLM in the loop | A small model | Too slow | — | **Don't.** Framing needs answers in ~100 ms. |

### 9.1 Recommended shape: a director, not a driver

Keep the selector and controller deterministic. Let an optional director agent
change *what they are trying to do*, on a slow clock:

- **At set-up time:** an operator writes intent in plain language ("follow
  whoever is at the counter; ignore people walking through"). The director
  turns it into a selector config (filter + weights), shows it, and the
  operator approves it. This is where an LLM earns its keep, and it can run
  on a laptop just as well as on the player.
- **At run time (optional):** every few seconds, or on events (new arrival,
  release), the director gets a compact text summary of the candidates and
  may call one of a few tools:

  ```text
  list_candidates()            -> [{key, gaze, dwell, in_zone, attended, ...}]
  suggest_target(key, reason)  -> selector gives this person a temporary bonus
  release_target(reason)
  set_mode("search" | "hold" | "track")
  adjust_weight(name, value, ttl)
  ```

  Every tool call is checked and bounded: suggestions are a bonus, not an
  order; weight changes expire. If the model is slow, wrong, or crashes, the
  deterministic selector carries on alone.

### 9.2 Running a model on the Rockchip

- The RK3588 and RK3576 can run small language models on the NPU with
  Rockchip's RKLLM runtime, or on the CPU with llama.cpp. Models in the
  1–3 billion parameter range are realistic. Expect seconds per decision, not
  milliseconds. **Measure on the target player before committing.**
- **The NPU is already busy.** Argus runs YOLOX and RetinaFace on every stream.
  An LLM on the NPU competes with them and could lower detection fps, which
  hurts tracking. Running the model on the CPU avoids that but is slower. Test
  both, with argus under real load.
- **Memory.** Check how much RAM the player has free with argus running. A
  quantised 1.5B model needs on the order of 1–2 GB.
- **Packaging.** Anything on the player has to ship as a BrightSign extension,
  like argus does.

Because of these costs, build the director last, behind the `Selector`
interface, and only if the weighted policy proves too rigid.

---

## 10. Language

Either Go or Rust works; nothing in this design depends on the choice. The
engine-side changes in [DESIGN-motion-feedback.md](DESIGN-motion-feedback.md)
are C++ regardless, because that is what the argus engine is written in.

Points in favour of Go, as a default:

- `gonvif` already works against this camera, including the Digest-auth and
  blocking-move quirks. Its ONVIF code can be lifted directly.
- This repo's watcher (supervisor) is Go, so build tooling and cross-compiling
  for the player are already solved.
- Go has solid MQTT (`eclipse/paho.mqtt.golang`) and rule engines (expr, CEL).
- Rust's ONVIF libraries are less mature, and the hard parts here are policy
  and control logic, not memory safety or raw speed.
- Either language can call the RKLLM C API if the director runs on the player
  (cgo in Go).

---

## 11. Interfaces Watchful exposes

| Topic | Direction | Content |
|---|---|---|
| `watchful/<cam>/state` | out, retained | Current state, target key, linked argus IDs, pose, reason for the last decision |
| `watchful/<cam>/events` | out | `acquired`, `lost`, `released` (with which rule fired), `switched` |
| `bs/argus/<id>/motion` | out (QoS 1) | Move `start` / `end` / `abort`, for the engine's tracker; see [DESIGN-motion-feedback.md](DESIGN-motion-feedback.md) |
| `bs/argus/<id>/motion_ack` | in | Whether the engine applied the move |
| `watchful/<cam>/cmd` | in | `{"cmd":"release"}`, `{"cmd":"follow","argus_id":63}`, `{"cmd":"mode","mode":"search"}` |

Every decision records *why* ("released: max_attend 60s reached"). That makes
tuning possible and is what a director agent would read.

---

## 12. Testing without a person walking around

- **Fake PTZ + simulated scene.** Simulated people move in world angles. Given
  the fake camera's pose and a lens model, the simulator produces argus-style
  messages, including made-up latency, missed detections and ID swaps after
  moves. The whole attention and control loop runs in a unit test.
- **Replay.** Record real MQTT from argus with `mosquitto_sub` and play it back.
  This tests ingest and selection against real data, but not control, because
  the camera's movement is baked into the recording.
- **Camera-in-the-loop.** A `watchful probe` command, like `gonvif`'s slew test,
  checks a camera profile against the real camera.

---

## 13. Build order

1. **Profile + driver:** port the ONVIF code from `gonvif`; add a camera profile
   file holding the measured quirks; `watchful probe` and `watchful calibrate`.
2. **Ingest + world model:** parse analytics, convert to angles, own the target
   identity, apply blind windows. Test with the simulator.
3. **Motion feedback in argus:** the engine changes in
   [DESIGN-motion-feedback.md](DESIGN-motion-feedback.md), in this repo's engine.
   Measure ID survival per move before and after.
4. **Controller:** deadband, lead, settle. Prove it follows one person in
   simulation, then for real at a 100–200 ms argus publish period.
5. **Attention + selector:** the state machine, release rules, weighted score,
   filter expression, MQTT state/events/cmd.
6. **Searching:** a preset patrol that never crosses the pan seam.
7. **Topology B (optional):** wide-camera ingest and wide→PTZ calibration.
8. **Director agent (optional):** set-up-time policy writer first; run-time
   advisor only if it proves useful, after measuring NPU/CPU cost next to argus.

---

## 14. Where the code goes

This repo, argus-rtsp-watchful, is the fork of argus-rtsp-watcher that holds
both halves. Proposed layout, following the repo's existing Go conventions:

```
engine/                 C++ engine; the motion-feedback changes land here
cmd/watchful/           Watchful CLI: run, probe, calibrate
internal/watchful/
  ingest/               argus MQTT → observations
  world/                pixels → angles, target identity across argus ID changes
  attend/               attention state machine and release rules
  selector/             policy: weighted score + filter expression
  frame/                framing controller (deadband, lead, settle)
  ptz/                  PTZ interface, ONVIF driver, fake driver, camera profiles
  sim/                  simulated scene for testing without a camera
```

The watcher could supervise Watchful the way it already supervises the
nightlights consumer (`nightlightsSpec` in `cmd/watcher/main.go`).

---

## 15. Open questions

1. Is argus already analysing the Amcrest's stream, or only `reo1`? Topology A
   needs the Amcrest added as an argus stream with `period_ms` of 100–200.
2. Would a second, fixed wide camera be acceptable (topology B)? With motion
   feedback in argus it is no longer needed to keep track IDs, but it still
   means the room is watched while the PTZ camera is pointed elsewhere.
3. Will the final PTZ camera have optical zoom? It changes "properly in view"
   from centring to centring plus sizing.
4. Who issues commands, and from where? An operator UI, BrightSign
   presentation logic, or only the policy?
5. What counts as "interesting" at the first real site? That decides the
   default weights.
6. Privacy: following a person with a camera is more intrusive than counting
   them. Does the deployment need signage, or a rule against following someone
   for long?
