package emby

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// PlaybackQuery merges scalar JSON options and query options. Emby clients use
// both encodings; explicit query values take precedence over the JSON body.
func PlaybackQuery(query url.Values, body []byte) (url.Values, error) {
	values := make(url.Values)
	var root map[string]json.RawMessage
	if len(body) > 0 {
		if err := json.Unmarshal(body, &root); err != nil {
			return nil, err
		}
	}
	for key, raw := range root {
		if strings.EqualFold(key, "DeviceProfile") {
			var profile struct{ MaxStreamingBitrate int64 }
			if json.Unmarshal(raw, &profile) == nil && profile.MaxStreamingBitrate > 0 {
				values.Set("MaxStreamingBitrate", strconv.FormatInt(profile.MaxStreamingBitrate, 10))
			}
		}
	}
	for key, raw := range root {
		canonical := playbackKey(key)
		if canonical == "" {
			continue
		}
		var value any
		decoder := json.NewDecoder(strings.NewReader(string(raw)))
		decoder.UseNumber()
		if decoder.Decode(&value) == nil {
			switch value.(type) {
			case string, bool, json.Number:
				values.Set(canonical, fmt.Sprint(value))
			}
		}
	}
	for key, value := range query {
		canonical := playbackKey(key)
		if canonical == "" {
			canonical = key
		}
		values[canonical] = append([]string(nil), value...)
	}
	return values, nil
}

func playbackKey(key string) string {
	for _, candidate := range []string{"UserId", "MediaSourceId", "PlaySessionId", "StartTimeTicks", "AudioStreamIndex", "SubtitleStreamIndex", "MaxStreamingBitrate", "VideoBitrate", "AudioBitrate", "MaxWidth", "MaxHeight", "EnableDirectPlay", "EnableDirectStream", "EnableTranscoding", "IsPlayback", "AutoOpenLiveStream", "DeviceId"} {
		if strings.EqualFold(key, candidate) {
			return candidate
		}
	}
	return ""
}

func positiveQuery(query url.Values, key string) int64 {
	n, _ := strconv.ParseInt(query.Get(key), 10, 64)
	if n < 0 {
		return 0
	}
	return n
}

func explicitlyFalse(query url.Values, key string) bool {
	return strings.EqualFold(query.Get(key), "false")
}

func needsLocalTranscode(source map[string]any, query url.Values) bool {
	if explicitlyFalse(query, "EnableTranscoding") {
		return false
	}
	info := sourceReportFromMap(source)
	if limit := positiveQuery(query, "MaxStreamingBitrate"); limit > 0 && info.Bitrate > limit {
		return true
	}
	if limit := positiveQuery(query, "VideoBitrate"); limit > 0 && info.Bitrate > limit {
		return true
	}
	if limit := positiveQuery(query, "MaxWidth"); limit > 0 && int64(info.Width) > limit {
		return true
	}
	if limit := positiveQuery(query, "MaxHeight"); limit > 0 && int64(info.Height) > limit {
		return true
	}
	if explicitlyFalse(query, "EnableDirectPlay") && explicitlyFalse(query, "EnableDirectStream") {
		return true
	}
	if boolValue(source, "SupportsDirectPlay") || boolValue(source, "SupportsDirectStream") {
		return false
	}
	// Missing flags are not evidence that direct playback is incompatible.
	_, hasDirect := source["SupportsDirectPlay"]
	_, hasStream := source["SupportsDirectStream"]
	return (hasDirect && hasStream) || stringValue(source, "TranscodingUrl") != ""
}
