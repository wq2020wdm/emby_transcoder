package proxy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/proxy"
)

func TestPlaybackInfoKeepsOriginalSubtitleIdentityForLocalEncoder(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://upstream.local"
	cfg.Server.PublicURL = "https://relay.example"
	cfg.Clients = []config.ClientProfile{{Name: "android", Match: []string{"Emby for Android"}, Mode: "auto", Transcode: true}}
	source := `{"MediaSources":[{"Id":"source-1","Bitrate":8000000,"RunTimeTicks":120000000,"DefaultSubtitleStreamIndex":4,"MediaStreams":[{"Type":"Video","Index":0,"Codec":"h264"},{"Type":"Audio","Index":1,"Codec":"aac"},{"Type":"Subtitle","Index":2,"Codec":"srt","IsExternal":true},{"Type":"Subtitle","Index":3,"Codec":"hdmv_pgs_subtitle","IsExternal":false},{"Type":"Subtitle","Index":4,"Codec":"mov_text","Language":"zho","DisplayTitle":"Chinese MOV_TEXT","IsExternal":false}]}]}`
	srv, err := proxy.NewWithTransport(cfg, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp := jsonResponse(source)
		resp.Request = r
		return resp, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())
	r := httptest.NewRequest(http.MethodGet, "/emby/Items/movie/PlaybackInfo?IsPlayback=false&MaxStreamingBitrate=4000000&X-Emby-Token=test-token&DeviceId=test-device", nil)
	r.Header.Set("User-Agent", "Emby for Android")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var reply struct {
		MediaSources []struct{ TranscodingUrl string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || len(reply.MediaSources) != 1 {
		t.Fatal("invalid rewritten PlaybackInfo")
	}
	parsed, _ := url.Parse(reply.MediaSources[0].TranscodingUrl)
	id := strings.Split(strings.Trim(parsed.Path, "/"), "/")[2]
	info, ok := srv.TranscodeMediaInfo(id)
	if !ok {
		t.Fatal("source report not remembered")
	}
	raw, _ := json.Marshal(info)
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	subs, ok := got["SubtitleStreams"].([]any)
	if !ok || len(subs) != 3 {
		t.Fatalf("original subtitle report missing: %s", raw)
	}
	mov := subs[2].(map[string]any)
	if mov["Index"] != float64(4) || mov["Ordinal"] != float64(1) || mov["Codec"] != "mov_text" || mov["Language"] != "zho" {
		t.Fatalf("wrong original mapping: %+v", mov)
	}
	if got["DefaultSubtitleStreamIndex"] != float64(4) || got["HasDefaultSubtitleStream"] != true {
		t.Fatalf("default subtitle identity lost: %s", raw)
	}
}
