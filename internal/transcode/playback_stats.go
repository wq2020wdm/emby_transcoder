package transcode

// PlaybackStats is an immutable projection for Emby's session statistics. Rates
// are encoder targets, not measured bandwidth or the original media bitrate.
type PlaybackStats struct {
	OwnerID          string
	ItemID           string
	MediaSourceID    string
	PlaySessionID    string
	VideoBitrate     int64
	AudioBitrate     int64
	HasAudio         bool
	HardwarePipeline string
}

// PlaybackStatsSnapshot never exposes live Session pointers or extends their
// lifetime. An ended/stopped/reaped session disappears from the next snapshot.
func (m *Manager) PlaybackStatsSnapshot() []PlaybackStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]PlaybackStats, 0, len(m.sessions))
	for _, session := range m.sessions {
		hasAudio := session.Media.AudioCodec != "" || len(session.Media.AudioStreams) > 0
		audioBitrate := int64(0)
		if hasAudio {
			audioBitrate = session.Quality.AudioBitrate
			if audioBitrate == 0 {
				audioBitrate = 160000
			}
		}
		owner := session.Media.StatsOwnerID
		if owner == "" {
			owner = session.Media.OwnerID
		}
		result = append(result, PlaybackStats{
			OwnerID: owner, ItemID: session.ItemID,
			MediaSourceID: session.MediaSourceID, PlaySessionID: session.PlaySessionID,
			VideoBitrate: session.Quality.VideoBitrate, AudioBitrate: audioBitrate,
			HasAudio: hasAudio, HardwarePipeline: session.HardwarePipeline,
		})
	}
	return result
}
