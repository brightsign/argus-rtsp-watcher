#include "input/motion_input.h"

#include "metrics/log_global.h"

#include <mosquitto.h>

namespace motion {

MotionInput::MotionInput(const InputCfg& cfg) : cfg_(cfg) { mosquitto_lib_init(); }

MotionInput::~MotionInput() {
  stop();
  mosquitto_lib_cleanup();
}

bool MotionInput::start() noexcept {
  if (mq_) return true;
  mq_ = mosquitto_new(cfg_.client_id.c_str(), /*clean_session=*/true, this);
  if (!mq_) {
    LG_ERROR("motion: mosquitto_new failed");
    return false;
  }
  mosquitto_connect_callback_set(mq_, &MotionInput::on_connect);
  mosquitto_disconnect_callback_set(mq_, &MotionInput::on_disconnect);
  mosquitto_message_callback_set(mq_, &MotionInput::on_message);
  mosquitto_reconnect_delay_set(mq_, 1, 10, /*exponential=*/true);

  const int rc = mosquitto_connect_async(mq_, cfg_.host.c_str(), cfg_.port, /*keepalive=*/15);
  if (rc != MOSQ_ERR_SUCCESS) {
    // Not fatal: the loop thread keeps retrying.
    LG_WARN("motion: connect to %s:%d not yet possible (%s); will retry",
            cfg_.host.c_str(), cfg_.port, mosquitto_strerror(rc));
  }
  if (mosquitto_loop_start(mq_) != MOSQ_ERR_SUCCESS) {
    LG_ERROR("motion: loop_start failed");
    mosquitto_destroy(mq_);
    mq_ = nullptr;
    return false;
  }
  LG_INFO("motion: listening on %s (acks on %s)", cfg_.topic.c_str(), cfg_.ack_topic.c_str());
  return true;
}

void MotionInput::stop() noexcept {
  if (!mq_) return;
  mosquitto_disconnect(mq_);
  mosquitto_loop_stop(mq_, /*force=*/false);
  mosquitto_destroy(mq_);
  mq_ = nullptr;
  connected_.store(false, std::memory_order_release);
}

bool MotionInput::publish_ack(const Ack& ack) noexcept {
  if (!mq_) return false;
  const std::string body = ack_json(ack);
  const int rc = mosquitto_publish(mq_, nullptr, cfg_.ack_topic.c_str(),
                                   static_cast<int>(body.size()), body.data(),
                                   /*qos=*/1, /*retain=*/false);
  if (rc != MOSQ_ERR_SUCCESS) {
    LG_WARN("motion: ack publish failed: %s", mosquitto_strerror(rc));
    return false;
  }
  return true;
}

void MotionInput::on_connect(mosquitto* m, void* self, int rc) {
  auto* in = static_cast<MotionInput*>(self);
  if (rc != 0) {
    LG_WARN("motion: broker refused connection (%d)", rc);
    return;
  }
  // (Re)subscribe on every connect: clean sessions forget subscriptions.
  const int sr = mosquitto_subscribe(m, nullptr, in->cfg_.topic.c_str(), /*qos=*/1);
  if (sr != MOSQ_ERR_SUCCESS) {
    LG_WARN("motion: subscribe to %s failed: %s", in->cfg_.topic.c_str(), mosquitto_strerror(sr));
    return;
  }
  in->connected_.store(true, std::memory_order_release);
  LG_INFO("motion: connected and subscribed to %s", in->cfg_.topic.c_str());
}

void MotionInput::on_disconnect(mosquitto* /*m*/, void* self, int rc) {
  auto* in = static_cast<MotionInput*>(self);
  const bool was = in->connected_.exchange(false, std::memory_order_acq_rel);
  if (rc != 0 && was) {
    // An end message may now never arrive; let the gate abort any active move.
    in->queue_.push(connection_lost_abort());
    LG_WARN("motion: lost broker connection (%d); aborting any active move", rc);
  }
}

void MotionInput::on_message(mosquitto* /*m*/, void* self, const mosquitto_message* msg) {
  auto* in = static_cast<MotionInput*>(self);
  if (!msg || !msg->payload || msg->payloadlen <= 0) return;
  const std::string_view payload(static_cast<const char*>(msg->payload),
                                 static_cast<size_t>(msg->payloadlen));
  if (!in->queue_.push_raw(payload)) {
    LG_WARN("motion: rejected message on %s: %s", msg->topic ? msg->topic : "?",
            in->queue_.last_error().c_str());
  }
}

}  // namespace motion
