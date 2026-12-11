# Docker deployment

The container proxies one upstream Emby server and performs local FFmpeg transcoding on demand.

For fnOS and Intel N5105, use [the deployment guide](../docs/client-quality.md) and `docker-compose.fnos.yml`. For a generic deployment, edit `config/config.json` and run from this directory:

```sh
mkdir -p data/transcode
docker compose up -d --build
docker compose logs -f
```

Set the single `upstream.url` before startup. Set `hardware_acceleration: true` and map `/dev/dri` for VAAPI, or use software encoding. Generated HLS segments are stored in `data/transcode` and removed as sessions end or old segments expire.

The dashboard at `/emby_transcoder` requires `server.dashboard_password` and shows encoding and HLS output status. The generic Compose mounts configuration writable for dashboard editing. The fnOS Compose uses a read-only local configuration; edit that file on the NAS and restart the container.

GitHub Actions builds an importable `emby-transcoder-linux-amd64` artifact. After extracting it:

```sh
docker load -i emby-transcoder.tar
docker compose up -d --no-build
```

To stop:

```sh
docker compose down
```
