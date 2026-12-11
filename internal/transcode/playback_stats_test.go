package transcode

import (
	"testing"
)

func TestMediaInfoWithStatsOwnerIsRemembered(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir()})
	m.RememberMedia("local", MediaInfo{StatsOwnerID: "stats-owner"})
	info, ok := m.MediaInfo("local")
	if !ok || info.StatsOwnerID != "stats-owner" || info.OwnerID != "" {
		t.Fatalf("statistics-only media identity discarded or changed authorization: %+v known=%t", info, ok)
	}
}

func TestPlaybackStatsSnapshotPrefersStatsOwnerWithoutChangingAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name, owner, statsOwner, want string
	}{
		{name: "force", statsOwner: "stats-owner", want: "stats-owner"},
		{name: "prefer-stats", owner: "playback-owner", statsOwner: "stats-owner", want: "stats-owner"},
		{name: "legacy-fallback", owner: "playback-owner", want: "playback-owner"},
		{name: "missing-identity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewManager(Options{TempDir: t.TempDir()})
			session, err := m.Ensure("local", Request{InputURL: "http://upstream/original", Media: MediaInfo{OwnerID: tc.owner, StatsOwnerID: tc.statsOwner}})
			if err != nil {
				t.Fatal(err)
			}
			stats := m.PlaybackStatsSnapshot()
			if len(stats) != 1 || stats[0].OwnerID != tc.want {
				t.Fatalf("statistics owner: %+v want=%q", stats, tc.want)
			}
			if session.Media.OwnerID != tc.owner {
				t.Fatalf("playback authorization changed to %q", session.Media.OwnerID)
			}
		})
	}
}

func TestPlaybackStatsSnapshotUsesLocalOutputAndStopsWithSession(t *testing.T) {
	m := NewManager(Options{TempDir: t.TempDir()})
	_, err := m.Ensure("local", Request{InputURL: "http://upstream/original", ItemID: "movie", MediaSourceID: "source", PlaySessionID: "play", Quality: OutputQuality{VideoBitrate: 3840000, AudioBitrate: 160000}, Media: MediaInfo{OwnerID: "owner", VideoCodec: "hevc", AudioCodec: "dts", Bitrate: 80000000}})
	if err != nil {
		t.Fatal(err)
	}
	stats := m.PlaybackStatsSnapshot()
	if len(stats) != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	s := stats[0]
	if s.OwnerID != "owner" || s.ItemID != "movie" || s.MediaSourceID != "source" || s.PlaySessionID != "play" || s.VideoBitrate != 3840000 || s.AudioBitrate != 160000 || !s.HasAudio {
		t.Fatalf("stats = %+v", s)
	}
	m.StopPlayback(PlaybackEvent{OwnerID: "owner", ItemID: "movie", PlaySessionID: "play"})
	if len(m.PlaybackStatsSnapshot()) != 0 {
		t.Fatal("stopped playback still has local output statistics")
	}
}
