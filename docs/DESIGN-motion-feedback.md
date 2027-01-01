# Watchful — Camera-motion feedback from the controller to argus (over MQTT)

Status: **exploration**, 2026-12-31. Companion to [DESIGN-watchful.md](DESIGN-watchful.md).

## The idea

When Watchful moves the camera, every person in the image jumps sideways at
once. Argus's tracker thinks they all moved, so track IDs break or swap, and
people appear to leave and re-enter. DESIGN-watchful.md section 3.1 works around this
*outside* argus, by re-matching people in Watchful.

This document fixes it *inside* argus instead. Before and after each move,
the controller publishes a short MQTT message saying "the camera is moving"
and then "it moved by this much". The engine pauses its tracker during the
move and then shifts every track by the known amount. People keep their IDs.

MQTT stays as the only transport. The broker is already on the player, the
engine already links libmosquitto, and a local publish costs about a
millisecond. The change is a small, opt-in engine feature, and any PTZ
controller can use it, not just Watchful.

---

## 1. What changes where

| Where | Change | Size |
|---|---|---|
| argus engine | New `MotionInput`: its own mosquitto client, subscribes to the stream's `motion` topic | New file, ~150 lines |
| argus engine | Supervisor loop: skip tracker updates for frames captured during a move; apply the shift when the move ends | ~60 lines in `orchestrator.cpp` |
| argus engine | `Tracker` and `ByteTrackLite`: new `apply_camera_motion()` that shifts all track state | ~80 lines |

Note (2026-12-31): the engine as configured runs the legacy `Tracker`, not
ByteTrack. Both trackers implement `apply_camera_motion()`, and both have tests.
| argus engine | Analytics message: new `motion` object; new `motion_ack` topic | ~40 lines in [`mqtt_publisher.cpp`](../engine/src/output/mqtt_publisher.cpp) |
| argus engine | Config: `motion_input` block, off by default | ~30 lines |
| argus watcher | `configgen`: render the per-stream `motion` topic | A few lines |
| Watchful | Publish `start`/`end` around every move; read `motion` and `motion_ack` | Part of the PTZ actor |

The changes go in this repo (argus-rtsp-watchful, a fork of argus-rtsp-watcher).
Because the feature is off by default and changes nothing when unused, it could
go upstream.

---

## 2. Topics and messages

All topics sit under the stream's existing prefix, because the engine owns
what they mean.

| Topic | Direction | QoS | Retained |
|---|---|---|---|
| `bs/argus/<id>/motion` | controller → engine | 1 | no |
| `bs/argus/<id>/motion_ack` | engine → controller | 1 | no |
| `bs/argus/<id>/analytics` | engine → everyone | 0 (as today) | no |

QoS 1 for `motion` because a lost `end` would leave the tracker paused until
its timeout. The broker is local, so QoS 1 costs almost nothing.

### 2.1 `motion` (controller → engine)

```json
{ "schema": "motion/v1", "epoch": 42, "phase": "start",
  "t_ms": 1767196800123, "expect_ms": 900, "source": "watchful" }
```

```json
{ "schema": "motion/v1", "epoch": 42, "phase": "end",
  "t_ms": 1767196801040,
  "shift_px": [-312.0, 18.5], "scale": 1.0,
  "pose": { "pan": -0.42, "tilt": 0.90, "zoom": 0.0 } }
```

```json
{ "schema": "motion/v1", "epoch": 42, "phase": "abort", "reason": "controller offline" }
```

| Field | Meaning |
|---|---|
| `epoch` | Increases by one per move. Ties `start`, `end` and the ack together. |
| `phase` | `start` (sent just before the camera is commanded), `end` (sent when the move has finished), `abort` (give up on this move) |
| `t_ms` | Wall-clock epoch ms, the same clock as the engine's `det_ts`. Frames captured from `start.t_ms` to `end.t_ms + settle_ms` are treated as "during the move". |
| `expect_ms` | How long the controller expects the move to take. The engine uses it to time out a move whose `end` never arrives. |
| `shift_px` | How far a point in the middle of the image moved, in source-frame pixels, `[dx, dy]` |
| `scale` | Zoom change as a size ratio; `1.0` for no zoom |
| `pose` | The camera's position afterwards, for logs and for the ack |

**The controller works out `shift_px`, not the engine.** The controller owns
the camera profile and the lens calibration (DESIGN-watchful.md section 8), so the
engine never needs to know the lens or what a pan unit means. It only applies
a pixel shift.

### 2.2 `motion_ack` (engine → controller)

```json
{ "schema": "motion_ack/v1", "epoch": 42, "result": "applied",
  "tracks_shifted": 3, "paused_ms": 1080, "dropped_frames": 9 }
```

`result` is one of:
- `applied`: tracks were shifted.
- `timeout`: no `end` arrived in time, so the engine resumed without a shift and reset the tracker.
- `aborted`: an `abort` message arrived.
- `ignored`: the epoch was old, or the feature is disabled.

### 2.3 New field in `analytics`

```json
"motion": { "state": "idle", "epoch": 42, "applied_epoch": 42 }
```

`state` is `idle`, `moving` or `settling`. Any consumer can tell that the boxes
in this message came from a stable camera (`idle`) and that the last move has
already been allowed for (`applied_epoch` equals the epoch the consumer is
waiting for). Watchful ignores every message that isn't `idle` with the
expected `applied_epoch`, so it never needs to guess from clocks.

---

## 3. One move, end to end

```mermaid
sequenceDiagram
    participant C as Watchful PTZ actor
    participant B as mosquitto (player)
    participant E as argus engine
    participant P as PTZ camera

    C->>B: motion {epoch 42, phase start, t_ms, expect_ms}
    B->>E: (≈1 ms)
    E->>E: state = moving; stop feeding the tracker<br/>frames with capture time ≥ start.t_ms
    C->>P: ONVIF AbsoluteMove (blocks until done)
    Note over E: detections keep arriving and are dropped;<br/>tracks are held, not aged
    P-->>C: move finished
    C->>P: GetStatus → actual pose
    C->>C: shift_px from the pose change and the lens model
    C->>B: motion {epoch 42, phase end, t_ms, shift_px}
    B->>E: (≈1 ms)
    E->>E: state = settling until end.t_ms + settle_ms
    E->>E: before the first frame after settling:<br/>apply_camera_motion(shift_px, scale, paused_s)
    E->>B: motion_ack {epoch 42, applied, tracks_shifted 3}
    E->>B: analytics {motion: idle, applied_epoch 42, tracks: same IDs}
    B->>C: ack + analytics
    C->>C: resume framing with the same target ID
```

**Order matters on the controller side:** publish `start` *before* sending the
ONVIF command, and `end` only after the move finishes and the pose is read
back. The `start` message reaches the engine in about a millisecond, and the
camera only begins moving after an HTTP round trip, so no frame captured
during motion can slip in ahead of it.

---

## 4. Engine changes in detail

### 4.1 `MotionInput`

A new class with its **own** mosquitto client, separate from `MqttPublisher`.
The publisher stays an output; this is an input, and mixing them would tangle
two lifecycles.

- `mosquitto_new` with client id `<device>-<stream>-motion`, subscribe to the
  configured topic at QoS 1, `mosquitto_loop_start`.
- The message callback parses and checks the JSON (schema, epoch, phase,
  numbers finite and in range) and pushes a `MotionEvent` onto a small
  mutex-protected queue. **It never touches the tracker**: the tracker belongs
  to the supervisor thread.
- If the broker connection drops while a move is active, treat it as an
  `abort`.

### 4.2 Supervisor loop

At the top of each tick, before `person_tracker_.update(...)`
([`engine/src/orchestration/orchestrator.cpp`](../engine/src/orchestration/orchestrator.cpp), around line 933), drain the queue into a small state machine:

```mermaid
stateDiagram-v2
    [*] --> Idle
    Idle --> Moving: start(epoch)
    Moving --> Settling: end(epoch) with shift
    Moving --> Idle: abort, or now > start + expect_ms + max_overrun_ms (reset tracker)
    Settling --> Idle: first detection captured after end.t_ms + settle_ms<br/>(apply_camera_motion, then ack)
    Settling --> Moving: start(epoch+1) (a new move before settling finished: keep the old shift, add the next)
```

The gate uses the **detection frame's capture time** (`det_ts`), not the
supervisor's tick time. `Tracker::update` is currently given the tick time
`now`, which says when the loop ran, not when the frame was taken. A detection
captured before the move but processed during it is still good. A detection
captured during the move but processed after it is not.

While `Moving` or `Settling`:
- **Don't call `person_tracker_.update()`.** That is what keeps tracks alive.
  Aging (`missed`, `max_missed`, ByteTrack's `max_age`) only advances inside
  `update()`, so skipping it holds every track exactly as it was.
- Keep publishing analytics with the held tracks and `motion.state` set, so
  consumers see that time is passing and why the boxes are frozen.
- Suppress `enter`/`exit` events (they can't fire anyway while the tracker is
  not updated).

Moves back to back (a correction right after a correction) add their shifts
together before applying them.

### 4.3 `apply_camera_motion(dx, dy, scale, paused_s)`

Shift every piece of per-track pixel state, in both tracker layers, so that
from the tracker's point of view the camera never moved:

| Layer | State to shift |
|---|---|
| `ByteTrackLite::Trk::kf` (`KFDiag2D`) | `cx += dx`, `cy += dy`; `w *= scale`, `h *= scale`. Keep `vx`, `vy`: they are the person's own motion, because no frames from the move were fed in. Widen the position covariance `P[0]`, `P[1]` a little, to say "less sure where they are now". |
| `Tracker::TrackStateInternal` | Smoothed box `x0..y1`, `cx`, `cy`, `cx_prev`, `cy_prev`, and **every history ring buffer**: `cx_hist`, `cy_hist`, `x0_hist`…`y1_hist` (and `w_hist`, `h_hist`, `area_hist` by `scale`) |
| Both | Advance each track by its own velocity for the pause (`cx += vx × paused_s`, capped), then set `last_ts` to now, so the next `predict` doesn't see a 1-second gap |

The ring buffers are the easy part to miss, and the most important. The
tracker computes speed and direction from them. If the buffers aren't shifted,
the first update after a move sees a 300-pixel jump. That gets clamped to
`max_speed_px_s`, and the track reports a burst of false motion and a wrong
direction.

**Shift versus homography.** A pan rotates the camera about its centre. In an
undistorted image that is exactly a perspective transform (a homography), not
a uniform shift. With this camera's barrel distortion, a uniform shift is
wrong by more near the image edges. Start with `shift_px` + `scale`. IoU
matching tolerates the error for moderate moves. If ID survival is poor on
large pans, add an optional `homography` field (a 3×3 matrix in pixel space,
computed by the controller from its lens model) in `motion/v2`.

### 4.4 Config

```json
"motion_input": {
  "enabled": true,
  "topic": "bs/argus/amcrest-ptz/motion",
  "ack_topic": "bs/argus/amcrest-ptz/motion_ack",
  "settle_ms": 150,
  "max_overrun_ms": 2000,
  "max_shift_frac": 1.0
}
```

`max_shift_frac` rejects absurd shifts (more than one frame width by default)
rather than applying them. The watcher's `configgen` fills in both topics from
the stream id, the same way it does the analytics topic.

### 4.5 Also worth doing in the same change

Tracks still only come out every 100 ms (the supervisor loop's fixed sleep),
and only as often as `period_ms` allows (1 s by default). For the PTZ camera's
stream, set `period_ms` to 100. Optionally, have the supervisor wake when a new
detection arrives instead of on a fixed sleep. That removes up to 100 ms of
delay and is independent of this feature.

---

## 5. What can go wrong

| Situation | What happens |
|---|---|
| Controller crashes mid-move | The controller's MQTT **last will** is an `abort` on the `motion` topic, so the broker sends it when the controller drops. If even that fails, `expect_ms + max_overrun_ms` times the move out. Either way: resume, reset the tracker, ack `timeout`/`aborted`. That gives today's behaviour (new IDs), never a stuck tracker. |
| `end` lost | Can't happen at QoS 1 on a local broker short of a crash; covered by the timeout above. |
| Someone moves the camera from the Amcrest app | The engine knows nothing; behaviour is as today. Only moves announced through `motion` are compensated. |
| Controller on another machine | `t_ms` comparisons need both clocks in sync (NTP). If `t_ms` is more than 2 s from the engine's clock, the engine falls back to the time it *received* the message, and logs a warning. |
| Engine restarts mid-move | It starts in `Idle` with no tracks; the late `end` gets an `ignored` ack. The controller sees no `applied` ack and re-acquires its target the slow way (DESIGN-watchful.md section 3.1). |
| Bad shift (wrong calibration) | IDs break, as today. `motion_ack` and the health counters below make this visible. |

---

## 6. Measuring whether it works

Add one number to the engine's `health` object: **ID survival per move**. Of
the confirmed tracks held when a move started, how many matched again within
one second after it ended. Report the last value and a running average.

Test plan:
1. **Unit (engine tests):** feed synthetic detections, call
   `apply_camera_motion` with a known shift, feed the same people shifted.
   Expect the same IDs, no `exit`/`enter`, and no speed spike.
2. **Bench, before and after:** with people standing still, have Watchful pan
   back and forth 50 times. Compare ID survival with the feature off (today)
   and on. Then repeat with someone walking.
3. **Calibration check:** the measured shift (where a still person reappears)
   minus the announced `shift_px` gives the lens model's error across the
   frame. That feeds back into `watchful calibrate`.

---

## 7. What this changes in DESIGN-watchful.md

- **Topology A becomes much more attractive.** The main reason to prefer a
  fixed wide camera (topology B) was that a moving camera breaks tracking.
  With feedback, a single PTZ camera keeps its IDs.
- **Watchful's own re-matching (section 3.1) becomes the fallback**, used only
  when an ack says `timeout`, `aborted` or `ignored`.
- **The blind window becomes explicit.** Watchful no longer guesses from clocks
  which frames to ignore. It waits for `motion.state == "idle"` and the expected
  `applied_epoch`.
