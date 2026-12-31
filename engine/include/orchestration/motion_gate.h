#pragma once
// MotionGate decides, once per tracker tick, whether the latest detections may
// be fed to the tracker, must be held back because they were captured while the
// camera was moving, or must be preceded by a camera-motion shift (or a reset).
// Pure logic: every time is passed in, nothing reads a clock.
// See docs/DESIGN-motion-feedback.md section 4.2.

#include "input/motion_event.h"

#include <cstdint>
#include <set>
#include <string>
#include <vector>

namespace motion {

struct GateCfg {
  int settle_ms{150};          // frames captured until end.t_ms + settle_ms are held
  int max_overrun_ms{2000};    // give up on a move this long past its expect_ms
  int default_expect_ms{3000}; // when start carries no expect_ms
  float max_shift_px{0.f};     // reject larger shifts; 0 = no limit
  int clock_skew_ms{2000};     // t_ms further than this from now: use receive time
  int survival_window_ms{1000};// how long after a move to look for the old IDs
};

enum class GateState { Idle, Moving, Settling };

const char* gate_state_str(GateState s) noexcept;

struct Decision {
  enum Kind { Feed, Hold, ApplyThenFeed, ResetThenFeed };
  Kind kind{Feed};
  float dx{0.f};
  float dy{0.f};
  float scale{1.f};
  double paused_s{0.0};
};

struct Snapshot {
  GateState state{GateState::Idle};
  uint32_t epoch{0};          // move currently (or last) in progress
  uint32_t applied_epoch{0};  // last move whose shift was applied (or reset for)
  uint64_t moves{0};          // moves completed (applied, timed out, aborted, rejected)
  uint64_t clock_skew_events{0};
  bool has_survival{false};
  float survival_last{0.f};   // fraction of confirmed IDs seen again after the last move
  float survival_avg{0.f};
};

// The analytics message's "motion" object, e.g.
// {"state":"idle","epoch":42,"applied_epoch":42,"moves":50,
//  "id_survival_last":0.67,"id_survival_avg":0.81}
// The id_survival_* keys appear once a survival figure exists.
std::string snapshot_json(const Snapshot& s);

class Gate {
 public:
  explicit Gate(const GateCfg& cfg = {}) : cfg_(cfg) {}

  void on_event(const Event& ev, int64_t now_ms);

  // det_capture_ms: capture time (epoch ms) of the frame the current
  // detections came from. Call once per tracker tick.
  Decision decide(int64_t det_capture_ms, int64_t now_ms);

  // Confirmed track IDs present after this tick's tracker update (or held).
  void note_tracks(const std::vector<int>& confirmed_ids, int64_t now_ms);

  // Acks produced since the last call.
  std::vector<Ack> take_acks();

  Snapshot snapshot() const;

 private:
  void finish(AckResult result, const char* reason, int64_t now_ms, bool reset);
  void ack(uint32_t epoch, AckResult result, const char* reason);
  int64_t event_time(const Event& ev, int64_t now_ms);
  void begin_survival_window(int64_t now_ms);

  GateCfg cfg_;
  GateState state_{GateState::Idle};
  uint32_t epoch_{0};
  uint32_t applied_epoch_{0};
  uint64_t moves_{0};
  uint64_t clock_skew_events_{0};

  int64_t start_t_{0};        // capture-time boundary: frames at/after this are held
  int64_t deadline_ms_{0};    // receive-clock deadline for the end message
  int64_t end_t_{0};
  bool unknown_shift_{false}; // a move in the chain never reported its shift
  float acc_dx_{0.f}, acc_dy_{0.f}, acc_scale_{1.f};
  bool pending_reset_{false};
  std::set<int64_t> held_frames_;

  std::vector<Ack> acks_;

  // ID survival measurement
  std::vector<int> last_ids_;
  std::vector<int> before_ids_;
  std::set<int> seen_after_;
  bool window_active_{false};
  int64_t window_end_ms_{0};
  bool has_survival_{false};
  float survival_last_{0.f};
  double survival_sum_{0.0};
  uint64_t survival_count_{0};
};

}  // namespace motion
