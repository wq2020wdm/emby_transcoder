package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"emby-transcoder/internal/transcode"
)

func isSessionsRequest(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	parts := splitPath(r.URL.Path)
	return len(parts) == 1 && strings.EqualFold(parts[0], "Sessions") || len(parts) == 2 && strings.EqualFold(parts[0], "emby") && strings.EqualFold(parts[1], "Sessions")
}

// localSessionStatsResponse overlays only a caller-owned, active local output.
// The upstream remains authoritative for authentication, session visibility,
// and original media metadata. Missing identity is never matched by item alone.
func localSessionStatsResponse(manager *transcode.Manager) func(*http.Response) error {
	return func(resp *http.Response) error {
		if resp.Request == nil || !isSessionsRequest(resp.Request) || resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "application/json") || resp.Header.Get("Content-Encoding") != "" {
			return nil
		}
		stats := manager.PlaybackStatsSnapshot()
		if len(stats) == 0 {
			return nil
		}
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		resp.Body.Close()
		// Restore even malformed/non-array JSON unchanged rather than breaking a
		// previously valid upstream response for an optional statistics enhancement.
		resp.Body = io.NopCloser(bytes.NewReader(data))
		var sessions []map[string]any
		if json.Unmarshal(data, &sessions) != nil {
			return nil
		}
		changed := false
		for _, session := range sessions {
			deviceID, _ := session["DeviceId"].(string)
			if deviceID == "" {
				continue
			}
			req := resp.Request.Clone(resp.Request.Context())
			u := *req.URL
			query := u.Query()
			query.Set("DeviceId", deviceID)
			u.RawQuery = query.Encode()
			req.URL = &u
			owner := clientOwner(req)
			if owner == "" {
				continue
			}
			item, _ := session["NowPlayingItem"].(map[string]any)
			state, _ := session["PlayState"].(map[string]any)
			if item == nil || state == nil {
				continue
			}
			itemID, _ := item["Id"].(string)
			sourceID, _ := state["MediaSourceId"].(string)
			playID, _ := state["PlaySessionId"].(string)
			for _, local := range stats {
				if local.OwnerID == "" || local.OwnerID != owner || local.ItemID != itemID || itemID == "" || local.MediaSourceID != "" && sourceID != local.MediaSourceID || playID != "" && playID != local.PlaySessionID {
					continue
				}
				state["PlayMethod"] = "Transcode"
				info := map[string]any{"VideoCodec": "h264", "IsVideoDirect": false, "IsAudioDirect": false, "Container": "ts", "SubProtocol": "hls"}
				if local.VideoBitrate > 0 {
					info["VideoBitrate"] = local.VideoBitrate
				}
				if local.HasAudio {
					info["AudioCodec"] = "aac"
					info["AudioBitrate"] = local.AudioBitrate
					info["AudioChannels"] = 2
				}
				// Without a fixed video target (QP/CRF), the original bitrate would be
				// misleading; omit the unknown output rate instead of inventing one.
				if local.VideoBitrate > 0 {
					info["Bitrate"] = local.VideoBitrate + local.AudioBitrate
				}
				if strings.HasPrefix(local.HardwarePipeline, "vaapi") {
					info["VideoEncoderHwAccel"] = "VAAPI"
					info["VideoEncoderIsHardware"] = true
					if local.HardwarePipeline == "vaapi-full" {
						info["VideoDecoderHwAccel"] = "VAAPI"
						info["VideoDecoderIsHardware"] = true
					}
				}
				session["TranscodingInfo"] = info
				changed = true
				break
			}
		}
		if !changed {
			return nil
		}
		encoded, err := json.Marshal(sessions)
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(encoded))
		resp.ContentLength = int64(len(encoded))
		resp.Header.Del("Content-Length")
		resp.Header.Del("ETag")
		resp.Header.Set("Cache-Control", "no-store")
		return nil
	}
}
