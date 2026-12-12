package proxy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/proxy"
)

func TestServerAddressesStayOnConfiguredRelay(t *testing.T) {
	for _, path := range []string{"/System/Info", "/System/Info/Public", "/emby/System/Info", "/emby/System/Info/Public", "/mediabrowser/system/info/public/"} {
		for _, authenticated := range []bool{false, true} {
			name := path
			if authenticated {
				name += "/authenticated"
			}
			t.Run(name, func(t *testing.T) {
				cfg := config.Default()
				cfg.Upstream.URL = "http://upstream.local"
				cfg.Server.PublicURL = "https://relay.example:21118"
				cfg.Transcode.Enabled = false
				cfg.Clients = nil
				transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					body := `{"Id":"upstream-server-id","ServerName":"Original server","Version":"4.10.3.0","LocalAddresses":[],"RemoteAddresses":[],"UnrelatedNumber":9007199254740993}`
					if authenticated {
						if r.Header.Get("X-Emby-Token") != "test-credential" {
							t.Fatal("login identity lost")
						}
						body = `{"Id":"upstream-server-id","ServerName":"Original server","Version":"4.10.3.0","LocalAddress":"http://upstream.local:8096","LocalAddresses":["http://upstream.local:8096"],"WanAddress":"https://upstream.local","RemoteAddresses":["https://upstream.local"],"UnrelatedNumber":9007199254740993}`
					}
					resp := jsonResponse(body)
					resp.Request = r
					resp.Header.Set("ETag", "upstream-etag")
					resp.Header.Set("Content-Length", "123")
					resp.Header.Add("Set-Cookie", "session=example; HttpOnly")
					return resp, nil
				})
				srv, err := proxy.NewWithTransport(cfg, transport)
				if err != nil {
					t.Fatal(err)
				}
				defer srv.Shutdown(context.Background())
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Accept-Encoding", "gzip, br")
				if authenticated {
					req.Header.Set("X-Emby-Token", "test-credential")
				}
				w := httptest.NewRecorder()
				srv.ServeHTTP(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
				}
				var body map[string]json.RawMessage
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"LocalAddress", "WanAddress"} {
					var address string
					_ = json.Unmarshal(body[key], &address)
					if address != cfg.Server.PublicURL {
						t.Errorf("%s=%q, want relay %q", key, address, cfg.Server.PublicURL)
					}
				}
				for _, key := range []string{"LocalAddresses", "RemoteAddresses"} {
					var addresses []string
					_ = json.Unmarshal(body[key], &addresses)
					if len(addresses) != 1 || addresses[0] != cfg.Server.PublicURL {
						t.Errorf("%s=%v, want relay only", key, addresses)
					}
				}
				if string(body["Id"]) != `"upstream-server-id"` || string(body["UnrelatedNumber"]) != "9007199254740993" {
					t.Fatalf("identity or unrelated data modified: %s", w.Body.String())
				}
				if w.Header().Get("ETag") != "" || w.Header().Get("Content-Length") != "" {
					t.Error("stale entity headers retained")
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Error("discovery reply must not be cached with upstream addresses")
				}
				if len(w.Header().Values("Set-Cookie")) != 1 {
					t.Error("upstream cookie lost")
				}
			})
		}
	}
}
