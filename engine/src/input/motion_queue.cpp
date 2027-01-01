#include "input/motion_queue.h"

namespace motion {

bool EventQueue::push_raw(std::string_view payload) {
  std::string err;
  auto ev = parse_event(payload, &err);
  if (!ev) {
    std::lock_guard<std::mutex> lk(m_);
    ++rejected_;
    last_error_ = err;
    return false;
  }
  push(*ev);
  return true;
}

void EventQueue::push(const Event& ev) {
  std::lock_guard<std::mutex> lk(m_);
  if (q_.size() >= capacity_) {
    q_.pop_front();
    ++dropped_;
  }
  q_.push_back(ev);
}

size_t EventQueue::drain(std::vector<Event>& out) {
  std::lock_guard<std::mutex> lk(m_);
  const size_t n = q_.size();
  for (auto& e : q_) out.push_back(std::move(e));
  q_.clear();
  return n;
}

uint64_t EventQueue::rejected() const {
  std::lock_guard<std::mutex> lk(m_);
  return rejected_;
}

uint64_t EventQueue::dropped() const {
  std::lock_guard<std::mutex> lk(m_);
  return dropped_;
}

std::string EventQueue::last_error() const {
  std::lock_guard<std::mutex> lk(m_);
  return last_error_;
}

Event connection_lost_abort() {
  Event e;
  e.phase = Phase::Abort;
  e.epoch = 0;
  e.reason = "engine lost its broker connection";
  return e;
}

}  // namespace motion
