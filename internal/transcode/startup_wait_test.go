package transcode_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"emby-transcoder/internal/transcode"
)

func TestHandlerStartupWaitHonorsExplicitOverrideAndCancellation(t *testing.T) {
	for _, kind := range []string{"first_segment", "playlist", "segment"} {
		for _, canceled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/canceled=%t", kind, canceled), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					m := transcode.NewManager(transcode.Options{TempDir: t.TempDir()})
					defer m.Close()
					h := transcode.Handler{
						Manager:       m,
						StartupWait:   50 * time.Millisecond,
						InputURLForID: func(string, *http.Request) string { return "http://upstream/slow" },
					}
					name := "master.m3u8"
					if kind == "first_segment" {
						m.RememberMedia("slow", transcode.MediaInfo{RunTimeTicks: 100_000_000})
					} else if kind == "segment" {
						name = "segment_00000.ts"
					}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					wantElapsed := 50 * time.Millisecond
					if canceled {
						h.StartupWait = 300 * time.Second
						wantElapsed = time.Second
						go func() { time.Sleep(time.Second); cancel() }()
					}
					rec := httptest.NewRecorder()
					started := time.Now()
					h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/slow/"+name, nil).WithContext(ctx))
					if elapsed := time.Since(started); elapsed != wantElapsed {
						t.Errorf("elapsed = %s, want %s", elapsed, wantElapsed)
					}
					if rec.Code != http.StatusGatewayTimeout {
						t.Errorf("status = %d, want 504 for unavailable file", rec.Code)
					}
				})
			})
		}
	}
}

func TestHandlerDefaultWaitAcceptsDelayedFirstSegment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		produced := make(chan struct{})
		m := transcode.NewManager(transcode.Options{
			TempDir: t.TempDir(),
			Runner: runnerFunc(func(ctx context.Context, session *transcode.Session, request transcode.Request) (transcode.Process, error) {
				go func() {
					defer close(produced)
					time.Sleep(21 * time.Second)
					if err := os.WriteFile(filepath.Join(session.Dir, "segment_00000.ts"), []byte("ts"), 0o644); err != nil {
						t.Errorf("write segment: %v", err)
					}
				}()
				return noopProcess{}, nil
			}),
		})
		defer m.Close()
		m.RememberMedia("slow", transcode.MediaInfo{RunTimeTicks: 100_000_000})
		h := transcode.Handler{
			Manager:       m,
			InputURLForID: func(string, *http.Request) string { return "http://upstream/slow" },
		}
		rec := httptest.NewRecorder()
		started := time.Now()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/slow/master.m3u8", nil))
		elapsed := time.Since(started)
		<-produced
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d after %s, body = %s; want 200 for first segment ready at 21s", rec.Code, elapsed, rec.Body.String())
		}
		if elapsed < 21*time.Second || elapsed > 22*time.Second {
			t.Fatalf("elapsed = %s, want 21s file readiness (not the full startup budget)", elapsed)
		}
		if !strings.Contains(rec.Body.String(), "segment_00000.ts") {
			t.Fatalf("ready segment missing from playlist: %s", rec.Body.String())
		}
	})
}
