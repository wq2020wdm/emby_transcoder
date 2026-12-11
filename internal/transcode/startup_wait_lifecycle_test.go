package transcode

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

func TestHandlerCanceledStartupWaitAllowsIdleReap(t *testing.T) {
	for _, kind := range []string{"first_segment", "playlist", "segment"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := NewManager(Options{TempDir: t.TempDir(), IdleTimeout: time.Second})
				defer m.Close()
				name := "master.m3u8"
				if kind == "first_segment" {
					m.RememberMedia("slow", MediaInfo{RunTimeTicks: 100_000_000})
				} else if kind == "segment" {
					name = "segment_00000.ts"
				}
				h := Handler{
					Manager: m, StartupWait: 300 * time.Second,
					InputURLForID: func(string, *http.Request) string { return "http://upstream/slow" },
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				rec := httptest.NewRecorder()
				done := make(chan struct{})
				go func() {
					defer close(done)
					h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/slow/"+name, nil).WithContext(ctx))
				}()
				synctest.Wait()
				time.Sleep(2 * time.Second)
				m.ReapIdle()
				m.mu.Lock()
				_, active := m.sessions["slow"]
				m.mu.Unlock()
				if !active {
					t.Error("active startup wait was reaped before cancellation")
				}
				canceledAt := time.Now()
				cancel()
				<-done
				if elapsed := time.Since(canceledAt); elapsed != 0 {
					t.Errorf("cancellation took %s, want immediate return", elapsed)
				}
				if rec.Code != http.StatusGatewayTimeout {
					t.Errorf("status = %d, want 504 for canceled missing file", rec.Code)
				}
				time.Sleep(2 * time.Second)
				m.ReapIdle()
				m.mu.Lock()
				_, alive := m.sessions["slow"]
				m.mu.Unlock()
				if alive {
					t.Error("canceled request kept the session alive past idle timeout")
				}
			})
		})
	}
}

func TestHandlerPendingWaitStopsWhenSessionRemovedOrReplaced(t *testing.T) {
	for _, kind := range []string{"first_segment", "playlist", "segment"} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replace=%t", kind, replace), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					m := NewManager(Options{TempDir: t.TempDir(), IdleTimeout: time.Second})
					defer m.Close()
					name := "master.m3u8"
					if kind == "first_segment" {
						m.RememberMedia("slow", MediaInfo{RunTimeTicks: 100_000_000})
					} else if kind == "segment" {
						name = "segment_00000.ts"
					}
					h := Handler{
						Manager: m, StartupWait: 300 * time.Second,
						InputURLForID: func(string, *http.Request) string { return "http://upstream/slow" },
					}
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					rec := httptest.NewRecorder()
					done := make(chan struct{})
					go func() {
						defer close(done)
						h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/slow/"+name, nil).WithContext(ctx))
					}()
					synctest.Wait()
					m.mu.Lock()
					old := m.sessions["slow"]
					m.mu.Unlock()
					if old == nil {
						cancel()
						<-done
						t.Fatal("request did not start its session")
					}
					time.Sleep(time.Second)
					if err := m.Stop("slow"); err != nil {
						t.Error(err)
					}
					var replacement *Session
					var createdAt time.Time
					if replace {
						var err error
						replacement, err = m.Ensure("slow", Request{InputURL: "http://upstream/new"})
						if err != nil {
							cancel()
							<-done
							t.Fatal(err)
						}
						createdAt = replacement.LastAccess
						if replacement == old || replacement.GenerationID == old.GenerationID {
							t.Error("replacement did not create a new generation")
						}
					}
					// Allow two polling intervals to detect removal without canceling the request.
					time.Sleep(400 * time.Millisecond)
					synctest.Wait()
					select {
					case <-done:
						if rec.Code != http.StatusGatewayTimeout {
							t.Errorf("obsolete request status = %d, want 504", rec.Code)
						}
					default:
						t.Error("obsolete startup wait still running 400ms after session removal/replacement")
					}
					if replace {
						m.mu.Lock()
						access, mediaAccess := replacement.LastAccess, replacement.LastMediaAccess
						m.mu.Unlock()
						if access != createdAt || mediaAccess != createdAt {
							t.Errorf("obsolete request refreshed replacement generation: last_access=%s, created=%s", access, createdAt)
						}
						time.Sleep(2 * time.Second)
						m.ReapIdle()
						m.mu.Lock()
						_, alive := m.sessions["slow"]
						m.mu.Unlock()
						if alive {
							t.Error("obsolete request kept replacement generation alive past idle timeout")
						}
					}
					cancel()
					<-done
				})
			})
		}
	}
}
