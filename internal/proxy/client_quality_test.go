package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/transcode"
)

func newQualityTestServer(t *testing.T, transport http.RoundTripper) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Upstream.URL = "http://upstream.local/emby"
	cfg.Transcode.FFmpegPath = ""
	cfg.Transcode.TempDir = t.TempDir()
	cfg.Clients = []config.ClientProfile{{Name: "mobile", Match: []string{"Emby for Android"}, Transcode: true, Mode: "auto", ExposeLocalTranscoding: true}}
	s, err := NewWithTransport(cfg, transport)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

func qualityRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Emby-Authorization", `Emby Client="Emby for Android", DeviceId="phone", Token="test-token"`)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func TestMobileQualityUsesPOSTBodyAndOriginalInput(t *testing.T) {
	s := newQualityTestServer(t, prewarmRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"MaxStreamingBitrate":4000000`) {
			t.Fatalf("client options were not forwarded: %s", body)
		}
		if embyTokenFromHeaders(r.Header) != "test-token" {
			t.Fatal("upstream credentials missing")
		}
		return jsonResponse(`{"PlaySessionId":"play1","MediaSources":[{"Id":"source1","Bitrate":20000000,"SupportsDirectPlay":true,"SupportsDirectStream":true,"DirectStreamUrl":"/emby/Videos/movie/stream.m3u8?VideoBitrate=3840000"}]}`), nil
	}))
	r := qualityRequest("POST", "/Items/movie/PlaybackInfo", `{"MaxStreamingBitrate":4000000,"StartTimeTicks":900000000,"AudioStreamIndex":2}`)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var root struct {
		MediaSources []struct {
			SupportsDirectPlay bool
			TranscodingUrl     string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &root); err != nil {
		t.Fatal(err)
	}
	if root.MediaSources[0].SupportsDirectPlay {
		t.Fatal("lowered quality still direct plays")
	}
	u, _ := url.Parse(root.MediaSources[0].TranscodingUrl)
	for key, value := range map[string]string{"MaxStreamingBitrate": "4000000", "StartTimeTicks": "900000000", "AudioStreamIndex": "2", "PlaySessionId": "play1"} {
		if u.Query().Get(key) != value {
			t.Fatalf("%s lost from local URL: %s", key, u)
		}
	}
	id := strings.Split(strings.TrimPrefix(u.Path, "/streambridge/transcode/"), "/")[0]
	info, ok := s.transcodeManager.MediaInfo(id)
	if !ok {
		t.Fatal("local source not registered")
	}
	input, _ := url.Parse(info.InputURL)
	if input.Path != "/emby/Videos/movie/stream" || input.Query().Get("Static") != "true" || input.Query().Get("VideoBitrate") != "" || input.Query().Get("StartTimeTicks") != "" {
		t.Fatalf("input would trigger upstream conversion or double seek: %s", input)
	}
	if _, ok := s.transcodeManager.Get(id); ok {
		t.Fatal("PlaybackInfo must not start FFmpeg")
	}
}

func TestPlaybackInfoErrorsAreNeverRewritten(t *testing.T) {
	for _, status := range []int{401, 403, 404, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			body := `{"MediaSources":[{"Id":"s1","SupportsDirectPlay":false,"SupportsDirectStream":false}]}`
			s := newQualityTestServer(t, prewarmRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp := jsonResponse(body)
				resp.StatusCode = status
				return resp, nil
			}))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, qualityRequest("GET", "/Items/movie/PlaybackInfo?MaxStreamingBitrate=4000000", ""))
			if w.Code != status || w.Body.String() != body {
				t.Fatalf("upstream error changed: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestLocalCapabilityHintsWithRealUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("capability request should disable compressed JSON")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"User":{"Id":"user1","Policy":{"EnableMediaPlayback":true,"EnableVideoPlaybackTranscoding":false,"IsAdministrator":false}},"AccessToken":"unchanged"}`)
	}))
	t.Cleanup(upstream.Close)
	cfg := config.Default()
	cfg.Upstream.URL = upstream.URL
	cfg.Transcode.FFmpegPath = ""
	cfg.Transcode.TempDir = t.TempDir()
	cfg.Clients = []config.ClientProfile{{Name: "mobile", Match: []string{"Emby for Android"}, Transcode: true, Mode: "auto", ExposeLocalTranscoding: true}}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	w := httptest.NewRecorder()
	r := qualityRequest("POST", "/Users/AuthenticateByName", `{"Username":"user1","Pw":"example"}`)
	r.Header.Set("Accept-Encoding", "gzip")
	s.ServeHTTP(w, r)
	var root struct {
		User        struct{ Policy map[string]bool }
		AccessToken string
	}
	json.Unmarshal(w.Body.Bytes(), &root)
	if !root.User.Policy["EnableVideoPlaybackTranscoding"] || root.User.Policy["IsAdministrator"] || root.AccessToken != "unchanged" {
		t.Fatalf("capability response=%s", w.Body)
	}
}

func TestDirectStartStopsOnlyThisClientsAutoSession(t *testing.T) {
	s := newQualityTestServer(t, prewarmRoundTripFunc(func(r *http.Request) (*http.Response, error) { return jsonResponse(`{}`), nil }))
	r := qualityRequest("POST", "/Sessions/Playing", `{"ItemId":"movie","PlaySessionId":"direct","PlayMethod":"DirectPlay"}`)
	_, err := s.transcodeManager.Ensure("local", transcode.Request{InputURL: "http://upstream/original", Media: transcode.MediaInfo{OwnerID: clientOwner(r), ItemID: "movie"}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if _, ok := s.transcodeManager.Get("local"); ok {
		t.Fatal("switching to original retained local transcode")
	}
}

func TestLocalPlaybackRejectsAnotherClientsToken(t *testing.T) {
	s := newQualityTestServer(t, prewarmRoundTripFunc(func(r *http.Request) (*http.Response, error) { return jsonResponse(`{}`), nil }))
	r := qualityRequest("GET", "/streambridge/transcode/local/master.m3u8", "")
	s.transcodeManager.RememberMedia("local", transcode.MediaInfo{OwnerID: clientOwner(r), ItemID: "movie"})
	r.Header.Set("X-Emby-Authorization", `Emby Client="Emby for Android", DeviceId="phone", Token="someone-else"`)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status=%d", w.Code)
	}
	if _, ok := s.transcodeManager.Get("local"); ok {
		t.Fatal("unauthorized request started encoder")
	}
}
