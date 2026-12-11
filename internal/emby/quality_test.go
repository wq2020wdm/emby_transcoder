package emby

import (
	"encoding/json"
	"net/url"
	"testing"
)

func TestAutoPlaybackFollowsClientQuality(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		direct      bool
	}{
		{"original", "MaxStreamingBitrate=120000000", true},
		{"lower_bitrate", "MaxStreamingBitrate=4000000", false},
		{"lower_resolution", "MaxWidth=1280&MaxHeight=720", false},
		{"explicit_transcode", "EnableDirectPlay=false&EnableDirectStream=false", false},
		{"no_limit", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"PlaySessionId":"play1","MediaSources":[{"Id":"source1","Protocol":"File","Bitrate":20000000,"SupportsDirectPlay":true,"SupportsDirectStream":true,"DirectStreamUrl":"/original.mkv","MediaStreams":[{"Type":"Video","Width":1920,"Height":1080}]}]}`)
			out, changed, report, err := RewritePlaybackInfoForClient(body, "item1", "", "auto", "client1", tc.query)
			if err != nil || !changed {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
			var decoded struct{ MediaSources []map[string]any }
			if err := json.Unmarshal(out, &decoded); err != nil {
				t.Fatal(err)
			}
			source := decoded.MediaSources[0]
			if source["SupportsDirectPlay"] != tc.direct {
				t.Fatalf("unexpected playback decision: %s", out)
			}
			if tc.direct && (source["DirectStreamUrl"] != "/original.mkv" || source["Protocol"] != "File") {
				t.Fatalf("direct source modified: %s", out)
			}
			u, err := url.Parse(source["TranscodingUrl"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if u.Query().Get("PlaySessionId") != "play1" || u.Query().Get("ItemId") != "item1" {
				t.Fatalf("local URL = %s", u)
			}
			if report.Sources[0].LocalRequired == tc.direct {
				t.Fatal("report decision disagrees")
			}
		})
	}
}

func TestPlaybackQueryCombinesBodyAndQuery(t *testing.T) {
	query, err := PlaybackQuery(url.Values{"maxstreamingbitrate": {"4000000"}}, []byte(`{"MaxStreamingBitrate":8000000,"StartTimeTicks":900000000,"AudioStreamIndex":2,"EnableTranscoding":true,"DeviceProfile":{"MaxStreamingBitrate":100000000}}`))
	if err != nil {
		t.Fatal(err)
	}
	for key, expected := range map[string]string{"MaxStreamingBitrate": "4000000", "StartTimeTicks": "900000000", "AudioStreamIndex": "2", "EnableTranscoding": "true"} {
		if query.Get(key) != expected {
			t.Fatalf("%s = %q", key, query.Get(key))
		}
	}
}

func TestAutoPlaybackRespectsDisabledTranscodingAndRestrictedResponses(t *testing.T) {
	for _, tc := range []struct{ body, query string }{
		{`{"MediaSources":[{"Id":"s1","Bitrate":80000000}]}`, "EnableTranscoding=false&MaxStreamingBitrate=4000000"},
		{`{"ErrorCode":"NotAllowed","MediaSources":[{"Id":"s1","Bitrate":80000000}]}`, "MaxStreamingBitrate=4000000"},
	} {
		out, changed, _, err := RewritePlaybackInfoForClient([]byte(tc.body), "item1", "", "auto", "client1", tc.query)
		if err != nil || changed || string(out) != tc.body {
			t.Fatalf("changed restricted response: %s err=%v", out, err)
		}
	}
}

func TestAutoPlaybackHandlesIncompatibleSourcesAndScopesClients(t *testing.T) {
	body := []byte(`{"ErrorCode":"NoCompatibleStream","MediaSources":[{"Id":"s1","SupportsDirectPlay":false,"SupportsDirectStream":false}]}`)
	_, _, a, err := RewritePlaybackInfoForClient(body, "item1", "", "auto", "client1", "")
	if err != nil {
		t.Fatal(err)
	}
	out, _, b, err := RewritePlaybackInfoForClient(body, "item1", "", "auto", "client2", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.Sources[0].SessionID == b.Sources[0].SessionID || !a.Sources[0].LocalRequired {
		t.Fatal("incompatible source/client scoping failed")
	}
	var root map[string]any
	json.Unmarshal(out, &root)
	if _, ok := root["ErrorCode"]; ok {
		t.Fatalf("local playback retains incompatible-stream error: %s", out)
	}
}
