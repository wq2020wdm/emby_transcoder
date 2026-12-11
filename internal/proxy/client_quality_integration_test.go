package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"emby-transcoder/internal/config"
)

// A real encoder check complements protocol tests without needing a NAS or a
// private Emby account. CI installs FFmpeg; local runs may provide EMBY_TEST_FFMPEG.
func TestMobileQualityWithRealFFmpeg(t *testing.T) {
	ffmpeg := os.Getenv("EMBY_TEST_FFMPEG")
	if ffmpeg == "" {
		ffmpeg, _ = exec.LookPath("ffmpeg")
	}
	if ffmpeg == "" {
		t.Skip("FFmpeg is not installed")
	}
	ffprobe := filepath.Join(filepath.Dir(ffmpeg), "ffprobe")
	if _, err := os.Stat(ffprobe); err != nil {
		t.Skip("ffprobe is not installed next to FFmpeg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	tmp := t.TempDir()
	input := filepath.Join(tmp, "original.mp4")
	command := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=960x540:rate=25", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "8", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", input)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate sample: %v %s", err, out)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/PlaybackInfo") {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"PlaySessionId":"play1","MediaSources":[{"Id":"s1","Container":"mp4","Bitrate":8000000,"RunTimeTicks":80000000,"SupportsDirectPlay":true,"SupportsDirectStream":true,"MediaStreams":[{"Type":"Video","Codec":"h264","Width":960,"Height":540},{"Type":"Audio","Index":1,"Codec":"aac","Channels":1}]}]}`)
			return
		}
		if r.URL.Path == "/Sessions" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, strings.ReplaceAll(localStatsSession, "source1", "s1"))
			return
		}
		if r.URL.Path == "/Sessions/Playing" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != "/Videos/movie/stream" || r.URL.Query().Get("Static") != "true" || r.URL.Query().Get("X-Emby-Token") != "test-token" || r.URL.Query().Has("MaxStreamingBitrate") || r.URL.Query().Has("StartTimeTicks") {
			t.Errorf("not an authenticated original-stream request: %s", r.URL)
			http.Error(w, "invalid input request", http.StatusForbidden)
			return
		}
		http.ServeFile(w, r, input)
	}))
	defer upstream.Close()
	cfg := config.Default()
	cfg.Upstream.URL = upstream.URL
	cfg.Transcode.FFmpegPath = ffmpeg
	cfg.Transcode.TempDir = filepath.Join(tmp, "transcode")
	cfg.Clients = []config.ClientProfile{{Name: "mobile", Match: []string{"Emby for Android"}, Transcode: true, Mode: "auto"}}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown(context.Background())
	playback := func(bitrate int) (string, string) {
		options, _ := json.Marshal(map[string]any{"MaxStreamingBitrate": bitrate, "MaxWidth": 640, "MaxHeight": 360, "StartTimeTicks": 20000000})
		w := httptest.NewRecorder()
		s.ServeHTTP(w, qualityRequest("POST", "/Items/movie/PlaybackInfo", string(options)))
		var root struct {
			MediaSources []struct{ TranscodingUrl string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &root); err != nil {
			t.Fatal(err)
		}
		local := root.MediaSources[0].TranscodingUrl
		u, _ := url.Parse(local)
		id := strings.Split(strings.TrimPrefix(u.Path, "/streambridge/transcode/"), "/")[0]
		return local, id
	}
	local, id := playback(1_000_000)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", local, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "#EXTM3U") {
		t.Fatalf("playlist: %d %s", w.Code, w.Body)
	}
	first, ok := s.transcodeManager.Get(id)
	if !ok {
		t.Fatal("missing encoder session")
	}
	if first.Quality.VideoBitrate != 840000 || first.StartTimeTicks != 20000000 {
		t.Fatalf("encoding settings: %+v", first)
	}
	probe := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "json", filepath.Join(first.Dir, "segment_00001.ts"))
	output, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("probe HLS: %v %s", err, output)
	}
	var result struct {
		Streams []struct {
			CodecName     string `json:"codec_name"`
			Width, Height int
		}
	}
	json.Unmarshal(output, &result)
	if len(result.Streams) == 0 || result.Streams[0].CodecName != "h264" || result.Streams[0].Width != 640 || result.Streams[0].Height != 360 {
		t.Fatalf("HLS output: %s", output)
	}
	assertOutputStats := func(wantVideo, wantAudio float64) {
		t.Helper()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, qualityRequest("GET", "/Sessions?deviceId=phone", ""))
		var sessions []struct {
			TranscodingInfo map[string]any
		}
		if err := json.Unmarshal(w.Body.Bytes(), &sessions); err != nil || len(sessions) != 1 {
			t.Fatalf("session stats: %d %s", w.Code, w.Body)
		}
		info := sessions[0].TranscodingInfo
		if info["VideoCodec"] != "h264" || info["AudioCodec"] != "aac" || info["VideoBitrate"] != wantVideo || info["AudioBitrate"] != wantAudio || info["Bitrate"] != wantVideo+wantAudio {
			t.Fatalf("output stats do not match encoder settings: %v", info)
		}
	}
	assertOutputStats(840000, 160000)
	local, _ = playback(500_000)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, qualityRequest("GET", local, ""))
	if w.Code != http.StatusOK {
		t.Fatalf("second quality: %d %s", w.Code, w.Body)
	}
	second, ok := s.transcodeManager.Get(id)
	if !ok || second.GenerationID == first.GenerationID || second.Quality.VideoBitrate != 400000 {
		t.Fatal("quality change failed to restart encoder")
	}
	assertOutputStats(400000, 100000)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, qualityRequest("POST", "/Sessions/Playing", `{"ItemId":"movie","PlayMethod":"DirectPlay"}`))
	if _, ok := s.transcodeManager.Get(id); ok {
		t.Fatal("direct playback retained encoder")
	}
}
