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
- `buffer_pause_seconds`, `buffer_resume_seconds`, and `segment_retention_seconds`: output buffering and cleanup.
- Client `mode: "auto"`: follow playback quality requests. `"force"` or an omitted mode retains forced encoding.
- Client `expose_local_transcoding: true`: advertise the NAS's transcoding and quality selection capability to that client.

The upstream must permit access to the original media. Its original bitrate still determines the bandwidth required from the server to the NAS. Actual Android client menus, N5105 hardware encoding, subtitles and HDR need device testing.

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
