#include "input/motion_event.h"

#include <3rdparty/nlohmann/json.hpp>

#include <cmath>

namespace motion {

namespace {

using json = nlohmann::json;

bool fail(std::string* err, const char* why) {
  if (err) *err = why;
  return false;
}

bool finite_number(const json& v, double& out) {
  if (!v.is_number()) return false;
  out = v.get<double>();
  return std::isfinite(out);
}

}  // namespace

std::optional<Event> parse_event(std::string_view text, std::string* err) {
  if (text.size() > kMaxPayloadBytes) {
    fail(err, "payload too large");
    return std::nullopt;
  }
  json j = json::parse(text.begin(), text.end(), nullptr, /*allow_exceptions=*/false);
  if (j.is_discarded() || !j.is_object()) {
    fail(err, "not a JSON object");
    return std::nullopt;
  }

  auto schema = j.find("schema");
  if (schema == j.end() || !schema->is_string() || schema->get<std::string>() != "motion/v1") {
    fail(err, "schema must be motion/v1");
    return std::nullopt;
  }

  Event ev;
  auto phase = j.find("phase");
  if (phase == j.end() || !phase->is_string()) {
    fail(err, "phase missing");
    return std::nullopt;
  }
  const std::string p = phase->get<std::string>();
  if (p == "start") ev.phase = Phase::Start;
  else if (p == "end") ev.phase = Phase::End;
  else if (p == "abort") ev.phase = Phase::Abort;
  else {
    fail(err, "unknown phase");
    return std::nullopt;
  }

  // epoch: required (>= 1) for start/end. An abort may omit it or send 0,
  // meaning "whatever move is active" -- the controller's MQTT last will is
  // registered at connect time, before any move exists.
  auto epoch = j.find("epoch");
  if (epoch == j.end()) {
    if (ev.phase != Phase::Abort) {
      fail(err, "epoch missing");
      return std::nullopt;
    }
  } else {
    if (!epoch->is_number_unsigned()) {
      fail(err, "epoch must be a non-negative integer");
      return std::nullopt;
    }
    const uint64_t e = epoch->get<uint64_t>();
    if (e > UINT32_MAX || (e == 0 && ev.phase != Phase::Abort)) {
      fail(err, "epoch out of range");
      return std::nullopt;
    }
    ev.epoch = static_cast<uint32_t>(e);
  }

  auto t = j.find("t_ms");
  if (t != j.end()) {
    if (!t->is_number_integer()) {
      fail(err, "t_ms must be an integer");
      return std::nullopt;
    }
    ev.t_ms = t->get<int64_t>();
    ev.has_t = true;
  } else if (ev.phase != Phase::Abort) {
    fail(err, "t_ms missing");
    return std::nullopt;
  }

  if (auto s = j.find("source"); s != j.end() && s->is_string()) ev.source = s->get<std::string>();
  if (auto r = j.find("reason"); r != j.end() && r->is_string()) ev.reason = r->get<std::string>();

  if (ev.phase == Phase::Start) {
    auto ex = j.find("expect_ms");
    if (ex != j.end()) {
      if (!ex->is_number_integer()) {
        fail(err, "expect_ms must be an integer");
        return std::nullopt;
      }
      const int64_t v = ex->get<int64_t>();
      if (v < 0 || v > kMaxExpectMs) {
        fail(err, "expect_ms out of range");
        return std::nullopt;
      }
      ev.expect_ms = static_cast<int32_t>(v);
    }
  }

  if (ev.phase == Phase::End) {
    auto sh = j.find("shift_px");
    if (sh == j.end() || !sh->is_array() || sh->size() != 2) {
      fail(err, "end needs shift_px [dx, dy]");
      return std::nullopt;
    }
    double dx = 0, dy = 0;
    if (!finite_number((*sh)[0], dx) || !finite_number((*sh)[1], dy)) {
      fail(err, "shift_px must be finite numbers");
      return std::nullopt;
    }
    ev.dx = static_cast<float>(dx);
    ev.dy = static_cast<float>(dy);
    auto sc = j.find("scale");
    if (sc != j.end()) {
      double s = 0;
      if (!finite_number(*sc, s) || s <= 0.0 || s > 100.0) {
        fail(err, "scale must be a finite number in (0, 100]");
        return std::nullopt;
      }
      ev.scale = static_cast<float>(s);
    }
  }
  return ev;
}

const char* ack_result_str(AckResult r) noexcept {
  switch (r) {
    case AckResult::Applied: return "applied";
    case AckResult::Timeout: return "timeout";
    case AckResult::Aborted: return "aborted";
    case AckResult::Ignored: return "ignored";
    case AckResult::Rejected: return "rejected";
  }
  return "ignored";
}

std::string ack_json(const Ack& a) {
  json j;
  j["schema"] = "motion_ack/v1";
  j["epoch"] = a.epoch;
  j["result"] = ack_result_str(a.result);
  j["tracks_shifted"] = a.tracks_shifted;
  j["paused_ms"] = a.paused_ms;
  j["dropped_frames"] = a.dropped_frames;
  if (a.result == AckResult::Applied) {
    j["shift_px"] = {a.dx, a.dy};
    j["scale"] = a.scale;
  }
  if (!a.reason.empty()) j["reason"] = a.reason;
  return j.dump();
}

}  // namespace motion
