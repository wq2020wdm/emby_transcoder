package transcode

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestVAAPIFallbackRequiresFailedExit(t *testing.T) {
	for _, exit := range []int{0, 1} {
		t.Run(fmt.Sprint(exit), func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "encoder")
			if err := os.WriteFile(script, []byte(fmt.Sprintf("#!/bin/sh\nexit %d\n", exit)), 0700); err != nil {
				t.Fatal(err)
			}
			runner := FFmpegRunner{Path: script, Options: FFmpegOptions{HardwareDecode: "vaapi", HardwarePipeline: "vaapi-full"}}
			m := NewManager(Options{TempDir: t.TempDir(), Runner: runner})
			defer m.Close()
			req := Request{InputURL: "input"}
			first, err := m.Ensure("one", req)
			if err != nil {
				t.Fatal(err)
			}
			if !first.process.(*execProcess).waitForExit(3 * time.Second) {
				t.Fatal("encoder did not exit")
			}
			req.StartTimeTicks = 2 * timeSecondTicks
			next, err := m.Ensure("one", req)
			if err != nil {
				t.Fatal(err)
			}
			want := "vaapi-full"
			if exit != 0 {
				want = "vaapi-encode"
			}
			if next.HardwarePipeline != want {
				t.Errorf("exit%d pipeline=%s want=%s", exit, next.HardwarePipeline, want)
			}
		})
	}
}

// Used by continuation regressions below: each run only publishes its first
// segment, so requesting a distant TS must actually start a different encoder.
type subtitleSeekRunner struct{}

func (subtitleSeekRunner) Start(_ context.Context, s *Session, _ Request) (Process, error) {
	n := s.SegmentStartIndex
	files := map[string]string{
		"master.m3u8":                     fmt.Sprintf("#EXTM3U\n#EXTINF:2,\nsegment_%05d.ts\n", n),
		"master_vtt.m3u8":                 fmt.Sprintf("#EXTM3U\n#EXTINF:2,\nmaster%d.vtt\n", n),
		fmt.Sprintf("segment_%05d.ts", n): "ts",
		fmt.Sprintf("master%d.vtt", n):    fmt.Sprintf("WEBVTT\n\n00:00:%02d.000 --> 00:00:%02d.000\ncue%d\n\n", n*2, n*2+1, n),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(s.Dir, name), []byte(data), 0600); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func TestOtherItemDoesNotEvictCompletedSubtitleArtifacts(t *testing.T) {
	for _, limit := range []int{1, 2} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			m := NewManager(Options{TempDir: t.TempDir(), MaxSessions: limit, Runner: completedSubtitleRunner{}})
			defer m.Close()
			m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
			s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Ensure("other", Request{InputURL: "other"})
			if limit == 1 && err != ErrTooManySessions {
				t.Errorf("capacity should remain occupied, err=%v", err)
			}
			if limit == 2 && err != nil {
				t.Fatal(err)
			}
			if !m.isCurrentSession(s) {
				t.Fatal("other item evicted completed playing subtitle generation")
			}
			if _, err := os.Stat(filepath.Join(s.Dir, "master0.vtt")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSubtitleWaitUsesCoherentPreWaitSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewManager(Options{TempDir: t.TempDir()})
		defer m.Close()
		info := MediaInfo{RunTimeTicks: 10 * timeSecondTicks, SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}}
		m.RememberMedia("one", info)
		s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
		if err != nil {
			t.Fatal(err)
		}
		h := Handler{Manager: m, StartupWait: time.Second}
		q := subtitleChildQuery(s, url.Values{})
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/master1.vtt?"+q, nil))
		}()
		synctest.Wait()
		info.RunTimeTicks = 0
		m.RememberMedia("one", info)
		for name, data := range map[string]string{
			"master0.vtt":     "WEBVTT\n\n00:00:02.200 --> 00:00:02.400\noriginal-grid\n\n",
			"master1.vtt":     "WEBVTT\n\n",
			"master_vtt.m3u8": "#EXTM3U\n#EXTINF:3,\nmaster0.vtt\n#EXTINF:2,\nmaster1.vtt\n",
		} {
			if err := os.WriteFile(filepath.Join(s.Dir, name), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		<-done
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "original-grid") {
			t.Fatalf("wait mixed old session and new media metadata: %d %s", rec.Code, rec.Body)
		}
	})
}

// Run with -race in a C-compiler-enabled environment. Identical Ensure writes
// and RememberMedia replacements overlap actual master/playlist/VTT rendering.
func TestSubtitleConcurrentMasterMediaAndChildren(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleSeekRunner{}})
	defer m.Close()
	info := MediaInfo{RunTimeTicks: 90 * timeSecondTicks, SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}}
	m.RememberMedia("one", info)
	req := Request{InputURL: "input", PlaySessionID: "play", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true}
	if _, err := m.Ensure("one", req); err != nil {
		t.Fatal(err)
	}
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { return "input" }}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 32; i++ {
			m.RememberMedia("one", info)
			if _, err := m.Ensure("one", req); err != nil {
				t.Error(err)
			}
		}
	}()
	for j := 0; j < 2; j++ {
		go func() {
			defer wg.Done()
			for i := 0; i < 32; i++ {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/master.m3u8?SubtitleStreamIndex=2&PlaySessionId=play", nil))
				for _, line := range strings.Split(rec.Body.String(), "\n") {
					if strings.HasPrefix(line, "video.m3u8?") {
						_, q, _ := strings.Cut(line, "?")
						for _, name := range []string{"subtitles.m3u8", "master0.vtt"} {
							child := httptest.NewRecorder()
							h.ServeHTTP(child, httptest.NewRequest("GET", "/streambridge/transcode/one/"+name+"?"+q, nil))
							if child.Code == 200 && name == "master0.vtt" && !strings.HasPrefix(child.Body.String(), "WEBVTT\n") {
								t.Errorf("invalid concurrent VTT: %s", child.Body)
							}
						}
					}
				}
			}
		}()
	}
	wg.Wait()
}

type subtitleBlockingStop struct{ entered, release chan struct{} }

func (p *subtitleBlockingStop) Stop() error { return p.StopWithGrace(time.Second) }
func (p *subtitleBlockingStop) StopWithGrace(time.Duration) error {
	close(p.entered)
	<-p.release
	return nil
}

type subtitleBlockingStopRunner struct {
	first  *subtitleBlockingStop
	starts int
}

func (r *subtitleBlockingStopRunner) Start(ctx context.Context, s *Session, q Request) (Process, error) {
	if _, err := (subtitleSeekRunner{}).Start(ctx, s, q); err != nil {
		return nil, err
	}
	r.starts++
	if r.starts == 1 {
		return r.first, nil
	}
	return nil, nil
}

func TestSubtitleContinuationStopDoesNotBlockNewMaster(t *testing.T) {
	p := &subtitleBlockingStop{entered: make(chan struct{}), release: make(chan struct{})}
	m := NewManager(Options{TempDir: t.TempDir(), Runner: &subtitleBlockingStopRunner{first: p}})
	defer m.Close()
	m.RememberMedia("one", MediaInfo{SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
	req := Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true}
	s, err := m.Ensure("one", req)
	if err != nil {
		t.Fatal(err)
	}
	query := subtitleChildQuery(s, url.Values{})
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { return "input" }}
	rec := httptest.NewRecorder()
	seekDone := make(chan struct{})
	go func() {
		defer close(seekDone)
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/segment_00020.ts?"+query, nil))
	}()
	<-p.entered
	masterDone := make(chan struct{})
	var fresh *Session
	var masterErr error
	go func() { defer close(masterDone); req.subtitleNewMaster = true; fresh, masterErr = m.Ensure("one", req) }()
	select {
	case <-masterDone:
	case <-time.After(100 * time.Millisecond):
		t.Error("encoder stop held manager mutex and blocked new master")
	}
	close(p.release)
	<-seekDone
	<-masterDone
	if masterErr != nil || !m.isCurrentSession(fresh) {
		t.Fatalf("new master err=%v", masterErr)
	}
	if rec.Code != http.StatusGone {
		t.Errorf("superseded continuation revived after stop: %d %s", rec.Code, rec.Body)
	}
}

func TestSubtitleContinuationRechecksOwnerAfterEncoderStop(t *testing.T) {
	p := &subtitleBlockingStop{entered: make(chan struct{}), release: make(chan struct{})}
	runner := &subtitleBlockingStopRunner{first: p}
	m := NewManager(Options{TempDir: t.TempDir(), Runner: runner})
	defer m.Close()
	info := MediaInfo{OwnerID: "original-owner", SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}}
	m.RememberMedia("one", info)
	s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
	if err != nil {
		t.Fatal(err)
	}
	q := subtitleChildQuery(s, url.Values{})
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { return "input" }}
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/segment_00020.ts?"+q, nil))
	}()
	<-p.entered
	info.OwnerID = "new-owner"
	m.RememberMedia("one", info)
	close(p.release)
	<-done
	if rec.Code != http.StatusGone || runner.starts != 1 {
		t.Fatalf("owner changed during stop but old continuation started: %d starts=%d", rec.Code, runner.starts)
	}
	if _, ok := m.Get("one"); ok {
		t.Fatal("invalid owner continuation reservation retained")
	}
}

func TestBoundSubtitleSeekRejectsSupersededResolverResult(t *testing.T) {
	for _, change := range []string{"selection", "master", "owner", "input"} {
		t.Run(change, func(t *testing.T) {
			m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleSeekRunner{}})
			defer m.Close()
			info := MediaInfo{OwnerID: "owner", SourceID: "source", RunTimeTicks: 90 * timeSecondTicks, SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}}
			m.RememberMedia("one", info)
			req := Request{InputURL: "input", PlaySessionID: "play", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true}
			first, err := m.Ensure("one", req)
			if err != nil {
				t.Fatal(err)
			}
			query := subtitleChildQuery(first, url.Values{})
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string {
				close(entered)
				<-release
				if change == "input" {
					return "different-input"
				}
				return "input"
			}}
			rec := httptest.NewRecorder()
			go func() {
				defer close(done)
				h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/segment_00020.ts?"+query+"&runtimeTicks=400000000", nil))
			}()
			<-entered
			current := first
			switch change {
			case "selection":
				req.SubtitleStreamIndex = -1
				current, err = m.Ensure("one", req)
			case "master":
				req.subtitleNewMaster = true
				current, err = m.Ensure("one", req)
			case "owner":
				info.OwnerID = "new-owner"
				m.RememberMedia("one", info)
			}
			if err != nil {
				close(release)
				<-done
				t.Fatal(err)
			}
			before, _ := m.subtitleSessionSnapshot(current)
			close(release)
			<-done
			if rec.Code != http.StatusGone {
				t.Errorf("obsolete resolver status=%d %s", rec.Code, rec.Body)
			}
			after, ok := m.subtitleSessionSnapshot(current)
			if !ok || !after.LastAccess.Equal(before.LastAccess) || after.SubtitleStreamIndex != before.SubtitleStreamIndex {
				t.Fatal("obsolete resolver revived or touched a superseded rendition")
			}
		})
	}
}

func TestBoundSubtitleSeekCannotChangeRenditionParameters(t *testing.T) {
	for key, value := range map[string]string{"VideoBitrate": "1000000", "AudioStreamIndex": "1", "MediaSourceId": "other"} {
		t.Run(key, func(t *testing.T) {
			m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleSeekRunner{}})
			defer m.Close()
			m.RememberMedia("one", MediaInfo{SourceID: "source", SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
			s, err := m.Ensure("one", Request{InputURL: "input", SubtitleStreamIndex: 2, HasSubtitleStreamIndex: true})
			if err != nil {
				t.Fatal(err)
			}
			q, _ := url.ParseQuery(subtitleChildQuery(s, url.Values{}))
			q.Set(key, value)
			h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string {
				t.Error("incompatible bound request resolved source")
				return "input"
			}}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/segment_00020.ts?"+q.Encode(), nil))
			if rec.Code != http.StatusGone || !m.isCurrentSession(s) {
				t.Fatalf("changed %s: %d %s", key, rec.Code, rec.Body)
			}
		})
	}
}

func TestBoundSubtitleVideoSeekKeepsRenditionEpoch(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir(), Runner: subtitleSeekRunner{}})
	defer m.Close()
	m.RememberMedia("one", MediaInfo{RunTimeTicks: 90 * timeSecondTicks, OwnerID: "owner", SourceID: "source", SubtitleStreams: []SubtitleStreamInfo{{Index: 2, Ordinal: 0, Codec: "mov_text"}}})
	h := Handler{Manager: m, StartupWait: time.Millisecond, InputURLForID: func(string, *http.Request) string { return "input" }}
	get := func(name string, q string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/streambridge/transcode/one/"+name+"?"+q, nil))
		return rec
	}
	master := get("master.m3u8", "SubtitleStreamIndex=2&PlaySessionId=play&StartTimeTicks=0")
	if master.Code != 200 {
		t.Fatalf("master %d %s", master.Code, master.Body)
	}
	var query string
	for _, line := range strings.Split(master.Body.String(), "\n") {
		if strings.HasPrefix(line, "video.m3u8?") {
			_, query, _ = strings.Cut(line, "?")
		}
	}
	if query == "" {
		t.Fatal("no bound child query")
	}
	first, _ := m.Get("one")
	video := get("video.m3u8", query)
	if !strings.Contains(video.Body.String(), "segment_00020.ts?") {
		t.Fatal("no distant synthetic segment")
	}
	far := get("segment_00020.ts", query+"&runtimeTicks=400000000")
	if far.Code != 200 {
		t.Fatalf("far TS %d %s", far.Code, far.Body)
	}
	current, _ := m.Get("one")
	if current == first || current.SegmentStartIndex != 20 {
		t.Fatalf("video seek did not create encoder at20: %+v", current)
	}
	sub := get("master20.vtt", query)
	if sub.Code != 200 || !strings.Contains(sub.Body.String(), "cue20") {
		t.Fatalf("TS-only seek lost subtitle rendition: %d %s", sub.Code, sub.Body)
	}
	if old := get("master0.vtt", query); old.Code != http.StatusGone {
		t.Errorf("absent earlier VTT should expire promptly, got%d %s", old.Code, old.Body)
	}
	if err := os.WriteFile(filepath.Join(current.Dir, "segment_00021.ts"), []byte("next"), 0600); err != nil {
		t.Fatal(err)
	}
	next := get("segment_00021.ts", query+"&runtimeTicks=420000000")
	if next.Code != 200 || !m.isCurrentSession(current) || current.StartTimeTicks != 40*timeSecondTicks {
		t.Fatalf("next TS reset continuation: %d %s", next.Code, next.Body)
	}
	if playlist := get("subtitles.m3u8", query); playlist.Code != 200 {
		t.Fatalf("old subtitle playlist expired: %d %s", playlist.Code, playlist.Body)
	}
	// A real master request is a new playback rendition, unlike a bound TS seek.
	if fresh := get("master.m3u8", "SubtitleStreamIndex=2&PlaySessionId=play&StartTimeTicks=400000000"); fresh.Code != 200 {
		t.Fatal(fresh.Body.String())
	}
	if old := get("master20.vtt", query); old.Code != http.StatusGone {
		t.Fatalf("explicit master retained superseded epoch: %d", old.Code)
	}
	fresh, _ := m.Get("one")
	freshQuery := subtitleChildQuery(fresh, url.Values{})
	off := get("master.m3u8", "SubtitleStreamIndex=-1&PlaySessionId=play&StartTimeTicks=400000000")
	if off.Code != 200 {
		t.Fatalf("off master %d %s", off.Code, off.Body)
	}
	if old := get("master20.vtt", freshQuery); old.Code != http.StatusGone {
		t.Fatalf("off retained old epoch: %d", old.Code)
	}
}
