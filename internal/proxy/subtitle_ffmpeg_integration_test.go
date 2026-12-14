package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"emby-transcoder/internal/config"
)

// Exercise PlaybackInfo -> real MP4/MOV_TEXT encoder -> HLS -> protected VTT.
// Run this test binary in the production image too: local FFmpeg may be newer.
func TestMOVTextHLSWithRealFFmpeg(t *testing.T) {
	for _, mode := range []string{"auto", "force"} {
		t.Run(mode, func(t *testing.T) {
			testMOVTextHLSWithRealFFmpeg(t, mode)
		})
	}
}

func testMOVTextHLSWithRealFFmpeg(t *testing.T, mode string) {
	ffmpeg := os.Getenv("EMBY_TEST_FFMPEG")
	if ffmpeg == "" {
		ffmpeg, _ = exec.LookPath("ffmpeg")
	}
	if ffmpeg == "" {
		t.Skip("FFmpeg not installed")
	}
	ffprobe := filepath.Join(filepath.Dir(ffmpeg), "ffprobe")
	if _, err := os.Stat(ffprobe); err != nil {
		t.Skip("ffprobe not installed next to FFmpeg")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tmp := t.TempDir()
	input := filepath.Join(tmp, "input.mp4")
	srt := filepath.Join(tmp, "input.srt")
	if err := os.WriteFile(srt, []byte("1\n00:00:00,800 --> 00:00:04,500\nCROSS_A\n\n2\n00:00:07,500 --> 00:00:10,500\nCROSS_B\n\n3\n00:00:12,200 --> 00:00:13,500\nLAST\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-i", srt, "-t", "14", "-map", "0:v", "-map", "1:a", "-map", "2:s", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-c:s", "mov_text", "-movflags", "+faststart", input}
	if out, err := exec.CommandContext(ctx, ffmpeg, args...).CombinedOutput(); err != nil {
		t.Fatalf("generate MOV_TEXT sample: %v %s", err, out)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/PlaybackInfo") {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"PlaySessionId":"play1","MediaSources":[{"Id":"s1","Container":"mp4","Bitrate":8000000,"RunTimeTicks":140000000,"DefaultSubtitleStreamIndex":2,"SupportsDirectPlay":true,"MediaStreams":[{"Type":"Video","Index":0,"Codec":"h264","Width":320,"Height":180},{"Type":"Audio","Index":1,"Codec":"aac","Channels":1},{"Type":"Subtitle","Index":2,"Codec":"mov_text","IsExternal":false,"Language":"eng","DisplayTitle":"English"}]}]}`)
			return
		}
		// PlaybackInfo deliberately omits DirectStreamUrl. Auto uses the
		// original static input; force exercises the request-query fallback.
		wantPath := "/Videos/movie/stream"
		if mode == "force" {
			wantPath = "/emby/Videos/movie/stream"
		}
		if r.URL.Path != wantPath || r.URL.Query().Get("X-Emby-Token") != "test-token" || (mode == "auto" && r.URL.Query().Get("Static") != "true") {
			http.Error(w, "not original authenticated input", http.StatusForbidden)
			return
		}
		http.ServeFile(w, r, input)
	}))
	defer upstream.Close()
	cfg := config.Default()
	cfg.Upstream.URL = upstream.URL
	cfg.Transcode.FFmpegPath = ffmpeg
	cfg.Transcode.TempDir = filepath.Join(tmp, "transcode")
	if os.Getenv("EMBY_TEST_VAAPI") == "1" {
		cfg.Transcode.HardwareDecode = "vaapi"
		cfg.Transcode.HardwareDevice = "/dev/dri/renderD128"
	}
	cfg.Clients = []config.ClientProfile{{Name: "android", Match: []string{"Emby for Android"}, Transcode: true, Mode: mode}}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())
	fetch := func(raw string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", raw, nil).WithContext(ctx)
		srv.ServeHTTP(w, r)
		return w
	}
	resolve := func(base, child string) string {
		t.Helper()
		a, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		b, err := url.Parse(child)
		if err != nil {
			t.Fatal(err)
		}
		return a.ResolveReference(b).String()
	}
	var oldSubtitle string
	for _, start := range []int64{0, 60000000, 20000000} {
		t.Run(fmt.Sprint(start), func(t *testing.T) {
			body := fmt.Sprintf(`{"MaxStreamingBitrate":1000000,"StartTimeTicks":%d,"SubtitleStreamIndex":2}`, start)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, qualityRequest("POST", "/Items/movie/PlaybackInfo", body).WithContext(ctx))
			var reply struct {
				MediaSources []struct{ TranscodingUrl string }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || len(reply.MediaSources) != 1 {
				t.Fatalf("PlaybackInfo %d %s", w.Code, w.Body)
			}
			masterURL := reply.MediaSources[0].TranscodingUrl
			master := fetch(masterURL)
			if master.Code != 200 {
				t.Fatalf("master %d %s", master.Code, master.Body)
			}
			var videoURI, subURI string
			for _, line := range strings.Split(master.Body.String(), "\n") {
				if !strings.HasPrefix(line, "#") && strings.Contains(line, ".m3u8") {
					videoURI = line
				}
				if strings.HasPrefix(line, "#EXT-X-MEDIA:TYPE=SUBTITLES") {
					_, tail, _ := strings.Cut(line, `URI="`)
					subURI = strings.Split(tail, `"`)[0]
				}
			}
			if videoURI == "" || subURI == "" {
				t.Fatalf("not a subtitle master: %s", master.Body)
			}
			subURL := resolve(masterURL, subURI)
			subs := fetch(subURL)
			if subs.Code != 200 || !strings.Contains(subs.Body.String(), "master1.vtt?") {
				t.Fatalf("subtitle list %d %s", subs.Code, subs.Body)
			}
			video := fetch(resolve(masterURL, videoURI))
			if video.Code != 200 {
				t.Fatalf("video list %d %s", video.Code, video.Body)
			}
			parsed, _ := url.Parse(masterURL)
			id := strings.Split(strings.TrimPrefix(parsed.Path, "/streambridge/transcode/"), "/")[0]
			session, ok := srv.transcodeManager.Get(id)
			if !ok {
				t.Fatal("missing session")
			}
			if os.Getenv("EMBY_TEST_VAAPI") == "1" && session.HardwarePipeline != "vaapi-full" {
				t.Fatalf("expected full VAAPI, got %q", session.HardwarePipeline)
			}
			index := int(start / 20000000)
			// A cue beginning before this segment must survive a seek into its span.
			wantIndex, wantCue := 1, "CROSS_A"
			if start == 60000000 {
				wantIndex, wantCue = 4, "CROSS_B"
			}
			var targetURI string
			for _, line := range strings.Split(subs.Body.String(), "\n") {
				if strings.HasPrefix(line, fmt.Sprintf("master%d.vtt?", wantIndex)) {
					targetURI = line
				}
			}
			cue := fetch(resolve(subURL, targetURI))
			if cue.Code != 200 || !strings.HasPrefix(cue.Body.String(), "WEBVTT") || !strings.Contains(cue.Body.String(), wantCue) {
				t.Fatalf("crossing subtitle at %d: %d %s", wantIndex, cue.Code, cue.Body)
			}
			if start == 60000000 {
				var firstURI string
				for _, line := range strings.Split(subs.Body.String(), "\n") {
					if strings.HasPrefix(line, "master3.vtt?") {
						firstURI = line
					}
				}
				first := fetch(resolve(subURL, firstURI))
				if first.Code != 200 || strings.Contains(first.Body.String(), "CROSS_A") {
					t.Fatalf("pre-seek cues leaked into empty interval: %d %s", first.Code, first.Body)
				}
			}
			// Verify the native encoder boundaries, not only the synthetic playlist.
			native, err := os.ReadFile(filepath.Join(session.Dir, "master.m3u8"))
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(native), "\n") {
				if strings.HasPrefix(line, "#EXTINF:") {
					v, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(line, "#EXTINF:"), ","), 64)
					if math.Abs(v-2) > 0.05 {
						t.Fatalf("native segment %.6f does not match 2s grid: %s", v, native)
					}
				}
			}
			out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0", filepath.Join(session.Dir, fmt.Sprintf("segment_%05d.ts", index))).CombinedOutput()
			if err != nil {
				t.Fatalf("probe: %v %s", err, out)
			}
			pts, _ := strconv.ParseFloat(strings.TrimSuffix(strings.Split(string(out), "\n")[0], ","), 64)
			if math.Abs(pts-float64(start)/10000000) > 0.06 {
				t.Fatalf("first video PTS=%f start=%d", pts, start)
			}
			// Force retains legacy ownerless authorization semantics.
			if mode == "auto" {
				bad, _ := url.Parse(subURL)
				q := bad.Query()
				q.Set("X-Emby-Token", "wrong-token")
				bad.RawQuery = q.Encode()
				if unauthorized := fetch(bad.String()); unauthorized.Code != 403 {
					t.Fatalf("wrong owner subtitle status=%d", unauthorized.Code)
				}
			}
			if start == 60000000 {
				// Emulate a VOD player seeking only by requesting another TS URI;
				// it does not reload the master or replace subtitle rendition URLs.
				var backVideo, nextVideo, backSubtitle string
				for _, line := range strings.Split(video.Body.String(), "\n") {
					if strings.HasPrefix(line, "segment_00001.ts?") {
						backVideo = line
					}
					if strings.HasPrefix(line, "segment_00002.ts?") {
						nextVideo = line
					}
				}
				for _, line := range strings.Split(subs.Body.String(), "\n") {
					if strings.HasPrefix(line, "master1.vtt?") {
						backSubtitle = line
					}
				}
				if backVideo == "" || backSubtitle == "" || nextVideo == "" {
					t.Fatal("missing synthetic seek resources")
				}
				back := fetch(resolve(masterURL, backVideo))
				if back.Code != 200 || back.Body.Len() == 0 {
					t.Fatalf("TS-only backward seek: %d %s", back.Code, back.Body)
				}
				backSub := fetch(resolve(subURL, backSubtitle))
				if backSub.Code != 200 || !strings.Contains(backSub.Body.String(), "CROSS_A") {
					t.Fatalf("TS-only seek lost subtitle rendition: %d %s", backSub.Code, backSub.Body)
				}
				if next := fetch(resolve(masterURL, nextVideo)); next.Code != 200 {
					t.Fatalf("next TS after seek: %d %s", next.Code, next.Body)
				}
			}
			if oldSubtitle != "" {
				if stale := fetch(oldSubtitle); stale.Code != 410 {
					t.Fatalf("stale generation status=%d body=%s", stale.Code, stale.Body)
				}
			}
			oldSubtitle = subURL
		})
	}
}
