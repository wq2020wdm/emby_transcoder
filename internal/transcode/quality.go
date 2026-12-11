package transcode

import (
	"net/url"
	"strconv"
)

// OutputQuality describes the requested output, separate from the original
// stream URL so a quality change restarts FFmpeg even when the input is stable.
type OutputQuality struct {
	VideoBitrate int64
	AudioBitrate int64
	MaxWidth     int
	MaxHeight    int
}

func qualityFromQuery(query url.Values) OutputQuality {
	positive := func(key string, max int64) int64 {
		n, _ := strconv.ParseInt(query.Get(key), 10, 64)
		if n < 0 {
			return 0
		}
		if n > max {
			return max
		}
		return n
	}
	q := OutputQuality{
		VideoBitrate: positive("VideoBitrate", 200_000_000),
		AudioBitrate: positive("AudioBitrate", 160_000),
		MaxWidth:     int(positive("MaxWidth", 1920)),
		MaxHeight:    int(positive("MaxHeight", 1080)),
	}
	if total := positive("MaxStreamingBitrate", 200_000_000); total > 0 {
		if q.AudioBitrate == 0 {
			q.AudioBitrate = 160_000
		}
		if q.AudioBitrate > total/5 {
			q.AudioBitrate = total / 5
		}
		if q.VideoBitrate == 0 || q.VideoBitrate > total-q.AudioBitrate {
			q.VideoBitrate = total - q.AudioBitrate
		}
	}
	return q
}

func (q OutputQuality) dimensions(info MediaInfo) (int, int) {
	w, h := maxTranscodeWidth, maxTranscodeHeight
	if q.MaxWidth > 0 && q.MaxWidth < w {
		w = q.MaxWidth
	}
	if q.MaxHeight > 0 && q.MaxHeight < h {
		h = q.MaxHeight
	}
	if info.Width > 0 && info.Width < w {
		w = info.Width
	}
	if info.Height > 0 && info.Height < h {
		h = info.Height
	}
	if w < 2 {
		w = 2
	}
	if h < 2 {
		h = 2
	}
	return w - w%2, h - h%2
}
