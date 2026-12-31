# Argus RTSP Watcher

Run real-time person and gaze analytics on **multiple RTSP camera feeds** from a single NPU-equipped BrightSign player.

Disclaimer: This works for me -- that's the entire guarantee. Built with AI in the loop, so check your own biases before you love it or hate it on principle. Use at your own risk, fork freely, and don't @ me when it explodes. (But do drop me a note if it helps -- pay it forward.)

## This fork: argus-rtsp-watchful

This is a fork of argus-rtsp-watcher that adds **Watchful**, a controller that
points a PTZ camera at a detected person and keeps them in view. It picks one
person by a policy you write (who is looking at the display, who is close, who
has not had attention lately), follows them, lets go when they leave or stop
being interesting, and patrols presets in between.

Watchful is a separate Go program in [watchful/](watchful/). The watcher starts
and supervises it when a stream has a `ptz` block, the same way it runs the
nightlights consumer. It reads the stream's analytics from MQTT and drives the
camera over ONVIF.

### Turning it on

Add `ptz` (and, for best tracking, `motion_input`) to the PTZ camera's stream.
See [examples/config-ptz.example.json](examples/config-ptz.example.json):

```json
{
  "id": "ptz",
  "rtsp_url": "rtsp://192.0.2.163:554/cam/realmonitor?channel=1&subtype=0",
  "analytics_period_ms": 200,
  "motion_input": true,
  "ptz": {
    "enabled": true,
    "onvif": "192.0.2.163:80",
    "user": "watchful",
    "password_file": "/storage/sd/watchful/camera.pass",
    "policy": "/storage/sd/watchful/policy.yaml"
  }
}
```

| Key | Meaning |
|---|---|
| `analytics_period_ms` | How often the engine publishes analytics (100–10000). Use 100–200 for a followed camera; the default is slower. |
| `motion_input` | `true`, or an object with `settle_ms` (0–2000, default 150), `max_overrun_ms` (100–10000, default 2000) and `max_shift_frac` (0–2, default 1). The engine listens on `bs/argus/<id>/motion` for Watchful's move announcements and shifts its tracks so people keep their IDs while the camera moves. Analytics then use schema `analytics/v7.2` and carry a `motion` object. |
| `ptz.onvif` | Camera ONVIF `host:port`. |
| `ptz.user`, `ptz.password_file` | Camera account. Keep the password in a file readable only by the player; `password` also works, but the zone dashboard shows it as `********`. |
| `ptz.profile` | Camera profile name or file. Default `amcrest-ip4m-1041b` (bundled). |
| `ptz.policy` | Watchful policy YAML. Without one, the built-in defaults apply. Edits are picked up within 2 s. See [watchful/examples/policy.example.yaml](watchful/examples/policy.example.yaml). |

### Watching and steering it

Watchful publishes retained state on `watchful/<id>/state` and decisions on
`watchful/<id>/events` (for example "released person 3: max_attend"). Send
commands to `watchful/<id>/cmd`:

```sh
mosquitto_sub -h <player> -t 'watchful/#' -v
mosquitto_pub -h <player> -t watchful/ptz/cmd -m '{"cmd":"release"}'
mosquitto_pub -h <player> -t watchful/ptz/cmd -m '{"cmd":"follow","argus_id":12}'
mosquitto_pub -h <player> -t watchful/ptz/cmd -m '{"cmd":"mode","mode":"hold"}'   # auto | search | hold
```

### Tools

The `watchful` binary also has set-up commands. Run them from a laptop on the
camera's network, or on the player:

| Command | What it does |
|---|---|
| `watchful probe --config config.json --stream ptz` | Times real moves and compares them with the camera profile. |
| `watchful calibrate --config config.json --stream ptz --write my-camera.yaml` | Fits the lens model while one person stands still in view. Turn `motion_input` off first. |
| `watchful validate-policy policy.yaml [--replay capture.txt]` | Checks a policy and, given recorded MQTT (`mosquitto_sub -v` output), prints who it would have watched and why. |

Build and test it with `make build-watchful` and `make test-watchful`;
`make build` packages it with everything else.

### Design

- [docs/DESIGN-watchful.md](docs/DESIGN-watchful.md): the controller. How it
  chooses a person, keeps them framed, decides they are no longer of interest,
  and goes back to searching. Includes the measured behaviour of the Amcrest
  IP4M-1041B.
- [docs/DESIGN-motion-feedback.md](docs/DESIGN-motion-feedback.md): an opt-in
  engine change. The controller announces each camera move over MQTT, and the
  engine shifts its tracks so people keep their IDs while the camera moves.

Everything below describes the upstream watcher. This fork changes it only by adding the keys above and supervising Watchful.

## Try it Now!

Want to see it run before building anything? Grab the prebuilt extension, drop it on an SD card, and reboot the player — no toolchain, no cross-compile, no cache setup.

1. **Download the prebuilt extension** (`.bsfw`):

   ```sh
   curl -L -O https://github.com/brightsign/argus-rtsp-watcher/releases/download/v0.1.2/cobra-standalone-npu_watch-0.1.2.bsfw
   ```

   This is the **cobra-family** standalone build, v0.1.2 — it runs on any cobra-family player (XT5, XS6, HD6). See the [releases page](https://github.com/brightsign/argus-rtsp-watcher/releases) for other versions.

2. **Copy it to the root of an SD card:**

   ```sh
   cp cobra-standalone-npu_watch-0.1.2.bsfw /media/<you>/<SD-CARD>/
   ```

   A player applies a `.bsfw` from the SD-card root automatically on boot.

3. **Insert the card and reboot the player.** On boot it installs the extension and starts the watcher.

4. **Configure your camera(s).** The watcher needs a `config.json` telling it which streams to run — it won't analyze anything until you give it one. Create `/storage/sd/configs/config.json` listing your RTSP sources:

   ```json
   {
     "streams": [
       { "id": "lobby", "rtsp_url": "rtsp://192.0.2.10:8554/lobby", "target_fps": 10 }
     ]
   }
   ```

   The watcher hot-reloads it within a few seconds — no reboot needed to add, remove, or retune cameras. No camera handy? [Test without one](#testing-without-cameras). Full field reference is in [Configuration](#configuration).

5. **See it working.** Two ways:

   - **Browse to the on-player dashboard** at `http://<player-ip>:20300` — it lists your streams, shows each camera's live snapshot, and exposes controls (draw a detection [zone](#zones-regions-of-interest) and save it straight into the live config).
   - **Watch the analytics over MQTT:**

     ```sh
     mosquitto_sub -h <player-ip> -t 'bs/argus/#' -v
     ```

That's it — you're running multi-camera analytics on the NPU. The rest of this README covers [how to use it](#configuration) in depth and [how to build it yourself](#building).

> **Building this? Read [docs/PRE-REQS.md](docs/PRE-REQS.md) first.** The cross-compile
> SDK, RKNN toolkit, and compiled models come from a **shared build cache outside the
> repo** (`BS_CACHE_DIR`, default `../argus-build-cache`), provisioned once per box and
> reused across the sibling BrightSign NPU extensions. PRE-REQS covers populating that
> cache and pointing this repo at it; then `make package` builds everything.

## What it does

Argus RTSP Watcher turns one BrightSign player into a multi-camera audience-measurement node. Point it at several RTSP streams and it runs the [Argus](../argus-audience-measurement-extension) person + gaze pipeline on each one, on the player's Rockchip NPU, and publishes per-stream analytics over MQTT.

For every camera it reports, per person: a bounding box, whether they're looking at the display (gaze), dwell time, movement direction and speed, and entry/exit events — with stable per-person IDs across frames. It can also serve each stream as an annotated MJPEG video (boxes drawn on the frame) for a browser.

The design goal: several cameras, one player, no cloud. All inference runs on-device; no images leave the player unless you enable the preview server.

### Why it exists

The base Argus extension analyzes **one** camera per player. Many installs have several cameras covering one space but want one player doing the compute. The NPU already has the headroom — several streams at 5–10 fps fit within the inference budget of one stream at 30 fps, and on an XT5 that stretches to eight — so what was missing was a way to run and supervise N pipelines at once. That's this project.

## Key features

- **Multiple RTSP streams, one player** — configurable N (up to 8 on XT5).
- **Per-person analytics** — person box, gaze + gaze time, dwell, direction, speed, entry/exit, stable track IDs.
- **Per-stream MQTT** — `bs/argus/<stream-id>/analytics`, ~1 msg/s. See **[docs/bounding-boxes.md](docs/bounding-boxes.md)** for the box data.
- **Light/dark detection** — per-stream real-world light state (`LIGHT`/`DARK`/`UNKNOWN`), IR-aware, on `bs/argus/<stream-id>/light` and in the analytics message. See [Light/dark detection](#lightdark-detection).
- **Zones of interest** — draw a per-camera rectangle and each person reports `in_zone` (their feet inside it). Set it with `tools/zone-picker.sh`; see [Zones](#zones-regions-of-interest).
- **Browser preview** — optional annotated MJPEG per stream (boxes over the video).
- **Live reconfiguration** — edit `config.json` and streams are added/removed/retuned without restarting the others.
- **Fault isolation** — each stream is its own process group; one camera failing never touches the others; automatic restart with backoff.
- **Health endpoint** — `GET :9200/healthz` reports per-stream state and capacity.

## Architecture

```mermaid
flowchart LR
    subgraph Cameras["RTSP cameras"]
        C1["cam 1"]
        C2["cam 2"]
        C3["cam N"]
    end
    subgraph Player["BrightSign player (one device)"]
        W["watcher (Go supervisor)"]
        subgraph Eng["per-stream engines"]
            E1["argus-engine #1"]
            E2["argus-engine #2"]
            E3["argus-engine #N"]
        end
        NPU["Shared NPU (all cores)"]
        BRK["mosquitto :1883"]
        subgraph Prev["per-stream MJPEG (:20200+i)"]
            P1["image-stream-server"]
        end
    end
    C1 --> E1
    C2 --> E2
    C3 --> E3
    W -. spawn / monitor / reconcile .-> E1 & E2 & E3 & P1
    E1 & E2 & E3 --> NPU
    E1 & E2 & E3 -->|bs/argus/&lt;id&gt;/analytics| BRK
    E1 & E2 & E3 -->|annotated JPEG| P1
    BRK --> SUB["MQTT subscribers"]
    P1 --> BROWSER["browser"]
```

The **watcher** is a small Go supervisor. It discovers `config.json`, renders one engine config per stream, starts one mosquitto broker plus one engine and one MJPEG preview server per stream, and supervises them all. The **engine** is a lean copy of the Argus person+gaze pipeline (YOLOX person detection + RetinaFace face/gaze + ByteTrack), one process per stream. See **[docs/DESIGN.md](docs/DESIGN.md)**.

## Supported hardware

| Player | SoC | NPU | Streams (person + gaze) |
|--------|-----|-----|-------------------------|
| **XT5** | RK3588 | 3-core, 6 TOPS | 8 @ 5–10 fps (primary target) |
| **XS6/XD6** | RK3576 | 2-core, 4 TOPS | 4 @ 5–10 fps |
| **LS5 / HS5** | RK3568 | 1-core, 1 TOPS | 1 stream (multi-stream not supported at target fps) |

Configuring more streams than a tier's capacity is a startup warning, not a failure.

## Prerequisites

- **A player**: an NPU-equipped BrightSign player (RK3588/RK3576/RK3568) with SSH enabled.
- **RTSP sources** reachable from the player, carrying **plain RTSP** H.264/H.265. Cameras that only offer secure RTSP (`rtsps://` / SRTP, e.g. UniFi Protect) must be fronted by an RTSP proxy — see [RTSP sources & MediaMTX](#rtsp-sources--mediamtx). To test with **no cameras at all**, serve looped video files as RTSP with the harness in [test/rtsp-sim/](test/rtsp-sim/).
- **To build**: an x86_64 Linux host with Docker (for RKNN model compilation), Go 1.22+, `git`, network access, and the BrightSign aarch64 cross-compile SDK. All runtime assets are built on the host from pinned upstream sources; you cannot build on the player. See **[docs/PRE-REQS.md](docs/PRE-REQS.md)** for one-time SDK + shared-cache setup, and [Building](#building) for the per-asset breakdown.

## Quick start

1. **Write `config.json`** listing your streams:

   ```json
   {
     "streams": [
       { "id": "lobby",      "rtsp_url": "rtsp://192.0.2.10:8554/lobby",      "target_fps": 10 },
       { "id": "entrance", "rtsp_url": "rtsp://192.0.2.10:8554/entrance", "target_fps": 10 },
       { "id": "aisle",   "rtsp_url": "rtsp://192.0.2.10:8554/aisle",   "target_fps": 5  }
     ]
   }
   ```

2. **Put it on the player's SD card** at `/storage/sd/configs/config.json`. It wins the config-discovery order, so no rebuild needed to change cameras.

3. **Install the extension** (see [Deploying to a player](#deploying-to-a-player)) and reboot.

4. **Watch the data**:

   ```sh
   mosquitto_sub -h <player-ip> -t 'bs/argus/#' -v
   ```

   You should see one message per second per stream on `bs/argus/lobby/analytics`, `.../entrance/analytics`, `.../aisle/analytics`.

5. **(Optional) Mark a zone** to learn when someone is standing in a specific area — see [Zones](#zones-regions-of-interest).

## Configuration

### `config.json`

The single operator-facing file. Top-level sections: `streams` (required), `mediamtx` (optional), `engine` (optional), and `log_level` (optional). Strict parsing: no comments, no unknown keys.

| Field | Required | Notes |
|-------|----------|-------|
| `streams` | yes | The list of cameras to run, one engine each (fields below). |
| `mediamtx` | no | `{ "enabled": bool, "config": "<path>" }` — run the bundled on-player RTSPS proxy. Default off. See [Running the proxy on the player](#running-the-proxy-on-the-player-optional). |
| `engine` | no | The per-stream engine template (models, thresholds, MQTT, logging). Omit to inherit the packaged default; include to override it. Rendered per stream, with `confidence`/`zone`/`target_fps`/`rtsp_url` applied on top. |
| `log_level` | no | Global engine log verbosity: `debug`, `info`, `warn`, `error`, or `critical`. Omit to inherit the template (`info`). Set `warn` to silence the engine's continuous per-event INFO logs. Set `debug` for performance diagnosis: it adds one line per second per stream with the cost of each stage (`input_rtsp: NV12->BGR convert`, `capture_loop: stage ms`, `inference_worker: stage ms`, as avg/max milliseconds). Applies to every stream's engine process. Where the logs go, and how to read them, is under [Logs](#logs). |
| `preview_stride` | no | Save one preview frame in every N processed frames: `1` (the default) updates the preview on every processed frame, `2` on every other, and so on, up to `30`. Higher values trade a choppier preview for less JPEG encoding. |
| `streams[].id` | yes | Unique, `^[A-Za-z0-9_-]+$`. Becomes the MQTT topic and preview port index. |
| `streams[].rtsp_url` | source* | The camera/proxy RTSP URL. |
| `streams[].file_path` | source* | A local video file to analyze instead of a live feed (test/offline). |
| `streams[].usb` | source* | `true` to capture from the player's local USB camera. The device is auto-detected. |
| `streams[].usb_width` | no | USB capture width in pixels. Only with `usb: true`; omit for the engine default. |
| `streams[].usb_height` | no | USB capture height in pixels. Only with `usb: true`; omit for the engine default. |
| `streams[].usb_fps` | no | USB capture frame rate. Only with `usb: true`; omit for the engine default. |
| `streams[].target_fps` | no | Default `10`; intended range 5–10. The most often the engine starts inference on this stream. It waits for each slot and then takes the **newest** frame, so the NPU is not driven harder than asked and the frame it picks is as fresh as possible. A stream whose frames take longer than the slot simply runs slower; there is no catch-up burst. `0` removes the cap. |
| `streams[].confidence` | no | Person-detection threshold, `0.0`–`1.0`. Omit for the engine default (`0.5`). See [Detection confidence](#detection-confidence). |
| `streams[].detect_faces` | no | `false` disables face detection (RetinaFace) on this stream, cutting NPU/CPU load; person detection, tracking, and zones keep running, but gaze/attention go empty. Omit (or `true`) to keep faces on. |
| `streams[].zone` | no | Custom "important area" as `[x0,y0,x1,y1]`, normalized 0..1. When set, each track reports `in_zone`. Draw it with the on-player dashboard (`:20300`) or `tools/zone-picker.html`. |
| `streams[].light` | no | Light/dark detection settings (`enabled`, `interval_seconds`, thresholds, ...). Defaults apply to omitted fields. See [Light/dark detection](#lightdark-detection). |
| `streams[].zone_mode` | no | How a box is tested against the zone: `any` (default) — any part of the box overlapping the zone counts; `base` — only when the box's feet (bottom-centre) are inside. |

*Each stream names exactly one source: `rtsp_url`, `file_path`, or `usb`.

### Choosing a source

Every stream has exactly one input. Pick the one that matches where the video comes from:

```json
{
  "streams": [
    { "id": "porch",  "rtsp_url": "rtsp://192.0.2.10:8554/porch", "target_fps": 10 },
    { "id": "sample", "file_path": "/storage/sd/clips/lobby.mp4",     "target_fps": 10 },
    { "id": "local",  "usb": true, "usb_width": 1280, "usb_height": 720, "usb_fps": 30, "target_fps": 10 }
  ]
}
```

- **`rtsp_url`** — a live camera or an RTSP proxy (the normal case).
- **`file_path`** — a video file on the player, for offline runs and accuracy testing.
- **`usb`** — the player's attached USB camera. The engine auto-detects the device node, so you do not name it. The `usb_width`/`usb_height`/`usb_fps` keys are optional overrides for how the camera is opened; leave them out to let the engine choose. Setting any `usb_*` key without `usb: true` is a config error.

### Detection confidence

`confidence` sets how sure the detector must be before it reports a person, from `0.0` (accept everything) to `1.0` (accept nothing). It defaults to the engine's built-in `0.5`. Lower it to catch more distant or partially-occluded people at the cost of more false positives; raise it to suppress spurious boxes in a busy scene. It is per stream, so a hard camera can run looser than a clean one:

```json
{
  "streams": [
    { "id": "far-lot", "rtsp_url": "rtsp://192.0.2.10:8554/far-lot", "confidence": 0.35 },
    { "id": "lobby",   "rtsp_url": "rtsp://192.0.2.10:8554/lobby",   "confidence": 0.6  }
  ]
}
```

### Discovery order

The watcher looks for `config.json` in this order, first found wins (no CLI/env override):

1. `/storage/sd/configs/config.json`  ← standard location
2. `/storage/sd/config.json`
3. `/storage/ssd/configs/config.json`
4. `/storage/ssd/config.json`
5. the packaged default inside the extension

See **[examples/](examples/)** for ready-to-copy `config.json` files (basic,
USB, and a multi-stream feature showcase).

### Zone dashboard (on the player)

The extension runs an on-player **zone dashboard** at `http://<player>:20300`
(the bundled `config-server`, supervised by the watcher). It lists your streams,
shows each camera's live snapshot, and lets you **draw a detection zone** on it
and **Save** — the write lands in the live `config.json` and the dashboard signals
the watcher (`SIGHUP`) to re-read it at once (no reboot; if the signal can't be
sent, the watcher's file watch applies it within a few seconds). The zone then
shows as a faint green outline on that camera's annotated feed. Each card also has
the per-stream **confidence** slider and **faces** on/off toggle.
(`tools/zone-picker.html` remains as an offline host-side picker that exports zone
coordinates to paste by hand.)

The **Global settings** panel sets the engine **log level** for every stream. A new
level changes each engine's rendered config, so the engines restart to apply it and
video pauses briefly.

**Restart services** (bottom bar) sends the watcher `SIGUSR1`: it re-reads
`config.json` **and** `mediamtx.yml`, then restarts mediamtx and every engine and
preview server — without a reboot. Use it after editing `mediamtx.yml` or any file
the watcher cannot see change. The dashboard itself and the MQTT broker are left
running. Only saved settings are applied; unsaved edits on the page are not. The
`POST /restart` endpoint requires an `X-Argus-Action: restart` header, so a web page
on another origin cannot trigger it.

## RTSP sources & MediaMTX

The engine consumes **plain RTSP** carrying **H.264 or H.265**. Point each
stream's `rtsp_url` at a camera or an RTSP proxy. Other codecs (e.g. VP9) must be
transcoded to H.264 first.

### Why a proxy is often required

BrightSign players **do not yet support secure RTSP** — `rtsps://` with SRTP
encryption. Several camera systems only expose their streams that way, so the
player cannot open them directly:

- **UniFi Protect** serves `rtsps://<nvr>:7441/<token>?enableSrtp` (SRTP-encrypted).
- Other cameras send non-standard RTP packetization that needs normalizing, only
  publish on demand, or you simply want one upstream pull fanned out to several
  readers.

The fix is a small **RTSP proxy** — [MediaMTX](https://github.com/bluenviron/mediamtx) —
on an always-on LAN host (a mini PC, NUC, or Pi). It pulls from each camera and
re-publishes a **plain `rtsp://`** stream the player can read. Your `config.json`
then points at the proxy, not the camera.

```
 UniFi / SRTP cameras ──rtsps(7441)──▶  MediaMTX proxy  ──rtsp(8554)──▶  BrightSign player
                                        (converts to plain RTSP)
```

### Configuring MediaMTX (UniFi Protect example)

`mediamtx.yml` on the proxy host:

```yaml
rtsp: yes
rtspAddress: :8554
rtmp: no
hls: no
webrtc: no
srt: no

paths:
  entrance:
    # UniFi Protect serves the SAME stream token as PLAIN RTSP on port 7447.
    # Use 7447 -- NOT the rtsps/SRTP variant on 7441 (?enableSrtp): the player
    # can't decrypt SRTP, and that variant also garbles through MediaMTX
    # (STAP-B / AU-index RTP errors). The token comes from the Protect UI:
    # camera -> Settings -> Advanced -> enable RTSP.
    source: rtsp://<nvr-ip>:7447/<camera-token>
    sourceOnDemand: no    # keep warm so the player gets its first frame quickly
    rtspTransport: tcp    # UniFi's oversized RTP packets get truncated over UDP
```

Run it with podman (or docker):

```sh
podman run -d --name mediamtx --network host \
  -v ./mediamtx.yml:/mediamtx.yml:ro bluenviron/mediamtx:latest
```

Then set `"rtsp_url": "rtsp://<proxy-ip>:8554/entrance"` in `config.json`
(see `examples/config-advanced.example.json`).

> **Key points:** use port **7447** (plain RTSP), never 7441 (`rtsps`/SRTP); pull
> over **TCP**; and keep `sourceOnDemand: no` so the stream stays warm and the
> engine's first-frame wait doesn't time out.

### Running the proxy on the player (optional)

Instead of a separate LAN host, the extension can run MediaMTX **on the player
itself**, supervised by the watcher (crash-restarted, cleanly stopped). It's
**opt-in** — off by default. Enable it in `config.json`:

```json
{
  "streams": [
    { "id": "entrance", "rtsp_url": "rtsp://localhost:8554/entrance", "target_fps": 10 }
  ],
  "mediamtx": { "enabled": true }
}
```

MediaMTX reads its config first-found from:

```
/storage/sd/configs/mediamtx.yml      # operator override (survives reinstall)
/storage/sd/mediamtx.yml
<extension dir>/mediamtx.yml           # packaged default (placeholders)
```

Put your `paths:` (the same `mediamtx.yml` shown above) in
`/storage/sd/configs/mediamtx.yml`, point each `config.json` stream at
`rtsp://localhost:8554/<path>`, and reboot or `bsext_init restart`. The
port-7447-vs-7441 guidance above still applies. See
[docs/mediamtx-secure-rtsp.md](docs/mediamtx-secure-rtsp.md) for the TLS details.

> On-player proxying uses the player's CPU/RAM; for many streams a dedicated LAN
> host is still the better choice. Measure before committing to it in production.

### Testing without cameras

Serve looped video files as RTSP with the bundled harnesses — no proxy or
cameras needed:

- [test/rtsp-sim/](test/rtsp-sim/) — several looped clips as separate cameras.
- [test/loop-stream/](test/loop-stream/) — one clip on N channels, used by the
  accuracy test that checks all channels report the same results.

## Outputs

### MQTT (primary)

Broker on the player, port `1883`, anonymous. One topic per stream: `bs/argus/<id>/analytics`, schema `analytics/v7.1` (additive over v7.0), ~1 msg/s. The per-person bounding boxes and gaze boxes are in the `tracks[]` array. A second topic, `bs/argus/<id>/light`, carries the scene light state — see [Light/dark detection](#lightdark-detection).

When a stream has a `zone` configured, each track also carries an `in_zone` boolean — see [Zones](#zones-regions-of-interest).

**→ Full detail, schema, coordinate system, and code examples: [docs/bounding-boxes.md](docs/bounding-boxes.md).**

#### Consuming the feeds

Any MQTT client works. The repo also ships a minimal example client that prints each message's JSON (one per line, connection logs on stderr), so you can pipe it to `jq`:

```sh
# raw JSON from every feed
mosquitto_sub -h <player-ip> -t 'bs/argus/#'

# bundled example client -> jq
make -C example-client build
example-client/bin/argus-example-client --broker <player-ip>:1883 | jq .

# only messages where someone is in a zone
example-client/bin/argus-example-client --broker <player-ip>:1883 \
  | jq -c 'select(any(.tracks[]?; .in_zone == true))'
```

### Light/dark detection

Each stream reports whether the scene is really light or dark. It is IR-aware: a monochrome night image from an IR-illuminated camera (near-zero chroma) is reported `DARK` even though the pixels are bright. In colour mode the decision uses smoothed luminance with hysteresis (a dead-band between `dark_luma` and `light_luma`) and a minimum dwell time so the state does not flap. Set `monochrome_camera: true` for feeds that are always grayscale; that skips the chroma rule and decides on luminance alone, which is less robust against IR illuminators.

```mermaid
flowchart LR
    F[Frame ROI sample] --> E[EMA luma and chroma]
    E --> C{chroma below threshold?}
    C -->|yes, IR/mono| D[DARK, level 0]
    C -->|no, colour| L{luma vs dark_luma / light_luma}
    L -->|"<= dark_luma"| D2[DARK]
    L -->|">= light_luma"| LT[LIGHT]
    L -->|in between| H[hold current state]
```

**Light topic.** `bs/argus/<id>/light` is published every `interval_seconds` (default 10) with `event: "periodic"`, and immediately on a state change with `event: "change"` (when `on_change` is true). It is published **retained** (`retain: true`) at **QoS 1**, unlike the analytics topic, which is not retained by default, because it is a state topic: a subscriber that connects between heartbeats gets the current state at once.

The delivery envelope (`device_id`, `event`, `ts_ms`) sits at top level; the scene
measurement is nested under `light` — the same object the analytics message carries.

```json
{
  "device_id": "cam1",
  "event": "periodic",
  "ts_ms": 1746732409123,
  "light": {
    "state": "DARK",
    "level": 0,
    "ir_mode": true,
    "luma": 182.4,
    "chroma": 2.1
  }
}
```

| Field | Meaning |
|-------|---------|
| `device_id` | Stream/device id. |
| `event` | `periodic` or `change`. |
| `ts_ms` | Publish timestamp, epoch milliseconds. |
| `light.state` | `LIGHT`, `DARK`, or `UNKNOWN` (during warm-up). |
| `light.level` | Real-world light, `0`..`100`. Always `0` in IR mode. |
| `light.ir_mode` | `true` when the feed is a monochrome/IR night image. |
| `light.luma`, `light.chroma` | Smoothed luminance and chroma, for tuning thresholds. |

**Analytics message (schema `analytics/v7.1`).** When light detection is enabled the analytics message gains a scene-level `"light": {"state","level","ir_mode","luma","chroma"}` object and each track gains a `"light": "<STATE>"` field. Both are omitted when detection is disabled, so v7.0 consumers keep working.

**Configuration.** Add an optional `light` object to a stream in `config.json`. Every field is optional; omitted fields take the defaults below.

| Field | Default | Notes |
|-------|---------|-------|
| `enabled` | `true` | Run light detection for this stream. |
| `interval_seconds` | `10` | Periodic publish period on the light topic. |
| `on_change` | `true` | Also publish immediately on a state transition. |
| `dark_luma` | `40` | Smoothed luma at or below this means `DARK` (colour mode). |
| `light_luma` | `70` | Smoothed luma at or above this means `LIGHT` (colour mode). Must be `>= dark_luma`. |
| `chroma_threshold` | `10` | Smoothed chroma below this means IR/monochrome, reported `DARK`. |
| `ema_alpha` | `0.1` | Per-frame smoothing factor. |
| `min_dwell_seconds` | `5` | Minimum time in a state before it may flip. |
| `warmup_seconds` | `3` | State is `UNKNOWN` until this much data is gathered. |
| `roi_frac` | `0.6` | Central fraction of the frame that is sampled. |
| `sample_stride` | `8` | Minimum pixel sampling stride. |
| `monochrome_camera` | `false` | Always-grayscale feed: skip the chroma rule, luminance only. |

```json
{ "id": "cam1", "rtsp_url": "rtsp://192.0.2.101:554/stream1", "light": { "enabled": true, "interval_seconds": 10 } }
```

Design detail: [docs/superpowers/specs/2026-10-24-light-dark-detection-design.md](docs/superpowers/specs/2026-10-24-light-dark-detection-design.md).

### Browser preview (optional, on by default)

Each stream is served as annotated MJPEG (boxes drawn on the video) at:

```
http://<player-ip>:<port>/      port = 20200 + the stream's 0-based index in config.json
```

So the example config above gives `lobby` → `:20200`, `entrance` → `:20201`, `aisle` → `:20202`. The player must allow inbound on those ports. Annotated frames are written on-device to `/tmp/argus-frames/<id>/output.jpg`.

### The time stamp on the preview, and what `lag` means

Each annotated frame carries one line of text in its lower-left corner (turn it off with `enable_frame_stamp: false` in the engine config):

```
#48213  2024-12-31T23:52:03.456Z  lag 55ms  avg15s 61ms
```

| Part | Meaning |
|------|---------|
| `#48213` | The frame number: the engine's count of captured frames for this stream since the engine process started (it restarts from 1 when the engine restarts). |
| `2024-12-31T23:52:03.456Z` | The time the **engine** captured the frame, UTC, read from the player's clock at the moment the engine fetched it. It ticks in real time, so you can see the picture is live. |
| `lag 55ms` | How old this frame already was when the engine got it. Defined below. Shown only when the camera's capture time is known. |
| `avg15s 61ms` | The average of `lag` over the last 15 seconds. Shown only beside a `lag`. |

#### Exactly what `lag` is

```
lag = (time the engine fetched the frame) − (time the camera captured it)
```

- **The camera's capture time** comes from the stream's RTCP sender reports, in which the camera says "RTP timestamp X is my clock reading T". The engine matches each decoded frame to its report by timestamp.
- **The engine's fetch time** is the player's UTC clock, read right after the engine pulls the decoded, colour-converted frame.

So `lag` covers everything between those two instants: the camera encoding and sending the frame, the network, the MediaMTX proxy if there is one, the RTSP jitter buffer, decoding (hardware or software), the colour conversion, and any wait before the engine's capture thread picked the frame up. A busy CPU shows up here.

It does **not** cover anything after the fetch: waiting for the inference worker, inference, drawing the boxes, JPEG encoding, the preview server and the browser. `lag` is therefore **not** the delay you see on screen, which is longer. To estimate the delay on screen, compare the stamped time with a UTC clock when you look at it: *(UTC now) − (stamped time)* is the time since the engine captured the frame, and adding `lag` gives roughly camera-to-screen. That only holds if the clock you compare against agrees with the player's.

**Read `lag` with these limits in mind:**

1. **It subtracts two clocks.** The camera's clock and the player's. Any offset between them goes straight into the number: a camera clock 100 ms behind makes `lag` read 100 ms too high, and one ahead makes it read too low and can turn it negative. Put the camera and the player on the same NTP source. `lag` is only as trustworthy as that sync. If the two clocks differ by more than 60 seconds the camera time is discarded and no `lag` is shown.
2. **A proxy can stand in for the camera.** If the stream is read through MediaMTX on the player, the time in the sender reports may be the proxy's clock when it received each packet, not the camera's capture instant. Then `lag` leaves out the camera's encode time and the camera-to-proxy network. A `lag` that stays within a few milliseconds for every camera is the sign of this.
3. **It is per frame, so it jitters.** Individual values commonly swing by tens of milliseconds or more, which is why the average is shown beside it. Sub-millisecond remainders are truncated.
4. **It is absent when the camera time is unavailable:** the camera sends no sender reports, `enable_camera_time` is `false`, or the input is a USB camera or a file (RTSP only).

#### The 15-second average

`avg15s` is the mean of `lag` over every frame the engine captured in the last 15 seconds, including the frame it is drawn on. It is taken over **all** captured frames, not only the ones that get drawn and saved to the preview, so it is smooth even when `preview_stride` is above 1 and the preview shows only some of the frames. It is rounded to the nearest millisecond (`lag` itself is truncated).

- It starts with the first frame after the engine starts, so for the first seconds it averages over fewer frames.
- If no frame has a camera time for more than 15 seconds, the average starts over, and it disappears from the line together with `lag`.
- Read the two together: `lag` is this frame, `avg15s` is the steady level. A `lag` far above the average is a spike, such as a stall or a burst of packets. An average that climbs over minutes means the pipeline or the network is falling behind.

The same numbers are available elsewhere. With `log_level: debug`, the `capture_loop` line in the stream's log (see [Logs](#logs)) reports `camera_time=<frames with a camera time>/<frames>` and `last_lag_ms`. In MQTT, `det_ts − source_ts` is the lag of the frame the boxes were detected on (see [docs/bounding-boxes.md](docs/bounding-boxes.md#frame-stamp-video--mqtt-sync)).

### Logs

Logs are split by who writes them, so one stream's trouble is never buried in another's:

| File | Written by | Holds |
|------|------------|-------|
| `<log_dir>/<stream>.log` | that stream's engine | Everything the engine logs for the stream: capture, inference, zones, MQTT, timing at `debug`. One file per stream, named for its `id` (`reo1.log`, `back-door.log`, ...). |
| `<log_dir>/main.log` | the watcher | Everything that is not one stream's engine log: the watcher's own lines (reloads, restarts, recovery), plus the output of MediaMTX (`[mediamtx]`), the broker (`[mosquitto]`), the dashboard (`[config-server]`), the preview servers (`[reo1:preview]`), and each engine's raw stderr (`[reo1]`: crashes and library noise that bypass its own log). |

- **`log_dir`** is the engine template's `log_dir`, `/tmp` by default. `/tmp` is memory on the player.
- **Rotation:** each file keeps up to 5 rotated copies of 5 MB (`reo1.log.1` ... `reo1.log.5`). Each stream rotates its own file, so streams never interfere with each other.
- **Time:** every line is UTC; engine lines end the time with `Z`, and `main.log` uses the same clock, so the files line up.
- **`/tmp/watcher.log`** is what the init script captures from the watcher process's own stderr: the watcher's own lines (also kept in `main.log`, so a startup failure or a panic is visible even if `main.log` could not be opened) and nothing from the processes it runs. It is not rotated, but the watcher's own output is small.
- **On a terminal** an engine also mirrors its log to stderr, for running it by hand; under the watcher it does not.
- **Level:** `log_level` applies to the engines. `debug` is verbose: expect several MB per stream per few minutes.

### Health

```sh
curl -s http://<player-ip>:9200/healthz
```

Returns the detected SoC/tier, configured vs. safe stream count, and each stream's state (`running` / `restarting` / `failed`) with restart counts.

## Zones (regions of interest)

Mark a rectangle on a camera and Argus tells you when a person is standing in it. It is additive **labeling, not a gate**: every message is still published; each track simply gains an `in_zone` boolean.

- **Match mode (`zone_mode`):** `any` (default) — any part of a person's box overlapping the rectangle counts; or `base` — only when their **feet** (bounding-box bottom-centre) are inside. Set per stream.
- **Inside rule:** a track reports `in_zone: true` when it satisfies the stream's match mode, otherwise `false`. It's per person, so two people in the same message can differ.
- **Coordinates:** normalized `0..1` fractions of the frame, `[x0, y0, x1, y1]` — resolution-independent.
- A stream with **no** `zone` emits no `in_zone` field at all.

**Set a zone:**

1. Draw it on the live camera and copy the coordinates:

   ```sh
   tools/zone-picker.sh --player <player-ip> --port <20200+index>
   ```

   Drag a rectangle over the area; copy the `"zone": [..]` line it prints. (No script? Open `tools/zone-picker.html` in a browser and load a frame or `http://<player>:<port>/image`.)

2. Add it to that stream in `config.json`:

   ```json
   { "id": "entrance", "rtsp_url": "rtsp://.../entrance", "target_fps": 10, "zone": [0.40, 0.53, 0.90, 1.00] }
   ```

3. Save it to `/storage/sd/configs/config.json`. That one camera's engine restarts (a few seconds) and its tracks start reporting `in_zone`; the other cameras are untouched.

**Act only when someone is in a zone** — filter client-side (nothing is suppressed on the player):

```sh
mosquitto_sub -h <player-ip> -t 'bs/argus/#' \
  | jq -c 'select(any(.tracks[]?; .in_zone == true))'
```

## Tools (host-side)

Helpers in `tools/` (their own Go module + scripts). Build the binaries with `make -C tools build`; full detail in **[tools/README.md](tools/README.md)**. To relate a box to a frame of a recorded video, use the MQTT `det_seq` / `det_ts` / `source_ts` fields described in **[docs/bounding-boxes.md](docs/bounding-boxes.md#frame-stamp-video--mqtt-sync)**.

| Tool | What it does |
|------|--------------|
| `tools/zone-picker.sh` / `zone-picker.html` | Draw a zone on a live or recorded frame; outputs the normalized `zone` for `config.json` and pixel coords for `boxstats`. |
| `tools/bin/boxstats` | Report the range of person-box areas inside a region across a recording of MQTT messages (helps pick a size/zone filter). |

## Building

All build and test go through the Makefile (run `make` with no target to list them):

```sh
make            # list targets
make run-tests  # Go unit tests + engine (C++) unit tests
make build      # cross-compile watcher + engine for all SoCs and produce the extension zips
```

`make build` produces two packages in the repo root:

- `argus-rtsp-watcher-ext-<ts>.zip` — the LVM **extension** (install this on a player).
- `argus-rtsp-watcher-<ts>.zip` — a dev bundle you unzip and run directly.

### First-time setup (once per build box)

The heavy, box-level assets — the cross-compile **SDK**, the **RKNN toolkit**, and the compiled **models** — are **not** built in this repo. They live in a **shared build cache outside the repo** (`sdk/`, `toolkit/`, `models/`), built **once per build box** and reused by every BrightSign NPU project. The first-time flow is: **(1)** build the SDK into the cache, **(2)** compile the models into the cache, **(3)** point this repo at the cache, then **(4)** build. See **[docs/PRE-REQS.md](docs/PRE-REQS.md)** for the full version with a diagram, supported targets, and troubleshooting.

#### Step 1 — Download and compile the SDK into the cache

The SDK is produced by the sibling [`brightsign-sdk-builder`](https://github.com/brightsign/brightsign-sdk-builder) repo, which downloads the BrightSign OS source and cross-compiles the cobra toolchain straight into the shared cache. Check it out **parallel** to this repo and build it:

```bash
cd ..
git clone https://github.com/brightsign/brightsign-sdk-builder.git
cd brightsign-sdk-builder
make build        # downloads OS source, builds the SDK into ../argus-build-cache/sdk (network + ~25 GB; HOURS)
```

This fills `../argus-build-cache/sdk/` (the default cache location, parallel to both repos).

> **Or let this repo do it for you.** If the cache is configured but has no SDK, `make build` in **this** repo auto-runs the builder (it is a `fetch-sdk` dependency). Disable the auto-build with `AUTO_BUILD_SDK=0`, or install a prebuilt `brightsign-x86_64-cobra-toolchain-*.sh` with `make fetch-sdk SDK_INSTALLER=/path/to/installer.sh`. Either way the SDK is a one-time, hours-long build. See [docs/PRE-REQS.md § Phase 1](docs/PRE-REQS.md#phase-1--populate-the-shared-cache-one-time-per-box).

#### Step 2 — Compile the RKNN models into the cache (needs Docker)

```bash
# in this repo
make build-models   # compiles RetinaFace + YOLOX per SoC into ../argus-build-cache/models/<SOC>/
```

Needs Docker + ~10 GB + network; idempotent once the models are present. `make build` runs this automatically as a dependency, but you can pre-stage it here.

#### Step 3 — Configure this repo to point at the cache

If this repo is checked out parallel to `brightsign-sdk-builder`, the default cache (`../argus-build-cache`) resolves automatically and this step is optional. Otherwise, tell the repo where the cache lives:

```bash
cp cache.env.example cache.env
# edit cache.env:  BS_CACHE_DIR := /abs/path/to/argus-build-cache
make cache-info     # show the resolved cache and whether sdk / toolkit / models are present
```

`cache.env` is git-ignored. A command-line override always wins: `make build BS_CACHE_DIR=/path/to/argus-build-cache`.

#### Step 4 — Build the packages

```bash
make build          # == make package: cross-compile all SoCs, sync models from the cache, emit the zips
```

`make build` (an alias for `make package`) depends on `fetch-sdk` + `build-models`, so a missing SDK or models is provisioned automatically — or the build stops with an actionable message. It produces the two zips described above. Host-only `make run-tests` needs no SDK.

### Build-time assets (self-contained)

The repo has **no dependency on a sibling Argus tree**. Every runtime asset is produced on demand from pinned upstream sources on the first `make build` and cached under gitignored `build/` (re-runs skip what's already built):

| Target | Produces | Needs |
|--------|----------|-------|
| `make prep` | the Rockchip RKNN API headers + `librknnrt.so` into `engine/include/` | network |
| `make fetch-sdk` | installs the aarch64 cross-compile SDK into `./sdk` | the cobra toolchain installer — see below |
| `make build-engine` | the C++ engine (aarch64) | the cross-compile SDK — see below |
| `make build-mosquitto` | the mosquitto broker (from source) + client tools | SDK |
| `make build-libs` | the runtime `lib/` tree (OpenCV/GStreamer/RGA/RKNN/TurboJPEG), harvested from the SDK sysroot | SDK |
| `make build-models` | `RetinaFace.rknn` + `yolox_s.rknn` per SoC + coco labels, compiled from upstream ONNX | **Docker** + ~10GB + network |
| `make build-image-server` | the MJPEG preview server (from its upstream repo, with this repo's preview page and source patch applied) | `git` + `go` + network |

The **preview server** is upstream's code plus two things kept in [`scripts/patches/`](scripts/patches): the preview page, and a source patch that makes the video stream send a frame only when it changes (plus a slow keepalive) instead of resending the cached frame on every 30 Hz tick, which had the browser decoding the same JPEG about seven times per new frame. The patch is a diff, so the build fails loudly if upstream changes the code it touches. `make test-image-server` runs the tests for the patched package.

The **RKNN headers and runtime** are not vendored: the Rockchip RKNN API headers and `librknnrt.so` are fetched from the pinned upstream (`airockchip/rknn-toolkit2` `v2.3.0`) by `make prep` into `engine/include/` (a prerequisite of the engine build), so no Rockchip-proprietary bytes live in this repo.

The **cross-compile SDK**, the **RKNN toolkit clone**, and the **compiled models** live in a **shared build cache outside the repo** (default `../argus-build-cache`, parallel to this checkout; override with `BS_CACHE_DIR` in `cache.env` — see [`cache.env.example`](cache.env.example)), so they are produced once and reused across sibling projects. Run `make cache-info` to see the resolved location and what is present. Full one-time setup is in **[docs/PRE-REQS.md](docs/PRE-REQS.md)**.

### Resetting the build

`make clean` returns this checkout to a freshly-cloned state (removes `build/`, `staging/`, zips, and the fetched prep headers) while leaving the shared cache intact. `make cache-clean` removes the shared cache itself — for **all** projects — forcing the hours-long SDK rebuild in [Step 1](#step-1--download-and-compile-the-sdk-into-the-cache) next time.

## Deploying to a player

### Copy the zip with `make copy`

Set the target player once in a local `.envrc` (gitignored — it holds a password):

```sh
cp envrc-example .envrc
$EDITOR .envrc          # set BS_PLAYER (host/ip) and BS_PASSWORD (SSH password)
direnv allow            # or without direnv:  set -a; . ./.envrc; set +a
```

Then push the most recently built zip to the player's SD card:

```sh
make copy               # scp's the newest *.zip to /storage/sd/ on $BS_PLAYER
make copy ZIP=argus-rtsp-watcher-ext-<ts>.zip   # or target a specific zip
```

`make copy` needs `sshpass` on your host (`sudo apt install sshpass`) and connects as
user `brightsign`. It copies **two** files to `/storage/sd/`: the zip and
`install-on-player.sh` — a helper regenerated by every `make package` that embeds
this build's exact zip name (so it installs the right one even though `/storage/sd`
accumulates old zips).

### Install on the player

SSH in, descend to the root Linux shell, and run the copied helper:

```sh
# descend from the SSH session: Ctrl-C, Enter -> exit -> exit  (dev/insecure player)
sh /storage/sd/install-on-player.sh
```

The helper runs the manual steps for you — `cd /usr/local`, `unzip` this build's zip,
`bash ./ext_npu_watch_install-lvm.sh` — then prunes older
`argus-rtsp-watcher-ext-*.zip` files from `/storage/sd` (keeping only the one it just
installed). **On success it reboots the player automatically; on failure it leaves you
in the shell** (no reboot) so you can inspect the error. (Equivalent manual form if you prefer:
`cd /usr/local && unzip -o /storage/sd/argus-rtsp-watcher-ext-<ts>.zip && bash ./ext_npu_watch_install-lvm.sh`.)

Extension lifecycle on the player (root shell): `/var/volatile/bsext/ext_npu_watch/bsext_init {start|stop|restart|status}`. The watcher owns mosquitto and all engine + preview processes; `bsext_init` only manages the single watcher. See **[docs/HARDWARE-VALIDATION.md](docs/HARDWARE-VALIDATION.md)** for the on-device checklist.

## Project structure

```
cmd/watcher/        Go supervisor entry point
internal/
  config/           config.json load + discovery + validation
  configgen/        render per-stream engine config from the template
  platform/         SoC detection + capacity tiers
  supervisor/       process lifecycle, backoff, live reconcile
  configwatch/      config.json change detection
  broker/           mosquitto start + readiness
  health/           /healthz
engine/             lean C++ person+gaze engine (copied/adapted from Argus)
packaging/          bsext_init + make-extension-lvm
configs/            config.json (per-stream engine config template)
examples/           example config.json configs (the default baked into the extension lives here)
scripts/            build.sh, fetch-sdk.sh
tools/              host tools: zone-picker(.sh/.html), boxstats
example-client/     minimal MQTT client that prints each message's JSON
test/               rtsp-sim (multi-cam sim) + loop-stream (accuracy test harness)
docs/               DESIGN.md, bounding-boxes.md, HARDWARE-VALIDATION.md
```

## Troubleshooting

| Symptom | Check |
|---------|-------|
| No MQTT messages | Is an engine running? `curl :9200/healthz` — if `Restarts` keeps climbing, the engine can't open its RTSP stream. |
| Engines crash-loop, `first-frame timeout` in the stream's log (`/tmp/<id>.log`) | The RTSP source is slow to deliver the first frame. Keep the source warm (e.g. MediaMTX `sourceOnDemand: no`) and confirm the player can reach the URL. The engine allows up to 15s for the first frame. |
| Preview page loads but shows a placeholder box | The engine isn't writing frames (usually the same RTSP problem above) — fix the engine first; the preview serves whatever is at `/tmp/argus-frames/<id>/output.jpg`. |
| `over_capacity: true` in health | More streams than the SoC tier supports (see the hardware table). |
| Player unreachable on preview ports | Open inbound `20200..20200+N-1`. |

| Startup log shows `stream not available yet (server says not found)` | Normal at boot: MediaMTX is still connecting to the camera, and the engine retries the same hardware-decode pipeline for up to a minute instead of falling back to software. If it ends with `giving up`, the camera never became available through MediaMTX. |
| A stream's preview is frozen | `grep -a "recover_pipeline" /tmp/<id>.log`. If a step "stalled", the engine ended itself and the watcher restarted it; look for `[<id>]` lines in `main.log` around that time. |

Logs: see [Logs](#logs). `tail -f /tmp/main.log` for the watcher and everything it runs, `tail -f /tmp/<id>.log` for one stream.

## Documentation

- **[docs/PRE-REQS.md](docs/PRE-REQS.md)** — SDK, shared build cache, and `cache.env` setup; read before building.
- **[docs/bounding-boxes.md](docs/bounding-boxes.md)** — live bounding-box data over MQTT (schema, coordinates, examples).
- **[tools/README.md](tools/README.md)** — host tools: zone picker, boxstats.
- **[test/rtsp-sim/README.md](test/rtsp-sim/README.md)** — serve looped video files as RTSP to test without live cameras.
- **[docs/DESIGN.md](docs/DESIGN.md)** — architecture and design decisions.
- **[docs/HARDWARE-VALIDATION.md](docs/HARDWARE-VALIDATION.md)** — on-device validation checklist.
- **[VISION.md](VISION.md)** — what and why.

## License

The original work in this repository is licensed under the **Apache License,
Version 2.0** — see [LICENSE](LICENSE) and [NOTICE](NOTICE). That covers the Go
supervisor (`cmd/`, `internal/`), the build and packaging scripts, the tools,
and the documentation.

This project also **collects together and packages a number of independently
licensed third-party components, which retain their own licenses.** The
Apache-2.0 grant does not relicense them. In particular:

- The analytics engine under `engine/` is **derived from the BrightSign Argus
  Audience Measurement Extension** and carries its upstream license.
- The **Rockchip RKNN** runtime and headers are proprietary to Rockchip and are
  redistributed under Rockchip's own terms.
- Bundled runtime libraries — **Eclipse Mosquitto, MediaMTX, FFmpeg, GStreamer,
  OpenCV, OpenSSL**, and others — each remain under their respective licenses.

See **[THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md)** for the full inventory.
