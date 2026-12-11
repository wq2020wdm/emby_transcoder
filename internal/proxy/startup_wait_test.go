package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/transcode"
)

func TestServerStartupWaitKeepsPendingSessionAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg, err := config.Parse([]byte(`{"transcode":{"startup_wait_seconds":120}}`))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Transcode.FFmpegPath = ""
		cfg.Transcode.TempDir = t.TempDir()
		srv, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer srv.transcodeManager.Close()
		defer srv.cancelReaper()
		srv.transcodeManager.RememberMedia("slow", transcode.MediaInfo{RunTimeTicks: 100_000_000, InputURL: "http://upstream/slow"})
		session, err := srv.transcodeManager.Ensure("slow", transcode.Request{InputURL: "http://upstream/slow"})
		if err != nil {
			t.Fatal(err)
		}
		produced := make(chan struct{})
		go func() {
			defer close(produced)
			time.Sleep(100 * time.Second)
			if _, ok := srv.transcodeManager.Get("slow"); !ok {
				t.Error("pending HTTP startup request was reaped before its 120s budget")
				return
			}
			if err := os.WriteFile(filepath.Join(session.Dir, "segment_00000.ts"), []byte("ts"), 0o644); err != nil {
				t.Errorf("write segment: %v", err)
			}
		}()
		rec := httptest.NewRecorder()
		started := time.Now()
		srv.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/slow/master.m3u8", nil))
		elapsed := time.Since(started)
		<-produced
		if rec.Code != http.StatusOK || elapsed < 100*time.Second || elapsed > 101*time.Second {
			t.Fatalf("status = %d after %s, want 200 when first segment is ready at 100s; body = %s", rec.Code, elapsed, rec.Body.String())
		}
		// Active waits must not disable normal idle cleanup once the request ends.
		time.Sleep(91 * time.Second)
		if _, ok := srv.transcodeManager.Get("slow"); ok {
			t.Fatal("completed request kept the idle session alive")
		}
	})
}

func TestServerUsesConfiguredStartupWait(t *testing.T) {
	for _, seconds := range []int{90, 1, 120} {
		for _, kind := range []string{"first_segment", "playlist", "segment"} {
			t.Run(fmt.Sprintf("%ds/%s", seconds, kind), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					cfg, err := config.Parse([]byte(fmt.Sprintf(`{"transcode":{"startup_wait_seconds":%d}}`, seconds)))
					if err != nil {
						t.Fatal(err)
					}
					cfg.Transcode.FFmpegPath = ""
					cfg.Transcode.TempDir = t.TempDir()
					srv, err := New(cfg)
					if err != nil {
						t.Fatal(err)
					}
					defer srv.transcodeManager.Close()
					defer srv.cancelReaper()
					name := "master.m3u8"
					if kind == "first_segment" {
						srv.transcodeManager.RememberMedia("slow", transcode.MediaInfo{RunTimeTicks: 100_000_000})
					} else if kind == "segment" {
						name = "segment_00000.ts"
					}
					rec := httptest.NewRecorder()
					started := time.Now()
					srv.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/slow/"+name, nil))
					if elapsed := time.Since(started); elapsed != time.Duration(seconds)*time.Second {
						t.Errorf("elapsed = %s, want configured %ds", elapsed, seconds)
					}
					if rec.Code != http.StatusGatewayTimeout {
						t.Errorf("status = %d, want 504", rec.Code)
					}
				})
			})
		}
	}
}
