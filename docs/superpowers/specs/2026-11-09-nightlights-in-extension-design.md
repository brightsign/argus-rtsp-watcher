# Nightlights In-Extension + Dashboard Light Control — Design

**Status:** Draft for review (2026-11-09)
**Repos touched:** `argus-rtsp-watcher` (config schema, 20300 dashboard, bsext_init,
packaging) and `argus-mqtt-nightlights` (config source, REST entity discovery,
live-reload, trigger rule).
**Supersedes for deployment:** the standalone nightlights config/run model — on the
player, nightlights now reads the watcher's `config.json` and ships inside the
watcher extension.

---

## 1. Intent (the why)

Make the person-triggered Kauf bulb control a **first-class, operator-tunable part of
the player**, not a separate service someone runs by hand. An operator points a
browser at the player's existing dashboard (`http://<player>:20300/`), and per video
feed can: turn bulb control **on/off**, choose whether the bulb lights **only when the
scene is dark** (today's behavior) or **whenever a person is present**, and set the
**bulb's IP/hostname**. Each feed has its own light settings; several feeds may point
at the same bulb.

The control logic already exists (`argus-mqtt-nightlights`). This project (a) **folds
that binary into the watcher extension** so it runs on the player, (b) **moves its
configuration into the watcher's `config.json`** so the 20300 dashboard is the single
place to edit it, and (c) **extends the dashboard** with the per-feed controls.

## 2. Goals

- Per-feed, in the 20300 dashboard: **enable/disable** bulb control; a **require-dark**
  toggle; a **bulb host/hostname** field. Saved into `config.json`, applied live.
- nightlights runs **on the player inside the watcher extension**, started/stopped by
  `bsext_init` alongside the watcher.
- nightlights reads the **watcher `config.json`** (per-stream `nightlight` blocks) and
  **re-reads on change**, so dashboard edits take effect without a reboot.
- The operator supplies **only the host**; nightlights **auto-discovers the bulb's
  light entity over the ESPHome REST API**.
- No zone required: if a feed has a zone, presence = in-zone; if not, presence = any
  person in the frame (your "whole frame" choice).
- Several feeds may target the **same bulb** safely.

## 3. Non-goals

- No brightness/color/scene control — plain `turn_on`/`turn_off` (unchanged).
- No per-feed off-delay in the UI — a fixed sensible default in code (your choice).
- No new transport — ESPHome `web_server` REST over HTTP, port 80, no auth (verified).
- No non-Kauf/non-ESPHome bulbs; no MQTT-controlled bulbs.
- Not changing the dark/light **detection** logic (the existing per-stream `light`
  block and "light region"); this project only **consumes** the published light state.
- No multi-bulb-per-feed, no groups, no scenes.

## 4. Anti-goals (failure even if it "works")

- **Two places to configure.** After this, the bulb settings live **only** in
  `config.json` (dashboard-edited). The standalone nightlights config file is not used
  on the player.
- **Edits that need a reboot.** A dashboard save must apply within seconds, like zones
  do today.
- **A bulb stuck on after the trigger clears**, or flapping. Off is timed; commands are
  edge-triggered (unchanged nightlights behavior).
- **Coupling that can break the watcher.** Adding the `nightlight` block must not stop
  the watcher parsing its config (it already rejects unknown fields — see §7), and a
  nightlights crash must never take the watcher or engines down.

## 5. Constraints

- **Go**, stdlib-leaning; nightlights stays Go 1.24 / paho v1.5.1.
- **Makefile-only builds** (hook-enforced) in both repos. nightlights gains an ARM64
  cross-compile target; the watcher's `package` includes the nightlights binary.
- **Pure-Go, linux/arm64** for the player (RK3588/76/68). No cgo.
- **The watcher config parser uses `DisallowUnknownFields`** (`internal/config/config.go:353`),
  so the `nightlight` block **must** be added to the watcher's `Stream` struct or the
  watcher refuses to start. (Same two-repo reality accepted for the PTZ work.)
- **Bulb reachability:** the bulb must be routable from the player. Observed bulb was
  `192.168.2.237`; the player/cameras are on `192.168.5.x`. Cross-subnet routing is the
  operator's to ensure; out of scope here. Documented, not solved.

## 6. Verified bulb facts (REST, against the real device 2026-11-09)

- **On/off:** `POST http://<host>/light/<entity>/turn_on` | `/turn_off` (verified in the
  original nightlights build). **State:** `GET http://<host>/light/<entity>` →
  `{"state":"ON|OFF", ...}` (verified now). Port 80, no auth.
- **Entity discovery over REST:** the ESPHome `web_server` `/events` SSE emits every
  entity's descriptor on connect. The **primary** light is the one with
  `domain:"light"`, `entity_category:0`, and not `is_disabled_by_default`. On the test
  bulb that is `id:"light-kauf_bulb_59629d"` → entity `kauf_bulb_59629d`; the config
  sub-lights `warm_rgb`/`cold_rgb` are `entity_category:1` + disabled, so they are
  excluded. Firmware ESPHome 2026.2.1, `proj_n:"Kauf.RGBWW"`, `hostname:"kauf-bulb-59629d"`.
- **Discovery rule:** connect to `/events`, read the initial state burst (a few hundred
  ms), select the single `domain=light, entity_category=0, not disabled` entity, strip
  the `light-` prefix. Cache it per host. If zero or multiple match, log an error and
  (optionally) honor a manual override (§7).

## 7. Configuration — the per-stream `nightlight` block (in the watcher `config.json`)

New optional block on each `Stream`, edited by the dashboard, read by nightlights. Named
`nightlight` to avoid any clash with the existing `light` (dark/light **detection**)
block.

```json
{
  "id": "reo1",
  "rtsp_url": "rtsp://.../h264Preview_01_sub",
  "target_fps": 10,
  "light": { "enabled": true, "interval_seconds": 10 },
  "zone": [0.0, 0.0, 1.0, 1.0],
  "nightlight": {
    "enabled": true,
    "require_dark": true,
    "bulb_host": "192.168.2.237",
    "bulb_entity": ""
  }
}
```

| Field | Required | Default | Meaning |
|-------|----------|---------|---------|
| `nightlight.enabled` | no | `false` | Master switch for this feed's bulb control. Absent/false ⇒ feed is ignored by nightlights. |
| `nightlight.require_dark` | no | `true` | `true` = bulb turns on only when the feed's light state is `DARK` **and** a person is present (today's behavior). `false` = on whenever a person is present, any light state. |
| `nightlight.bulb_host` | **yes** (if enabled) | — | Bulb IP/hostname. |
| `nightlight.bulb_entity` | no | `""` | Optional override of the auto-discovered light entity. Blank ⇒ discover over REST (§6). Not shown in the basic dashboard UI; present for edge cases. |

**Fixed in code (not in the UI, your choice):** bulb port `80`; off-after-no-person
`1` minute; presence-timeout (stale-feed release) `10` s; command retry/backoff as in
the existing driver.

**Startup state sync.** On startup (and on each live-reload rebuild) nightlights
reads each bulb's **actual physical state** over REST and seeds the controller with
it, so a bulb that is already on when the service (re)starts is turned off once
presence clears — rather than being left on forever because the process assumed it
had started off. It does not command the bulb until the first real presence signal
arrives, so an on bulb with a person present is never briefly switched off at
startup.

**Validation.** Added to the watcher's `Stream` struct (required by
`DisallowUnknownFields`); the watcher validates structure/ranges (e.g. `bulb_host`
non-empty when `enabled`) and fails fast with a field-named error. nightlights
re-validates the subset it consumes. The watcher engine ignores the block
functionally.

**Trigger semantics (per feed):**
- *Presence* = the locked signal: **in-zone** if the stream has a `zone`, else **any
  person in frame** (analytics `people > 0`) — the whole-frame fallback you chose.
- *On* = presence AND (`require_dark ? lightState == "DARK" : true`).
- *Off* = no presence for the fixed off-delay (`require_dark` does not force-off; a
  scene going light does not turn the bulb off while a person remains, matching current
  nightlights).

## 8. The 20300 dashboard changes (`cmd/config-server`)

`web/index.html` already renders a per-camera pane and saves `config.json` (tmp-write +
rename, with a `.bak` backup). Add to each pane a **"Light control"** sub-section:

- **Enable** checkbox → `nightlight.enabled`.
- **"Only when dark"** toggle → `nightlight.require_dark` (on by default), shown only
  when enabled.
- **Bulb host** text input → `nightlight.bulb_host`, shown only when enabled.
- Dirty-tracking: extend `zoneSig(s)` to include the three `nightlight` fields so Save
  enables/disables correctly and unsaved edits are flagged.
- Save path (`main.go`): persist the `nightlight` block alongside the existing
  per-stream fields (the server already round-trips the whole stream object; confirm it
  preserves unknown/new fields rather than reconstructing a fixed shape — if it
  reconstructs, add the field there).
- Copy: one line explaining dark-vs-always and that the same host may be reused across
  feeds. No zone warning needed (whole-frame fallback).

**Apply-live:** Save writes `config.json`; the watcher already live-reloads it, and
nightlights will too (§9). The existing **"Restart services"** button also restarts
nightlights (§10) as a belt-and-suspenders path.

## 9. Nightlights changes (`argus-mqtt-nightlights`)

1. **Config source = the watcher `config.json`.** Replace the standalone config model
   on the player: nightlights takes `--config <watcher config.json>` and builds its
   per-stream mappings from the `nightlight` blocks. Broker + prefix come from the
   watcher reality (`localhost:1883`, `bs/argus`) with CLI/env override — identical to
   the PTZ design's corrected broker sourcing (the config publisher block is not
   authoritative). The standalone config file remains supported off-player for testing.
2. **Live-reload (implemented).** nightlights polls its config file (~2 s) and, when
   the **nightlight-relevant** settings change, tears down and rebuilds its session
   (broker + machines) in place — so a dashboard **Save** applies within a couple of
   seconds, exactly like a zone edit, with **no "Restart services" and no restart**.
   The rebuild is gated on a `nightlightSignature` (broker endpoint/prefix + each
   enabled mapping's stream, bulb, dark-gating, zone/zone-event use): edits that don't
   change it (a zone's color, a disabled stream, an unrelated watcher field) don't
   rebuild, so unrelated saves never thrash a bulb. Rebuild re-sends the current
   desired state, which is idempotent, so a bulb that should stay on doesn't blink. A
   removed/disabled mapping leaves its bulb in its last physical state (never
   force-off), consistent with the shutdown policy. *(Originally deferred to v2;
   implemented after the on-player stale-config incident showed apply-on-restart was a
   footgun.)*
3. **REST entity auto-discovery** (§6) in the Kauf driver: given `bulb_host`, resolve
   the entity once (cache per host), refresh on failure. Honor `bulb_entity` override
   when set.
4. **Trigger rule update:** support the whole-frame fallback (presence = in-zone when a
   zone exists, else `people > 0`) and the per-feed `require_dark` toggle. Off-delay is
   the fixed default.
5. **Same-bulb safety:** if multiple feeds map to one host, their "desired on" states
   are OR-combined per bulb so they don't fight (any feed wanting it on ⇒ on; off only
   when all contributing feeds are clear for the off-delay). *(Author decision — see
   §12; without it, two feeds on one bulb would flap.)*
6. **Shutdown policy unchanged:** leave bulbs as-is on exit; never force state on
   startup.

## 10. Packaging / fold-in (`argus-rtsp-watcher`)

- **Build:** nightlights gets a Make target producing a `linux/arm64` binary; the
  watcher's `package` copies it into each `staging/<SOC>/` and the extension zip, next
  to `watcher`.
- **Supervised by the watcher (not a bsext_init daemon).** *(Revised after builder
  check.)* The watcher already runs independent consumers — notably `config-server`
  (its own port, its own process) — as **supervised children** via a `supervisor.Spec`
  in `cmd/watcher/main.go`'s `buildSpecs`, handing each the watcher's PID and the
  **exact resolved `config.json` path**. nightlights is added the same way: one more
  `Spec` launching `.../<SOC>/nightlights --config <resolvedCfgPath> --broker-host
  localhost ...`. This gives, for free, what a standalone daemon would have to
  re-invent: crash-isolation + auto-restart, the exact config path (no duplicated
  discovery, no SD-race divergence), and inclusion in the **"Restart services"** restart
  (SIGUSR1 → `restartAll`). **`bsext_init` needs no changes.** Its spec fingerprint is a
  hash of its launch args (stable across unrelated `config.json` edits, like
  config-server's), so a nightlight-only edit does not needlessly restart it — the
  operator clicks Restart services to apply.
- **Logs:** nightlights' stdout/stderr go to the watcher's child-log directory like the
  other supervised children.

## 11. Bundle the SD-mount race fix (Option 2)

Since this project rebuilds and reflashes the extension anyway, include the previously
agreed **Option 2**: make the watcher's config discovery **wait (bounded, ~20–30 s) for
an SD/SSD config to appear** before falling back to the packaged default, fixing the
"no feeds after reboot" race. nightlights, reading the same file, benefits for free
(and should apply the same bounded wait for the config at startup). Tracked as its own
plan task(s); called out here so one reflash ships both.

## 12. Author decisions (the calls I made)

1. **New block named `nightlight`** on the watcher `Stream` (distinct from the existing
   `light` detection block).
2. **Single source = watcher `config.json`**, dashboard-edited, live-reloaded; standalone
   nightlights config retained only for off-player testing. (Consistent with PTZ.)
3. **REST entity auto-discovery**, host-only UI, optional non-UI `bulb_entity` override
   for robustness. (Per your "it supports REST" — verified.)
4. **Whole-frame fallback** when no zone; **fixed off-delay** (1 min); **require_dark**
   toggle semantics as in §7.
5. **Same-bulb OR-combining** so multiple feeds can share a bulb without flapping.
6. **nightlights as a watcher-supervised child** (a `supervisor.Spec`, like
   config-server), inheriting the resolved config path + crash-restart + the Restart
   button; **no bsext_init changes**. *(Revised after builder check — the original
   standalone-daemon decision duplicated what the supervisor already provides.)*
   **Live-reload is implemented** (§9.2): nightlight edits apply on Save within ~2 s,
   no restart needed.
7. **Bundle the SD-mount race fix** (Option 2) in the same build/reflash.

## 13. Risks & open questions

- **config-server round-trip fidelity:** the save path must preserve the `nightlight`
  block (and any field it doesn't itself edit). If it reconstructs streams from a fixed
  schema, every new field must be threaded through. *Resolved in the plan by reading
  `main.go`'s save logic first.*
- **Discovery variance:** a bulb with multiple enabled `domain=light` category-0
  entities, or discovery blocked, needs the `bulb_entity` override. Logged, overridable.
- **Live-reload churn:** reconciling on every `config.json` write (zones, colors, etc.)
  must not bounce bulbs — reconcile keys only on `nightlight`-relevant fields.
- **Cross-subnet reachability** to the bulb (operator's network), noted in §5.
- **Whole-frame fallback sensitivity:** `people > 0` on a busy feed keeps the bulb on
  continuously — intended, but worth noting vs. a drawn zone that narrows the trigger.

## 14. Success criteria

1. In the 20300 dashboard, enabling light + setting a bulb host on a feed, then Save,
   turns that feed's bulb on when a person appears (dark-gated per the toggle) and off
   after the off-delay — **without a reboot**.
2. Operator never types an entity id; it is discovered over REST.
3. Two feeds pointing at one bulb cooperate (no flapping).
4. nightlights runs as a player daemon via `bsext_init`; a forced nightlights crash
   leaves the watcher and video feeds unaffected.
5. After a reboot, feeds **and** light control come up correctly (SD-race fix).
6. Unit tests: trigger truth table (zone/no-zone × require_dark × dark/light × presence),
   same-bulb OR-combining, REST discovery parsing, config parse/validate of the
   `nightlight` block; dashboard save round-trips the block. Hardware-gated integration
   against the real bulb. All via the Makefiles.

## 15. Testing strategy

- **nightlights unit:** trigger state machine with fake clock + fake bulb; OR-combining;
  discovery parser against captured `/events` sample; watcher-config subset parse/validate;
  live-reload reconcile (add/remove/retarget).
- **config-server:** a test that a saved stream preserves a `nightlight` block (extend
  `main_test.go`).
- **watcher config:** `nightlight` validation (required host when enabled, ranges).
- **Integration (hardware-gated):** discover entity + on/off/state against the real bulb.
- **On-player acceptance:** edit in 20300 → observe bulb follow presence on a live feed;
  reboot → feeds + light control both healthy.
