#include <gtest/gtest.h>

#include "input/motion_queue.h"

#include <thread>

using motion::Event;
using motion::EventQueue;
using motion::Phase;

TEST(MotionQueue, ParsesAndDrainsInOrder) {
  EventQueue q;
  EXPECT_TRUE(q.push_raw(R"({"schema":"motion/v1","epoch":1,"phase":"start","t_ms":10})"));
  EXPECT_TRUE(q.push_raw(R"({"schema":"motion/v1","epoch":1,"phase":"end","t_ms":20,"shift_px":[5,6]})"));
  std::vector<Event> out;
  EXPECT_EQ(2u, q.drain(out));
  ASSERT_EQ(2u, out.size());
  EXPECT_EQ(Phase::Start, out[0].phase);
  EXPECT_EQ(Phase::End, out[1].phase);
  EXPECT_EQ(0u, q.drain(out));
}

TEST(MotionQueue, CountsRejectionsWithReason) {
  EventQueue q;
  EXPECT_FALSE(q.push_raw("garbage"));
  EXPECT_FALSE(q.push_raw(R"({"schema":"motion/v1","phase":"start","t_ms":1})"));
  EXPECT_EQ(2u, q.rejected());
  EXPECT_EQ("epoch missing", q.last_error());
  std::vector<Event> out;
  EXPECT_EQ(0u, q.drain(out));
}

TEST(MotionQueue, DropsOldestWhenFull) {
  EventQueue q(2);
  for (uint32_t i = 1; i <= 3; ++i) {
    Event e;
    e.epoch = i;
    q.push(e);
  }
  EXPECT_EQ(1u, q.dropped());
  std::vector<Event> out;
  q.drain(out);
  ASSERT_EQ(2u, out.size());
  EXPECT_EQ(2u, out[0].epoch);
  EXPECT_EQ(3u, out[1].epoch);
}

TEST(MotionQueue, ConnectionLostAbortIsAWildcardAbort) {
  Event e = motion::connection_lost_abort();
  EXPECT_EQ(Phase::Abort, e.phase);
  EXPECT_EQ(0u, e.epoch);
  EXPECT_FALSE(e.reason.empty());
}

TEST(MotionQueue, ConcurrentPushAndDrainLoseNothing) {
  EventQueue q(100000);
  constexpr int kN = 20000;
  std::thread producer([&] {
    for (int i = 1; i <= kN; ++i) {
      Event e;
      e.epoch = static_cast<uint32_t>(i);
      q.push(e);
    }
  });
  std::vector<Event> out;
  while (out.size() < static_cast<size_t>(kN)) q.drain(out);
  producer.join();
  ASSERT_EQ(static_cast<size_t>(kN), out.size());
  for (int i = 0; i < kN; ++i) ASSERT_EQ(static_cast<uint32_t>(i + 1), out[i].epoch);
}
