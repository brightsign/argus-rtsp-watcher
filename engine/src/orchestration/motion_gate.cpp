#include "orchestration/motion_gate.h"

#include <algorithm>
#include <cmath>
#include <cstdio>
#include <cstdlib>

namespace motion {

const char* gate_state_str(GateState s) noexcept {
  switch (s) {
    case GateState::Idle: return "idle";
    case GateState::Moving: return "moving";
    case GateState::Settling: return "settling";
  }
  return "idle";
}

std::string snapshot_json(const Snapshot& s) {
  char buf[256];
  int n = std::snprintf(buf, sizeof(buf),
                        "{\"state\":\"%s\",\"epoch\":%u,\"applied_epoch\":%u,\"moves\":%llu",
                        gate_state_str(s.state), s.epoch, s.applied_epoch,
                        static_cast<unsigned long long>(s.moves));
  if (s.has_survival && n > 0 && n < static_cast<int>(sizeof(buf))) {
    n += std::snprintf(buf + n, sizeof(buf) - n, ",\"id_survival_last\":%.2f,\"id_survival_avg\":%.2f",
                       s.survival_last, s.survival_avg);
  }
  std::string out(buf);
  out += "}";
  return out;
}

int64_t Gate::event_time(const Event& ev, int64_t now_ms) {
  if (!ev.has_t) return now_ms;
  if (std::llabs(ev.t_ms - now_ms) > cfg_.clock_skew_ms) {
    ++clock_skew_events_;
    return now_ms;
  }
  return ev.t_ms;
}

void Gate::ack(uint32_t epoch, AckResult result, const char* reason) {
  Ack a;
  a.epoch = epoch;
  a.result = result;
  if (reason) a.reason = reason;
  acks_.push_back(std::move(a));
}

void Gate::begin_survival_window(int64_t now_ms) {
  seen_after_.clear();
  window_active_ = !before_ids_.empty();
  window_end_ms_ = now_ms + cfg_.survival_window_ms;
}

// Ends the current move without applying a shift. reset=true makes the next
// decide() return ResetThenFeed so the tracker starts fresh.
void Gate::finish(AckResult result, const char* reason, int64_t now_ms, bool reset) {
  Ack a;
  a.epoch = epoch_;
  a.result = result;
  a.paused_ms = std::max<int64_t>(0, now_ms - start_t_);
  a.dropped_frames = static_cast<int>(held_frames_.size());
  if (reason) a.reason = reason;
  acks_.push_back(std::move(a));
  ++moves_;
  applied_epoch_ = epoch_;
  state_ = GateState::Idle;
  pending_reset_ = reset;
  held_frames_.clear();
  begin_survival_window(now_ms);
}

void Gate::on_event(const Event& ev, int64_t now_ms) {
  switch (ev.phase) {
    case Phase::Start: {
      const int64_t t = event_time(ev, now_ms);
      const int expect = ev.expect_ms > 0 ? ev.expect_ms : cfg_.default_expect_ms;
      if (state_ == GateState::Idle) {
        before_ids_ = last_ids_;
        acc_dx_ = acc_dy_ = 0.f;
        acc_scale_ = 1.f;
        unknown_shift_ = false;
        start_t_ = t;
        held_frames_.clear();
        window_active_ = false;
      } else if (state_ == GateState::Moving) {
        // The previous move never reported where it ended up.
        ack(epoch_, AckResult::Aborted, "superseded by a new move before its end");
        unknown_shift_ = true;
      }
      // Settling: chain onto the previous move; keep its shift and start time.
      epoch_ = ev.epoch;
      deadline_ms_ = now_ms + expect + cfg_.max_overrun_ms;
      state_ = GateState::Moving;
      return;
    }
    case Phase::End: {
      if (state_ != GateState::Moving || ev.epoch != epoch_) {
        ack(ev.epoch, AckResult::Ignored, "no matching move in progress");
        return;
      }
      if (cfg_.max_shift_px > 0.f &&
          (std::fabs(ev.dx) > cfg_.max_shift_px || std::fabs(ev.dy) > cfg_.max_shift_px)) {
        finish(AckResult::Rejected, "shift larger than max_shift", now_ms, true);
        return;
      }
      acc_dx_ += ev.dx;
      acc_dy_ += ev.dy;
      acc_scale_ *= ev.scale;
      end_t_ = event_time(ev, now_ms);
      deadline_ms_ = now_ms + cfg_.settle_ms + cfg_.max_overrun_ms;
      state_ = GateState::Settling;
      return;
    }
    case Phase::Abort: {
      if (state_ == GateState::Idle || (ev.epoch != 0 && ev.epoch != epoch_)) {
        ack(ev.epoch, AckResult::Ignored, "no matching move in progress");
        return;
      }
      finish(AckResult::Aborted, ev.reason.empty() ? "aborted" : ev.reason.c_str(), now_ms, true);
      return;
    }
  }
}

Decision Gate::decide(int64_t det_capture_ms, int64_t now_ms) {
  Decision d;
  if (pending_reset_) {
    pending_reset_ = false;
    d.kind = Decision::ResetThenFeed;
    return d;
  }
  switch (state_) {
    case GateState::Idle:
      return d;  // Feed

    case GateState::Moving:
      if (now_ms > deadline_ms_) {
        finish(AckResult::Timeout, "no end before deadline", now_ms, false);
        d.kind = Decision::ResetThenFeed;
        return d;
      }
      if (det_capture_ms >= start_t_) {
        held_frames_.insert(det_capture_ms);
        d.kind = Decision::Hold;
      }
      return d;

    case GateState::Settling: {
      const bool settled = det_capture_ms >= end_t_ + cfg_.settle_ms;
      if (!settled && now_ms <= deadline_ms_) {
        if (det_capture_ms >= start_t_) {
          held_frames_.insert(det_capture_ms);
          d.kind = Decision::Hold;
        }
        return d;
      }
      if (unknown_shift_) {
        finish(AckResult::Timeout, "an earlier move's shift is unknown", now_ms, false);
        d.kind = Decision::ResetThenFeed;
        return d;
      }
      d.kind = Decision::ApplyThenFeed;
      d.dx = acc_dx_;
      d.dy = acc_dy_;
      d.scale = acc_scale_;
      d.paused_s = std::max<int64_t>(0, det_capture_ms - start_t_) / 1000.0;

      Ack a;
      a.epoch = epoch_;
      a.result = AckResult::Applied;
      a.paused_ms = std::max<int64_t>(0, now_ms - start_t_);
      a.dropped_frames = static_cast<int>(held_frames_.size());
      a.dx = acc_dx_;
      a.dy = acc_dy_;
      a.scale = acc_scale_;
      acks_.push_back(std::move(a));
      ++moves_;
      applied_epoch_ = epoch_;
      state_ = GateState::Idle;
      held_frames_.clear();
      begin_survival_window(now_ms);
      return d;
    }
  }
  return d;
}

void Gate::note_tracks(const std::vector<int>& confirmed_ids, int64_t now_ms) {
  if (window_active_) {
    seen_after_.insert(confirmed_ids.begin(), confirmed_ids.end());
    if (now_ms >= window_end_ms_) {
      size_t kept = 0;
      for (int id : before_ids_) kept += seen_after_.count(id);
      survival_last_ = static_cast<float>(kept) / static_cast<float>(before_ids_.size());
      survival_sum_ += survival_last_;
      ++survival_count_;
      has_survival_ = true;
      window_active_ = false;
    }
  }
  if (state_ == GateState::Idle && !window_active_) last_ids_ = confirmed_ids;
}

std::vector<Ack> Gate::take_acks() {
  std::vector<Ack> out;
  out.swap(acks_);
  return out;
}

Snapshot Gate::snapshot() const {
  Snapshot s;
  s.state = state_;
  s.epoch = epoch_;
  s.applied_epoch = applied_epoch_;
  s.moves = moves_;
  s.clock_skew_events = clock_skew_events_;
  s.has_survival = has_survival_;
  s.survival_last = survival_last_;
  s.survival_avg = survival_count_ ? static_cast<float>(survival_sum_ / survival_count_) : 0.f;
  return s;
}

}  // namespace motion
