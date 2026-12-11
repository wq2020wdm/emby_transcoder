package transcode

import (
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestFFmpegQualityUsesClientBitrateOnEveryPipeline(t *testing.T) {
	for _, pipeline := range []string{"", "vaapi-full", "vaapi-hybrid", "vaapi-encode"} {
		t.Run(pipeline, func(t *testing.T) {
			opts := FFmpegOptions{}
			if pipeline != "" {
				opts.HardwareDecode = "vaapi"
				opts.HardwarePipeline = pipeline
			}
			query, _ := url.ParseQuery("MaxStreamingBitrate=4000000&MaxWidth=1280&MaxHeight=720")
			args := buildFFmpegArgs(&Session{Dir: t.TempDir()}, Request{InputURL: "http://upstream/original", Quality: qualityFromQuery(query)}, opts)
			for key, expected := range map[string]string{"-b:v": "3840000", "-maxrate": "3840000", "-bufsize": "7680000", "-b:a": "160000"} {
				i := slices.Index(args, key)
				if i < 0 || args[i+1] != expected {
					t.Fatalf("%s: %v", key, args)
				}
			}
			if slices.Contains(args, "-qp") {
				t.Fatalf("fixed QP conflicts with bitrate: %v", args)
			}
			i := slices.Index(args, "-vf")
			if i < 0 || !strings.Contains(args[i+1], "w=1280:h=720") {
				t.Fatalf("missing requested resolution: %v", args)
			}
		})
	}
}

func TestHTTPPlaybackQualityKeepsItemAndSeek(t *testing.T) {
	r := httptest.NewRequest("GET", "/streambridge/transcode/opaque/master.m3u8?ItemId=movie&StartTimeTicks=900000000&MaxStreamingBitrate=4000000&AudioStreamIndex=2", nil)
	request := requestFromHTTP("opaque", "http://upstream/original", r)
	if request.ItemID != "movie" || request.StartTimeTicks != 900000000 || request.AudioStreamIndex != 2 || request.Quality.VideoBitrate != 3840000 {
		t.Fatalf("request = %+v", request)
	}
}

func TestManagerRestartsWhenOnlyOutputQualityChanges(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir()})
	t.Cleanup(m.Close)
	request := Request{InputURL: "http://upstream/original", StartTimeTicks: 900000000, Quality: OutputQuality{VideoBitrate: 3840000}}
	one, err := m.Ensure("local", request)
	if err != nil {
		t.Fatal(err)
	}
	request.Quality.VideoBitrate = 1840000
	two, err := m.Ensure("local", request)
	if err != nil {
		t.Fatal(err)
	}
	if one.GenerationID == two.GenerationID || two.Quality.VideoBitrate != 1840000 || two.StartTimeTicks != 900000000 {
		t.Fatalf("quality switch did not restart at current position: %+v", two)
	}
	three, err := m.Ensure("local", request)
	if err != nil || two != three {
		t.Fatal("identical quality should reuse the session")
	}
}

func TestDirectPlaybackStopsOnlyItsOwner(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir(), MaxSessions: 2})
	t.Cleanup(m.Close)
	for id, owner := range map[string]string{"one": "client1", "two": "client2"} {
		_, err := m.Ensure(id, Request{InputURL: "http://upstream/original", Media: MediaInfo{OwnerID: owner, ItemID: "movie"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	m.StopOwner("client1")
	if _, ok := m.Get("one"); ok {
		t.Fatal("direct client retains local transcode")
	}
	if _, ok := m.Get("two"); !ok {
		t.Fatal("other client was stopped")
	}
}

func TestLatePlaybackStopCannotStopNewAutoSession(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir()})
	t.Cleanup(m.Close)
	_, err := m.Ensure("local", Request{InputURL: "http://upstream/original", ItemID: "movie", PlaySessionID: "new", Media: MediaInfo{OwnerID: "client1"}})
	if err != nil {
		t.Fatal(err)
	}
	if m.StopPlayback(PlaybackEvent{ItemID: "movie", PlaySessionID: "old"}) != 0 {
		t.Fatal("late event stopped current playback")
	}
}
