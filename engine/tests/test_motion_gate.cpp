#include <gtest/gtest.h>

#include "orchestration/motion_gate.h"

using motion::AckResult;
using motion::Decision;
using motion::Event;
using motion::Gate;
using motion::GateCfg;
using motion::GateState;
using motion::Phase;

namespace {

constexpr int64_t T0 = 1'767'196'800'000;  // arbitrary wall-clock epoch ms

Event start(uint32_t epoch, int64_t t, int expect_ms = 900) {
  Event e;
  e.epoch = epoch;
  e.phase = Phase::Start;
  e.has_t = true;
  e.t_ms = t;
  e.expect_ms = expect_ms;
  return e;
}

Event end(uint32_t epoch, int64_t t, float dx, float dy, float scale = 1.f) {
  Event e;
  e.epoch = epoch;
  e.phase = Phase::End;
  e.has_t = true;
  e.t_ms = t;
  e.dx = dx;
  e.dy = dy;
  e.scale = scale;
  return e;
}

Event abort_any() {
  Event e;
  e.phase = Phase::Abort;
  e.epoch = 0;
  return e;
}

GateCfg cfg() {
  GateCfg c;
  c.settle_ms = 150;
  c.max_overrun_ms = 2000;
  c.survival_window_ms = 1000;
  return c;
}

}  // namespace

TEST(MotionGate, IdleFeedsEverything) {
  Gate g(cfg());
  EXPECT_EQ(Decision::Feed, g.decide(T0, T0).kind);
  EXPECT_EQ(GateState::Idle, g.snapshot().state);
  EXPECT_TRUE(g.take_acks().empty());
}

TEST(MotionGate, HoldsFramesCapturedDuringTheMoveButFeedsEarlierOnes) {
  Gate g(cfg());
  g.on_event(start(1, T0), T0);
  EXPECT_EQ(GateState::Moving, g.snapshot().state);
  EXPECT_EQ(1u, g.snapshot().epoch);
  // captured before the move started, processed after: still good
  EXPECT_EQ(Decision::Feed, g.decide(T0 - 50, T0 + 10).kind);
  // captured during the move: held
  EXPECT_EQ(Decision::Hold, g.decide(T0, T0 + 100).kind);
  EXPECT_EQ(Decision::Hold, g.decide(T0 + 400, T0 + 500).kind);
}

TEST(MotionGate, AppliesShiftOnFirstFrameAfterSettling) {
  Gate g(cfg());
  g.on_event(start(1, T0), T0);
  g.decide(T0 + 100, T0 + 150);
  g.decide(T0 + 200, T0 + 250);
  g.on_event(end(1, T0 + 900, -312.f, 18.5f), T0 + 905);
  EXPECT_EQ(GateState::Settling, g.snapshot().state);
  // captured before end + settle: still held
  EXPECT_EQ(Decision::Hold, g.decide(T0 + 1000, T0 + 1100).kind);
  // first frame after end + settle
  Decision d = g.decide(T0 + 1060, T0 + 1200);
  ASSERT_EQ(Decision::ApplyThenFeed, d.kind);
  EXPECT_FLOAT_EQ(-312.f, d.dx);
  EXPECT_FLOAT_EQ(18.5f, d.dy);
  EXPECT_FLOAT_EQ(1.f, d.scale);
  EXPECT_NEAR(1.06, d.paused_s, 1e-9);  // move start to this frame's capture
  EXPECT_EQ(GateState::Idle, g.snapshot().state);
  EXPECT_EQ(1u, g.snapshot().applied_epoch);
  EXPECT_EQ(1u, g.snapshot().moves);

  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(AckResult::Applied, acks[0].result);
  EXPECT_EQ(1u, acks[0].epoch);
  EXPECT_EQ(3, acks[0].dropped_frames);  // three distinct held frames
  EXPECT_FLOAT_EQ(-312.f, acks[0].dx);
  // then back to normal
  EXPECT_EQ(Decision::Feed, g.decide(T0 + 1160, T0 + 1300).kind);
  EXPECT_TRUE(g.take_acks().empty());
}

TEST(MotionGate, SameFrameSeenTwiceCountsOnceAsDropped) {
  Gate g(cfg());
  g.on_event(start(1, T0), T0);
  g.decide(T0 + 100, T0 + 150);
  g.decide(T0 + 100, T0 + 250);  // supervisor re-fed the same detection
  g.on_event(end(1, T0 + 300, 10.f, 0.f), T0 + 300);
  g.decide(T0 + 500, T0 + 510);
  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(1, acks[0].dropped_frames);
}

TEST(MotionGate, TimesOutWhenEndNeverArrives) {
  Gate g(cfg());
  g.on_event(start(5, T0, 900), T0);
  EXPECT_EQ(Decision::Hold, g.decide(T0 + 100, T0 + 2899).kind);
  // deadline = receive time + expect_ms + max_overrun_ms = T0 + 2900
  EXPECT_EQ(Decision::ResetThenFeed, g.decide(T0 + 2950, T0 + 2901).kind);
  EXPECT_EQ(GateState::Idle, g.snapshot().state);
  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(AckResult::Timeout, acks[0].result);
  EXPECT_EQ(5u, acks[0].epoch);
  EXPECT_EQ(Decision::Feed, g.decide(T0 + 3000, T0 + 3000).kind);
}

TEST(MotionGate, StartWithoutExpectUsesDefault) {
  GateCfg c = cfg();
  c.default_expect_ms = 3000;
  Gate g(c);
  g.on_event(start(1, T0, 0), T0);
  EXPECT_EQ(Decision::Hold, g.decide(T0 + 100, T0 + 4999).kind);
  EXPECT_EQ(Decision::ResetThenFeed, g.decide(T0 + 100, T0 + 5001).kind);
}

TEST(MotionGate, AbortWhileMovingResets) {
  Gate g(cfg());
  g.on_event(start(2, T0), T0);
  g.on_event(abort_any(), T0 + 300);
  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(AckResult::Aborted, acks[0].result);
  EXPECT_EQ(2u, acks[0].epoch);
  EXPECT_EQ(Decision::ResetThenFeed, g.decide(T0 + 400, T0 + 400).kind);
  EXPECT_EQ(Decision::Feed, g.decide(T0 + 500, T0 + 500).kind);
}

TEST(MotionGate, AbortWithWrongEpochIsIgnored) {
  Gate g(cfg());
  g.on_event(start(2, T0), T0);
  Event a = abort_any();
  a.epoch = 9;
  g.on_event(a, T0 + 10);
  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(AckResult::Ignored, acks[0].result);
  EXPECT_EQ(GateState::Moving, g.snapshot().state);
}

TEST(MotionGate, AbortWhenIdleIsIgnored) {
  Gate g(cfg());
  g.on_event(abort_any(), T0);
  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(AckResult::Ignored, acks[0].result);
  EXPECT_EQ(Decision::Feed, g.decide(T0, T0).kind);
}

TEST(MotionGate, EndForUnknownEpochIsIgnored) {
  Gate g(cfg());
  g.on_event(end(3, T0, 1.f, 1.f), T0);  // idle
  g.on_event(start(4, T0), T0);
  g.on_event(end(3, T0 + 100, 1.f, 1.f), T0 + 100);  // stale epoch
  auto acks = g.take_acks();
  ASSERT_EQ(2u, acks.size());
  EXPECT_EQ(AckResult::Ignored, acks[0].result);
  EXPECT_EQ(AckResult::Ignored, acks[1].result);
  EXPECT_EQ(GateState::Moving, g.snapshot().state);
}

TEST(MotionGate, BackToBackMovesAddTheirShifts) {
  Gate g(cfg());
  g.on_event(start(1, T0), T0);
  g.on_event(end(1, T0 + 500, 100.f, -10.f, 1.0f), T0 + 500);
  // a correction before settling finished
  g.on_event(start(2, T0 + 560), T0 + 560);
  EXPECT_EQ(GateState::Moving, g.snapshot().state);
  EXPECT_EQ(Decision::Hold, g.decide(T0 + 600, T0 + 700).kind);
  g.on_event(end(2, T0 + 1200, 50.f, 5.f, 2.0f), T0 + 1200);
  Decision d = g.decide(T0 + 1400, T0 + 1410);
  ASSERT_EQ(Decision::ApplyThenFeed, d.kind);
  EXPECT_FLOAT_EQ(150.f, d.dx);
  EXPECT_FLOAT_EQ(-5.f, d.dy);
  EXPECT_FLOAT_EQ(2.0f, d.scale);
  EXPECT_NEAR(1.4, d.paused_s, 1e-9);  // from the first move's start
  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(2u, acks[0].epoch);
  EXPECT_EQ(AckResult::Applied, acks[0].result);
}

TEST(MotionGate, NewStartBeforeOldEndResetsBecauseTheShiftIsUnknown) {
  Gate g(cfg());
  g.on_event(start(1, T0), T0);
  g.on_event(start(2, T0 + 300), T0 + 300);  // move 1 never ended
  g.on_event(end(2, T0 + 900, 10.f, 0.f), T0 + 900);
  EXPECT_EQ(Decision::ResetThenFeed, g.decide(T0 + 1100, T0 + 1100).kind);
  auto acks = g.take_acks();
  ASSERT_EQ(2u, acks.size());
  EXPECT_EQ(1u, acks[0].epoch);
  EXPECT_EQ(AckResult::Aborted, acks[0].result);
  EXPECT_EQ(2u, acks[1].epoch);
  EXPECT_EQ(AckResult::Timeout, acks[1].result);
}

TEST(MotionGate, OversizedShiftIsRejectedAndResets) {
  GateCfg c = cfg();
  c.max_shift_px = 1000.f;
  Gate g(c);
  g.on_event(start(1, T0), T0);
  g.on_event(end(1, T0 + 500, 1500.f, 0.f), T0 + 500);
  auto acks = g.take_acks();
  ASSERT_EQ(1u, acks.size());
  EXPECT_EQ(AckResult::Rejected, acks[0].result);
  EXPECT_EQ(Decision::ResetThenFeed, g.decide(T0 + 700, T0 + 700).kind);
}

TEST(MotionGate, SkewedClockFallsBackToReceiveTime) {
  Gate g(cfg());
  // controller clock 10 s ahead
  g.on_event(start(1, T0 + 10'000), T0);
  EXPECT_EQ(1u, g.snapshot().clock_skew_events);
  // with the receive time as the boundary, a frame from T0 + 100 is held
  EXPECT_EQ(Decision::Hold, g.decide(T0 + 100, T0 + 150).kind);
}

TEST(MotionGate, SettlingAppliesAnywayIfNoNewFrameArrivesBeforeDeadline) {
  Gate g(cfg());
  g.on_event(start(1, T0), T0);
  g.on_event(end(1, T0 + 500, 20.f, 0.f), T0 + 500);
  // detector stalled: the newest detection is still from during the move
  EXPECT_EQ(Decision::Hold, g.decide(T0 + 400, T0 + 2000).kind);
  // deadline = end receive + settle + overrun = T0 + 2650
  EXPECT_EQ(Decision::ApplyThenFeed, g.decide(T0 + 400, T0 + 2651).kind);
}

TEST(MotionGate, MeasuresIdSurvival) {
  Gate g(cfg());
  g.note_tracks({1, 2, 3, 4}, T0 - 100);
  g.on_event(start(1, T0), T0);
  g.note_tracks({1, 2, 3, 4}, T0 + 100);  // held tracks; must not change the baseline
  g.on_event(end(1, T0 + 500, 10.f, 0.f), T0 + 500);
  ASSERT_EQ(Decision::ApplyThenFeed, g.decide(T0 + 700, T0 + 700).kind);
  g.note_tracks({1, 2, 9}, T0 + 700);
  g.note_tracks({1, 3, 9}, T0 + 1200);
  EXPECT_FALSE(g.snapshot().has_survival);  // window still open
  g.note_tracks({1, 9}, T0 + 1701);         // window closes: 1,2,3 of 1..4 seen
  auto s = g.snapshot();
  ASSERT_TRUE(s.has_survival);
  EXPECT_FLOAT_EQ(0.75f, s.survival_last);
  EXPECT_FLOAT_EQ(0.75f, s.survival_avg);
}

TEST(MotionGate, SurvivalAveragesAcrossMoves) {
  Gate g(cfg());
  g.note_tracks({1, 2}, T0);
  g.on_event(start(1, T0), T0);
  g.on_event(end(1, T0 + 100, 1.f, 0.f), T0 + 100);
  g.decide(T0 + 300, T0 + 300);
  g.note_tracks({1, 2}, T0 + 1400);  // 100%
  g.on_event(start(2, T0 + 2000), T0 + 2000);
  g.on_event(end(2, T0 + 2100, 1.f, 0.f), T0 + 2100);
  g.decide(T0 + 2300, T0 + 2300);
  g.note_tracks({7}, T0 + 3400);  // 0%
  auto s = g.snapshot();
  EXPECT_FLOAT_EQ(0.f, s.survival_last);
  EXPECT_FLOAT_EQ(0.5f, s.survival_avg);
}

TEST(MotionGate, NoSurvivalRecordedWhenNobodyWasTracked) {
  Gate g(cfg());
  g.on_event(start(1, T0), T0);
  g.on_event(end(1, T0 + 100, 1.f, 0.f), T0 + 100);
  g.decide(T0 + 300, T0 + 300);
  g.note_tracks({5}, T0 + 2000);
  EXPECT_FALSE(g.snapshot().has_survival);
}

TEST(MotionGate, StateNames) {
  EXPECT_STREQ("idle", motion::gate_state_str(GateState::Idle));
  EXPECT_STREQ("moving", motion::gate_state_str(GateState::Moving));
  EXPECT_STREQ("settling", motion::gate_state_str(GateState::Settling));
}

TEST(MotionGate, SnapshotJsonWithoutSurvival) {
  motion::Snapshot s;
  s.state = GateState::Moving;
  s.epoch = 3;
  s.applied_epoch = 2;
  s.moves = 2;
  EXPECT_EQ(R"({"state":"moving","epoch":3,"applied_epoch":2,"moves":2})", motion::snapshot_json(s));
}

TEST(MotionGate, SnapshotJsonWithSurvival) {
  motion::Snapshot s;
  s.epoch = 42;
  s.applied_epoch = 42;
  s.moves = 50;
  s.has_survival = true;
  s.survival_last = 0.667f;
  s.survival_avg = 0.81f;
  EXPECT_EQ(
      R"({"state":"idle","epoch":42,"applied_epoch":42,"moves":50,"id_survival_last":0.67,"id_survival_avg":0.81})",
      motion::snapshot_json(s));
}
