# Presence Action Runner (off-player) — Design

**Status:** Draft for review (2026-11-13)
**Replaces:** the on-player, bulb-control direction of
`2026-11-09-nightlights-in-extension-design.md`. That approach (fold into the
extension, config in the watcher `config.json`, edit via the 20300 dashboard, drive a
Kauf bulb) is **abandoned**.

---

## 1. Intent

A small, standalone service that runs **on a separate host** (not the BrightSign
player), connects to the player's MQTT broker over the LAN, and — when a video feed's
zone is entered (optionally only while the scene is DARK) — runs a **user-specified
shell command**; when the zone clears (after a timeout) it runs another. It runs with
**ordinary user permissions** on that host, so the scripts do too.

It is a generic "presence → run a command" bridge: drive a relay, hit a webhook,
start/stop a recording, flip a smart-home device — anything the host user can do.

## 2. Deployment model

```
  BrightSign player (192.168.5.166)                 some Linux host (your box)
  ┌───────────────────────────────┐                ┌──────────────────────────┐
  │ watcher + engines              │   MQTT (TCP)   │ nightlights (this service)│
  │ mosquitto :1883 (0.0.0.0) ─────┼───────────────▶│  reads its own config    │
  │ publishes bs/argus/<id>/...    │  player:1883   │  runs trigger/clear cmds  │
  └───────────────────────────────┘                └──────────────────────────┘
```

- Runs anywhere that can reach `player:1883` and whatever the scripts touch.
- No player-side changes required: the watcher already publishes
  `bs/argus/<id>/analytics`, `/light`, `/zone_event` for any stream that has a zone,
  and its broker already listens on all interfaces.
- Runs as a normal user (systemd user service, a terminal, a container — operator's
  choice). Nothing runs as root on the player.

## 3. Goals

- Per video feed (by stream id): a **trigger command** and an optional **clear
  command**, an **only-when-dark** toggle, and zone/timeout settings.
- Run commands with **`sh -c "<command>"`** (pipes/args/redirection work) and pass
  context via env vars: `ARGUS_STREAM`, `ARGUS_EVENT` (`trigger`|`clear`),
  `ARGUS_LIGHT` (`DARK`|`LIGHT`|`UNKNOWN`), `ARGUS_TS` (epoch ms).
- Keep the proven trigger logic: presence (in-zone, or any person when a feed has no
  zone), optional dark-gating, a no-person **clear timeout** (default 1 min),
  edge-triggered so each command runs once per transition.
- **Live-reload** its own config file (edits apply within ~2 s, no restart).
- Reach the player's broker via config (`broker.host = <player-ip>`), overridable by
  flag/env.

## 4. Non-goals / removed

- **Not on the player.** No fold-into-extension, no watcher `supervisor.Spec`, no
  `bsext_init`, no arm64 staging in the watcher's `build.sh`/`Makefile`.
- **Not configured via the 20300 dashboard** and **not in the watcher `config.json`**.
  The service has its own config file on its host. (So `LoadWatcher`/`LoadAny` — added
  for the abandoned single-source model — are dropped; native `Load` only.)
- **No bulb/Kauf/ESPHome** — `internal/kauf` and `internal/bulbgroup` deleted.
- No OR-combining; each feed runs independently.
- No output piped back; a command's exit status is logged, stdout/stderr at debug.

## 5. Config (its own file on the host)

Native JSON, `--config`. The broker points at the player.

```json
{
  "broker": {
    "host": "192.168.5.166",
    "port": 1883,
    "client_id": "argus-actions",
    "topic_prefix": "bs/argus"
  },
  "log_level": "info",
  "mappings": [
    {
      "stream_id": "reo1",
      "require_dark": false,
      "has_zone": true,
      "trigger_command": "/home/me/argus/on.sh",
      "clear_command": "/home/me/argus/off.sh",
      "off_after_minutes": 1,
      "presence_timeout_seconds": 10,
      "use_zone_event": true,
      "enabled": true
    }
  ]
}
```

| Field | Required | Default | Meaning |
|-------|----------|---------|---------|
| `broker.host` | **yes** | — | The **player's** IP/hostname. |
| `broker.port` | no | `1883` | |
| `broker.client_id` | no | `argus-actions` | |
| `broker.topic_prefix` | no | `bs/argus` | Must match the watcher. |
| `mappings[].stream_id` | **yes** | — | The Argus stream id to watch. |
| `mappings[].require_dark` | no | `true` | Fire only when DARK + present, or on any presence. |
| `mappings[].has_zone` | no | `true` | `true` → presence = a track `in_zone` (stream must have a zone in the watcher). `false` → presence = any person in frame. |
| `mappings[].trigger_command` | **yes** (if enabled) | — | Shell command on the trigger edge. |
| `mappings[].clear_command` | no | `""` | Shell command on the clear edge; empty = nothing. |
| `mappings[].off_after_minutes` | no | `1` | No-person delay before clear. |
| `mappings[].presence_timeout_seconds` | no | `10` | Stale-feed release window. |
| `mappings[].use_zone_event` | no | `true` | Also subscribe to the low-latency `zone_event`. |
| `mappings[].enabled` | no | `true` | |

**Overrides:** `--broker-host`/`--broker-port`/`--topic-prefix` and
`NL_BROKER_HOST`/`NL_BROKER_PORT`/`NL_TOPIC_PREFIX` (flag > env > config).

## 6. Command execution (`internal/action`, new)

A `Runner` implements the controller's actuator interface:

- `On(ctx, light)` → `trigger_command`; `Off(ctx, light)` → `clear_command` (empty =
  no-op).
- `exec.CommandContext(ctx, "sh", "-c", command)`, env = process env + `ARGUS_STREAM`,
  `ARGUS_EVENT`, `ARGUS_LIGHT`, `ARGUS_TS`.
- Bounded timeout per run (15 s); on timeout the process is killed and logged.
- Non-zero exit / spawn error → `warn` log (stream, event, code); never fatal, never
  stops other feeds. stdout/stderr logged at `debug`, truncated.
- A long-running action should background itself and return promptly, or the timeout
  kills it. Documented.

## 7. Controller (minimal change)

- Rename the `Bulb` interface to **`Actuator`**; methods gain the light:
  `On(ctx, light string) error` / `Off(ctx, light string) error`. `send` passes
  `ma.light`. (Method names On/Off kept as abstract activate/deactivate so the
  state-machine tests are untouched except the fake's signatures.)
- Edge semantics unchanged: on-edge → `On` (trigger), off-edge → `Off` (clear).
- Keep the `seenSignal` guard (no command before the first real presence signal).
- No persisted edge state: on (re)start, if a feed is already triggered the trigger
  command runs again on the first post-restart signal. **Commands must be idempotent.**
- `lastSent` initializes to cleared (no bulb-state read — there is none).

## 8. run.go

Native `Load` only. Per enabled mapping: `action.NewRunner(trigger, clear, streamID,
logger)` + `controller.NewMachine(m, runner, now, logger)`. No groups, no kauf, no
bulb-state query. Live-reload's signature keys on `{streamID, require_dark, has_zone,
trigger_command, clear_command, broker}`.

## 9. Build & run

- `make build` → host binary (`bin/nightlights`); keep `make build-arm64` for an ARM
  host. No watcher packaging.
- Run: `nightlights --config /path/to/config.json` (or with `--broker-host`). A sample
  systemd **user** unit and an example config ship in the repo README.

## 10. Watcher-side cleanup (separate, needs its own reflash)

The on-player bits added for the abandoned direction are now dead weight on the player:
the `nightlight` block in the watcher `Stream` schema, the config-server "Light
control" UI, the `nightlightsSpec` supervised child, and the nightlights staging in
`build.sh`/`Makefile`. **Recommend reverting them** (one watcher reflash) to return the
watcher to pure CV + MQTT — **but keep the SD-mount race fix** (`DiscoverWait`), which
is an unrelated, genuine watcher bug fix. This is optional and independent of shipping
the off-host runner; tracked as its own task. *(Open question: revert now, or leave the
on-player bits dormant? They don't run unless a stream enables the block, which it
won't.)*

## 11. Security

Scripts run as the **host user** running the service, on a host the operator controls —
not as root on the player. The config file is a local file with normal file
permissions. This is a materially better posture than the on-player/dashboard model.

## 12. Author decisions

1. `sh -c` command strings + env-var context + keep `require_dark` (your three choices).
2. **Off-player standalone**, own config file, broker → player (your direction).
3. Drop `LoadWatcher`/`LoadAny`, the dashboard integration, and all watcher packaging
   of nightlights; native `Load` only.
4. Remove `kauf` + `bulbgroup`; per-feed independent runners.
5. Keep service/repo/binary name `nightlights` (historical); de-bulbed everywhere.
6. Idempotent-command contract (no persisted edge state).
7. Clear timeout default **1 min**; `clear_command` optional.

## 13. Testing

- `internal/action`: runs the command; injects env vars (a command writes `$ARGUS_*`
  to a temp file, assert contents); empty command is a no-op; non-zero exit → error
  (logged, non-fatal); timeout kills a `sleep`.
- `internal/controller`: unchanged behavior under the renamed `Actuator` (update the
  fake's method signatures); existing edge/timeout tests stay.
- `internal/config`: `mappings[]` with command fields parse/validate (trigger required
  when enabled; broker.host required), require_dark/has_zone defaults.
- `cmd/nightlights`: reload signature sensitivity (command change → reload; unrelated →
  no reload).
- `make run-tests`, `make build`, `make build-arm64`, `make vet` all clean.
