# Emby-Transcoder

[English](README.en.md)

在 NAS 上代理一个 Emby 服务器，并按客户端的画质选择使用本机 FFmpeg 转码。媒体库、海报、搜索、登录和观看记录继续由上游 Emby 提供，无需管理员 API Key。

```text
Emby 客户端 → NAS 代理 → 一个上游 Emby
                 │
                 └→ 原始媒体流 → FFmpeg → 本地 HLS → 客户端
```

## 播放方式

- 原画且设备支持源格式：保留直放路径。
- 客户端请求较低码率或分辨率，或直放不兼容：NAS 转码成 H.264/AAC/HLS。
- 播放中切换画质：按请求的播放位置重建转码任务。
- 切回直放或停止播放：释放本地转码进程。
- 浏览媒体库和详情页不会启动 FFmpeg。

服务只配置一个 `upstream.url`。FFmpeg 直接读取该入口提供的原始媒体流；保留上游返回的签名原始地址及正常 HTTP 重定向。

## 飞牛 / N5105 部署

详见 [安卓客户端画质切换与飞牛部署](docs/client-quality.md)。在仓库根目录执行：

```sh
cp docker/config/fnos.example.json docker/config/config.local.json
mkdir -p docker/data/transcode
```

编辑 `docker/config/config.local.json`，把 `upstream.url` 改为你的 Emby 地址，然后启动：

```sh
docker compose -f docker/docker-compose.fnos.yml up -d --build
```

安卓官方 Emby 客户端手动添加 `http://NAS局域网IP:8097`，用原来的账号登录。硬件转码需将 `/dev/dri` 映射到容器，并正确配置 `hardware_device`；飞牛示例启用 VAAPI，限制同时运行一个转码会话。

也可以从本分支 GitHub Actions 下载 `emby-transcoder-linux-amd64` 构建产物，解压后用 `docker load -i emby-transcoder.tar` 导入，再运行上述 Compose 命令并将 `--build` 换成 `--no-build`。

## 配置

完整示例见 [config.example.json](config.example.json)。

- `upstream.url`：唯一的上游服务器地址。
- `transcode.hardware_acceleration`：启用 Intel/AMD VAAPI。容器启动时验证设备和编码器。
- `transcode.max_sessions`：本地转码会话上限。
- `transcode.temp_dir`：本地 HLS 分片目录。
- `transcode.segment_seconds`：HLS 分片时长。
- `transcode.startup_wait_seconds`：等待首片、播放列表或请求分片就绪的上限，默认 90 秒，接受 1–300 的整数；旧配置省略此项时自动使用默认值。修改后重启服务。
- `transcode.buffer_pause_seconds` / `buffer_resume_seconds`：转码领先播放位置的暂停和恢复阈值。
- `transcode.segment_retention_seconds`：播放位置之前保留分片的时长。
- 客户端 `mode: "auto"`：按请求选择直放或 NAS 转码；`mode: "force"` 或省略模式时强制使用 NAS 转码。
- 客户端 `expose_local_transcoding: true`：向该客户端声明 NAS 提供转码及画质选择能力。

上游必须允许你的账号读取原始媒体；NAS 到上游仍需要原始流的带宽。真实安卓客户端菜单行为、N5105 核显、字幕与 HDR 需要实机验证，参见部署文档中的验证步骤和限制。

### 首片等待与超时

较慢的上游或较大的 MP4 `moov` 元数据可能让 FFmpeg 在 20 秒之后才产出首片。延长等待上限只避免代理过早返回 504，不会加快上游下载、探测或编码；文件就绪后立即响应，客户端断开会及时结束等待。等待中的请求视为会话活动，不会因默认空闲清理而提前终止。

客户端、外层反向代理或网关可能有更短的超时；它们也必须允许足够长的首片等待，调整本配置不能覆盖这些限制。参见[部署验证说明](docs/client-quality.md#首片等待与超时)。

### 客户端重开后绕回上游地址

设置 `server.public_url` 为客户端实际使用的 relay 地址。代理会在 `/System/Info` 与 `/System/Info/Public`（含 `/emby`、`/mediabrowser` 前缀）的成功 JSON 响应中，将 `LocalAddress`、`WanAddress`、`LocalAddresses`、`RemoteAddresses` 统一公布为该入口；匿名与登录后的请求都适用，服务器 ID、账号及令牌保持不变。未设置此项时保留上游响应，不会使用任意请求 Host 覆盖发现地址。

旧版已经缓存了上游地址的客户端，更新后先删除本地服务器记录，再手动添加 relay 地址并登录；这不等于删除上游账号。不要把同一上游服务器的原站地址和 relay 地址当成两个独立服务器反复添加：它们仍使用同一个服务器 ID。Android 客户端关闭重开后的实际行为仍需设备验证。

### 客户端媒体统计

本地转码播放时，代理会在当前客户端的 `/Sessions` 响应里补充 H.264/AAC、HLS、编码目标码率和已知的 VAAPI 加速信息。原片的编码、音轨与码率仍保留，客户端可同时显示「原始媒体 → 转码输出」。这里只修改与请求令牌、设备及正在播放的媒体匹配的本地会话，不改上游媒体库或其他设备的会话。

显示的码率是本地编码目标，不是实时网络吞吐；未设置固定视频码率时不伪造输出码率。官方客户端的统计可能缓存约 10 秒，切换画质后需稍等刷新。

### 内嵌 MOV_TEXT 字幕

本地转码时，选中的内嵌 `mov_text` / `tx3g` 字幕与视频共用同一 FFmpeg 输入和进程，转换为独立的 HLS WebVTT 字幕轨，不使用字幕烧录，也不额外完整下载媒体来提取字幕。字幕默认索引由上游提供；显式 `SubtitleStreamIndex=-1` 关闭字幕。

- 返回真正的 HLS master，以及视频和字幕子播放列表；子资源保留客户端鉴权及播放身份。
- 支持跨分片字幕和仅通过视频分片请求触发的前后拖动；切换字幕、关闭字幕或建立新播放配置会使旧字幕链接失效。
- 外置 SRT 保持上游交付方式；直放时不改字幕元数据。ASS、PGS 等其他内嵌格式不在本功能支持范围内，不做 OCR 或自动烧录。
- 自动化验证覆盖真实 MP4/MOV_TEXT、跨片 cue、前后 seek、错误身份、过期链接及并发 race；已在 NAS 原 FFmpeg 镜像和 VAAPI 全硬解路径验证。Android 真机的字幕菜单、关闭/换轨和持续播放仍需客户端实测。任意可变帧率源的分片边界不保证与合成网格数学精确一致。

## 状态后台

设置 `server.dashboard_password` 后访问 `/emby_transcoder`。后台显示转码速度、HLS 发送速率、发送量、播放缓冲，并支持中英文、配置编辑和服务重启。编辑功能需要可写的配置挂载；飞牛模板默认只读，需在 NAS 上编辑文件后重启容器。

## 本地开发

```sh
go test -race ./...
go vet ./...
go build ./cmd/emby-transcoder
go run ./cmd/emby-transcoder -config config.example.json
```

安装 FFmpeg 和 ffprobe 后，测试会执行真实编码与画质切换验证。没有 GPU 时可进行软件转码测试；硬件路径需在 NAS 上验证。

## 协议

代码使用 Apache License 2.0，保留上游版权。Docker 镜像包含的 Debian、FFmpeg 与 VAAPI 用户态组件遵循各自许可证。
