package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/proxy"
)

func TestServerAddressRewriteLeavesOtherResponsesUntouched(t *testing.T) {
	original := `{"Id":"same-id","WanAddress":"https://upstream.local"}`
	for _, tc := range []struct {
		name, public, path, contentType, encoding, body string
		status                                          int
	}{
		{name: "not configured", path: "/emby/System/Info", body: original},
		{name: "invalid public address", public: "javascript:bad", path: "/emby/System/Info", body: original},
		{name: "public URL credentials", public: "https://user:pass@relay.example", path: "/emby/System/Info", body: original},
		{name: "other endpoint", public: "https://relay.example", path: "/emby/Users/Me", body: original},
		{name: "suffix endpoint", public: "https://relay.example", path: "/emby/System/Info/Other", body: original},
		{name: "error response", public: "https://relay.example", path: "/emby/System/Info", status: 401, body: original},
		{name: "non JSON", public: "https://relay.example", path: "/emby/System/Info", contentType: "text/plain", body: original},
		{name: "invalid JSON", public: "https://relay.example", path: "/emby/System/Info", body: "not-json"},
		{name: "null", public: "https://relay.example", path: "/emby/System/Info", body: "null"},
		{name: "non server JSON", public: "https://relay.example", path: "/emby/System/Info", body: `{"Message":"error"}`},
		{name: "unsupported encoding", public: "https://relay.example", path: "/emby/System/Info", encoding: "br", body: original},
		{name: "truncated gzip", public: "https://relay.example", path: "/emby/System/Info", encoding: "gzip", body: "bad-gzip"},
		{name: "oversized", public: "https://relay.example", path: "/emby/System/Info", body: original + strings.Repeat(" ", 1<<20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Upstream.URL = "http://upstream.local"
			cfg.Server.PublicURL = tc.public
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp := jsonResponse(tc.body)
				resp.Request = r
				resp.Header.Set("ETag", "unchanged")
				if tc.status != 0 {
					resp.StatusCode = tc.status
				}
				if tc.contentType != "" {
					resp.Header.Set("Content-Type", tc.contentType)
				}
				if tc.encoding != "" {
					resp.Header.Set("Content-Encoding", tc.encoding)
				}
				return resp, nil
			})
			srv, err := proxy.NewWithTransport(cfg, transport)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Shutdown(context.Background())
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Host = "attacker.invalid"
			req.Header.Set("X-Forwarded-Host", "attacker.invalid")
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, req)
			if w.Body.String() != tc.body {
				t.Fatal("passthrough body changed")
			}
			if w.Header().Get("ETag") != "unchanged" || w.Header().Get("Content-Encoding") != tc.encoding {
				t.Fatal("passthrough headers changed")
			}
		})
	}
}
