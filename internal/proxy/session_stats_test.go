package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/transcode"
)

const localStatsSession = `[{"Id":"upstream-session","DeviceId":"phone","NowPlayingItem":{"Id":"movie","Container":"mkv","Bitrate":80000000,"MediaStreams":[{"Type":"Video","Codec":"hevc","DisplayTitle":"4K HEVC"}]},"PlayState":{"PlayMethod":"Transcode","MediaSourceId":"source1"}}]`

func TestSessionsReportLocalTranscodingOutput(t *testing.T) {
	for _, path := range []string{"/Sessions", "/emby/Sessions", "/emby/Sessions/"} {
		t.Run(path, func(t *testing.T) {
			cfg := config.Default()
			cfg.Upstream.URL = "http://upstream.local"
			cfg.Transcode.FFmpegPath = ""
			cfg.Transcode.TempDir = t.TempDir()
			var accept string
			srv, err := NewWithTransport(cfg, lifecycleRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				accept = r.Header.Get("Accept-Encoding")
				resp := lifecycleResponse(http.StatusOK, localStatsSession)
				resp.Request = r
				resp.Header.Set("Content-Type", "application/json; charset=utf-8")
				resp.Header.Set("Content-Length", strconv.Itoa(len(localStatsSession)))
				resp.Header.Set("ETag", "upstream-etag")
				resp.ContentLength = int64(len(localStatsSession))
				return resp, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { srv.Shutdown(context.Background()) })
			owner := clientOwner(qualityRequest("GET", "/anything", ""))
			_, err = srv.transcodeManager.Ensure("local", transcode.Request{InputURL: "http://upstream/original", ItemID: "movie", MediaSourceID: "source1", PlaySessionID: "play1", Quality: transcode.OutputQuality{VideoBitrate: 3840000, AudioBitrate: 160000}, Media: transcode.MediaInfo{OwnerID: owner, AudioCodec: "dts", VideoCodec: "hevc", Bitrate: 80000000}})
			if err != nil {
				t.Fatal(err)
			}
			req := qualityRequest("GET", path+"?deviceId=phone", "")
			req.Header.Set("Accept-Encoding", "gzip, deflate, br")
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
			}
			var sessions []map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil {
				t.Fatal(err)
			}
			info, ok := sessions[0]["TranscodingInfo"].(map[string]any)
			if !ok {
				t.Fatalf("missing local TranscodingInfo: %s", rec.Body)
			}
			for key, want := range map[string]any{"VideoCodec": "h264", "AudioCodec": "aac", "SubProtocol": "hls", "Container": "ts", "IsVideoDirect": false, "IsAudioDirect": false, "VideoBitrate": float64(3840000), "AudioBitrate": float64(160000), "Bitrate": float64(4000000)} {
				if info[key] != want {
					t.Errorf("%s=%v want=%v", key, info[key], want)
				}
			}
			item := sessions[0]["NowPlayingItem"].(map[string]any)
			if item["Bitrate"] != float64(80000000) || item["Container"] != "mkv" {
				t.Fatalf("source metadata changed: %v", item)
			}
			if accept != "identity" {
				t.Errorf("Accept-Encoding=%q", accept)
			}
			if rec.Header().Get("ETag") != "" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("stale caching headers: %v", rec.Header())
			}
			if rec.Header().Get("Content-Length") != "" {
				t.Fatal("upstream content length retained")
			}
		})
	}
}

func TestForcePlaybackSessionsReportLocalOutput(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://upstream.local"
	cfg.Transcode.FFmpegPath = ""
	cfg.Transcode.TempDir = t.TempDir()
	cfg.Clients = []config.ClientProfile{{Name: "mobile", Match: []string{"Emby for Android"}, Transcode: true, Mode: "force"}}
	sessionBody := strings.ReplaceAll(localStatsSession, `"PlayMethod":"Transcode"`, `"PlayMethod":"DirectPlay"`)
	srv, err := NewWithTransport(cfg, lifecycleRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := sessionBody
		if strings.HasSuffix(r.URL.Path, "/PlaybackInfo") {
			body = `{"PlaySessionId":"play1","MediaSources":[{"Id":"source1","Bitrate":80000000,"SupportsDirectPlay":true,"SupportsDirectStream":true,"DirectStreamUrl":"/Videos/movie/stream?Static=true","MediaStreams":[{"Type":"Video","Codec":"hevc"},{"Type":"Audio","Codec":"dts"}]}]}`
		}
		resp := lifecycleResponse(http.StatusOK, body)
		resp.Request = r
		resp.Header.Set("Content-Type", "application/json")
		return resp, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Shutdown(context.Background()) })

	playback := httptest.NewRecorder()
	srv.ServeHTTP(playback, qualityRequest("POST", "/Items/movie/PlaybackInfo", `{"MaxStreamingBitrate":4000000}`))
	var root struct {
		MediaSources []struct{ TranscodingUrl string }
	}
	if err := json.Unmarshal(playback.Body.Bytes(), &root); err != nil || playback.Code != http.StatusOK || len(root.MediaSources) != 1 {
		t.Fatalf("PlaybackInfo: %d %s", playback.Code, playback.Body)
	}
	local, err := url.Parse(root.MediaSources[0].TranscodingUrl)
	if err != nil || !strings.HasPrefix(local.Path, "/streambridge/transcode/") {
		t.Fatalf("missing local playback URL: %s", playback.Body)
	}
	id := strings.Split(strings.TrimPrefix(local.Path, "/streambridge/transcode/"), "/")[0]
	media, ok := srv.transcodeManager.MediaInfo(id)
	if !ok || media.OwnerID != "" {
		t.Fatalf("force playback must retain its legacy empty authorization owner: %+v", media)
	}
	if _, ok := srv.transcodeManager.Get(id); ok {
		t.Fatal("PlaybackInfo started the encoder before local playback")
	}
	// Dry-run mode has no encoder; provide its output fixture before the HTTP
	// playlist request creates the first generation through the real handler.
	dir := filepath.Join(cfg.Transcode.TempDir, id+"-g1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "master.m3u8"), []byte("#EXTM3U\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A different token still works for force playback: statistics ownership
	// must not silently introduce the auto-mode playback authorization check.
	query := local.Query()
	query.Set("X-Emby-Token", "another-token")
	local.RawQuery = query.Encode()
	playlist := httptest.NewRecorder()
	srv.ServeHTTP(playlist, httptest.NewRequest("GET", local.String(), nil))
	if playlist.Code != http.StatusOK || !strings.Contains(playlist.Body.String(), "#EXTM3U") {
		t.Fatalf("local playback: %d %s", playlist.Code, playlist.Body)
	}
	if session, ok := srv.transcodeManager.Get(id); !ok || session.Media.OwnerID != "" {
		t.Fatal("local force playback missing or authorization owner changed")
	}

	for _, tc := range []struct {
		name, token, device string
		wantStats           bool
	}{
		{name: "matching-owner", token: "test-token", device: "phone", wantStats: true},
		{name: "other-token", token: "another-token", device: "phone"},
		{name: "other-device", token: "test-token", device: "other"},
		{name: "missing-token", device: "phone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessionBody = strings.ReplaceAll(strings.ReplaceAll(localStatsSession, `"PlayMethod":"Transcode"`, `"PlayMethod":"DirectPlay"`), "phone", tc.device)
			req := httptest.NewRequest("GET", "/Sessions", nil)
			req.Header.Set("X-Emby-Token", tc.token)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			var sessions []map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil || rec.Code != http.StatusOK || len(sessions) != 1 {
				t.Fatalf("Sessions: %d %s", rec.Code, rec.Body)
			}
			info, hasStats := sessions[0]["TranscodingInfo"].(map[string]any)
			if hasStats != tc.wantStats {
				t.Fatalf("local TranscodingInfo present=%t want=%t: %s", hasStats, tc.wantStats, rec.Body)
			}
			if !tc.wantStats {
				if rec.Body.String() != sessionBody {
					t.Fatalf("unrelated force session modified: %s", rec.Body)
				}
				return
			}
			if info["VideoCodec"] != "h264" || info["AudioCodec"] != "aac" || info["Bitrate"] != float64(4000000) || info["IsVideoDirect"] != false || info["IsAudioDirect"] != false {
				t.Fatalf("wrong local output statistics: %v", info)
			}
			if state := sessions[0]["PlayState"].(map[string]any); state["PlayMethod"] != "Transcode" {
				t.Fatalf("local force playback still labeled DirectPlay: %v", state)
			}
		})
	}
}

func TestSessionsStatsOmitUnknownAndAbsentStreamRates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		media      transcode.MediaInfo
		quality    transcode.OutputQuality
		want       map[string]any
		absentKeys []string
	}{
		{
			name:       "unknown-video-bitrate",
			media:      transcode.MediaInfo{AudioCodec: "dts", Bitrate: 80000000},
			want:       map[string]any{"AudioCodec": "aac", "AudioBitrate": float64(160000)},
			absentKeys: []string{"VideoBitrate", "Bitrate"},
		},
		{
			name:       "video-only",
			media:      transcode.MediaInfo{VideoCodec: "hevc", Bitrate: 80000000},
			quality:    transcode.OutputQuality{VideoBitrate: 3840000, AudioBitrate: 160000},
			want:       map[string]any{"VideoBitrate": float64(3840000), "Bitrate": float64(3840000)},
			absentKeys: []string{"AudioCodec", "AudioBitrate", "AudioChannels"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newQualityTestServer(t, lifecycleRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp := lifecycleResponse(http.StatusOK, localStatsSession)
				resp.Request = r
				resp.Header.Set("Content-Type", "application/json")
				return resp, nil
			}))
			tc.media.OwnerID = clientOwner(qualityRequest("GET", "/Sessions", ""))
			_, err := srv.transcodeManager.Ensure("local", transcode.Request{InputURL: "http://upstream/original", ItemID: "movie", MediaSourceID: "source1", Quality: tc.quality, Media: tc.media})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, qualityRequest("GET", "/Sessions", ""))
			var sessions []struct{ TranscodingInfo map[string]any }
			if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil || rec.Code != http.StatusOK || len(sessions) != 1 || sessions[0].TranscodingInfo == nil {
				t.Fatalf("Sessions: %d %s", rec.Code, rec.Body)
			}
			info := sessions[0].TranscodingInfo
			for key, want := range tc.want {
				if info[key] != want {
					t.Errorf("%s=%v want=%v", key, info[key], want)
				}
			}
			for _, key := range tc.absentKeys {
				if value, ok := info[key]; ok {
					t.Errorf("%s must be omitted, got %v", key, value)
				}
			}
		})
	}
}

func TestSessionsStatsLeaveUnrelatedResponsesUntouched(t *testing.T) {
	for _, tc := range []struct {
		name, body, token, path string
		stopped                 bool
	}{
		{name: "other-device", body: strings.ReplaceAll(localStatsSession, "phone", "other"), token: "test-token", path: "/Sessions"},
		{name: "other-token", body: localStatsSession, token: "another-token", path: "/Sessions"},
		{name: "other-item", body: strings.ReplaceAll(localStatsSession, `"Id":"movie"`, `"Id":"different"`), token: "test-token", path: "/Sessions"},
		{name: "other-source", body: strings.ReplaceAll(localStatsSession, "source1", "different"), token: "test-token", path: "/Sessions"},
		{name: "old-play-session", body: strings.ReplaceAll(localStatsSession, `"PlayMethod":"Transcode"`, `"PlayMethod":"Transcode","PlaySessionId":"old"`), token: "test-token", path: "/Sessions"},
		{name: "no-token", body: localStatsSession, path: "/Sessions"},
		{name: "stopped", body: localStatsSession, token: "test-token", path: "/Sessions", stopped: true},
		{name: "non-sessions", body: localStatsSession, token: "test-token", path: "/Other"},
		{name: "invalid-json", body: `{broken`, token: "test-token", path: "/Sessions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Upstream.URL = "http://upstream.local"
			cfg.Transcode.FFmpegPath = ""
			cfg.Transcode.TempDir = t.TempDir()
			srv, err := NewWithTransport(cfg, lifecycleRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp := lifecycleResponse(200, tc.body)
				resp.Request = r
				resp.Header.Set("Content-Type", "application/json")
				return resp, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Shutdown(context.Background())
			owner := clientOwner(qualityRequest("GET", "/anything", ""))
			_, err = srv.transcodeManager.Ensure("local", transcode.Request{InputURL: "http://upstream/original", ItemID: "movie", MediaSourceID: "source1", PlaySessionID: "play1", Media: transcode.MediaInfo{OwnerID: owner, AudioCodec: "dts"}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.stopped {
				srv.transcodeManager.StopPlayback(transcode.PlaybackEvent{OwnerID: owner, ItemID: "movie", PlaySessionID: "play1"})
			}
			req := httptest.NewRequest("GET", tc.path, nil)
			req.Header.Set("X-Emby-Token", tc.token)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			data, _ := io.ReadAll(rec.Result().Body)
			if string(data) != tc.body {
				t.Fatalf("unrelated response modified: %s", data)
			}
		})
	}
}
