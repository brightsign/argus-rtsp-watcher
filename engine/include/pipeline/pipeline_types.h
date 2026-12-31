#ifndef PIPELINE_TYPES_H
#define PIPELINE_TYPES_H

#include "orchestration/motion_gate.h"
#include <cstdint>
#include <vector>
#include <string>
#include <memory>
#include "models/model_runner.h"
#include "tracking/tracker.h"  // For TrackedBox complete definition
#include "analysis/light_state.h"

// Reuse your Resource and Model types where included
enum class PixFmt : uint8_t { NV12, RGB24, BGR24, GRAY8 };

// Raw frame from capture (non-owning view)
struct RawFrame {
  PixFmt   fmt{PixFmt::NV12};
  int      width{0}, height{0};
  int      stride0{0}, stride1{0};
  uint8_t* plane0{nullptr};
  uint8_t* plane1{nullptr};
  int64_t  pts_ns{0};
  uint64_t seq{0}; // monotonic for debugging
  int64_t  capture_wall_ns{0}; // CLOCK_REALTIME ns, minted alongside seq (video<->MQTT sync)
};

// Preprocessed frame ready for inference
// Either points into a scratch ImageBuffer (owned by ResourceManager)
// or directly into the RKNN input tensor (zero-copy path).
struct PreprocFrame {
  // When using scratch buffer
  PixFmt   fmt{PixFmt::RGB24};
  int      width{0}, height{0};
  int      stride{0};
  uint8_t* data{nullptr};

  // When using direct tensor fill (preferred)
  uint8_t* tensor_ptr{nullptr}; // model input buffer
  int      tensor_bytes{0};

  int64_t  pts_ns{0};
  uint64_t seq{0};
};

struct InferenceOut {
  const Detection* dets{nullptr}; int num_dets{0};
  const Landmarks* lms{nullptr};  int num_lms{0};
  int64_t pts_ns{0}; uint64_t seq{0};
};

// Final results after post-process (owning to survive callbacks)
struct Track {
  Detection box{};
  Landmarks lms{};
  int       id{-1};
  float     gaze_yaw{0.f};   // degrees
  float     gaze_pitch{0.f};
  
  // Ensure proper default construction/destruction
  Track() = default;
  ~Track() = default;
  Track(const Track&) = default;
  Track& operator=(const Track&) = default;
  Track(Track&&) = default;
  Track& operator=(Track&&) = default;
};

struct PipelineResult {
  std::vector<Track> tracks;  // Legacy field (can deprecate)
  std::vector<TrackedBox> person_tracks;  // Person tracking with stable IDs
  int64_t pts_ns{0};
  uint64_t seq{0};
  uint64_t ts_ns{0};        // timestamp in nanoseconds (for MQTT)
  int64_t capture_wall_ns{0}; // CLOCK_REALTIME ns at capture (frame_seq/frame_ts sync key)
  // The frame the person boxes were actually detected on. It lags the newest
  // capture named by seq/capture_wall_ns by the inference delay, and is what a
  // consumer must use to relate boxes to a video frame.
  uint64_t det_seq{0};             // 0 = no detection frame yet
  int64_t det_capture_wall_ns{0};  // engine capture time of that frame (Unix epoch ns)
  int64_t det_source_wall_ns{0};   // camera capture time of that frame; 0 = unavailable
  int people_count{0};      // YOLOX: person detections
  int gaze_count{0};        // RetinaFace: faces looking at screen
  int fps{0};               // Actual frame processing rate
  // Camera-clock-independent media-chain latency (ms), windowed average; <0 =
  // unavailable. Published as health.queue_latency_ms (see pipeline_latency.h).
  int64_t pipeline_latency_ms{-1};
  int frame_width{0};       // V6.2: Frame width for normalized speed
  int frame_height{0};      // V6.2: Frame height for normalized speed
  LightState light{};       // Latest light/dark measurement (valid when light_enabled)
  bool light_enabled{false}; // Publishers omit light fields when detection is off
  bool motion_enabled{false};    // Camera-motion feedback active for this stream
  motion::Snapshot motion{};     // Gate state + ID survival (valid when motion_enabled)
  
  // Ensure proper default construction/destruction
  PipelineResult() = default;
  ~PipelineResult() = default;
  PipelineResult(const PipelineResult&) = default;
  PipelineResult& operator=(const PipelineResult&) = default;
  PipelineResult(PipelineResult&&) = default;
  PipelineResult& operator=(PipelineResult&&) = default;
};

#endif // PIPELINE_TYPES_H

