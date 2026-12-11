package proxy

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"emby-transcoder/internal/config"
	"emby-transcoder/internal/emby"
	"emby-transcoder/internal/policy"
)

func clientHeaders(r *http.Request) http.Header {
	headers := r.Header.Clone()
	if headers == nil {
		headers = make(http.Header)
	}
	for _, key := range []string{"X-Emby-Client", "X-Emby-Authorization"} {
		if headers.Get(key) == "" {
			headers.Set(key, r.URL.Query().Get(key))
		}
	}
	return headers
}

func (s *Server) clientPolicy(r *http.Request) policy.Result {
	return policy.ShouldTranscode(clientHeaders(r), s.cfg.Clients)
}

func clientOwner(r *http.Request) string {
	query := authAwareQuery(r)
	token := query.Get("X-Emby-Token")
	if token == "" {
		token = query.Get("api_key")
	}
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(token + "\x00" + clientDeviceID(r)))
	return fmt.Sprintf("%x", sum[:16])
}

func clientDeviceID(r *http.Request) string {
	query := r.URL.Query()
	device := query.Get("DeviceId")
	if device == "" {
		device = query.Get("X-Emby-Device-Id")
	}
	if device == "" {
		device = r.Header.Get("X-Emby-Device-Id")
	}
	if device == "" {
		for _, key := range []string{"X-Emby-Authorization", "Authorization"} {
			for _, part := range strings.Split(r.Header.Get(key), ",") {
				pair := strings.SplitN(strings.TrimSpace(part), "=", 2)
				if len(pair) == 2 && strings.EqualFold(pair[0], "DeviceId") {
					device = strings.Trim(pair[1], `"`)
				}
			}
		}
	}
	return device
}

func localOwner(r *http.Request, mode string) string {
	if mode != "auto" {
		return ""
	}
	return clientOwner(r)
}

// An original URL must never inherit local output/seek parameters: FFmpeg
// performs the seek and conversion locally. Keep signed original URLs intact.
func (s *Server) originalMediaURL(responseRequest *http.Request, itemID string, source emby.SourceReport, r *http.Request, mode string) string {
	raw := resolveMediaInputURL(responseRequest, s.upstream, source.BeforeDirectStreamURL)
	if mode != "auto" {
		return raw
	}
	if parsed, err := url.Parse(raw); err == nil && raw != "" {
		if strings.EqualFold(parsed.Query().Get("Static"), "true") || strings.EqualFold(parsed.Query().Get("static"), "true") || strings.Contains(strings.ToLower(parsed.Path), "/original.") {
			return raw
		}
	}
	u := *s.upstream
	u.Path = singleJoiningSlash(s.upstream.Path, "/Videos/"+url.PathEscape(itemID)+"/stream")
	query := url.Values{"Static": {"true"}, "MediaSourceId": {source.ID}}
	for key, values := range authAwareQuery(r) {
		switch strings.ToLower(key) {
		case "x-emby-token", "api_key", "deviceid", "x-emby-device-id":
			query[key] = values
		}
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func localCapabilityRequest(cfg config.Config, r *http.Request) bool {
	if !cfg.Transcode.Enabled {
		return false
	}
	result := policy.ShouldTranscode(clientHeaders(r), cfg.Clients)
	if !result.Enabled || !result.ExposeLocalTranscoding {
		return false
	}
	parts := splitPath(strings.TrimPrefix(r.URL.Path, "/emby"))
	return len(parts) == 2 && strings.EqualFold(parts[0], "Users") && (r.Method == http.MethodGet || strings.EqualFold(parts[1], "AuthenticateByName"))
}

// This changes only capability hints in successful responses to the local
// client. Upstream user policy, credentials and authorization remain untouched.
func localCapabilityResponse(cfg config.Config) func(*http.Response) error {
	return func(resp *http.Response) error {
		if resp.Request == nil || !localCapabilityRequest(cfg, resp.Request) || resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
			return nil
		}
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		resp.Body.Close()
		var root map[string]any
		if json.Unmarshal(data, &root) == nil {
			user := root
			if nested, ok := root["User"].(map[string]any); ok {
				user = nested
			}
			if hints, ok := user["Policy"].(map[string]any); ok {
				for _, key := range []string{"EnableVideoPlaybackTranscoding", "EnableAudioPlaybackTranscoding", "EnableTranscodingQuality"} {
					hints[key] = true
				}
				if encoded, err := json.Marshal(root); err == nil {
					data = encoded
				}
			}
		}
		resp.Body = io.NopCloser(bytes.NewReader(data))
		resp.ContentLength = int64(len(data))
		resp.Header.Del("Content-Length")
		resp.Header.Del("ETag")
		resp.Header.Set("Cache-Control", "no-store")
		return nil
	}
}
