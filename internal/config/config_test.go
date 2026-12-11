package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"emby-transcoder/internal/config"
)

func TestClientQualityModeValidationAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"clients":[{"name":"mobile","match":["Emby for Android"],"transcode":true,"mode":"AUTO","expose_local_transcoding":true}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Clients[0].Mode != "auto" {
		t.Fatal("mode not normalized")
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"mode":"auto"`) || !strings.Contains(string(data), `"expose_local_transcoding":true`) {
		t.Fatalf("client options lost: %s", data)
	}
	if err := os.WriteFile(path, []byte(`{"clients":[{"mode":"typo"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestDefaultConfigIsUsable(t *testing.T) {
	cfg := config.Default()

	if cfg.Server.Listen != ":8097" {
		t.Fatalf("listen = %q", cfg.Server.Listen)
	}
	if cfg.Upstream.URL != "http://127.0.0.1:8096" {
		t.Fatalf("upstream url = %q", cfg.Upstream.URL)
	}
	if !cfg.Transcode.Enabled {
		t.Fatal("transcoding should be enabled by default")
	}
	if cfg.Transcode.FFmpegPath == "" {
		t.Fatal("ffmpeg path should default")
	}
	if cfg.Transcode.HardwareDevice != "/dev/dri/renderD128" {
		t.Fatalf("hardware device = %q", cfg.Transcode.HardwareDevice)
	}
	if cfg.Transcode.MaxSessions != 2 {
		t.Fatalf("max sessions = %d", cfg.Transcode.MaxSessions)
	}
	if cfg.Transcode.BufferPauseSeconds != 300 {
		t.Fatalf("buffer pause seconds = %d", cfg.Transcode.BufferPauseSeconds)
	}
	if cfg.Transcode.BufferResumeSeconds != 120 {
		t.Fatalf("buffer resume seconds = %d", cfg.Transcode.BufferResumeSeconds)
	}
	if cfg.Transcode.SegmentSeconds != 2 {
		t.Fatalf("segment seconds = %d", cfg.Transcode.SegmentSeconds)
	}
	if cfg.Transcode.SegmentRetentionSeconds != 300 {
		t.Fatalf("segment retention seconds = %d", cfg.Transcode.SegmentRetentionSeconds)
	}
	if cfg.Server.Debug {
		t.Fatal("server debug should default false")
	}
}

func TestLoadMergesJSONOverDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	err := os.WriteFile(path, []byte(`{
		"server": {"listen": ":9000", "dashboard_password": "status-secret", "debug": true},
		"upstream": {"url": "http://emby.local:8096/"},
		"transcode": {"max_sessions": 4, "buffer_pause_seconds": 600, "buffer_resume_seconds": 90, "segment_seconds": 2, "segment_retention_seconds": 180},
		"clients": [{"name": "yamby", "match": ["Yamby"], "transcode": true}]
	}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Server.Listen != ":9000" {
		t.Fatalf("listen = %q", cfg.Server.Listen)
	}
	if cfg.Path != path {
		t.Fatalf("config path = %q", cfg.Path)
	}
	if cfg.Upstream.URL != "http://emby.local:8096" {
		t.Fatalf("upstream url = %q", cfg.Upstream.URL)
	}
	if cfg.Transcode.FFmpegPath == "" {
		t.Fatal("ffmpeg path should be preserved from defaults")
	}
	if cfg.Transcode.MaxSessions != 4 {
		t.Fatalf("max sessions = %d", cfg.Transcode.MaxSessions)
	}
	if cfg.Transcode.BufferPauseSeconds != 600 || cfg.Transcode.BufferResumeSeconds != 90 {
		t.Fatalf("buffer thresholds = %d/%d", cfg.Transcode.BufferPauseSeconds, cfg.Transcode.BufferResumeSeconds)
	}
	if cfg.Transcode.SegmentSeconds != 2 {
		t.Fatalf("segment seconds = %d", cfg.Transcode.SegmentSeconds)
	}
	if cfg.Transcode.SegmentRetentionSeconds != 180 {
		t.Fatalf("segment retention seconds = %d", cfg.Transcode.SegmentRetentionSeconds)
	}
	if !cfg.Server.Debug {
		t.Fatal("server debug should be loaded from config")
	}
	if cfg.Server.DashboardPassword != "status-secret" {
		t.Fatalf("dashboard password = %q", cfg.Server.DashboardPassword)
	}
	if len(cfg.Clients) != 1 || cfg.Clients[0].Name != "yamby" {
		t.Fatalf("clients = %+v", cfg.Clients)
	}
}

func TestSaveAndParseConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := config.Default()
	cfg.Upstream.URL = "https://emby.example/"
	cfg.Server.DashboardPassword = "secret"

	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := config.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Upstream.URL != "https://emby.example" {
		t.Fatalf("upstreams = %+v", parsed.Upstream)
	}
	if parsed.Server.DashboardPassword != "secret" {
		t.Fatalf("dashboard password = %q", parsed.Server.DashboardPassword)
	}
	if !strings.Contains(string(data), `"url": "https://emby.example"`) {
		t.Fatalf("saved config is missing the single upstream URL: %s", data)
	}
	if !strings.Contains(string(data), `"hardware_acceleration": false`) ||
		strings.Contains(string(data), `"hardware_decode"`) {
		t.Fatalf("disabled hardware decode was not saved as a boolean: %s", data)
	}
}

func TestParseRejectsUnsupportedUpstreamConfiguration(t *testing.T) {
	for _, input := range []string{
		`{"upstream":{"url":""}}`,
		`{"upstream":{"url":"ftp://emby.example"}}`,
		`{"upstream":{"url":"https://emby.example?token=example"}}`,
		`{"upstream":{"urls":["https://emby.example"]}}`,
		`{"transcode":{"download_workers":2}}`,
		`{"transcode":{"download_mode":"parallel"}}`,
		`{"transcode":{"download_chunk_mb":8}}`,
		`{"transcode":{"download_buffer_mb":64}}`,
	} {
		if _, err := config.Parse([]byte(input)); err == nil {
			t.Fatalf("unsupported configuration accepted: %s", input)
		}
	}
}

func TestLoadSupportsVAAPIHardwareDecode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	err := os.WriteFile(path, []byte(`{
		"upstream": {"url": "http://emby.local:8096"},
		"transcode": {"hardware_decode": "vaapi"}
	}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Transcode.HardwareDecode != "vaapi" {
		t.Fatalf("hardware decode = %q", cfg.Transcode.HardwareDecode)
	}
	if cfg.Transcode.HardwareDevice != "/dev/dri/renderD128" {
		t.Fatalf("hardware device = %q", cfg.Transcode.HardwareDevice)
	}
}

func TestLoadSupportsBooleanFalseHardwareDecode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	err := os.WriteFile(path, []byte(`{
		"upstream": {"url": "http://upstream.local"},
		"transcode": {"hardware_decode": false}
	}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Transcode.HardwareDecode != "false" {
		t.Fatalf("hardware decode = %q", cfg.Transcode.HardwareDecode)
	}
	if cfg.Transcode.HardwareDevice != "/dev/dri/renderD128" {
		t.Fatalf("hardware device = %q", cfg.Transcode.HardwareDevice)
	}
}

func TestSaveWritesVAAPIHardwareDecodeAsBooleanTrue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := config.Default()
	cfg.Transcode.HardwareDecode = "vaapi"
	if err := config.Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"hardware_acceleration": true`) ||
		strings.Contains(string(data), `"hardware_decode"`) {
		t.Fatalf("VAAPI hardware decode was not saved as boolean true: %s", data)
	}
}

func TestLoadSupportsBooleanTrueHardwareDecode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	err := os.WriteFile(path, []byte(`{
		"upstream": {"url": "http://upstream.local"},
		"transcode": {"hardware_acceleration": true}
	}`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Transcode.HardwareDecode != "vaapi" {
		t.Fatalf("hardware decode = %q", cfg.Transcode.HardwareDecode)
	}
	if cfg.Transcode.HardwareDevice != "/dev/dri/renderD128" {
		t.Fatalf("hardware device = %q", cfg.Transcode.HardwareDevice)
	}
}
