package emby_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"emby-transcoder/internal/emby"
)

func TestSubtitleDeliveryPreservesExternalTracksDirectPlayAndOff(t *testing.T) {
	input := []byte(`{"MediaSources":[{"Id":"source-1","Bitrate":8000000,"SupportsDirectPlay":true,"DefaultSubtitleStreamIndex":3,"MediaStreams":[{"Type":"Video","Index":0,"Codec":"h264"},{"Type":"Audio","Index":1,"Codec":"aac"},{"Type":"Subtitle","Index":2,"Codec":"srt","IsExternal":true,"DeliveryMethod":"External","DeliveryUrl":"/external.vtt"},{"Type":"Subtitle","Index":3,"Codec":"mov_text","IsExternal":false,"Language":"zho","IsForced":true},{"Type":"Subtitle","Index":4,"Codec":"hdmv_pgs_subtitle","IsExternal":false}]}]}`)
	for _, tc := range []struct {
		name, query string
		local       bool
	}{
		{"direct", "", false},
		{"local-off", "MaxStreamingBitrate=4000000&SubtitleStreamIndex=-1", true},
		{"local-other-track", "MaxStreamingBitrate=4000000&SubtitleStreamIndex=2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, _, report, err := emby.RewritePlaybackInfoForClient(input, "movie", "https://relay.example", "auto", "owner", tc.query)
			if err != nil {
				t.Fatal(err)
			}
			var root struct {
				MediaSources []struct {
					TranscodingUrl string
					MediaStreams   []map[string]any
				}
			}
			if err := json.Unmarshal(output, &root); err != nil {
				t.Fatal(err)
			}
			source := root.MediaSources[0]
			ext, mov, pgs := source.MediaStreams[2], source.MediaStreams[3], source.MediaStreams[4]
			if ext["Codec"] != "srt" || ext["DeliveryMethod"] != "External" || ext["DeliveryUrl"] != "/external.vtt" {
				t.Fatalf("external changed: %+v", ext)
			}
			if pgs["Codec"] != "hdmv_pgs_subtitle" || pgs["DeliveryMethod"] != nil {
				t.Fatalf("bitmap changed: %+v", pgs)
			}
			if !tc.local && (mov["Codec"] != "mov_text" || mov["DeliveryMethod"] != nil) {
				t.Fatalf("direct play metadata changed: %+v", mov)
			}
			if mov["IsForced"] != true || mov["Index"] != float64(3) || mov["Language"] != "zho" {
				t.Fatalf("identity lost: %+v", mov)
			}
			u, _ := url.Parse(source.TranscodingUrl)
			if tc.name == "local-off" && u.Query().Get("SubtitleStreamIndex") != "-1" {
				t.Fatal("explicit off replaced with default")
			}
			if tc.name == "local-other-track" && u.Query().Get("SubtitleStreamIndex") != "2" {
				t.Fatal("explicit selection replaced with default")
			}
			if len(report.Sources) != 1 || len(report.Sources[0].SubtitleStreams) != 3 {
				t.Fatal("original report incomplete")
			}
			subs := report.Sources[0].SubtitleStreams
			if subs[0].Ordinal != -1 || subs[1].Ordinal != 0 || subs[1].Codec != "mov_text" || subs[2].Ordinal != 1 {
				t.Fatalf("original stream ordinal corrupted: %+v", subs)
			}
		})
	}
}

func TestMOVTextMetadataMultipleTracksAndNoDefault(t *testing.T) {
	for _, defaultField := range []string{"", `,"DefaultSubtitleStreamIndex":-1`} {
		input := []byte(`{"MediaSources":[{"Id":"source-1","Bitrate":8000000` + defaultField + `,"MediaStreams":[{"Type":"Video","Index":0,"Codec":"h264"},{"Type":"Subtitle","Index":1,"Codec":"tx3g","IsExternal":false},{"Type":"Subtitle","Index":2,"Codec":"mov_text","IsExternal":false}]}]}`)
		output, _, report, err := emby.RewritePlaybackInfoForClient(input, "movie", "https://relay.example", "auto", "owner", "MaxStreamingBitrate=4000000&X-Emby-Token=test-token&DeviceId=device-1")
		if err != nil {
			t.Fatal(err)
		}
		var root struct {
			MediaSources []struct {
				TranscodingUrl string
				MediaStreams   []map[string]any
			}
		}
		if err := json.Unmarshal(output, &root); err != nil {
			t.Fatal(err)
		}
		source := root.MediaSources[0]
		for i, sub := range source.MediaStreams[1:] {
			if sub["Codec"] != "webvtt" || sub["DeliveryMethod"] != "Hls" || sub["DeliveryFormat"] != "vtt" {
				t.Fatalf("track %d: %+v", i, sub)
			}
			u, err := url.Parse(sub["DeliveryUrl"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if u.Query().Get("SubtitleStreamIndex") != []string{"1", "2"}[i] {
				t.Fatalf("track %d URL=%s", i, u)
			}
		}
		u, _ := url.Parse(source.TranscodingUrl)
		if defaultField == "" && u.Query().Has("SubtitleStreamIndex") {
			t.Fatal("invented a default subtitle")
		}
		if defaultField != "" && u.Query().Get("SubtitleStreamIndex") != "-1" {
			t.Fatal("lost default off")
		}
		subs := report.Sources[0].SubtitleStreams
		if len(subs) != 2 || subs[0].Codec != "tx3g" || subs[1].Codec != "mov_text" || subs[0].Ordinal != 0 || subs[1].Ordinal != 1 {
			t.Fatalf("original tracks=%+v", subs)
		}
	}
}

func TestLocalTranscodeAdvertisesMovTextAsLocalHLSSubtitle(t *testing.T) {
	input := []byte(`{"PlaySessionId":"play-1","MediaSources":[{"Id":"source-1","Container":"mp4","Bitrate":8000000,"DefaultSubtitleStreamIndex":2,"SupportsDirectPlay":true,"MediaStreams":[{"Type":"Video","Index":0,"Codec":"h264"},{"Type":"Audio","Index":1,"Codec":"aac"},{"Type":"Subtitle","Index":2,"Codec":"mov_text","Language":"chi","IsExternal":false,"IsTextSubtitleStream":true,"CustomValue":"keep"}]}]}`)
	output, changed, _, err := emby.RewritePlaybackInfoForClient(input, "movie", "https://relay.example", "auto", "owner", "MaxStreamingBitrate=4000000&X-Emby-Token=test-token&DeviceId=device-1")
	if err != nil || !changed {
		t.Fatalf("rewrite changed=%t err=%v", changed, err)
	}
	var root struct {
		MediaSources []struct {
			TranscodingUrl string
			MediaStreams   []map[string]any
		}
	}
	if err := json.Unmarshal(output, &root); err != nil {
		t.Fatal(err)
	}
	source := root.MediaSources[0]
	sub := source.MediaStreams[2]
	if sub["Codec"] != "webvtt" || sub["DeliveryMethod"] != "Hls" || sub["DeliveryFormat"] != "vtt" {
		t.Fatalf("MOV_TEXT not advertised as HLS WebVTT: %+v", sub)
	}
	raw, ok := sub["DeliveryUrl"].(string)
	if !ok {
		t.Fatal("local subtitle DeliveryUrl absent")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u.Path, "/streambridge/transcode/") || !strings.HasSuffix(u.Path, "/subtitles.m3u8") {
		t.Fatalf("subtitle URL leaves local session: %s", u.Path)
	}
	for key, want := range map[string]string{"X-Emby-Token": "test-token", "DeviceId": "device-1", "SubtitleStreamIndex": "2", "PlaySessionId": "play-1"} {
		if u.Query().Get(key) != want {
			t.Errorf("subtitle %s=%q want %q", key, u.Query().Get(key), want)
		}
	}
	video, err := url.Parse(source.TranscodingUrl)
	if err != nil {
		t.Fatal(err)
	}
	if video.Query().Get("SubtitleStreamIndex") != "2" {
		t.Fatal("default subtitle not forwarded to local transcode")
	}
	if sub["CustomValue"] != "keep" {
		t.Fatal("unrelated subtitle metadata lost")
	}
}
