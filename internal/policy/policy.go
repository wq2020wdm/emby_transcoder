package policy

import (
	"net/http"
	"strings"

	"emby-transcoder/internal/config"
)

type Result struct {
	Enabled                bool
	ProfileName            string
	Mode                   string
	ExposeLocalTranscoding bool
}

func ShouldTranscode(headers http.Header, profiles []config.ClientProfile) Result {
	haystack := strings.ToLower(strings.Join([]string{
		headers.Get("User-Agent"),
		headers.Get("X-Emby-Authorization"),
		headers.Get("X-MediaBrowser-Token"),
		headers.Get("Authorization"),
		headers.Get("X-Emby-Client"),
	}, "\n"))

	for _, profile := range profiles {
		for _, needle := range profile.Match {
			needle = strings.ToLower(strings.TrimSpace(needle))
			if needle == "*" {
				return profileResult(profile)
			}
			if needle != "" && strings.Contains(haystack, needle) {
				return profileResult(profile)
			}
		}
	}
	return Result{}
}

func profileResult(profile config.ClientProfile) Result {
	return Result{Enabled: profile.Transcode, ProfileName: profile.Name, Mode: profile.Mode, ExposeLocalTranscoding: profile.ExposeLocalTranscoding}
}
