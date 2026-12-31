#pragma once
// Thread-safe, bounded queue of parsed motion/v1 events. The MQTT callback
// thread pushes; the orchestrator's supervisor thread drains. Kept free of any
// MQTT dependency so it can be unit tested.

#include "input/motion_event.h"

#include <cstdint>
#include <deque>
#include <mutex>
#include <string>
#include <string_view>
#include <vector>

namespace motion {

class EventQueue {
 public:
  explicit EventQueue(size_t capacity = 64) : capacity_(capacity == 0 ? 1 : capacity) {}

  // Parse a raw payload and enqueue it. Returns false (and counts a rejection)
  // when the payload is not a valid motion/v1 message.
  bool push_raw(std::string_view payload);

  // Enqueue an already-built event (e.g. a synthetic abort). When full, the
  // oldest event is dropped and counted.
  void push(const Event& ev);

  // Move every queued event into out (appending). Returns how many.
  size_t drain(std::vector<Event>& out);

  uint64_t rejected() const;
  uint64_t dropped() const;
  std::string last_error() const;

 private:
  mutable std::mutex m_;
  std::deque<Event> q_;
  size_t capacity_;
  uint64_t rejected_{0};
  uint64_t dropped_{0};
  std::string last_error_;
};

// The event the input pushes when it loses the broker: abort whatever move is
// active, because its end message may never arrive.
Event connection_lost_abort();

}  // namespace motion
