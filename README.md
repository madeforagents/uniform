# Uniform

多设备同步音频的实验项目。协议、时钟同步、抖动缓冲和 UI 用 Go + mygo 写一套；macOS 上的系统音频捕获和 sample-accurate 播放由 Swift native module 实现。

## 现在能跑什么

- mygo 原生 UI（macOS / Windows 共用一套 Go 代码）
- TCP 主机 + 客户端
- 基于单调 host clock 的 NTP 风格四时间戳同步
- 按绝对帧号索引的 jitter buffer（缺帧补静音、迟到丢弃）
- macOS：CoreAudio process tap 捕获系统音频（48 kHz stereo），`AVAudioSourceNode` 按音频设备的播放时间戳映射 host 时间并渲染
- macOS 未构建 native module 时，回退到 440 Hz 测试音和 mygo `audio` 开发监视器
- 测试覆盖：协议、时钟估计、抖动缓冲、真实 TCP 回环、native 播放/捕获链路

## 运行

需要 macOS 14.2+、Go 1.27+、Xcode 或 Command Line Tools（Swift 6）。

```sh
# 一次即可
go install github.com/egoist/mygo/cmd/mygo@v0.10.0

# 构建 Swift native module（go run / go test 会加载它）
mygo native build -target host ./internal/engine

go run .
```

也可以直接用 `mygo dev`，它会随 Swift 源码变化重新构建 native module。

操作顺序：

1. **Start host** — 默认监听 `:47832`
2. 可选打开 **Capture system audio**（捕获系统输出；session 运行期间本机系统声音会被 mute，Uniform 自己的输出不计入捕获）
3. **Connect** — 默认连接 `127.0.0.1:47832`
4. **Start session** — 2 秒预缓冲后开始播放

勾选 **Play on this PC** 可以听到声音；界面会显示 offset、RTT、buffer、underrun、native output buffer 等实时数据。

两台 Mac 之间测试时，主机填 `:47832`，另一台客户端填主机的局域网 IP。macOS 第一次会询问是否允许接受传入连接。

## 测试

```sh
go test ./...
go vet ./...
```

`internal/host` 里有一个本机回环集成测试：真实 TCP、真实 ping/pong、真实音频块。
`internal/nativeplayer` 会真的打开音频输出，验证 host 时间线、jitter buffer 和 `AVAudioSourceNode` 的整条链路。没有构建 native module 时，这些测试会自动跳过。

捕获测试默认跳过，因为 process tap 只有在系统有声音输出时才会产生 buffer（运行期间本机输出会被 mute 一小段时间）：

```sh
# 先播放一点音乐，再跑
UNIFORM_AUDIO_TEST=1 go test ./... -v
```

## 结构

```
internal/proto/        wire format：长度前缀 + JSON 控制 + 二进制 PCM
internal/clock/        单调 host clock（mach_absolute_time / 进程单调时钟）
internal/clocksync/    NTP 式 offset / RTT 估计
internal/jitter/       按帧号索引的抖动缓冲
internal/timeline/     host 时间 ↔ 音频帧
internal/host/         TCP 主机、会话、音源、系统音频 CaptureSource
internal/client/       TCP 客户端、时钟、接收缓冲
internal/engine/       Swift native module：Clock / Capturer / Player
internal/nativeplayer/ 把 client 的 jitter buffer 喂给 AVAudioSourceNode
internal/monitor/      mygo `audio` 开发监视器（非 macOS 回退）
app.go                 mygo UI
```

`internal/engine` 是 mygo native module：`engine.go` 声明 Go 接口，`swift/` 是 Swift 实现，`engine_native.go` 和 `engine.mygo.swift` 由 mygo 生成，不要手改。

## 时钟和同步

所有网络时间戳、时间线和 native 渲染都使用各机器自己的**单调时钟**，单位纳秒。macOS 上通过 `mach_absolute_time`（换算成纳秒）与 `AVAudioSourceNode` 的 render timestamp 直接对齐；clock sync 只估计两台机器时钟之间的 offset，因此绝对原点不重要。

播放路径不在音频回调里调用 Go：Go 提前把 PCM 推进 native ring，Swift render callback 用设备给出的播放 host time 计算当前帧号，再从 ring 取帧。缺帧输出静音并记 underrun。

## 已知限制 / 下一步

1. iOS：接 `AVAudioSession`、锁屏后台、本地网络权限和蓝牙输出延迟。
2. 用麦克风录制多设备声音，互相关测偏移；先验证两台设备 < 10 ms，再扩展三台。
3. capture 尚未处理默认输出设备切换和 tap 重启；非 48 kHz 输出设备会直接报错，而不是重采样。
4. native ring 目前用锁保护（开发够用）；下一步改成 lock-free SPSC，减少音频线程阻塞风险。
5. Windows 端仍是开发监视器；如果以后也要当主机，需要接 WASAPI loopback。
6. 跨设备时钟漂移还没有做长期校正，当前依赖 host 和 client 的单调时钟本身足够接近。
