package proxy_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/proxy"
)

func TestServerAddressesRewriteGzipWhenUpstreamIgnoresIdentity(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://upstream.local"
	cfg.Server.PublicURL = "https://relay.example:21118"
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, _ = gz.Write([]byte(`{"Id":"same-server-id","WanAddress":"https://upstream.local"}`))
	_ = gz.Close()
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("discovery request did not request identity encoding")
		}
		resp := jsonResponse("")
		resp.Request = r
		resp.Body = io.NopCloser(bytes.NewReader(compressed.Bytes()))
		resp.Header.Set("Content-Encoding", "gzip")
		return resp, nil
	})
	srv, err := proxy.NewWithTransport(cfg, transport)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/emby/System/Info/Public", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	var info struct{ Id, WanAddress string }
	if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil {
		t.Fatalf("rewritten discovery should be plain JSON: %v", err)
	}
	if info.Id != "same-server-id" || info.WanAddress != cfg.Server.PublicURL {
		t.Fatalf("unexpected discovery: %+v", info)
	}
	if w.Header().Get("Content-Encoding") != "" {
		t.Fatal("stale gzip encoding retained")
	}
}
