# AGENTS.md

产品能力、运行方式、目录结构和已知限制以 `README.md` 为准。本文件只记录 agent 改代码时需要知道、而 README 没写的实现约束。

## 平台实现约束

- `internal/engine` 和 `internal/discovery` 是只有 Swift 实现的 mygo native module，声明为 `SwiftOS: ["macos", "ios"]`；Windows 上 `engine.NewClock()`、`engine.NewPlayer()`、`discovery.NewBrowser()` / `NewAdvertiser()` 仍会返回 `errors.ErrUnsupported`（或 “is not built”）。
- 主机捕获由 `internal/syscapture.New(clock)` 统一选择实现：
  - Apple：`engine.NewCapturer()`，Swift process tap 会排除 Uniform 自身。
  - Windows：`wasapi_windows.go` 里纯 Go 的 WASAPI loopback；不依赖 native module，也不会被 `engine` 的 Swift 限制影响。
  - 其他平台：`errors.ErrUnsupported`。
- Windows loopback 抓默认输出端点的 mix format，再转成 48 kHz stereo int16（非 48 kHz 用线性重采样）。它**不能排除 Uniform 自己的进程，也不会静音原声**，所以：
  - 不要在 Windows 上给主机加本地延迟播放；那会把 Uniform 自己的输出录回去形成反馈。
  - `newHostMonitor()` 在 Windows 上继续返回 nil，`hostMonitorChunk` 不工作。
- 客户端播放链不变：`nativeplayer.New()` 失败后回退 `internal/monitor` + mygo `audio` 的 WASAPI shared mode。`internal/monitor` 不是 sample-accurate 路径。
- 时钟仍回退到 `clock.Mono()`；捕获 chunk 的 `HostNS` 对当前 host 流程没有实际影响，`host.CaptureSource` 只使用 PCM。
- 自动发现：Apple 用 `internal/discovery` Swift module 广播和浏览；Windows 广播走 `internal/landsd`（`DnsServiceRegister`）。Windows 仍没有浏览实现，`discovery.go` 会隐藏列表，只能手动填地址；连接页的 `chooseHost` 文案仍可能提示“附近设备会出现在下方”，这是已知 UI 不一致。

## 关键代码入口

- `app.go`
  - `newApp()`：用 `syscapture.New(clk)` 探测 `captureAvailable`，不要改回 `engine.NewCapturer()`。
  - `startSession()`：用 `syscapture.New(a.clk)` 创建会话捕获源。
  - `hostPanel()`：Windows 上 `captureActive` 时不显示 macOS 的“原声已被 mute”提示。
  - `applyMonitor()`：native player 失败后回退开发监视器。
- `internal/syscapture/`
  - `wasapi_windows.go`：WASAPI COM 封装、loopback 启停、格式转换和重采样，全部在锁定 OS 线程的 goroutine 里完成。
  - `syscapture_apple.go` / `syscapture_other.go` / `syscapture_windows_other.go`：按平台选择实现。
- `discovery.go`：先试 native advertiser，`discovery.Unavailable` 时回退 `landsd.NewAdvertiser()`；Windows 的 `Publish` 调 `DnsServiceRegister`，广播名仍是 `Uniform · <host>`，TXT 带 `v=1`。
- `internal/landsd/`
  - `landsd_windows.go`：`DnsServiceConstructInstance` + `DnsServiceRegister`/`DnsServiceDeRegister`，回调里 `DnsServiceFreeInstance` 释放系统给的副本。
  - `landsd_other.go` / `landsd_windows_other.go`：非 Windows / 32 位 Windows 返回 unsupported。
- `internal/host/capture.go`：把 `engine.Capturer.Chunks` 转成 `host.Source` 的队列，读不到就补静音。
- `internal/engine/engine_native.go`、`internal/discovery/discovery_native.go`：native module 的平台声明，决定 Apple 之外能不能用。
- `locales/*.json`：消息在运行时从 JSON 读取；改动后不需要重新生成 catalog 也能生效，但注释里的原文会滞后。

## 实时音响（live 模式）的实现约束

- `internal/live` 是独立于同步时间线的 UDP 链路：
  - 固定 5 ms 一包（48 kHz stereo = 240 帧，960 B 载荷，24 B 头），避免 IP 分片；发送端会把任意采集块拆成 5 ms 包。
  - 包头 magic `UNLA`，字段为 version、channels、frames、seq、hostNS；接收端的数据帧号由 `seq - baseSeq` 推导，因此包长必须固定，改了 `PacketMS` 或采样率要同时改两端。
  - 接收端每 1 s 发 `UNLR` 注册包，发送端 3 s 过期；`Sender.Count()` 的变化通过 `SetOnChange` 驱动应用层启停捕获。
- 主机侧：`host.Config.Live` 只改变 TCP 控制行为——不触发 `OnClient`、不允许 `StartSession`；音频根本不走 `host.Server` 的 timeline。UDP 端口和 TCP 端口同号，都是 47832（不同协议）。
- 应用侧：`startLiveCapture()` 只有在至少一个接收端注册后才打开 `syscapture`，最后一个接收端过期后关闭；`live.Sender.Send` 直接消费 `engine.Capturer.Chunks`，不要绕回 `host.CaptureSource`。
- 接收端播放：`internal/live.Player` 用 `engine.Player`，但**不**使用 `SetTimeline` 的 session 语义，只在创建时把 timeline 绑到 `clk.Now()`。目标队列 20 ms，engine ring lead 15 ms，消费比例限制在 ±0.5% 用来吸收时钟漂移；低于 2 帧或读不满时让引擎欠载，不要补大段静音。
- 接收端目前只实现 macOS 路径（`engine.Player`）；Windows 上 `engine.NewPlayer()` 返回 unsupported，应用会显示 “real-time playback is unavailable”。不要为此在 Windows 上回退到默认端点同步播放，那会把 live 流当成 silence。
- 广播：live 模式在 TXT 里加 `live=1`；客户端仍按 `_uniform._tcp` 发现，不需要新服务类型。
- 已知坑：Windows 防火墙默认不放行入站 UDP 47832；Wi-Fi 省电、AP 隔离会直接吞掉注册包。多接收端各自独立缓冲，不要把它当同步组。

## 修改 Windows 捕获时的注意点

- `IAudioClient::Initialize` 用 mix format；先试 0 让引擎选最短周期，失败再试 1 秒。不要假设设备一定是 48 kHz stereo；转换层必须兜住 44.1 kHz、5.1、16/24/32-bit 和 float32。
- COM 对象只在 `Capturer.run` 的那个锁定线程上创建、调用和释放；`Chunks` 只读队列。
- `New` 会真的打开再关闭一次 loopback 来探测可用性；没有输出设备时应返回错误，让 UI 走 `captureUnavailable`。
- 默认输出设备切换、独占模式占用或格式不受支持时，捕获会失败；当前不自动重启，重启会话即可重新打开。
- `build/windows-amd64/` 是旧构建产物，不能当作当前源码的验证结果。

## 开发约定

- 不要自行截图。
- 不要自行开始编译、测试、打包或运行 App（`go build`、`go test`、`mygo build`、`mygo dev` 等）；需要验证时先询问用户并获得明确同意。
- 默认只读代码、做静态分析；改代码后如实说明“未运行验证”。
