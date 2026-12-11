package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	Server    Server          `json:"server"`
	Upstream  Upstream        `json:"upstream"`
	Transcode Transcode       `json:"transcode"`
	Clients   []ClientProfile `json:"clients"`
	Path      string          `json:"-"`
}

type Server struct {
	Listen            string `json:"listen"`
	PublicURL         string `json:"public_url"`
	DashboardPassword string `json:"dashboard_password"`
	Debug             bool   `json:"debug"`
}

type Upstream struct {
	URL string `json:"url"`
}

// Reject unsupported upstream fields instead of silently using the default
// server when an obsolete configuration is loaded.
func (u *Upstream) UnmarshalJSON(data []byte) error {
	type upstreamAlias Upstream
	next := upstreamAlias(*u)
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&next); err != nil {
		return err
	}
	*u = Upstream(next)
	return nil
}

type Transcode struct {
	Enabled                 bool          `json:"enabled"`
	FFmpegPath              string        `json:"ffmpeg_path"`
	TempDir                 string        `json:"temp_dir"`
	HardwareDecode          string        `json:"hardware_decode"`
	HardwareDevice          string        `json:"hardware_device"`
	MaxSessions             int           `json:"max_sessions"`
	BufferPauseSeconds      int           `json:"buffer_pause_seconds"`
	BufferResumeSeconds     int           `json:"buffer_resume_seconds"`
	SegmentSeconds          int           `json:"segment_seconds"`
	SegmentRetentionSeconds int           `json:"segment_retention_seconds"`
	IdleTimeoutSeconds      int           `json:"idle_timeout_seconds"`
	StartupWaitSeconds      int           `json:"startup_wait_seconds"`
	BufferPause             time.Duration `json:"-"`
	BufferResume            time.Duration `json:"-"`
	SegmentDuration         time.Duration `json:"-"`
	SegmentRetention        time.Duration `json:"-"`
	IdleTimeout             time.Duration `json:"-"`
}

func (t Transcode) MarshalJSON() ([]byte, error) {
	hardwareDecode := any(t.HardwareDecode)
	switch strings.ToLower(strings.TrimSpace(t.HardwareDecode)) {
	case "", "false", "none", "off":
		hardwareDecode = false
	case "vaapi":
		hardwareDecode = true
	}
	return json.Marshal(struct {
		Enabled                 bool   `json:"enabled"`
		FFmpegPath              string `json:"ffmpeg_path"`
		TempDir                 string `json:"temp_dir"`
		HardwareAcceleration    any    `json:"hardware_acceleration"`
		HardwareDevice          string `json:"hardware_device"`
		MaxSessions             int    `json:"max_sessions"`
		BufferPauseSeconds      int    `json:"buffer_pause_seconds"`
		BufferResumeSeconds     int    `json:"buffer_resume_seconds"`
		SegmentSeconds          int    `json:"segment_seconds"`
		SegmentRetentionSeconds int    `json:"segment_retention_seconds"`
		IdleTimeoutSeconds      int    `json:"idle_timeout_seconds"`
		StartupWaitSeconds      int    `json:"startup_wait_seconds"`
	}{
		Enabled:                 t.Enabled,
		FFmpegPath:              t.FFmpegPath,
		TempDir:                 t.TempDir,
		HardwareAcceleration:    hardwareDecode,
		HardwareDevice:          t.HardwareDevice,
		MaxSessions:             t.MaxSessions,
		BufferPauseSeconds:      t.BufferPauseSeconds,
		BufferResumeSeconds:     t.BufferResumeSeconds,
		SegmentSeconds:          t.SegmentSeconds,
		SegmentRetentionSeconds: t.SegmentRetentionSeconds,
		IdleTimeoutSeconds:      t.IdleTimeoutSeconds,
		StartupWaitSeconds:      t.StartupWaitSeconds,
	})
}

func (t *Transcode) UnmarshalJSON(data []byte) error {
	type transcodeAlias Transcode
	aux := struct {
		HardwareAcceleration json.RawMessage `json:"hardware_acceleration"`
		HardwareDecode       json.RawMessage `json:"hardware_decode"`
		*transcodeAlias
	}{
		transcodeAlias: (*transcodeAlias)(t),
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&aux); err != nil {
		return err
	}
	raw := aux.HardwareAcceleration
	if len(raw) == 0 || string(raw) == "null" {
		raw = aux.HardwareDecode
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if len(aux.HardwareAcceleration) > 0 {
			return errors.New(`transcode.hardware_acceleration must be a boolean`)
		}
		t.HardwareDecode = text
		return nil
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err == nil {
		if enabled {
			t.HardwareDecode = "vaapi"
		} else {
			t.HardwareDecode = "false"
		}
		return nil
	}
	return errors.New(`transcode.hardware_acceleration must be a boolean`)
}

type ClientProfile struct {
	Name      string   `json:"name"`
	Match     []string `json:"match"`
	Transcode bool     `json:"transcode"`
	// Empty preserves the original force-transcode behavior.
	Mode string `json:"mode,omitempty"`
	// Advertise the proxy's own transcoding capability to this client only.
	ExposeLocalTranscoding bool `json:"expose_local_transcoding,omitempty"`
}

func Default() Config {
	cfg := Config{
		Server: Server{
			Listen: ":8097",
		},
		Upstream: Upstream{
			URL: "http://127.0.0.1:8096",
		},
		Transcode: Transcode{
			Enabled:                 true,
			FFmpegPath:              "/usr/bin/ffmpeg",
			TempDir:                 "/var/lib/emby-transcoder/transcode",
			HardwareDevice:          "/dev/dri/renderD128",
			MaxSessions:             2,
			BufferPauseSeconds:      300,
			BufferResumeSeconds:     120,
			SegmentSeconds:          2,
			SegmentRetentionSeconds: 300,
			IdleTimeoutSeconds:      60,
			StartupWaitSeconds:      90,
		},
		Clients: []ClientProfile{
			{Name: "emby_android_tv", Match: []string{"Emby for Android TV", "Android TV"}, Transcode: true},
			{Name: "emby_android_mobile", Match: []string{"Emby for Android", "Emby Android"}, Transcode: true, Mode: "auto", ExposeLocalTranscoding: true},
			{Name: "yamby_tv", Match: []string{"Yamby"}, Transcode: true},
			{Name: "senplayer_macos", Match: []string{"SenPlayer"}, Transcode: false},
		},
	}
	normalize(&cfg)
	return cfg
}

func Load(path string) (Config, error) {
	cfg := Default()
	if strings.TrimSpace(path) == "" {
		return cfg, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, err
	}
	cfg.Path = path
	if err := validateAndNormalize(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func Parse(data []byte) (Config, error) {
	cfg := Default()
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, err
	}
	if err := validateAndNormalize(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func Save(path string, cfg Config) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("config path is not available")
	}
	if err := validateAndNormalize(&cfg); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	mode := os.FileMode(0o600)
	if stat, statErr := os.Stat(path); statErr == nil {
		mode = stat.Mode().Perm()
	}
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".config-*.json")
	if err == nil {
		tempPath := temp.Name()
		defer os.Remove(tempPath)
		if chmodErr := temp.Chmod(mode); chmodErr == nil {
			if _, writeErr := temp.Write(data); writeErr == nil {
				if syncErr := temp.Sync(); syncErr == nil {
					if closeErr := temp.Close(); closeErr == nil {
						if renameErr := os.Rename(tempPath, path); renameErr == nil {
							return nil
						}
					}
				}
			}
		}
		_ = temp.Close()
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	return nil
}

func validateAndNormalize(cfg *Config) error {
	if cfg.Transcode.StartupWaitSeconds < 1 || cfg.Transcode.StartupWaitSeconds > 300 {
		return errors.New("transcode.startup_wait_seconds must be between 1 and 300")
	}
	for i := range cfg.Clients {
		profile := &cfg.Clients[i]
		profile.Mode = strings.ToLower(strings.TrimSpace(profile.Mode))
		if profile.Mode != "" && profile.Mode != "force" && profile.Mode != "auto" {
			return fmt.Errorf("clients[%d].mode must be auto or force", i)
		}
	}

	normalize(cfg)
	endpoint, err := url.Parse(cfg.Upstream.URL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return errors.New("upstream.url must be an absolute http(s) URL without a query or fragment")
	}
	return nil
}

func normalize(cfg *Config) {
	cfg.Server.PublicURL = strings.TrimRight(cfg.Server.PublicURL, "/")
	cfg.Upstream.URL = strings.TrimRight(strings.TrimSpace(cfg.Upstream.URL), "/")
	if cfg.Server.Listen == "" {
		cfg.Server.Listen = ":8097"
	}
	if cfg.Transcode.FFmpegPath == "" {
		cfg.Transcode.FFmpegPath = "/usr/bin/ffmpeg"
	}
	if cfg.Transcode.TempDir == "" {
		cfg.Transcode.TempDir = "/var/lib/emby-transcoder/transcode"
	}
	cfg.Transcode.HardwareDecode = strings.ToLower(strings.TrimSpace(cfg.Transcode.HardwareDecode))
	cfg.Transcode.HardwareDevice = strings.TrimSpace(cfg.Transcode.HardwareDevice)
	if cfg.Transcode.HardwareDevice == "" {
		cfg.Transcode.HardwareDevice = "/dev/dri/renderD128"
	}
	if cfg.Transcode.MaxSessions <= 0 {
		cfg.Transcode.MaxSessions = 2
	}
	if cfg.Transcode.BufferPauseSeconds <= 0 {
		cfg.Transcode.BufferPauseSeconds = 300
	}
	if cfg.Transcode.BufferResumeSeconds <= 0 {
		cfg.Transcode.BufferResumeSeconds = 120
	}
	if cfg.Transcode.SegmentSeconds <= 0 {
		cfg.Transcode.SegmentSeconds = 2
	}
	if cfg.Transcode.SegmentRetentionSeconds <= 0 {
		cfg.Transcode.SegmentRetentionSeconds = 300
	}
	if cfg.Transcode.IdleTimeoutSeconds <= 0 {
		cfg.Transcode.IdleTimeoutSeconds = 60
	}
	cfg.Transcode.BufferPause = time.Duration(cfg.Transcode.BufferPauseSeconds) * time.Second
	cfg.Transcode.BufferResume = time.Duration(cfg.Transcode.BufferResumeSeconds) * time.Second
	cfg.Transcode.SegmentDuration = time.Duration(cfg.Transcode.SegmentSeconds) * time.Second
	cfg.Transcode.SegmentRetention = time.Duration(cfg.Transcode.SegmentRetentionSeconds) * time.Second
	cfg.Transcode.IdleTimeout = time.Duration(cfg.Transcode.IdleTimeoutSeconds) * time.Second
}
