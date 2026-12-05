# Uniform

多设备同步音频的 Windows 开发骨架。当前目标是先把**协议、时钟同步、抖动缓冲和 UI**跑通；真正的系统音频捕获与 sample-accurate 播放随后在 macOS/iOS 上用 Swift 原生模块实现。

## 现在能跑什么

- mygo 原生 UI（macOS / Windows 共用一套 Go 代码）
- TCP 主机 + 客户端
- NTP 风格四时间戳时钟同步
- 按绝对帧号索引的 jitter buffer（缺帧补静音、迟到丢弃）
- 440 Hz 模拟音源
- 客户端在 Windows 上用 mygo `audio` 播放收到的流（开发监视器，不是最终同步引擎）

## 运行

```powershell
cd D:\code\project\uniform
go run .
```

操作顺序：

1. **Start host** — 默认监听 `:47832`
2. **Connect** — 默认连接 `127.0.0.1:47832`
3. **Start session** — 2 秒预缓冲后开始播放

勾选 **Play on this PC** 可以听到模拟音源；界面会显示 offset、RTT、buffer、underrun 等实时数据。

## 测试

```powershell
go test ./...
go vet ./...
```

`internal/host` 里有一个本机回环集成测试：真实 TCP、真实 ping/pong、真实音频块。

## 结构

```
internal/proto/      wire format：长度前缀 + JSON 控制 + 二进制 PCM
internal/clocksync/  NTP 式 offset / RTT 估计
internal/jitter/     按帧号索引的抖动缓冲
internal/timeline/   host 时间 ↔ 音频帧
internal/host/       TCP 主机、会话、音源
internal/client/     TCP 客户端、时钟、接收缓冲
internal/monitor/    Windows 开发用播放监视器
app.go               mygo UI
```

## 下一阶段（Mac 上做）

1. `mygo.json` 已预留 macOS/iOS 权限与后台音频配置。
2. 写 Swift native module：
   - macOS：`CATapDescription(stereoGlobalTapButExcludeProcesses: [自己])` + `muteBehavior = .muted` + aggregate device
   - macOS/iOS：`AVAudioSourceNode` render callback，用 host time 映射帧号
3. 把 `internal/monitor` 替换成 Swift 播放器；Go 只负责网络、时钟和 UI。
4. 用麦克风录制多设备声音，互相关测偏移；先验证两台设备 < 10 ms，再扩展三台。
5. iOS 真机验证锁屏后台、本地网络权限和蓝牙输出延迟警告。

## 说明

- 当前时间戳使用系统 wall clock（`UnixNano`），只适合开发验证。生产版应改成各平台的 monotonic host time（`mach_absolute_time` / 等价物）。
- Windows 上的播放监视器使用 mygo `audio`，有混音提前量，**不要用它评估同步精度**。
- 跨机器测试时，客户端地址要填主机的局域网 IP，并在 Windows 防火墙里放行 47832。
- `go.mod` 里的 `replace github.com/egoist/mygo => ../../github/mygo` 指向这台 Windows 机器上的本地 mygo。到 MacBook 上时，改成你在 Mac 上的 mygo 路径，或删掉 `replace` 直接用 `v0.10.0`。
- 这次没有实现真正的 Windows 系统音频捕获，也没有实现 macOS/iOS 的实时引擎；当前目的是先把“同步协议 + 缓冲 + UI”跑通。Windows 端如果以后也要当主机，再接 WASAPI loopback。
