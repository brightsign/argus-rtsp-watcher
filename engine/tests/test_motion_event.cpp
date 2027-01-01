#include <gtest/gtest.h>

#include "input/motion_event.h"

#include <string>

using motion::AckResult;
using motion::Phase;
using motion::parse_event;

namespace {

std::string start_msg() {
  return R"({"schema":"motion/v1","epoch":42,"phase":"start","t_ms":1767196800123,"expect_ms":900,"source":"watchful"})";
}

}  // namespace

TEST(MotionEvent, ParsesStart) {
  std::string err;
  auto ev = parse_event(start_msg(), &err);
  ASSERT_TRUE(ev.has_value()) << err;
  EXPECT_EQ(42u, ev->epoch);
  EXPECT_EQ(Phase::Start, ev->phase);
  EXPECT_TRUE(ev->has_t);
  EXPECT_EQ(1767196800123LL, ev->t_ms);
  EXPECT_EQ(900, ev->expect_ms);
  EXPECT_EQ("watchful", ev->source);
}

TEST(MotionEvent, ParsesEndWithShiftAndScale) {
  auto ev = parse_event(
      R"({"schema":"motion/v1","epoch":42,"phase":"end","t_ms":5,"shift_px":[-312.0,18.5],"scale":1.25,"pose":{"pan":-0.42}})");
  ASSERT_TRUE(ev.has_value());
  EXPECT_EQ(Phase::End, ev->phase);
  EXPECT_FLOAT_EQ(-312.0f, ev->dx);
  EXPECT_FLOAT_EQ(18.5f, ev->dy);
  EXPECT_FLOAT_EQ(1.25f, ev->scale);
}

TEST(MotionEvent, EndScaleDefaultsToOne) {
  auto ev = parse_event(R"({"schema":"motion/v1","epoch":1,"phase":"end","t_ms":5,"shift_px":[1,2]})");
  ASSERT_TRUE(ev.has_value());
  EXPECT_FLOAT_EQ(1.0f, ev->scale);
}

TEST(MotionEvent, AbortWithoutEpochOrTimeIsAWildcard) {
  auto ev = parse_event(R"({"schema":"motion/v1","phase":"abort","reason":"controller offline"})");
  ASSERT_TRUE(ev.has_value());
  EXPECT_EQ(Phase::Abort, ev->phase);
  EXPECT_EQ(0u, ev->epoch);
  EXPECT_FALSE(ev->has_t);
  EXPECT_EQ("controller offline", ev->reason);
}

TEST(MotionEvent, UnknownFieldsAreIgnored) {
  auto ev = parse_event(
      R"({"schema":"motion/v1","epoch":3,"phase":"start","t_ms":1,"future_field":{"x":1}})");
  ASSERT_TRUE(ev.has_value());
}

struct BadCase {
  const char* name;
  const char* json;
};

class MotionEventRejects : public ::testing::TestWithParam<BadCase> {};

TEST_P(MotionEventRejects, WithAReason) {
  std::string err;
  auto ev = parse_event(GetParam().json, &err);
  EXPECT_FALSE(ev.has_value()) << GetParam().name;
  EXPECT_FALSE(err.empty()) << GetParam().name;
}

INSTANTIATE_TEST_SUITE_P(
    Motion, MotionEventRejects,
    ::testing::Values(
        BadCase{"not json", "start"},
        BadCase{"array", "[1,2]"},
        BadCase{"no schema", R"({"epoch":1,"phase":"start","t_ms":1})"},
        BadCase{"wrong schema", R"({"schema":"motion/v2","epoch":1,"phase":"start","t_ms":1})"},
        BadCase{"unknown phase", R"({"schema":"motion/v1","epoch":1,"phase":"go","t_ms":1})"},
        BadCase{"start without epoch", R"({"schema":"motion/v1","phase":"start","t_ms":1})"},
        BadCase{"start epoch 0", R"({"schema":"motion/v1","epoch":0,"phase":"start","t_ms":1})"},
        BadCase{"negative epoch", R"({"schema":"motion/v1","epoch":-1,"phase":"start","t_ms":1})"},
        BadCase{"epoch too big", R"({"schema":"motion/v1","epoch":4294967296,"phase":"start","t_ms":1})"},
        BadCase{"start without t_ms", R"({"schema":"motion/v1","epoch":1,"phase":"start"})"},
        BadCase{"float t_ms", R"({"schema":"motion/v1","epoch":1,"phase":"start","t_ms":1.5})"},
        BadCase{"expect_ms negative", R"({"schema":"motion/v1","epoch":1,"phase":"start","t_ms":1,"expect_ms":-1})"},
        BadCase{"expect_ms huge", R"({"schema":"motion/v1","epoch":1,"phase":"start","t_ms":1,"expect_ms":60001})"},
        BadCase{"end without shift", R"({"schema":"motion/v1","epoch":1,"phase":"end","t_ms":1})"},
        BadCase{"shift wrong length", R"({"schema":"motion/v1","epoch":1,"phase":"end","t_ms":1,"shift_px":[1]})"},
        BadCase{"shift not numbers", R"({"schema":"motion/v1","epoch":1,"phase":"end","t_ms":1,"shift_px":["a",2]})"},
        BadCase{"scale zero", R"({"schema":"motion/v1","epoch":1,"phase":"end","t_ms":1,"shift_px":[1,2],"scale":0})"},
        BadCase{"scale negative", R"({"schema":"motion/v1","epoch":1,"phase":"end","t_ms":1,"shift_px":[1,2],"scale":-2})"}),
    [](const ::testing::TestParamInfo<BadCase>& info) {
      std::string n = info.param.name;
      for (auto& c : n) if (!isalnum(static_cast<unsigned char>(c))) c = '_';
      return n;
    });

TEST(MotionEvent, RejectsOversizedPayload) {
  std::string big = start_msg();
  big.insert(big.size() - 1, ",\"pad\":\"" + std::string(motion::kMaxPayloadBytes, 'x') + "\"");
  std::string err;
  EXPECT_FALSE(parse_event(big, &err).has_value());
  EXPECT_EQ("payload too large", err);
}

TEST(MotionAck, AppliedCarriesShift) {
  motion::Ack a;
  a.epoch = 42;
  a.result = AckResult::Applied;
  a.tracks_shifted = 3;
  a.paused_ms = 1080;
  a.dropped_frames = 9;
  a.dx = -312.0f;
  a.dy = 18.5f;
  EXPECT_EQ(
      R"({"dropped_frames":9,"epoch":42,"paused_ms":1080,"result":"applied","scale":1.0,"schema":"motion_ack/v1","shift_px":[-312.0,18.5],"tracks_shifted":3})",
      motion::ack_json(a));
}

TEST(MotionAck, TimeoutHasReasonAndNoShift) {
  motion::Ack a;
  a.epoch = 7;
  a.result = AckResult::Timeout;
  a.reason = "no end before deadline";
  const std::string s = motion::ack_json(a);
  EXPECT_NE(std::string::npos, s.find(R"("result":"timeout")"));
  EXPECT_NE(std::string::npos, s.find(R"("reason":"no end before deadline")"));
  EXPECT_EQ(std::string::npos, s.find("shift_px"));
}
