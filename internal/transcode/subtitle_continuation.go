package transcode

import (
	"net/http"
	"time"
)

// subtitleSessionSnapshot copies all rendering inputs under the manager lock.
// The original pointer is retained separately for lifetime/identity checks; no
// manager lock is held during file IO, normalization, or HTTP waits.
func (m *Manager) subtitleSessionSnapshot(s *Session) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s == nil || m.sessions[s.ID] != s {
		return nil, false
	}
	snapshot := *s
	snapshot.Media.AudioStreams = append([]AudioStreamInfo(nil), s.Media.AudioStreams...)
	snapshot.Media.SubtitleStreams = append([]SubtitleStreamInfo(nil), s.Media.SubtitleStreams...)
	return &snapshot, true
}

// subtitleEpoch identifies a client rendition; GenerationID identifies only an
// encoder and its temporary directory. Only an internally bound video seek can
// inherit an epoch. A new master/selection has a new epoch.
func subtitleEpoch(s *Session) uint64 {
	if s.SubtitleGenerationID != 0 {
		return s.SubtitleGenerationID
	}
	return s.GenerationID
}

func sameSubtitleRendition(s *Session, r Request) bool {
	source := r.MediaSourceID
	if source == "" {
		source = r.Media.SourceID
	}
	_, selected := selectedMOVText(s.Media, s.SubtitleStreamIndex, s.HasSubtitleStreamIndex)
	return selected && s.Quality == r.Quality && s.AudioStreamIndex == r.AudioStreamIndex &&
		s.SubtitleStreamIndex == r.SubtitleStreamIndex && s.HasSubtitleStreamIndex == r.HasSubtitleStreamIndex &&
		s.PlaySessionID == r.PlaySessionID && s.ItemID == r.ItemID && s.MediaSourceID == source &&
		s.Media.ItemID == r.Media.ItemID && s.Media.SourceID == r.Media.SourceID &&
		s.Media.OwnerID == r.Media.OwnerID && s.Media.StatsOwnerID == r.Media.StatsOwnerID &&
		segmentInputCompatible(s.InputURL, r.InputURL)
}

// Reuse checks and playback activity are bound to exactly the expected encoder,
// never a newer session looked up by reusable ID after a slow URL resolver.
func (m *Manager) reuseSubtitleSegment(s *Session, r Request, index int, name string) (*Session, error) {
	m.mu.Lock()
	if m.sessions[s.ID] != s || subtitleEpoch(s) != r.subtitleEpoch || !sameSubtitleRendition(s, r) {
		m.mu.Unlock()
		return nil, ErrSubtitleGenerationGone
	}
	if !fileExists(sessionSegmentPath(s, index)) && (sessionProcessDone(s) || !segmentReusable(s, index, name)) {
		m.mu.Unlock()
		return nil, nil
	}
	now := time.Now()
	s.LastAccess = now
	s.LastMediaAccess = now
	if index > s.HighestSegmentSeen {
		s.HighestSegmentSeen = index
	}
	action, apply := m.bufferActionLocked(s)
	m.mu.Unlock()
	if apply {
		m.applyBufferAction(action)
	}
	return s, nil
}

func (h Handler) sessionForSubtitleSegment(s *Session, index int, name string, r *http.Request) (*Session, error) {
	view, current := h.Manager.subtitleSessionSnapshot(s)
	if !current {
		return nil, ErrSubtitleGenerationGone
	}
	segmentReq := requestWithSegmentStart(r, index, sessionSegmentTicks(view))
	req := requestFromHTTP(view.ID, "", segmentReq)
	req.SegmentRequest = true
	req.SegmentStartIndex = index
	req.SegmentTicks = sessionSegmentTicks(view)
	// The original playlist's StartTimeTicks remains in all child URLs. It is
	// not a new seek command and must not undo a later TS-driven continuation.
	req.RequestedStartTimeTicks = req.StartTimeTicks
	req.Media = view.Media
	req.subtitleContinuation = s
	req.subtitleEpoch = subtitleEpoch(view)
	if current, err := h.Manager.reuseSubtitleSegment(s, req, index, name); current != nil || err != nil {
		return current, err
	}
	if h.InputURLForID != nil {
		req.InputURL = h.InputURLForID(view.ID, segmentReq)
	}
	return h.Manager.Ensure(view.ID, req)
}
