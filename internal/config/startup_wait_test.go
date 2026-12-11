package config_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"emby-transcoder/internal/config"
)

func TestStartupWaitDefaultsForOlderConfigs(t *testing.T) {
	for _, input := range []string{"", `{}`, `{"transcode":{"max_sessions":4}}`} {
		t.Run(input, func(t *testing.T) {
			cfg := config.Default()
			if input != "" {
				var err error
				cfg, err = config.Parse([]byte(input))
				if err != nil {
					t.Fatal(err)
				}
			}
			data, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var saved struct {
				Transcode struct {
					StartupWaitSeconds int `json:"startup_wait_seconds"`
				} `json:"transcode"`
			}
			if err := json.Unmarshal(data, &saved); err != nil {
				t.Fatal(err)
			}
			if saved.Transcode.StartupWaitSeconds != 90 {
				t.Fatalf("startup wait seconds = %d, want 90", saved.Transcode.StartupWaitSeconds)
			}
		})
	}
}

func TestStartupWaitLoadSavePreservesDefaultAndCustomValues(t *testing.T) {
	for _, seconds := range []int{0, 1, 120, 300} {
		t.Run(fmt.Sprint(seconds), func(t *testing.T) {
			input := `{"transcode":{"max_sessions":4}}`
			want := 90
			if seconds != 0 {
				input = fmt.Sprintf(`{"transcode":{"startup_wait_seconds":%d}}`, seconds)
				want = seconds
			}
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Transcode.StartupWaitSeconds != want {
				t.Fatalf("loaded startup wait = %d, want %d", cfg.Transcode.StartupWaitSeconds, want)
			}
			if err := config.Save(path, cfg); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), fmt.Sprintf(`"startup_wait_seconds": %d`, want)) {
				t.Fatalf("saved startup wait missing: %s", data)
			}
			parsed, err := config.Parse(data)
			if err != nil || parsed.Transcode.StartupWaitSeconds != want {
				t.Fatalf("saved startup wait = %d, err = %v, want %d", parsed.Transcode.StartupWaitSeconds, err, want)
			}
		})
	}
}

func TestStartupWaitRejectsOutOfRangeValues(t *testing.T) {
	for _, seconds := range []int{-1, 0, 301, 2147483647} {
		t.Run(fmt.Sprint(seconds), func(t *testing.T) {
			input := fmt.Sprintf(`{"transcode":{"startup_wait_seconds":%d}}`, seconds)
			if _, err := config.Parse([]byte(input)); err == nil || !strings.Contains(err.Error(), "startup_wait_seconds") {
				t.Errorf("Parse(%s) error = %v, want startup_wait_seconds validation error", input, err)
			}
			cfg := config.Default()
			cfg.Transcode.StartupWaitSeconds = seconds
			if err := config.Save(filepath.Join(t.TempDir(), "config.json"), cfg); err == nil || !strings.Contains(err.Error(), "startup_wait_seconds") {
				t.Errorf("Save startup wait %d error = %v, want validation error", seconds, err)
			}
		})
	}
}

func TestStartupWaitRejectsNonIntegerValues(t *testing.T) {
	for _, value := range []string{`1.5`, `"90"`, `true`} {
		if _, err := config.Parse([]byte(`{"transcode":{"startup_wait_seconds":` + value + `}}`)); err == nil {
			t.Errorf("accepted non-integer startup wait %s", value)
		}
	}
}
