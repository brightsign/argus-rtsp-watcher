# Hardware validation: Watchful and motion feedback

What has been checked against real hardware, and the checklist for a bench
run on a player. Player for this round: **xt5gch** (192.168.4.42). Camera:
Amcrest IP4M-1041B at 192.168.4.163.

## Done (2026-12-31, from a dev host on the camera's network)

| Check | Result |
|---|---|
| `watchful probe` against the camera through the Watchful ONVIF driver (Digest auth, GetCapabilities → GetProfiles → AbsoluteMove/GetStatus) | Works; camera returned to its starting pose |
| Pan slew, overhead | 114–122 °/s, 0.23–0.25 s (profile: 118, 0.24) |
| Tilt per unit, overhead | 0.445–0.449 s, 0.33 s (profile: 0.445, 0.33) |
| Pan seam | At 0. -0.05 → +0.05 takes 3.1 s (profile predicts 3.03 s); -0.9 → +0.9 takes 0.56 s. The earlier "dead zone at -0.5..0" was wrong. |

## Needs the player

The engine half (motion_input) and the full loop need `make build` and a
player. Steps, in order:

1. **Package and install.** `make build`, then `make copy` and install as in
   the README. Confirm `watchful` and `profiles/amcrest-ip4m-1041b.yaml` are in
   the extension directory.
2. **Engine integration tests on the player.** `make run-integration-tests`
   (or `go test -tags integration -run Motion ./test/`). Expect:
   - `TestMotionFeedbackStartEndApplied`: ack `applied`; analytics go
     `moving → idle` with `applied_epoch` 7.
   - `TestMotionFeedbackStartWithoutEndTimesOut`: ack `timeout` within about
     0.9 s plus one analytics period.
3. **Config.** Put the camera password in `/storage/sd/watchful/camera.pass`
   (mode 600) and use `examples/config-ptz.example.json` with the real camera
   address. Open the zone dashboard (:20300) and check the password shows as
   `********`.
4. **Start-up.** The watcher log should show Watchful started for stream
   `ptz`. `mosquitto_sub -h 192.168.4.42 -t 'watchful/#' -v` shows retained
   state `searching`, and the camera goes to the patrol (or home).
5. **Follow one person.** Walk into view. Expect `acquiring`, then
   `tracking`; the camera moves to keep you near the aim point. Walk slowly
   left and right; Watchful should follow without moving on every frame
   (deadband).
6. **ID survival.** While you are followed, watch
   `bs/argus/ptz/analytics`: `motion.id_survival_last` should stay near 1.0,
   and your argus track ID should not change across moves. Compare with
   `motion_input` off (the ID changes on most moves).
7. **Release.** Walk out of view: released with reason `gone` after
   `lost_grace` (3 s), then back to searching. Stand still without looking at
   the display: released `idle` after 20 s.
8. **Commands.** `{"cmd":"release"}`, `{"cmd":"mode","mode":"hold"}`,
   `{"cmd":"mode","mode":"auto"}` on `watchful/ptz/cmd`.
9. **Faults.** Restart the engine mid-follow (kill `argus-engine`): Watchful
   keeps going by re-matching on angle. Unplug the camera: Watchful logs
   errors and retries; the watcher keeps the rest running.

Record results below, with the date and firmware versions.

## Results

| Date | Step | Result | Notes |
|---|---|---|---|
