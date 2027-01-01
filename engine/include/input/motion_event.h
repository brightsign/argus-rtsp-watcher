#pragma once
// Camera-motion feedback messages (motion/v1), sent by a PTZ controller on the
// stream's motion topic so the engine can hold its tracker while the camera
// moves and shift every track by the known amount afterwards.
// See docs/DESIGN-motion-feedback.md.

#include <cstdint>
#include <optional>
#include <string>
#include <string_view>

namespace motion {

enum class Phase { Start, End, Abort };

struct Event {
  uint32_t epoch{0};      // one per move; ties start/end/abort/ack together.
                          // 0 only on abort: "whatever move is active".
  Phase phase{Phase::Start};
  bool has_t{false};      // abort may omit t_ms
  int64_t t_ms{0};        // wall clock, epoch ms (same clock as det_ts)
  int32_t expect_ms{0};   // start: expected move duration
  float dx{0.f};          // end: image shift of the frame centre, source pixels
  float dy{0.f};
  float scale{1.f};       // end: zoom change as a size ratio
  std::string source;     // informational
  std::string reason;     // abort: informational
};

// Largest payload accepted; anything bigger is rejected unparsed.
constexpr size_t kMaxPayloadBytes = 4096;
// Upper bound on expect_ms.
constexpr int32_t kMaxExpectMs = 60000;

// Parse and validate one motion/v1 message. On failure returns nullopt and,
// when err is non-null, a short reason.
std::optional<Event> parse_event(std::string_view json, std::string* err = nullptr);

enum class AckResult { Applied, Timeout, Aborted, Ignored, Rejected };

const char* ack_result_str(AckResult r) noexcept;

struct Ack {
  uint32_t epoch{0};
  AckResult result{AckResult::Ignored};
  int tracks_shifted{0};
  int64_t paused_ms{0};
  int dropped_frames{0};
  float dx{0.f};
  float dy{0.f};
  float scale{1.f};
  std::string reason;
};

// motion_ack/v1 JSON for publishing on the ack topic.
std::string ack_json(const Ack& ack);

}  // namespace motion
