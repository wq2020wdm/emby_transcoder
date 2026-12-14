# Emby-Transcoder

[中文](README.md)

Proxy a single Emby server through a NAS and use local FFmpeg transcoding when the client selects a lower playback quality. Authentication, libraries, artwork, search and watch history remain on the upstream server. A normal user access token is sufficient; an administrator API key is not required.

## Playback

- Preserve direct playback when the source and selected quality are compatible.
- Convert locally to H.264/AAC/HLS when the requested bitrate/resolution is lower or direct playback is incompatible.
- Restart FFmpeg at the requested position when output quality changes.
- Release local encoding when playback stops or switches back to direct playback.
- Browsing libraries and requesting PlaybackInfo does not start FFmpeg.

Configure one `upstream.url`. FFmpeg reads the original stream directly, preserving signed original URLs and ordinary upstream HTTP redirects.

## Docker on fnOS / N5105

See the [deployment and validation guide](docs/client-quality.md). From the repository root:

```sh
cp docker/config/fnos.example.json docker/config/config.local.json
mkdir -p docker/data/transcode
```

Set `upstream.url` to your Emby server in the local configuration. Check the Intel render device path and run:

```sh
docker compose -f docker/docker-compose.fnos.yml up -d --build
```

Manually add `http://NAS-IP:8097` in the Android Emby app and sign in with the original account. The fnOS template enables VAAPI through `/dev/dri` and allows one concurrent transcode session. Alternatively, import `emby-transcoder.tar` from the branch's GitHub Actions artifact with `docker load`, then start Compose with `--no-build`.

## Configuration

See [config.example.json](config.example.json).

- `upstream.url`: the single upstream server.
- `transcode.hardware_acceleration` and `hardware_device`: VAAPI device configuration.
- `transcode.max_sessions`: the local encoding session limit.
- `transcode.temp_dir`: generated HLS storage.
- `transcode.segment_seconds`: HLS segment duration.
- `transcode.startup_wait_seconds`: maximum wait for the first segment, playlist, or requested segment. Defaults to 90 seconds; accepts integers from 1 to 300. Older configurations that omit it inherit the default. Restart the service after changing it.
- `buffer_pause_seconds`, `buffer_resume_seconds`, and `segment_retention_seconds`: output buffering and cleanup.
- Client `mode: "auto"`: follow playback quality requests. `"force"` or an omitted mode retains forced encoding.
- Client `expose_local_transcoding: true`: advertise the NAS's transcoding and quality selection capability to that client.

The upstream must permit access to the original media. Its original bitrate still determines the bandwidth required from the server to the NAS. Actual Android client menus, N5105 hardware encoding, subtitles and HDR need device testing.

### Startup waits and timeouts

A slow upstream or large MP4 `moov` metadata can delay FFmpeg's first segment beyond 20 seconds. The longer wait prevents an early proxy 504; it does not accelerate upstream downloads, probing, or encoding. Requests return as soon as the file is ready, and client cancellation interrupts the wait. Pending media requests count as session activity so idle cleanup does not end them prematurely.

Clients, outer reverse proxies, and gateways may enforce shorter timeouts. Configure those layers to allow enough time as well; this setting cannot override their limits.

### Embedded MOV_TEXT subtitles

During local transcoding, the selected embedded `mov_text` / `tx3g` track is converted into an HLS WebVTT rendition using the same FFmpeg input and process as video. No subtitle burn-in or second whole-media extraction is used. The upstream default is respected; `SubtitleStreamIndex=-1` explicitly disables subtitles.

- A real HLS master references separate video and subtitle playlists, preserving authentication and playback identity on child resources.
- Spanning cues and video-segment-only seeks are supported. A new playback configuration, subtitle change, or explicit subtitle disable invalidates old rendition links.
- External SRT retains upstream delivery. Direct playback metadata is unchanged. Other embedded formats such as ASS and PGS are outside this feature's scope; no OCR or automatic burn-in is performed.
- Automated tests cover real MP4/MOV_TEXT encoding, spanning cues, forward/backward seeks, ownership, stale links, and races. The NAS's existing FFmpeg image and full VAAPI path were exercised. Actual Android subtitle controls and sustained client playback still need device validation. Arbitrary variable-frame-rate sources are not guaranteed mathematically exact alignment with the synthetic segment grid.

## Dashboard

Set `server.dashboard_password` and open `/emby_transcoder`. The dashboard shows encoding speed, HLS upload rate, sent bytes and output buffer status. It supports Chinese/English, configuration editing and service restart. Editing requires a writable configuration mount; the fnOS template mounts configuration read-only.

## Development

```sh
go test -race ./...
go vet ./...
go build ./cmd/emby-transcoder
```

With FFmpeg and ffprobe installed, tests include real encoding and output quality changes. GPU validation requires a suitable NAS host.

## License

Apache License 2.0, retaining upstream copyright. Debian, FFmpeg and VAAPI components in the container retain their respective licenses.
