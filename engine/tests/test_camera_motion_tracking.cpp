// Camera-motion compensation in the person tracker (Tracker::apply_camera_motion).
// Uses the same tracker settings as the orchestrator's person_tracker_.
#include <gtest/gtest.h>

#include "models/model_runner.h"
#include "tracking/tracker.h"

#include <algorithm>
#include <cmath>
#include <memory>
#include <set>
#include <vector>

namespace {

TrackerConfig engine_cfg(const char* core = "legacy") {
  TrackerConfig c;
  c.tracker_core = core;
  c.iou_match_thresh = 0.35f;
  c.confirm_hits = 2;
  c.max_missed = 8;
  c.min_det_score = 0.35f;
  c.min_area_px = 1600;
  c.motion_eps_px = 0.8f;
  c.motion_deadband_px = 2.0f;
  c.smooth_pos_alpha = 0.60f;
  c.smooth_vel_alpha = 0.55f;
  c.dir_hysteresis_deg = 22.5f;
  c.bin_hysteresis_deg = 8.0f;
  c.class_person = 0;
  c.max_center_dist_px = 80.f;
  c.min_speed_px_s = 3.0f;
  c.publish_grace_missed = 6;
  c.enter_exit_border_frac = 0.30f;
  c.dir_hold_ms = 300.0;
  c.dir_decay_per_s = 0.5f;
  c.low_score_thresh = 0.80f;
  return c;
}

Detection box(float x0, float y0, float w = 150.f, float h = 400.f) {
  Detection d;
  d.x0 = x0;
  d.y0 = y0;
  d.x1 = x0 + w;
  d.y1 = y0 + h;
  d.score = 0.9f;
  d.class_id = 0;
  return d;
}

std::vector<Detection> shifted(const std::vector<Detection>& in, float dx, float dy,
                               float scale = 1.f, float fcx = 640.f, float fcy = 360.f) {
  std::vector<Detection> out = in;
  for (auto& d : out) {
    d.x0 = fcx + scale * (d.x0 - fcx) + dx;
    d.x1 = fcx + scale * (d.x1 - fcx) + dx;
    d.y0 = fcy + scale * (d.y0 - fcy) + dy;
    d.y1 = fcy + scale * (d.y1 - fcy) + dy;
  }
  return out;
}

std::set<int> ids(const std::vector<TrackedBox>& tracks) {
  std::set<int> s;
  for (const auto& t : tracks) s.insert(t.id);
  return s;
}

class CameraMotion : public ::testing::Test {
 protected:
  void make(const char* core = "legacy") {
    tracker_ = std::make_unique<Tracker>(engine_cfg(core));
    tracker_->set_frame_size(1280, 720);
  }

  // Feed the same detections `n` times at 10 Hz.
  std::vector<TrackedBox> feed(const std::vector<Detection>& dets, int n) {
    std::vector<TrackedBox> out;
    for (int i = 0; i < n; ++i) {
      out = tracker_->update(dets, ts_);
      ts_ += 0.1;
    }
    return out;
  }

  std::unique_ptr<Tracker> tracker_;
  double ts_{100.0};
};

const std::vector<Detection> kThreePeople = {box(200, 200), box(450, 200), box(700, 200)};

}  // namespace

TEST_F(CameraMotion, WithoutCompensationAPanChangesEveryId) {
  make();
  const auto before = ids(feed(kThreePeople, 5));
  ASSERT_EQ(3u, before.size());
  ts_ += 0.8;  // the move
  const auto after = ids(feed(shifted(kThreePeople, 300.f, 0.f), 3));
  std::set<int> fresh;
  std::set_difference(after.begin(), after.end(), before.begin(), before.end(),
                      std::inserter(fresh, fresh.begin()));
  EXPECT_FALSE(fresh.empty()) << "the 120 px teleport guard should force new IDs";
}

TEST_F(CameraMotion, CompensationKeepsIdsWithoutFalseMotionOrEvents) {
  make();
  const auto before = ids(feed(kThreePeople, 5));
  ASSERT_EQ(3u, before.size());
  ts_ += 0.8;
  EXPECT_EQ(3, tracker_->apply_camera_motion(300.f, 0.f, 1.f, 0.8, ts_));
  const auto after_tracks = feed(shifted(kThreePeople, 300.f, 0.f), 3);
  EXPECT_EQ(before, ids(after_tracks));
  for (const auto& t : after_tracks) {
    EXPECT_FALSE(t.just_entered) << t.id;
    EXPECT_FALSE(t.just_exited) << t.id;
    EXPECT_LT(t.speed, 3.0f) << "no speed spike for track " << t.id;
  }
}

TEST_F(CameraMotion, CompensationHandlesVerticalShift) {
  make();
  const auto before = ids(feed(kThreePeople, 5));
  tracker_->apply_camera_motion(-40.f, -150.f, 1.f, 0.5, ts_ + 0.5);
  ts_ += 0.5;
  EXPECT_EQ(before, ids(feed(shifted(kThreePeople, -40.f, -150.f), 3)));
}

TEST_F(CameraMotion, CompensationHandlesZoom) {
  make();
  const auto before = ids(feed(kThreePeople, 5));
  tracker_->apply_camera_motion(0.f, 0.f, 1.5f, 0.5, ts_ + 0.5);
  ts_ += 0.5;
  EXPECT_EQ(before, ids(feed(shifted(kThreePeople, 0.f, 0.f, 1.5f), 3)));
}

TEST_F(CameraMotion, WalkingPersonKeepsIdAcrossAPan) {
  make();
  // 5 px per 0.1 s = 50 px/s to the right
  int id = -1;
  float x = 300.f;
  for (int i = 0; i < 8; ++i) {
    auto out = tracker_->update({box(x, 200)}, ts_);
    if (!out.empty()) id = out[0].id;
    ts_ += 0.1;
    x += 5.f;
  }
  ASSERT_GT(id, 0);
  // 0.6 s pan; the person keeps walking meanwhile
  const double pause = 0.6;
  x += 5.f * static_cast<float>(pause / 0.1);
  ts_ += pause;
  tracker_->apply_camera_motion(-250.f, 0.f, 1.f, pause, ts_);
  std::set<int> seen;
  for (int i = 0; i < 4; ++i) {
    for (const auto& t : tracker_->update({box(x - 250.f, 200)}, ts_)) seen.insert(t.id);
    ts_ += 0.1;
    x += 5.f;
  }
  EXPECT_EQ(std::set<int>{id}, seen);
}

TEST_F(CameraMotion, TentativeTracksAreShiftedAndStillConfirm) {
  make();
  tracker_->update({box(300, 200)}, ts_);  // one hit: tentative, not published
  ts_ += 0.5;
  tracker_->apply_camera_motion(200.f, 0.f, 1.f, 0.4, ts_);
  auto out = tracker_->update({box(500, 200)}, ts_);
  ASSERT_EQ(1u, out.size());
  EXPECT_EQ(1, out[0].id);
}

TEST_F(CameraMotion, ShiftAcrossTheRoiBorderFiresNoExit) {
  make();
  // ROI is x 384..896 (30% border). This person is inside it...
  const std::vector<Detection> one = {box(420, 200)};
  const auto before = ids(feed(one, 5));
  ASSERT_EQ(1u, before.size());
  // ...and the pan moves them out of it in the image.
  tracker_->apply_camera_motion(-330.f, 0.f, 1.f, 0.5, ts_ + 0.5);
  ts_ += 0.5;
  const auto after = feed(shifted(one, -330.f, 0.f), 3);
  ASSERT_EQ(1u, after.size());
  EXPECT_EQ(before, ids(after));
  EXPECT_FALSE(after[0].just_exited);
}

TEST_F(CameraMotion, RejectsNonsenseInput) {
  make();
  feed(kThreePeople, 3);
  EXPECT_EQ(0, tracker_->apply_camera_motion(NAN, 0.f, 1.f, 0.1, ts_));
  EXPECT_EQ(0, tracker_->apply_camera_motion(1.f, 0.f, 0.f, 0.1, ts_));
}

TEST_F(CameraMotion, ByteTrackCoreKeepsIds) {
  make("byte");
  const auto before = ids(feed(kThreePeople, 6));
  ASSERT_EQ(3u, before.size());
  ts_ += 0.8;
  tracker_->apply_camera_motion(300.f, 0.f, 1.f, 0.8, ts_);
  EXPECT_EQ(before, ids(feed(shifted(kThreePeople, 300.f, 0.f), 3)));
}
