#pragma once
// MotionInput: the engine's MQTT subscriber for camera-motion feedback. It owns
// its own mosquitto client (separate from MqttPublisher, which is an output),
// subscribes to the stream's motion topic at QoS 1, parses messages into an
// EventQueue for the supervisor thread, and publishes motion_ack/v1 messages.
// See docs/DESIGN-motion-feedback.md section 4.1.

#include "input/motion_event.h"
#include "input/motion_queue.h"

#include <atomic>
#include <string>
#include <vector>

struct mosquitto;
struct mosquitto_message;

namespace motion {

struct InputCfg {
  std::string host{"127.0.0.1"};
  int port{1883};
  std::string client_id{"argus-motion"};
  std::string topic;
  std::string ack_topic;
};

class MotionInput {
 public:
  explicit MotionInput(const InputCfg& cfg);
  ~MotionInput();
  MotionInput(const MotionInput&) = delete;
  MotionInput& operator=(const MotionInput&) = delete;

  // Starts the network thread. Connection and subscription happen
  // asynchronously and are retried by libmosquitto if the broker is not up yet.
  bool start() noexcept;
  void stop() noexcept;

  size_t drain(std::vector<Event>& out) { return queue_.drain(out); }
  bool publish_ack(const Ack& ack) noexcept;

  bool connected() const noexcept { return connected_.load(std::memory_order_acquire); }
  uint64_t rejected() const { return queue_.rejected(); }

 private:
  static void on_connect(mosquitto* m, void* self, int rc);
  static void on_disconnect(mosquitto* m, void* self, int rc);
  static void on_message(mosquitto* m, void* self, const mosquitto_message* msg);

  InputCfg cfg_;
  EventQueue queue_;
  mosquitto* mq_{nullptr};
  std::atomic<bool> connected_{false};
};

}  // namespace motion
