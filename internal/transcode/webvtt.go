package transcode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// FFmpeg's WebVTT HLS muxer writes a spanning cue only to its first file.
// Reconstruct each response from finalized, playlist-published cue files, using
// absolute cue times (output_ts_offset already aligns them with MPEG-TS).
type vttCue struct {
	start, end int64
	block      string
}

func normalizedVTT(s *Session, name string) ([]byte, error) {
	target, ok := subtitleIndexFromName(name)
	if !ok {
		return nil, errors.New("invalid subtitle name")
	}
	manifest, err := os.ReadFile(filepath.Join(s.Dir, "master_vtt.m3u8"))
	if err != nil {
		return nil, err
	}
	start := int64(target) * sessionSegmentTicks(s)
	end := start + sessionSegmentTicks(s)
	cursor := s.StartTimeTicks
	var duration int64
	published := false
	var names []string
	for _, raw := range strings.Split(string(manifest), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "#EXTINF:") {
			value, _, _ := strings.Cut(strings.TrimPrefix(line, "#EXTINF:"), ",")
			d, e := time.ParseDuration(value + "s")
			if e != nil || d <= 0 {
				return nil, errors.New("invalid subtitle duration")
			}
			duration = durationToTicks(d)
		} else if line != "" && !strings.HasPrefix(line, "#") {
			index, valid := subtitleIndexFromName(line)
			if !valid {
				return nil, errors.New("invalid subtitle playlist URI")
			}
			if index <= target {
				names = append(names, line)
			}
			if line == name {
				published = true
				if s.Media.RunTimeTicks <= 0 {
					if duration <= 0 {
						return nil, errors.New("missing subtitle duration")
					}
					start, end = cursor, cursor+duration
				}
			}
			cursor += duration
			duration = 0
		}
	}
	if !published {
		return nil, errors.New("subtitle is not published")
	}
	var cues []vttCue
	seen := map[string]bool{}
	for _, source := range names {
		data, e := os.ReadFile(filepath.Join(s.Dir, source))
		if os.IsNotExist(e) && source != name {
			continue
		} // expired companion
		if e != nil {
			return nil, e
		}
		parsed, e := parseVTTCues(data)
		if e != nil {
			return nil, e
		}
		for _, cue := range parsed {
			if cue.start < end && cue.end > start && !seen[cue.block] {
				cues = append(cues, cue)
				seen[cue.block] = true
			}
		}
	}
	sort.SliceStable(cues, func(i, j int) bool { return cues[i].start < cues[j].start })
	var body strings.Builder
	body.WriteString("WEBVTT\nX-TIMESTAMP-MAP=LOCAL:00:00:00.000,MPEGTS:0\n\n")
	for _, cue := range cues {
		body.WriteString(cue.block)
		body.WriteString("\n\n")
	}
	return []byte(body.String()), nil
}

func parseVTTCues(data []byte) ([]vttCue, error) {
	text := strings.TrimPrefix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\ufeff")
	if !strings.HasPrefix(text, "WEBVTT\n") {
		return nil, errors.New("invalid WebVTT header")
	}
	var cues []vttCue
	for _, block := range strings.Split(text, "\n\n") {
		block = strings.Trim(block, "\n")
		lines := strings.Split(block, "\n")
		timing := -1
		for i := 0; i < len(lines) && i < 2; i++ {
			if strings.Contains(lines[i], " --> ") {
				timing = i
				break
			}
		}
		if timing < 0 {
			continue
		}
		fields := strings.Fields(lines[timing])
		if len(fields) < 3 || fields[1] != "-->" {
			return nil, errors.New("invalid WebVTT cue")
		}
		start, e1 := vttTimestampTicks(fields[0])
		end, e2 := vttTimestampTicks(fields[2])
		if e1 != nil || e2 != nil || end <= start {
			return nil, errors.New("invalid WebVTT cue timestamps")
		}
		cues = append(cues, vttCue{start: start, end: end, block: block})
	}
	return cues, nil
}

func vttTimestampTicks(raw string) (int64, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return 0, errors.New("invalid WebVTT timestamp")
	}
	var hours int64
	if len(parts) == 3 {
		h, err := strconv.ParseInt(parts[0], 10, 32)
		if err != nil || h < 0 {
			return 0, errors.New("invalid WebVTT hours")
		}
		hours = h
		parts = parts[1:]
	}
	minutes, e1 := strconv.Atoi(parts[0])
	seconds := strings.Split(parts[1], ".")
	if e1 != nil || minutes < 0 || minutes > 59 || len(seconds) != 2 || len(seconds[1]) != 3 {
		return 0, errors.New("invalid WebVTT timestamp")
	}
	sec, e2 := strconv.Atoi(seconds[0])
	ms, e3 := strconv.Atoi(seconds[1])
	if e2 != nil || e3 != nil || sec < 0 || sec > 59 || ms < 0 || ms > 999 {
		return 0, errors.New("invalid WebVTT timestamp")
	}
	// ParseDuration checks overflow instead of allowing large hours to wrap ticks.
	d, err := time.ParseDuration(fmt.Sprintf("%dh%dm%ds%dms", hours, minutes, sec, ms))
	if err != nil {
		return 0, err
	}
	return durationToTicks(d), nil
}
