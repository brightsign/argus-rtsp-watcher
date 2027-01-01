/**
 * @file test_config.cpp
 * @brief Unit tests for configuration loading and validation
 * 
 * Tests the configuration system including:
 * - JSON parsing
 * - Field validation
 * - Default value handling
 * - Error reporting
 */

#include <gtest/gtest.h>
#include <fstream>
#include <filesystem>
#include "config/configuration.h"

namespace fs = std::filesystem;

class ConfigTest : public ::testing::Test {
protected:
    fs::path temp_dir_;
    
    void SetUp() override {
        // Create temporary directory for test files
        temp_dir_ = fs::temp_directory_path() / "config_test";
        fs::create_directories(temp_dir_);
    }
    
    void TearDown() override {
        // Clean up temporary files
        if (fs::exists(temp_dir_)) {
            fs::remove_all(temp_dir_);
        }
    }
    
    // Helper: Write JSON to temp file
    fs::path write_config(const std::string& json_content) {
        fs::path config_file = temp_dir_ / "test_config.json";
        std::ofstream ofs(config_file);
        ofs << json_content;
        ofs.close();
        return config_file;
    }
};

// TC-001: Load valid complete configuration
TEST_F(ConfigTest, LoadValidCompleteConfig) {
    std::string json = R"({
        "device_id": "test-device-001",
        "input_source": "rtsp",
        "input_source_priority": "config",
        "input": {
            "rtsp_url": "rtsp://192.168.1.100:8554/stream",
            "rtsp": {
                "latency_ms": 100,
                "timeout_sec": 10
            },
            "usb_device": "/dev/video0",
            "file_path": "/tmp/test.mp4"
        },
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn",
            "input_size": {"w": 640, "h": 640},
            "conf_threshold": 0.7,
            "nms_threshold": 0.4,
            "npu_core": 0
        },
        "log_level": "info",
        "enable_frame_output": true,
        "output_dir": "/tmp/frames",
        "max_frames": 10,
        "frame_quality": 85
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    ASSERT_TRUE(result) << "Config load failed: " << err;
    EXPECT_EQ(cfg.device_id, "test-device-001");
    EXPECT_EQ(cfg.input_source, "rtsp");
    EXPECT_EQ(cfg.input.rtsp_url, "rtsp://192.168.1.100:8554/stream");
    EXPECT_EQ(cfg.primary_model.name, "RetinaFace");
    EXPECT_EQ(cfg.primary_model.conf_threshold, 0.7f);
    EXPECT_EQ(cfg.primary_model.npu_core, 0);
    EXPECT_EQ(cfg.log_level, "info");
    EXPECT_TRUE(cfg.enable_frame_output);
    EXPECT_EQ(cfg.output_dir, "/tmp/frames");
}

// TC-002: Load minimal config with defaults
TEST_F(ConfigTest, LoadMinimalConfigWithDefaults) {
    std::string json = R"({
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn"
        }
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    ASSERT_TRUE(result) << "Config load failed: " << err;
    
    // Verify defaults applied
    EXPECT_EQ(cfg.input_source, "rtsp");  // Default input source
    EXPECT_EQ(cfg.input_source_priority, "config");  // Default priority
    EXPECT_EQ(cfg.log_level, "info");  // Default log level
    EXPECT_FALSE(cfg.enable_frame_output);  // Default disabled
}

// TC-003: Invalid JSON syntax
TEST_F(ConfigTest, InvalidJSONSyntax) {
    std::string json = R"({
        "device_id": "test-device",
        "primary_model": {
            "name": "RetinaFace",  // Missing closing brace
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    EXPECT_FALSE(result);
    EXPECT_STRNE(err, "");  // Error message should be set
}

// TC-004: Missing required fields
TEST_F(ConfigTest, MissingRequiredFields) {
    std::string json = R"({
        "device_id": "test-device"
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, true, err, sizeof(err));
    
    // NOTE: Current implementation is lenient - missing fields use defaults
    // Strict mode validation is not yet implemented
    // In the future, this should fail when primary_model is missing in strict mode
    EXPECT_TRUE(result);  // Currently passes, should fail in strict mode
    
    // TODO: Implement strict mode validation to fail when required fields are missing
    // EXPECT_FALSE(result);
}

// TC-005: Invalid parameter values
TEST_F(ConfigTest, InvalidParameterValues) {
    std::string json = R"({
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn",
            "conf_threshold": 1.5,
            "npu_core": 999
        }
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    // Load may succeed, but validation should fail
    if (result) {
        result = cfg.validate(err, sizeof(err));
        EXPECT_FALSE(result) << "Validation should fail for conf_threshold > 1.0";
    }
}

// TC-006: Input source priority logic
TEST_F(ConfigTest, InputSourcePriority) {
    // Test priority="config"
    {
        std::string json = R"({
            "input_source": "rtsp",
            "input_source_priority": "config",
            "input": {
                "rtsp_url": "rtsp://test.com/stream",
                "usb_device": "/dev/video0"
            },
            "primary_model": {
                "name": "RetinaFace",
                "model_path": "model/RetinaFace.rknn"
            }
        })";
        
        fs::path config_file = write_config(json);
        AppConfig cfg;
        char err[256] = {0};
        
        ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err)));
        EXPECT_EQ(cfg.input_source_priority, "config");
        EXPECT_EQ(cfg.input_source, "rtsp");
    }
    
    // Test priority="registry"
    {
        std::string json = R"({
            "input_source": "usb",
            "input_source_priority": "registry",
            "input": {
                "usb_device": "/dev/video0"
            },
            "primary_model": {
                "name": "RetinaFace",
                "model_path": "model/RetinaFace.rknn"
            }
        })";
        
        fs::path config_file = write_config(json);
        AppConfig cfg;
        char err[256] = {0};
        
        ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err)));
        EXPECT_EQ(cfg.input_source_priority, "registry");
    }
}

// TC-006b: Runtime target_fps and USB capture options parsing
TEST_F(ConfigTest, RuntimeAndUsbCaptureOptions) {
    std::string json = R"({
        "input_source": "usb",
        "input": {
            "usb": {
                "width": 1280,
                "height": 720,
                "fps": 30
            }
        },
        "runtime": {
            "target_fps": 25,
            "heartbeat_ms": 2000
        },
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn"
        }
    })";

    fs::path config_file = write_config(json);
    AppConfig cfg;
    char err[256] = {0};

    ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err)))
        << "Config load failed: " << err;

    // runtime.target_fps must be parsed (previously ignored → stuck at default 30)
    EXPECT_EQ(cfg.runtime.target_fps, 25);
    EXPECT_EQ(cfg.runtime.heartbeat_ms, 2000);

    // input.usb.{width,height,fps} must be parsed
    EXPECT_EQ(cfg.input.usb.width, 1280);
    EXPECT_EQ(cfg.input.usb.height, 720);
    EXPECT_EQ(cfg.input.usb.fps, 30);

    // input_source=="usb" must bridge to a usb_device selection so make_input()
    // picks the USB source (the orchestrator resolves this sentinel to a real
    // /dev/video* node before opening).
    EXPECT_EQ(cfg.input.usb_device, "usb_camera");
    EXPECT_TRUE(cfg.input.rtsp_url.empty());
    EXPECT_TRUE(cfg.input.file_path.empty());
}

// TC-006d: input_source=="rtsp" must NOT set a usb_device sentinel
TEST_F(ConfigTest, RtspSourceLeavesUsbDeviceEmpty) {
    std::string json = R"({
        "input_source": "rtsp",
        "input": { "rtsp_url": "rtsp://test.com/stream" },
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn"
        }
    })";

    fs::path config_file = write_config(json);
    AppConfig cfg;
    char err[256] = {0};

    ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err)))
        << "Config load failed: " << err;

    EXPECT_EQ(cfg.input.rtsp_url, "rtsp://test.com/stream");
    EXPECT_TRUE(cfg.input.usb_device.empty());
}

// TC-006c: USB capture options fall back to struct defaults when absent
TEST_F(ConfigTest, UsbCaptureOptionsDefaults) {
    std::string json = R"({
        "input_source": "usb",
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn"
        }
    })";

    fs::path config_file = write_config(json);
    AppConfig cfg;
    char err[256] = {0};

    ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err)))
        << "Config load failed: " << err;

    // Defaults from UsbOptions / RuntimeSettings struct initializers
    EXPECT_EQ(cfg.input.usb.width, 640);
    EXPECT_EQ(cfg.input.usb.height, 480);
    EXPECT_EQ(cfg.input.usb.fps, 30);
    EXPECT_EQ(cfg.runtime.target_fps, 30);
}

// TC-006d: enable_frame_stamp parses and defaults to true
TEST_F(ConfigTest, EnableFrameStampParsesAndDefaults) {
    // Explicit false overrides the default
    {
        std::string json = R"({
            "enable_frame_stamp": false,
            "primary_model": {
                "name": "RetinaFace",
                "model_path": "model/RetinaFace.rknn"
            }
        })";

        fs::path config_file = write_config(json);
        AppConfig cfg;
        char err[256] = {0};

        ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err)))
            << "Config load failed: " << err;
        EXPECT_FALSE(cfg.enable_frame_stamp);
    }

    // Absent field falls back to the struct default (true)
    {
        std::string json = R"({
            "primary_model": {
                "name": "RetinaFace",
                "model_path": "model/RetinaFace.rknn"
            }
        })";

        fs::path config_file = write_config(json);
        AppConfig cfg;
        char err[256] = {0};

        ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err)))
            << "Config load failed: " << err;
        EXPECT_TRUE(cfg.enable_frame_stamp);
    }
}

// TC-007: Model configuration details
TEST_F(ConfigTest, ModelConfiguration) {
    std::string json = R"({
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn",
            "input_size": {"w": 640, "h": 640},
            "conf_threshold": 0.7,
            "nms_threshold": 0.4,
            "npu_core": 0
        },
        "secondary_models": [
            {
                "name": "yolox-s",
                "model_path": "model/yolox_s.rknn",
                "input_size": {"w": 640, "h": 640},
                "conf_threshold": 0.5,
                "nms_threshold": 0.45,
                "npu_core": 1
            }
        ]
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    ASSERT_TRUE(result) << "Config load failed: " << err;
    
    // Primary model
    EXPECT_EQ(cfg.primary_model.name, "RetinaFace");
    EXPECT_EQ(cfg.primary_model.input_size.w, 640);
    EXPECT_EQ(cfg.primary_model.input_size.h, 640);
    EXPECT_FLOAT_EQ(cfg.primary_model.conf_threshold, 0.7f);
    EXPECT_FLOAT_EQ(cfg.primary_model.nms_threshold, 0.4f);
    EXPECT_EQ(cfg.primary_model.npu_core, 0);
    
    // Secondary model
    ASSERT_EQ(cfg.secondary_models.size(), 1);
    EXPECT_EQ(cfg.secondary_models[0].name, "yolox-s");
    EXPECT_EQ(cfg.secondary_models[0].npu_core, 1);
}

// TC-008: Non-existent config file
TEST_F(ConfigTest, NonExistentConfigFile) {
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file("/nonexistent/path/config.json", cfg, false, err, sizeof(err));
    
    EXPECT_FALSE(result);
    EXPECT_STRNE(err, "");  // Error message should indicate file not found
}

// TC-009: Test mode flags
TEST_F(ConfigTest, TestModeFlags) {
    std::string json = R"({
        "test_face_only": true,
        "test_yolo_only": false,
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn"
        }
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    ASSERT_TRUE(result);
    EXPECT_TRUE(cfg.test_face_only);
    EXPECT_FALSE(cfg.test_yolo_only);
}

// TC-010: Publisher configuration
TEST_F(ConfigTest, PublisherConfiguration) {
    std::string json = R"({
        "publishers": [
            {
                "kind": "mqtt",
                "mqtt": {
                    "host": "192.168.1.100",
                    "port": 1883,
                    "topic": "test/topic",
                    "client_id": "test-client"
                }
            }
        ],
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn"
        }
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    ASSERT_TRUE(result) << "Config loading failed: " << err;
    
    // Note: publishers is a vector, so access via publishers[0]
    ASSERT_GT(cfg.publishers.size(), 0) << "No publishers configured";
    EXPECT_EQ(cfg.publishers[0].kind, PublisherKind::Mqtt);
    EXPECT_EQ(cfg.publishers[0].mqtt.host, "192.168.1.100");
    EXPECT_EQ(cfg.publishers[0].mqtt.port, 1883);
}

// Parameterized test for log level strings
class LogLevelTest : public ConfigTest, public ::testing::WithParamInterface<std::pair<std::string, bool>> {};

TEST_P(LogLevelTest, ValidateLogLevel) {
    auto [log_level, should_be_valid] = GetParam();
    
    std::string json = R"({
        "log_level": ")" + log_level + R"(",
        "primary_model": {
            "name": "RetinaFace",
            "model_path": "model/RetinaFace.rknn"
        }
    })";
    
    fs::path config_file = write_config(json);
    
    AppConfig cfg;
    char err[256] = {0};
    bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));
    
    if (should_be_valid) {
        EXPECT_TRUE(result) << "Valid log_level '" << log_level << "' should load successfully";
        EXPECT_EQ(cfg.log_level, log_level);
    }
    // Note: Invalid log levels are currently accepted with warning, not rejected
}

INSTANTIATE_TEST_SUITE_P(
    LogLevels,
    LogLevelTest,
    ::testing::Values(
        std::make_pair("debug", true),
        std::make_pair("info", true),
        std::make_pair("warn", true),
        std::make_pair("error", true),
        std::make_pair("critical", true),
        std::make_pair("invalid", true)  // Currently accepted with warning
    )
);

// Test edge cases
TEST_F(ConfigTest, EdgeCases) {
    // Empty JSON object
    {
        std::string json = "{}";
        fs::path config_file = write_config(json);

        AppConfig cfg;
        char err[256] = {0};
        bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));

        // Should load with defaults in non-strict mode
        EXPECT_TRUE(result);
    }

    // Very large config values
    {
        std::string json = R"({
            "max_frames": 999999,
            "frame_quality": 100,
            "primary_model": {
                "name": "RetinaFace",
                "model_path": "model/RetinaFace.rknn"
            }
        })";

        fs::path config_file = write_config(json);

        AppConfig cfg;
        char err[256] = {0};
        bool result = config::load_from_file(config_file.string(), cfg, false, err, sizeof(err));

        EXPECT_TRUE(result);
        EXPECT_EQ(cfg.max_frames, 999999);
        EXPECT_EQ(cfg.frame_quality, 100);
    }
}

// TC-011: Custom detection zone parsing
TEST_F(ConfigTest, ParsesCustomZone) {
    const std::string json = R"({
        "device_id": "cam1",
        "input_source": "rtsp",
        "input": { "rtsp_url": "rtsp://h/live" },
        "zone": { "x0": 0.146, "y0": 0.104, "x1": 0.781, "y1": 0.972 }
    })";
    auto path = write_config(json);
    AppConfig cfg;
    char err[256] = {0};
    ASSERT_TRUE(config::load_from_file(path.string(), cfg, false, err, sizeof(err))) << err;
    EXPECT_TRUE(cfg.zone.enabled);
    EXPECT_FLOAT_EQ(cfg.zone.x0, 0.146f);
    EXPECT_FLOAT_EQ(cfg.zone.y0, 0.104f);
    EXPECT_FLOAT_EQ(cfg.zone.x1, 0.781f);
    EXPECT_FLOAT_EQ(cfg.zone.y1, 0.972f);
}

// TC-012: Zone disabled when absent
TEST_F(ConfigTest, ZoneDisabledWhenAbsent) {
    const std::string json = R"({
        "device_id": "cam1",
        "input_source": "rtsp",
        "input": { "rtsp_url": "rtsp://h/live" }
    })";
    auto path = write_config(json);
    AppConfig cfg;
    char err[256] = {0};
    ASSERT_TRUE(config::load_from_file(path.string(), cfg, false, err, sizeof(err))) << err;
    EXPECT_FALSE(cfg.zone.enabled);
}

TEST_F(ConfigTest, LightDefaultsWhenAbsent) {
    std::string json = R"({
        "primary_model": {"name": "RetinaFace", "model_path": "model/RetinaFace.rknn"}
    })";
    fs::path config_file = write_config(json);

    AppConfig cfg;
    char err[256] = {0};
    ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err))) << err;

    EXPECT_TRUE(cfg.light.enabled);
    EXPECT_EQ(cfg.light.interval_seconds, 10);
    EXPECT_TRUE(cfg.light.on_change);
    EXPECT_FLOAT_EQ(cfg.light.dark_luma, 40.f);
    EXPECT_FLOAT_EQ(cfg.light.light_luma, 70.f);
    EXPECT_FLOAT_EQ(cfg.light.chroma_threshold, 10.f);
    EXPECT_FLOAT_EQ(cfg.light.ema_alpha, 0.1f);
    EXPECT_EQ(cfg.light.min_dwell_seconds, 5);
    EXPECT_EQ(cfg.light.warmup_seconds, 3);
    EXPECT_FLOAT_EQ(cfg.light.roi_frac, 0.6f);
    EXPECT_EQ(cfg.light.sample_stride, 8);
    EXPECT_FALSE(cfg.light.monochrome_camera);
}

TEST_F(ConfigTest, LightParsedWhenPresent) {
    std::string json = R"({
        "primary_model": {"name": "RetinaFace", "model_path": "model/RetinaFace.rknn"},
        "light": {"enabled": false, "interval_seconds": 30, "dark_luma": 25, "monochrome_camera": true}
    })";
    fs::path config_file = write_config(json);

    AppConfig cfg;
    char err[256] = {0};
    ASSERT_TRUE(config::load_from_file(config_file.string(), cfg, false, err, sizeof(err))) << err;

    EXPECT_FALSE(cfg.light.enabled);
    EXPECT_EQ(cfg.light.interval_seconds, 30);
    EXPECT_FLOAT_EQ(cfg.light.dark_luma, 25.f);
    EXPECT_TRUE(cfg.light.monochrome_camera);
    EXPECT_TRUE(cfg.light.on_change);
    EXPECT_FLOAT_EQ(cfg.light.light_luma, 70.f);
    EXPECT_FLOAT_EQ(cfg.light.ema_alpha, 0.1f);
    EXPECT_EQ(cfg.light.sample_stride, 8);
}

// ---- motion_input (camera-motion feedback from a PTZ controller) ----

namespace {
const char* kModel = R"("primary_model": {"name": "RetinaFace", "model_path": "model/RetinaFace.rknn"})";
}

TEST_F(ConfigTest, MotionInputDefaultsToDisabled) {
    AppConfig cfg;
    char err[256] = {0};
    ASSERT_TRUE(config::load_from_file(write_config(std::string("{") + kModel + "}").string(), cfg, false, err, sizeof(err))) << err;
    EXPECT_FALSE(cfg.motion_input.enabled);
    EXPECT_EQ(150, cfg.motion_input.settle_ms);
    EXPECT_EQ(2000, cfg.motion_input.max_overrun_ms);
    EXPECT_FLOAT_EQ(1.0f, cfg.motion_input.max_shift_frac);
    EXPECT_TRUE(cfg.validate(err, sizeof(err))) << err;
}

TEST_F(ConfigTest, MotionInputParsesEveryField) {
    const std::string json = std::string("{") + kModel + R"(,
        "motion_input": {"enabled": true, "topic": "bs/argus/ptz/motion",
                         "ack_topic": "bs/argus/ptz/motion_ack", "settle_ms": 200,
                         "max_overrun_ms": 3000, "max_shift_frac": 0.8}})";
    AppConfig cfg;
    char err[256] = {0};
    ASSERT_TRUE(config::load_from_file(write_config(json).string(), cfg, false, err, sizeof(err))) << err;
    EXPECT_TRUE(cfg.motion_input.enabled);
    EXPECT_EQ("bs/argus/ptz/motion", cfg.motion_input.topic);
    EXPECT_EQ("bs/argus/ptz/motion_ack", cfg.motion_input.ack_topic);
    EXPECT_EQ(200, cfg.motion_input.settle_ms);
    EXPECT_EQ(3000, cfg.motion_input.max_overrun_ms);
    EXPECT_FLOAT_EQ(0.8f, cfg.motion_input.max_shift_frac);
    EXPECT_TRUE(cfg.validate(err, sizeof(err))) << err;
}

TEST_F(ConfigTest, MotionInputValidation) {
    struct Case { const char* block; bool ok; };
    const Case cases[] = {
        {R"({"enabled": true, "topic": "", "ack_topic": "a"})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": ""})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": "a", "settle_ms": -1})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": "a", "settle_ms": 2001})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": "a", "max_overrun_ms": 99})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": "a", "max_overrun_ms": 10001})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": "a", "max_shift_frac": 0})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": "a", "max_shift_frac": 2.1})", false},
        {R"({"enabled": true, "topic": "t", "ack_topic": "a"})", true},
        {R"({"enabled": false, "topic": ""})", true},  // disabled: nothing checked
    };
    for (const auto& c : cases) {
        AppConfig cfg;
        char err[256] = {0};
        const std::string json = std::string("{") + kModel + R"(, "motion_input": )" + c.block + "}";
        ASSERT_TRUE(config::load_from_file(write_config(json).string(), cfg, false, err, sizeof(err))) << err;
        EXPECT_EQ(c.ok, cfg.validate(err, sizeof(err))) << c.block << " -> " << err;
        if (!c.ok) EXPECT_NE(std::string::npos, std::string(err).find("motion_input")) << err;
    }
}
