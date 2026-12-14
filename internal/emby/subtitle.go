package emby

import (
	"net/url"
	"strconv"
	"strings"
)

// Keep source identities/codecs separate from the WebVTT rendition advertised
// to a local HLS player. External subtitle indices are not FFmpeg ordinals.
type SubtitleStreamReport struct {
	Index      int
	Ordinal    int
	Codec      string
	Language   string
	Title      string
	IsExternal bool
}

func subtitleReports(source map[string]any) ([]SubtitleStreamReport, int, bool) {
	var reports []SubtitleStreamReport
	ordinal := 0
	streams, _ := source["MediaStreams"].([]any)
	for _, raw := range streams {
		stream, ok := raw.(map[string]any)
		if !ok || !strings.EqualFold(stringValue(stream, "Type"), "Subtitle") {
			continue
		}
		index, ok := optionalIntValue(stream, "Index")
		if !ok || index < 0 {
			continue
		}
		external := boolValue(stream, "IsExternal")
		report := SubtitleStreamReport{Index: index, Ordinal: ordinal, Codec: stringValue(stream, "Codec"), Language: stringValue(stream, "Language"), Title: stringValue(stream, "DisplayTitle"), IsExternal: external}
		if external {
			report.Ordinal = -1
		} else {
			ordinal++
		}
		reports = append(reports, report)
	}
	index, ok := optionalIntValue(source, "DefaultSubtitleStreamIndex")
	return reports, index, ok
}

func rewriteLocalMOVTextSubtitles(source map[string]any, localURL string) {
	parsed, err := url.Parse(localURL)
	if err != nil {
		return
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "master.m3u8") + "subtitles.m3u8"
	streams, _ := source["MediaStreams"].([]any)
	for _, raw := range streams {
		stream, ok := raw.(map[string]any)
		if !ok || !strings.EqualFold(stringValue(stream, "Type"), "Subtitle") || boolValue(stream, "IsExternal") {
			continue
		}
		codec := strings.ToLower(stringValue(stream, "Codec"))
		if codec != "mov_text" && codec != "tx3g" {
			continue
		}
		index, ok := optionalIntValue(stream, "Index")
		if !ok || index < 0 {
			continue
		}
		query := parsed.Query()
		query.Set("SubtitleStreamIndex", strconv.Itoa(index))
		parsed.RawQuery = query.Encode()
		stream["Codec"] = "webvtt"
		stream["DeliveryMethod"] = "Hls"
		stream["DeliveryFormat"] = "vtt"
		stream["DeliveryUrl"] = parsed.String()
	}
}
