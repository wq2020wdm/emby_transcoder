package transcode

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const subtitleGenerationQuery = "sbGeneration"

// An explicit malformed selection disables subtitles instead of accidentally
// selecting stream zero or falling back to the media's default subtitle.
func subtitleSelectionFromQuery(rawQuery string) (int, bool) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		// URL.Query silently drops malformed fields. Do not mistake an invalid
		// explicit selection for absence and reactivate the default track.
		for _, field := range strings.Split(rawQuery, "&") {
			rawKey, _, _ := strings.Cut(field, "=")
			key, _ := url.QueryUnescape(rawKey)
			if key == "SubtitleStreamIndex" {
				return -1, true
			}
		}
	}
	values, present := q["SubtitleStreamIndex"]
	if !present {
		return 0, false
	}
	if len(values) != 1 {
		return -1, true
	}
	index, err := strconv.Atoi(values[0])
	if err != nil || strconv.Itoa(index) != values[0] {
		return -1, true
	}
	return index, true
}

func selectedMOVText(info MediaInfo, index int, has bool) (SubtitleStreamInfo, bool) {
	if !has || index < 0 {
		return SubtitleStreamInfo{}, false
	}
	for _, stream := range info.SubtitleStreams {
		codec := strings.ToLower(strings.TrimSpace(stream.Codec))
		if stream.Index == index && !stream.IsExternal && stream.Ordinal >= 0 && (codec == "mov_text" || codec == "tx3g") {
			return stream, true
		}
	}
	return SubtitleStreamInfo{}, false
}

// serveSubtitleHLS intercepts only the MOV_TEXT master and its child resources.
// In particular, child requests never call Ensure or the upstream URL resolver.
func (h Handler) serveSubtitleHLS(w http.ResponseWriter, r *http.Request, id, name string) bool {
	var session *Session
	if name == "master.m3u8" {
		info, _ := h.Manager.MediaInfo(id)
		req := requestFromHTTP(id, "", r)
		index, has := req.SubtitleStreamIndex, req.HasSubtitleStreamIndex
		if !has && info.HasDefaultSubtitleStream {
			index, has = info.DefaultSubtitleStreamIndex, true
		}
		if _, ok := selectedMOVText(info, index, has); !ok {
			return false
		}
		var err error
		session, err = h.ensureFromRequest(id, r)
		if err != nil {
			h.writeEnsureError(w, id, err)
			return true
		}
		if session == nil {
			http.Error(w, "session unavailable", http.StatusBadGateway)
			return true
		}
		view, current := h.Manager.subtitleSessionSnapshot(session)
		if !current {
			http.Error(w, "subtitle generation is gone", http.StatusGone)
			return true
		}
		if !waitForFile(r.Context(), sessionSegmentPath(view, view.SegmentStartIndex), h.startupWait(), func() bool { return h.Manager.touchCurrentSession(session) }) {
			http.Error(w, "first segment is not ready", http.StatusGatewayTimeout)
			return true
		}
		subtitle, _ := selectedMOVText(view.Media, view.SubtitleStreamIndex, view.HasSubtitleStreamIndex)
		query := subtitleChildQuery(view, r.URL.Query())
		title := subtitle.Title
		if title == "" {
			title = "Subtitles"
		}
		bandwidth := view.Quality.VideoBitrate + view.Quality.AudioBitrate
		if bandwidth <= 0 {
			bandwidth = view.Media.Bitrate
		}
		if bandwidth <= 0 {
			bandwidth = 8000000
		}
		body := fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:6\n#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"subs\",NAME=\"%s\",LANGUAGE=\"%s\",DEFAULT=YES,AUTOSELECT=YES,URI=\"subtitles.m3u8?%s\"\n#EXT-X-STREAM-INF:BANDWIDTH=%d,SUBTITLES=\"subs\"\nvideo.m3u8?%s\n", hlsAttribute(title), hlsAttribute(subtitle.Language), query, bandwidth, query)
		writeHLS(w, body)
		return true
	}
	isVTT := strings.HasSuffix(name, ".vtt")
	if name != "video.m3u8" && name != "subtitles.m3u8" && !isVTT {
		return false
	}
	// The initial DeliveryUrl may be unbound; every generated child is bound.
	session = h.Manager.currentSubtitleSession(id, r, name != "subtitles.m3u8")
	if session == nil {
		http.Error(w, "subtitle generation is gone", http.StatusGone)
		return true
	}
	if !h.Manager.beginSubtitleWait(session) {
		http.Error(w, "subtitle generation is gone", http.StatusGone)
		return true
	}
	defer h.Manager.endSubtitleWait(session)
	view, current := h.Manager.subtitleSessionSnapshot(session)
	if !current {
		http.Error(w, "subtitle generation is gone", http.StatusGone)
		return true
	}
	query := subtitleChildQuery(view, r.URL.Query())
	if isVTT {
		if index, ok := subtitleIndexFromName(name); !ok {
			http.NotFound(w, r)
			return true
		} else if index < view.SegmentStartIndex {
			http.Error(w, "subtitle segment is gone", http.StatusGone)
			return true
		}
		if !waitForReady(r.Context(), h.startupWait(), func() bool { return publishedVTT(view, name) }, func() bool { return h.Manager.touchSubtitleSession(session) }) {
			if !h.Manager.isCurrentSession(session) {
				http.Error(w, "subtitle generation is gone", http.StatusGone)
			} else {
				http.Error(w, "subtitle is not ready", http.StatusGatewayTimeout)
			}
			return true
		}
		data, err := normalizedVTT(view, name)
		if err != nil {
			http.Error(w, "subtitle unavailable", http.StatusBadGateway)
			return true
		}
		if !h.Manager.isCurrentSession(session) {
			http.Error(w, "subtitle generation is gone", http.StatusGone)
			return true
		}
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
		return true
	}
	nativeName := "master.m3u8"
	if name == "subtitles.m3u8" {
		nativeName = "master_vtt.m3u8"
	}
	if !waitForFile(r.Context(), filepath.Join(view.Dir, nativeName), h.startupWait(), func() bool { return h.Manager.touchSubtitleSession(session) }) {
		if !h.Manager.isCurrentSession(session) {
			http.Error(w, "subtitle generation is gone", http.StatusGone)
		} else {
			http.Error(w, "playlist is not ready", http.StatusGatewayTimeout)
		}
		return true
	}
	if playlist, ok := GrowingMediaPlaylist(view.Media, sessionSegmentTicks(view), query, view.SegmentStartIndex, 1); ok {
		if name == "subtitles.m3u8" {
			playlist = subtitlePlaylist(playlist)
		}
		writeHLS(w, playlist)
		return true
	}
	// Unknown duration: retain FFmpeg's real media timelines. Never invent a VOD
	// duration or accept native arbitrary/remote URIs into the local auth tree.
	data, err := os.ReadFile(filepath.Join(view.Dir, nativeName))
	if err != nil {
		http.Error(w, "playlist unavailable", http.StatusBadGateway)
		return true
	}
	var out strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			_, video := segmentIndexFromName(line)
			_, subtitle := subtitleIndexFromName(line)
			if (name == "video.m3u8" && !video) || (name == "subtitles.m3u8" && !subtitle) {
				http.Error(w, "invalid native playlist", http.StatusBadGateway)
				return true
			}
			line += "?" + query
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	writeHLS(w, out.String())
	return true
}

func (m *Manager) currentSubtitleSession(id string, r *http.Request, requireGeneration bool) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil {
		return nil
	}
	q := r.URL.Query()
	raw := q.Get(subtitleGenerationQuery)
	if q.Has(subtitleGenerationQuery) || requireGeneration {
		if len(q[subtitleGenerationQuery]) != 1 || raw != strconv.FormatUint(subtitleEpoch(s), 10) {
			return nil
		}
	}
	req := requestFromHTTP(id, "", r)
	if !req.HasSubtitleStreamIndex || req.SubtitleStreamIndex != s.SubtitleStreamIndex || !s.HasSubtitleStreamIndex {
		return nil
	}
	if s.PlaySessionID != "" && req.PlaySessionID != s.PlaySessionID {
		return nil
	}
	if _, ok := selectedMOVText(s.Media, s.SubtitleStreamIndex, s.HasSubtitleStreamIndex); !ok {
		return nil
	}
	return s
}

// Only activity is refreshed: subtitle prefetch cannot advance the video window,
// playback position, retention, or LastMediaAccess. Identity is checked atomically.
func (m *Manager) beginSubtitleWait(s *Session) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s == nil || m.sessions[s.ID] != s {
		return false
	}
	s.pendingSubtitleWaits++
	s.LastAccess = time.Now()
	return true
}

func (m *Manager) endSubtitleWait(s *Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.pendingSubtitleWaits--
}

func (m *Manager) touchSubtitleSession(s *Session) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s == nil || m.sessions[s.ID] != s {
		return false
	}
	s.LastAccess = time.Now()
	return true
}

func publishedVTT(s *Session, name string) bool {
	manifest, err := os.ReadFile(filepath.Join(s.Dir, "master_vtt.m3u8"))
	if err != nil {
		return false
	}
	listed := false
	for _, line := range strings.Split(string(manifest), "\n") {
		if strings.TrimSpace(line) == name {
			listed = true
			break
		}
	}
	if !listed {
		return false
	}
	data, err := os.ReadFile(filepath.Join(s.Dir, name))
	return err == nil && (strings.HasPrefix(string(data), "WEBVTT\n") || strings.HasPrefix(string(data), "WEBVTT\r\n"))
}

func (m *Manager) isCurrentSession(s *Session) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return s != nil && m.sessions[s.ID] == s
}

func subtitleChildQuery(s *Session, q url.Values) string {
	q.Set(subtitleGenerationQuery, strconv.FormatUint(subtitleEpoch(s), 10))
	q.Set("SubtitleStreamIndex", strconv.Itoa(s.SubtitleStreamIndex))
	if s.PlaySessionID != "" {
		q.Set("PlaySessionId", s.PlaySessionID)
	}
	return q.Encode()
}

func hlsAttribute(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func writeHLS(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(body))
}

func subtitlePlaylist(video string) string {
	lines := strings.Split(video, "\n")
	for i, line := range lines {
		name, query, _ := strings.Cut(line, "?")
		if index, ok := segmentIndexFromName(name); ok {
			lines[i] = fmt.Sprintf("master%d.vtt?%s", index, query)
		}
	}
	return strings.Join(lines, "\n")
}

func subtitleIndexFromName(name string) (int, bool) {
	if !strings.HasPrefix(name, "master") || !strings.HasSuffix(name, ".vtt") {
		return 0, false
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(name, "master"), ".vtt")
	index, err := strconv.Atoi(raw)
	return index, err == nil && index >= 0 && strconv.Itoa(index) == raw
}
