package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"emby-transcoder/internal/config"
)

const maxServerInfoBytes = 1 << 20

func isServerInfoRequest(r *http.Request) bool {
	if r == nil || r.URL == nil || r.Method != http.MethodGet {
		return false
	}
	p := strings.Trim(strings.ToLower(r.URL.Path), "/")
	for _, prefix := range []string{"emby/", "mediabrowser/"} {
		p = strings.TrimPrefix(p, prefix)
	}
	return p == "system/info" || p == "system/info/public"
}

// Server information is also queried after sign-in. Advertising upstream
// addresses there lets automatic reconnect bypass the relay on a later launch.
// Keep the original identity and credentials; change only connection addresses.
func serverAddressResponse(cfg config.Config) func(*http.Response) error {
	public := strings.TrimRight(strings.TrimSpace(cfg.Server.PublicURL), "/")
	parsed, err := url.Parse(public)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		public = ""
	}
	return func(resp *http.Response) error {
		if public == "" || resp == nil || resp.StatusCode != http.StatusOK || !isServerInfoRequest(resp.Request) || resp.Body == nil {
			return nil
		}
		encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
		if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") || (encoding != "" && encoding != "identity" && encoding != "gzip") {
			return nil
		}
		original := resp.Body
		raw, err := io.ReadAll(io.LimitReader(original, maxServerInfoBytes+1))
		if err != nil {
			return err
		}
		if len(raw) > maxServerInfoBytes {
			resp.Body = &replayedResponseBody{Reader: io.MultiReader(bytes.NewReader(raw), original), Closer: original}
			return nil
		}
		_ = original.Close()
		resp.Body = io.NopCloser(bytes.NewReader(raw))
		decoded := raw
		if encoding == "gzip" {
			reader, err := gzip.NewReader(bytes.NewReader(raw))
			if err != nil {
				return nil
			}
			decoded, err = io.ReadAll(io.LimitReader(reader, maxServerInfoBytes+1))
			_ = reader.Close()
			if err != nil || len(decoded) > maxServerInfoBytes {
				return nil
			}
		}
		var info map[string]json.RawMessage
		if json.Unmarshal(decoded, &info) != nil || info == nil {
			return nil
		}
		var id string
		if json.Unmarshal(info["Id"], &id) != nil || id == "" {
			return nil
		}
		address, _ := json.Marshal(public)
		addresses, _ := json.Marshal([]string{public})
		info["LocalAddress"], info["WanAddress"] = address, address
		info["LocalAddresses"], info["RemoteAddresses"] = addresses, addresses
		encoded, err := json.Marshal(info)
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(encoded))
		resp.ContentLength = -1
		for _, header := range []string{"Content-Length", "Content-Encoding", "ETag", "Last-Modified", "Content-MD5", "Digest"} {
			resp.Header.Del(header)
		}
		resp.Header.Set("Cache-Control", "no-store")
		return nil
	}
}

type replayedResponseBody struct {
	io.Reader
	io.Closer
}
