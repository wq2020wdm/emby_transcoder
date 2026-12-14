package transcode

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestMOVTextMappingUsesOriginalOrdinalSingleInput(t *testing.T) {
	info := MediaInfo{SubtitleStreams: []SubtitleStreamInfo{
		{Index: 2, Ordinal: 0, Codec: "mov_text"},
		{Index: 3, Ordinal: 1, Codec: "srt", IsExternal: true},
		{Index: 4, Ordinal: 1, Codec: "hdmv_pgs_subtitle"},
		{Index: 5, Ordinal: 2, Codec: "tx3g"},
	}}
	for _, tc := range []struct {
		index  int
		mapped string
	}{{2, "0:s:0"}, {5, "0:s:2"}, {3, ""}, {4, ""}, {-1, ""}, {99, ""}} {
		t.Run(string(rune(tc.index+100)), func(t *testing.T) {
			r := httptest.NewRequest("GET", "/?SubtitleStreamIndex="+strings.TrimSpace(fmtInt(tc.index)), nil)
			req := requestFromHTTP("one", "http://upstream/input?token=data", r)
			if !req.HasSubtitleStreamIndex || req.SubtitleStreamIndex != tc.index {
				t.Fatalf("subtitle parse = %+v", req)
			}
			args := buildFFmpegArgs(&Session{Dir: t.TempDir(), Media: info}, req)
			inputs := 0
			mapped := ""
			for i, a := range args {
				if a == "-i" {
					inputs++
				}
				if a == "-map" && strings.HasPrefix(args[i+1], "0:s:") {
					mapped = args[i+1]
				}
			}
			if inputs != 1 || mapped != tc.mapped {
				t.Fatalf("inputs=%d map=%q args=%v", inputs, mapped, args)
			}
			if strings.Contains(strings.Join(args, " "), "-c:s webvtt") != (tc.mapped != "") {
				t.Fatalf("subtitle codec args=%v", args)
			}
		})
	}
}

func TestSubtitleSelectionRestartsAndDefaultHonorsOff(t *testing.T) {
	info := MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}, {Index: 4, Ordinal: 1, Codec: "tx3g"}}, DefaultSubtitleStreamIndex: 2, HasDefaultSubtitleStream: true}
	m := NewManager(Options{TempDir: t.TempDir()})
	defer m.Close()
	m.RememberMedia("one", info)
	req := Request{InputURL: "http://upstream/input"}
	first, err := m.Ensure("one", req)
	if err != nil {
		t.Fatal(err)
	}
	if !first.HasSubtitleStreamIndex || first.SubtitleStreamIndex != 2 {
		t.Fatalf("default selection=%+v", first)
	}
	if same, err := m.Ensure("one", req); err != nil || same != first {
		t.Fatalf("default reuse=%p err=%v", same, err)
	}
	req.HasSubtitleStreamIndex = true
	req.SubtitleStreamIndex = 4
	second, err := m.Ensure("one", req)
	if err != nil || second == first || second.SubtitleStreamIndex != 4 {
		t.Fatalf("selection restart=%+v err=%v", second, err)
	}
	req.SubtitleStreamIndex = -1
	off, err := m.Ensure("one", req)
	if err != nil || off == second || off.SubtitleStreamIndex != -1 {
		t.Fatalf("off restart=%+v err=%v", off, err)
	}
	if same, err := m.Ensure("one", req); err != nil || same != off {
		t.Fatalf("off reuse=%p err=%v", same, err)
	}
	if (MediaInfo{SubtitleStreams: info.SubtitleStreams}).IsZero() {
		t.Fatal("subtitle-only media incorrectly zero")
	}
}

func TestMOVTextMasterAndAlignedChildrenPreserveQuery(t *testing.T) {
	for _, runtime := range []int64{12 * timeSecondTicks, 0} {
		t.Run(fmt.Sprint(runtime), func(t *testing.T) {
			m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleFixtureRunner{}})
			defer m.Close()
			info := MediaInfo{RunTimeTicks: runtime, SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text", Title: "中文\"\n#EXT-X-BAD:1", Language: "zh\r\n"}}}
			m.RememberMedia("one", info)
			h := Handler{Manager: m, InputURLForID: func(string, *http.Request) string { return "http://upstream/input" }}
			query := url.Values{"api_key": {"a\"b&x"}, "DeviceId": {"device"}, "SubtitleStreamIndex": {"2"}, "AudioStreamIndex": {"1"}, "PlaySessionId": {"play"}, "StartTimeTicks": {"60000000"}, "VideoBitrate": {"1000000"}}
			get := func(name string, q url.Values) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/"+name+"?"+q.Encode(), nil))
				return rec
			}
			master := get("master.m3u8", query)
			if master.Code != 200 || !strings.Contains(master.Body.String(), "#EXT-X-MEDIA:TYPE=SUBTITLES") || !strings.Contains(master.Body.String(), `SUBTITLES="subs"`) {
				t.Fatalf("master %d %s", master.Code, master.Body)
			}
			if strings.Contains(master.Body.String(), "\n#EXT-X-BAD") || strings.Contains(master.Body.String(), "\r") {
				t.Fatalf("metadata injection: %s", master.Body)
			}
			var videoURI, subURI string
			for _, line := range strings.Split(master.Body.String(), "\n") {
				if strings.HasPrefix(line, "video.m3u8?") {
					videoURI = line
				}
				if strings.HasPrefix(line, "#EXT-X-MEDIA:") {
					_, v, _ := strings.Cut(line, `URI="`)
					subURI = strings.Split(v, `"`)[0]
				}
			}
			for _, uri := range []string{videoURI, subURI} {
				u, err := url.Parse(uri)
				if err != nil || u.Path == "" {
					t.Fatalf("bad child %q: %v", uri, err)
				}
				for key, values := range query {
					if u.Query().Get(key) != values[0] {
						t.Errorf("child lost %s: %s", key, uri)
					}
				}
				if u.Query().Get("sbGeneration") == "" {
					t.Fatalf("child not generation bound: %s", uri)
				}
				child := get(u.Path, u.Query())
				if child.Code != 200 {
					t.Fatalf("child %s %d %s", uri, child.Code, child.Body)
				}
				if runtime > 0 && (strings.Count(child.Body.String(), "#EXTINF:") != 6 || !strings.Contains(child.Body.String(), "#EXT-X-ENDLIST")) {
					t.Fatalf("not full aligned VOD: %s", child.Body)
				}
				if u.Path == "subtitles.m3u8" {
					if !strings.Contains(child.Body.String(), "master3.vtt?") {
						t.Fatalf("missing VTT: %s", child.Body)
					}
					if strings.Contains(child.Body.String(), "segment_") {
						t.Fatalf("wrong subtitle files: %s", child.Body)
					}
				}
			}
		})
	}
}

type subtitleFixtureRunner struct{}

func (subtitleFixtureRunner) Start(_ context.Context, s *Session, _ Request) (Process, error) {
	files := map[string]string{"master.m3u8": "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\nsegment_00003.ts\n#EXT-X-ENDLIST\n", "master_vtt.m3u8": "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\nmaster3.vtt\n#EXT-X-ENDLIST\n", fmt.Sprintf("segment_%05d.ts", s.SegmentStartIndex): "ts", fmt.Sprintf("master%d.vtt", s.SegmentStartIndex): "WEBVTT\n\n"}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(s.Dir, name), []byte(data), 0600); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func TestSubtitleWaitRequiresPublishedCompleteVTTAndCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(Options{TempDir: t.TempDir(), IdleTimeout: time.Second})
		defer m.Close()
		info := MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}}
		m.RememberMedia("one", info)
		s, err := m.Ensure("one", Request{InputURL: "http://upstream/input", PlaySessionID: "play", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.Dir, "master0.vtt"), []byte("WEBVTT\n\n"), 0600); err != nil {
			t.Fatal(err)
		}
		h := Handler{Manager: m, StartupWait: 300 * time.Second, InputURLForID: func(string, *http.Request) string { t.Error("VTT must never resolve source"); return "" }}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		query := subtitleChildQuery(s, url.Values{})
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/master0.vtt?"+query, nil).WithContext(ctx))
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("unpublished VTT was served before muxer finalized it")
		default:
		}
		time.Sleep(2 * time.Second)
		m.ReapIdle()
		if !m.isCurrentSession(s) {
			t.Error("pending subtitle wait reaped")
		}
		if !s.LastMediaAccess.Equal(s.uploadSampleTime) || s.HighestSegmentSeen != 0 || s.PositionTicks != 0 {
			t.Error("subtitle prefetch changed video progress")
		}
		cancel()
		<-done
		if rec.Code != http.StatusGatewayTimeout {
			t.Fatalf("cancel status=%d", rec.Code)
		}
		time.Sleep(2 * time.Second)
		m.ReapIdle()
		if m.isCurrentSession(s) {
			t.Fatal("canceled wait kept session alive")
		}
	})
}

func TestSubtitleCleanupRetainsVTTInLockstepWithVideo(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"segment_00000.ts", "master0.vtt", "segment_00001.ts", "master1.vtt", "master_vtt.m3u8", "ffmpeg.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cleanupOldSegments(segmentCleanupTask{dir: dir, beforeSegment: 1})
	for _, name := range []string{"segment_00000.ts", "master0.vtt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("old companion remains: %s", name)
		}
	}
	for _, name := range []string{"segment_00001.ts", "master1.vtt", "master_vtt.m3u8", "ffmpeg.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("retained %s: %v", name, err)
		}
	}
}

func TestMOVTextHLSUsesSameFixedSegmentGrid(t *testing.T) {
	for _, options := range []FFmpegOptions{{}, {HardwareDecode: "vaapi", HardwarePipeline: "vaapi-full", HardwareDevice: "/dev/dri/renderD128"}} {
		s := &Session{Dir: t.TempDir(), Media: MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}}}
		args := buildFFmpegArgs(s, Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true}, options)
		values := map[string]string{}
		for i := 0; i+1 < len(args); i++ {
			values[args[i]] = args[i+1]
		}
		if values["-hls_init_time"] != "2" || values["-hls_time"] != "2" || values["-force_key_frames"] != "expr:gte(t,n_forced*2)" || values["-g"] != "250" || values["-keyint_min"] != "250" {
			t.Fatalf("subtitle grid not fixed: %v", args)
		}
		if strings.Contains(strings.Join(args, " "), "subtitles=") {
			t.Fatal("must not burn subtitles")
		}
	}
}

func TestTranscodeHandlerRejectsNonMediaFiles(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir()})
	defer m.Close()
	s, err := m.Ensure("one", Request{InputURL: "input"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "ffmpeg.log"), []byte("secret upstream token"), 0600); err != nil {
		t.Fatal(err)
	}
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { t.Error("invalid resource resolved upstream"); return "input" }}
	for _, name := range []string{"ffmpeg.log", "master_vtt.m3u8", "segment_0.ts.tmp", "nested/master.m3u8", "../ffmpeg.log"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/"+name, nil))
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestSubtitleChildrenRejectStaleGenerationAndSelection(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleFixtureRunner{}})
	defer m.Close()
	m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}, {Index: 4, Ordinal: 1, Codec: "tx3g"}}})
	req := Request{InputURL: "input", PlaySessionID: "play", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true}
	first, err := m.Ensure("one", req)
	if err != nil {
		t.Fatal(err)
	}
	oldQuery := subtitleChildQuery(first, url.Values{})
	req.SubtitleStreamIndex = 4
	current, err := m.Ensure("one", req)
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { t.Error("rejected child resolved upstream"); return "input" }}
	cases := []url.Values{}
	stale, _ := url.ParseQuery(oldQuery)
	cases = append(cases, stale)
	for key, value := range map[string]string{"PlaySessionId": "other", "SubtitleStreamIndex": "-1", subtitleGenerationQuery: "invalid"} {
		q, _ := url.ParseQuery(subtitleChildQuery(current, url.Values{}))
		q.Set(key, value)
		cases = append(cases, q)
	}
	emptyGeneration, _ := url.ParseQuery(subtitleChildQuery(current, url.Values{}))
	emptyGeneration.Set(subtitleGenerationQuery, "")
	cases = append(cases, emptyGeneration)
	for _, q := range cases {
		for _, name := range []string{"video.m3u8", "subtitles.m3u8", "master0.vtt", "segment_00000.ts"} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/"+name+"?"+q.Encode(), nil))
			if rec.Code != http.StatusGone {
				t.Errorf("%s %s: %d %s", name, q.Encode(), rec.Code, rec.Body)
			}
			if !m.isCurrentSession(current) || current.SubtitleStreamIndex != 4 {
				t.Fatal("stale child changed selection/generation")
			}
		}
	}
}

func TestSubtitleSegmentsRepeatSpanningCuesWithoutShiftingAbsoluteTime(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir()})
	defer m.Close()
	m.RememberMedia("one", MediaInfo{RunTimeTicks: 12 * timeSecondTicks, SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
	s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"master_vtt.m3u8": "#EXTM3U\n#EXTINF:2,\nmaster0.vtt\n#EXTINF:2,\nmaster1.vtt\n#EXTINF:2,\nmaster2.vtt\n#EXTINF:2,\nmaster3.vtt\n#EXTINF:2,\nmaster4.vtt\n#EXTINF:2,\nmaster5.vtt\n",
		"master0.vtt":     "WEBVTT\n\n00:00:00.822 --> 00:00:02.522\ncross\n\n00:00:01.000 --> 00:00:09.000\nlong\n\n",
		"master1.vtt":     "WEBVTT\n\n", "master2.vtt": "WEBVTT\n\n00:00:04.000 --> 00:00:05.500\nshort\n\n",
		"master3.vtt": "WEBVTT\n\n00:00:00.800 --> 00:00:02.500\nstale\n\n00:00:04.000 --> 00:00:05.500\nstale2\n\n",
		"master4.vtt": "WEBVTT\n\n00:00:08.000 --> 00:00:10.500\nlater\n\n", "master5.vtt": "WEBVTT\n\n",
		// A file on disk alone is not published and must never supply cue data.
		"master6.vtt": "WEBVTT\n\n00:00:00.000 --> 00:01:00.000\nunpublished\n\n",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(s.Dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	h := Handler{Manager: m, StartupWait: time.Millisecond}
	for _, tc := range []struct {
		index           int
		present, absent []string
	}{
		{1, []string{"cross", "long", "00:00:00.822 --> 00:00:02.522"}, []string{"short", "unpublished"}},
		{3, []string{"long"}, []string{"stale", "short", "unpublished"}},
		{4, []string{"long", "later", "00:00:08.000 --> 00:00:10.500"}, []string{"cross", "short"}},
		{5, []string{"later"}, []string{"long", "cross"}},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/streambridge/transcode/one/master%d.vtt?%s", tc.index, subtitleChildQuery(s, url.Values{})), nil))
		if rec.Code != 200 {
			t.Fatalf("segment%d: %d %s", tc.index, rec.Code, rec.Body)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "X-TIMESTAMP-MAP=LOCAL:00:00:00.000,MPEGTS:0") {
			t.Errorf("missing absolute timestamp map: %s", body)
		}
		for _, text := range tc.present {
			if !strings.Contains(body, text) {
				t.Errorf("segment%d lacks %q: %s", tc.index, text, body)
			}
		}
		for _, text := range tc.absent {
			if strings.Contains(body, text) {
				t.Errorf("segment%d contains %q: %s", tc.index, text, body)
			}
		}
	}
}

func TestSubtitleCleanupKeepsLongCueSourceUntilCueExpires(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"segment_00000.ts": "ts",
		"master0.vtt":      "WEBVTT\n\n00:00:00.500 --> 00:00:09.000\nlong\n\n",
		"master1.vtt":      "WEBVTT\n\n",
		"master3.vtt":      "WEBVTT\n\n",
		"master_vtt.m3u8":  "#EXTM3U\n#EXTINF:2,\nmaster0.vtt\n#EXTINF:2,\nmaster1.vtt\n#EXTINF:2,\nmaster3.vtt\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cleanupOldSegments(segmentCleanupTask{dir: dir, beforeSegment: 2})
	if _, err := os.Stat(filepath.Join(dir, "segment_00000.ts")); !os.IsNotExist(err) {
		t.Fatal("old video retained")
	}
	if _, err := os.Stat(filepath.Join(dir, "master0.vtt")); err != nil {
		t.Fatalf("long cue source deleted too early: %v", err)
	}
	s := &Session{Dir: dir, Media: MediaInfo{RunTimeTicks: 12 * timeSecondTicks}}
	data, err := normalizedVTT(s, "master3.vtt")
	if err != nil || !strings.Contains(string(data), "long") {
		t.Fatalf("carryover after cleanup: %s %v", data, err)
	}
	cleanupOldSegments(segmentCleanupTask{dir: dir, beforeSegment: 5})
	if _, err := os.Stat(filepath.Join(dir, "master0.vtt")); !os.IsNotExist(err) {
		t.Fatal("expired long cue leaked")
	}
}

func TestSubtitleWaitKeepsPausedGenerationAliveWithoutPlaybackProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(Options{TempDir: t.TempDir(), IdleTimeout: time.Second})
		defer m.Close()
		m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
		s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
		if err != nil {
			t.Fatal(err)
		}
		m.RecordProgress(PlaybackEvent{ItemID: "one", IsPaused: true})
		initialMediaAccess := s.LastMediaAccess
		h := Handler{Manager: m, StartupWait: 300 * time.Second}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		rec := httptest.NewRecorder()
		go func() {
			defer close(done)
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/master0.vtt?"+subtitleChildQuery(s, url.Values{}), nil).WithContext(ctx))
		}()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		m.ReapIdle()
		if !m.isCurrentSession(s) {
			t.Error("paused generation reaped during subtitle wait")
		}
		if !s.LastMediaAccess.Equal(initialMediaAccess) || s.PositionTicks != 0 {
			t.Error("subtitle wait masqueraded as playback")
		}
		cancel()
		<-done
		time.Sleep(2 * time.Second)
		m.ReapIdle()
		if m.isCurrentSession(s) {
			t.Fatal("canceled subtitle wait pinned paused session")
		}
	})
}

func TestVideoSegmentCannotReuseDifferentSubtitleSelection(t *testing.T) {
	for _, raw := range []string{"-1", "invalid", "4"} {
		t.Run(raw, func(t *testing.T) {
			m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleFixtureRunner{}})
			defer m.Close()
			m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}, {Index: 4, Ordinal: 1, Codec: "tx3g"}}})
			old, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
			if err != nil {
				t.Fatal(err)
			}
			h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { return "input" }}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/segment_00000.ts?SubtitleStreamIndex="+raw, nil))
			if rec.Code != 200 {
				t.Fatalf("segment: %d %s", rec.Code, rec.Body)
			}
			current, _ := m.Get("one")
			if current == old || current.SubtitleStreamIndex == 2 {
				t.Fatal("segment reused incompatible subtitle selection")
			}
		})
	}
}

type completedSubtitleProcess struct{}

func (completedSubtitleProcess) Stop() error { return nil }
func (completedSubtitleProcess) Done() bool  { return true }

type completedSubtitleRunner struct{}

func (completedSubtitleRunner) Start(ctx context.Context, s *Session, r Request) (Process, error) {
	if _, err := (subtitleFixtureRunner{}).Start(ctx, s, r); err != nil {
		return nil, err
	}
	return completedSubtitleProcess{}, nil
}

func TestCompletedSubtitleGenerationServesCachedVideoWithoutRestart(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir(), Runner: completedSubtitleRunner{}})
	defer m.Close()
	m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
	s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { t.Error("cached bound video resolved upstream"); return "input" }}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/segment_00000.ts?"+subtitleChildQuery(s, url.Values{}), nil))
	if rec.Code != 200 || !m.isCurrentSession(s) {
		t.Fatalf("completed generation restarted: %d %s", rec.Code, rec.Body)
	}
	m.ReapIdle()
	if !m.isCurrentSession(s) {
		t.Fatal("active completed subtitle artifacts reaped")
	}
}

func TestSubtitleWaitStopsOnReplacementWithoutTouchingNewGeneration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(Options{TempDir: t.TempDir()})
		defer m.Close()
		m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}, {Index: 4, Ordinal: 1, Codec: "tx3g"}}})
		req := Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true}
		first, err := m.Ensure("one", req)
		if err != nil {
			t.Fatal(err)
		}
		h := Handler{Manager: m, StartupWait: 300 * time.Second}
		done := make(chan struct{})
		rec := httptest.NewRecorder()
		go func() {
			defer close(done)
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/master0.vtt?"+subtitleChildQuery(first, url.Values{}), nil))
		}()
		synctest.Wait()
		req.SubtitleStreamIndex = 4
		next, err := m.Ensure("one", req)
		if err != nil {
			t.Fatal(err)
		}
		initial := next.LastAccess
		<-done
		if rec.Code != http.StatusGone {
			t.Errorf("obsolete wait status=%d", rec.Code)
		}
		if !next.LastAccess.Equal(initial) || next.pendingSubtitleWaits != 0 {
			t.Fatal("obsolete wait touched replacement")
		}
	})
}

func TestUnknownRuntimeSubtitleUsesNativeBoundariesAndEmptyGaps(t *testing.T) {
	s := &Session{Dir: t.TempDir(), StartTimeTicks: 6 * timeSecondTicks, SegmentStartIndex: 3}
	files := map[string]string{
		"master_vtt.m3u8": "#EXTM3U\n#EXTINF:2.5,\nmaster3.vtt\n#EXTINF:1.5,\nmaster4.vtt\n#EXTINF:2,\nmaster5.vtt\n",
		"master3.vtt":     "WEBVTT\n\n00:00:08.400 --> 00:00:08.600\nboundary\n\n",
		"master4.vtt":     "WEBVTT\n\n", "master5.vtt": "WEBVTT\n\n",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(s.Dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"master3.vtt", "master4.vtt", "master5.vtt"} {
		data, err := normalizedVTT(s, name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "boundary") != (name != "master5.vtt") {
			t.Errorf("native interval %s: %s", name, data)
		}
	}
}

func TestMalformedEncodedSubtitleSelectionCannotFallBackToDefault(t *testing.T) {
	for _, raw := range []string{"SubtitleStreamIndex=%zz", "SubtitleStreamIndex=0;invalid"} {
		req := requestFromHTTP("one", "input", httptest.NewRequest("GET", "/?"+raw, nil))
		if !req.HasSubtitleStreamIndex || req.SubtitleStreamIndex >= 0 {
			t.Errorf("malformed selection fell back to default: %s %+v", raw, req)
		}
	}
}

func TestMalformedChildQueryCannotBypassGenerationGuard(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleFixtureRunner{}})
	defer m.Close()
	m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
	s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
	if err != nil {
		t.Fatal(err)
	}
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { t.Error("malformed child resolved upstream"); return "input" }}
	for _, name := range []string{"subtitles.m3u8", "segment_00000.ts"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/"+name+"?SubtitleStreamIndex=2&sbGeneration=%zz", nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("malformed child status=%d %s", rec.Code, rec.Body)
		}
		if !m.isCurrentSession(s) {
			t.Fatal("malformed child changed generation")
		}
	}
}

func fmtInt(v int) string { return strconv.Itoa(v) }

func TestInvalidSubtitleIndexNeverSelectsZeroOrDefault(t *testing.T) {
	for _, raw := range []string{"", "invalid", "9223372036854775808", "+0", "00", " 0", "0&SubtitleStreamIndex=2"} {
		t.Run(raw, func(t *testing.T) {
			encoded := url.QueryEscape(raw)
			if strings.Contains(raw, "&") {
				encoded = raw
			}
			req := requestFromHTTP("one", "http://upstream/input", httptest.NewRequest("GET", "/?SubtitleStreamIndex="+encoded, nil))
			if !req.HasSubtitleStreamIndex || req.SubtitleStreamIndex >= 0 {
				t.Fatalf("invalid selection became active/default: %+v", req)
			}
			m := NewManager(Options{TempDir: t.TempDir()})
			defer m.Close()
			m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 0, Ordinal: 0, Codec: "mov_text"}}, DefaultSubtitleStreamIndex: 0, HasDefaultSubtitleStream: true})
			s, err := m.Ensure("one", req)
			if err != nil {
				t.Fatal(err)
			}
			if _, active := selectedMOVText(s.Media, s.SubtitleStreamIndex, s.HasSubtitleStreamIndex); active {
				t.Fatal("invalid query selected stream zero")
			}
		})
	}
}
