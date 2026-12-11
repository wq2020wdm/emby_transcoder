# 安卓官方客户端按需转码与飞牛部署

本分支支持通过 Emby 客户端的画质/最大码率选择控制 NAS 转码。
上游继续提供账号认证、媒体库、海报与观看记录；无需管理员 API Key。

## 行为

客户端规则增加两个可选字段：

```json
{
  "name": "emby_android_mobile",
  "match": ["Emby for Android", "Emby Android"],
  "transcode": true,
  "mode": "auto",
  "expose_local_transcoding": true
}
```

- `mode: "auto"`：保留可直放的源与原始播放地址，并提供本地 HLS 作为转码候选。请求码率或分辨率低于片源、明确禁止直放，或上游报告直放不兼容时，选择 NAS 转码。
- `mode: "force"` 或省略 `mode`：保留原项目的强制转码行为。
- `transcode: false`：普通代理，不接管转码。
- `expose_local_transcoding: true`：在发给该客户端的成功登录/用户信息响应中，声明代理自身提供转码和画质选择能力；不修改上游账号或权限。菜单是否展示仍需使用实际客户端版本验证。

同时支持 GET query、POST query 和 POST JSON；query 优先。识别 `MaxStreamingBitrate`、`VideoBitrate`、`AudioBitrate`、`MaxWidth`、`MaxHeight`、`StartTimeTicks`、`AudioStreamIndex` 与播放方式开关。`EnableTranscoding=false` 在 auto 模式下原样放行。

本地输出固定 H.264/AAC/HLS。总目标码率会为音频预留最多 160 kbps，剩余用于视频；显式分辨率最多输出 1920×1080 并保持比例。码率是编码器目标，不承诺每秒精确等于所选数字。画质或音轨改变时重建 FFmpeg，保留客户端请求的播放位置。收到 DirectPlay/DirectStream 开始事件后停止该用户设备的本地转码。浏览详情页不会启动转码。

“自动”会结合客户端能力和网络选择码率，并不表示禁止转码。选择原画/足够高码率，且手机支持源格式时才会直放。上游必须允许账号读取原始媒体；401/403 等错误原样返回。NAS 到上游的流量仍是原始流码率。

## 飞牛 / N5105

1. 在飞牛终端确认 `ls -l /dev/dri`，找到 Intel 核显 render 设备；示例为 `/dev/dri/renderD128`。
2. 将本分支放到 NAS，在仓库根目录运行：

```sh
cp docker/config/fnos.example.json docker/config/config.local.json
mkdir -p docker/data/transcode
```

3. 修改 `docker/config/config.local.json` 的 `upstream.url` 为真实入口，保留入口本身所需的路径前缀。确认 `hardware_device` 与核显设备一致。默认同时运行一个转码会话，FFmpeg 直接拉取原始流。可设置 `server.dashboard_password` 查看状态；该 Compose 以只读方式挂载配置，修改配置需在 NAS 文件中进行。
4. 构建并运行：

```sh
docker compose -f docker/docker-compose.fnos.yml up -d --build
docker compose -f docker/docker-compose.fnos.yml logs -f
```

也可以下载该分支 GitHub Actions 的 `emby-transcoder-linux-amd64` 构建产物，解压得到 `emby-transcoder.tar` 后导入：

```sh
docker load -i emby-transcoder.tar
docker compose -f docker/docker-compose.fnos.yml up -d --no-build
```

5. 安卓 Emby 手动添加 `http://NAS局域网IP:8097`，使用原来的账号登录。已有登录需退出并重新登录以刷新客户端能力。先用局域网地址验证。

## 首片等待与超时

`transcode.startup_wait_seconds` 默认 90 秒，允许 1–300 的整数；省略此项的旧配置在加载及保存后仍使用 90 秒。修改配置后重启服务。该上限用于首片、播放列表和分片等待，非固定延迟：文件就绪立即返回，客户端取消立即退出等待；等待中的媒体请求保持会话活跃，完成或取消后恢复正常空闲清理。

这是对过早 504 的修复，不是上游加速。远端 MP4 的 `moov` 元数据、读取带宽及 FFmpeg 探测/编码仍决定实际首片时间。若客户端、外层反向代理或网关先超时，仍会中断播放，需要分别调整其请求/响应超时；仅增大本配置无效。验证时先直连 NAS 局域网端口，观察首片就绪耗时，再检查经过外层代理的路径。

## 验证

用同一段视频依次测试原画 → 4 Mbps → 2 Mbps → 原画，并在每次切换后检查播放位置及状态后台/日志。原画可直放时应没有 NAS 转码进程；降低码率后应看到 `h264_vaapi`，画质变化后应重建会话，转回原画后应释放进程。再验证拖动、音轨选择和停止播放。

此分支已增加协议与会话回归测试，但尚未在真实安卓客户端和 N5105 上联调。客户端可能直接拼接播放 URL；若没有重新请求 PlaybackInfo 或使用返回的本地候选 URL，仍可能需要额外适配。暂不承诺字幕烧录、HDR 色调映射、直播、DRM、多设备缺少 DeviceId 时的完全隔离。

## 更新配置

升级自上一版时，请使用新的示例配置：上游现在使用单个 `upstream.url` 字符串；旧的地址数组和下载加速字段不再接受，避免无效配置被忽略。
