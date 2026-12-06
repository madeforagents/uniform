# Uniform

多设备同步音频的实验项目。协议、时钟同步、抖动缓冲和 UI 用 Go + mygo 写一套；Windows 的系统音频捕获用 Go WASAPI loopback，macOS 的系统音频捕获和 Apple 平台上的 sample-accurate 播放由 Swift native module 实现。

## 现在能跑什么

- mygo 原生 UI（macOS / Windows / iPhone / iPad 共用一套 Go 代码）
- 顶部在「监听 / 连接」之间切换，只显示当前模式的面板
- 主界面只显示状态和一个主操作，统计、地址、音量等收进「详情」折叠项
- 界面支持跟随系统语言，或手动切换 English / 简体中文，语言在「设置」菜单里
- 局域网自动发现：macOS/iOS 用 Bonjour 广播和浏览；Windows 用系统 DNS-SD 广播，可以被 Apple 客户端发现，但 Windows 自己还不能浏览附近主机，需要通过手动填 IP 连接
- 客户端连上后自动开始会话，最后一个客户端断开后自动停止
- TCP 主机 + 客户端
- 基于单调 host clock 的 NTP 风格四时间戳同步
- 按绝对帧号索引的 jitter buffer（缺帧补静音、迟到丢弃）
- macOS：CoreAudio process tap 捕获系统音频（48 kHz stereo），`AVAudioSourceNode` 按音频设备的播放时间戳映射 host 时间并渲染
- Windows：WASAPI loopback 捕获默认输出（统一转成 48 kHz stereo），可以当主机；loopback 不会静音原声，也不能排除 Uniform 自身，所以 Windows 主机不做本地延迟播放
- macOS 主机也能本地延迟播放同一时间线（host monitor），方便和客户端直接对比同步
- iOS：`AVAudioSourceNode` 客户端播放，`AVAudioSession` 后台音频、来电中断后恢复、输出路由与蓝牙延迟提示
- **实时音响**：Windows/macOS 主机可以把系统音频以低延迟 UDP 流推给一台或多台 macOS，接收端各自用 20 ms 左右的小缓冲播放，不做多端严格同步
- iOS 不能捕获其他 App 的系统音频，所以 iOS 只作为客户端；host 可以用 macOS 或 Windows
- macOS 未构建 native module 时，主机会提示无法捕获系统音频；客户端播放回退到 mygo `audio` 开发监视器。Windows 的系统捕获是 Go 实现，播放仍走该开发监视器

## 运行

需要 macOS 14.2+、Go 1.27+、Xcode 或 Command Line Tools（Swift 6）。Windows 只需要 Go 1.27+，不需要 Xcode；系统音频捕获用 WASAPI loopback，已经在 Go 里实现。

```sh
# 一次即可
go install github.com/egoist/mygo/cmd/mygo@v0.10.0

# 构建 Swift native module（go run / mygo dev 会加载它）
mygo native build -target host ./internal/engine
mygo native build -target host ./internal/discovery

go run .
```

也可以直接用 `mygo dev`，它会随 Swift 源码变化重新构建 native module。

Windows 不需要 native module，也不需要 Xcode，直接：

```sh
go run .
```

需要安装包时再装 `mygo` 并运行 `mygo build`。

操作顺序：

1. **监听 → Start listening** — 默认监听 `:47832`，开始捕获系统音频；macOS 同时用 Bonjour 广播，Windows 需要手动填地址
2. macOS 主机会捕获系统输出并在本机及客户端延迟播放；捕获期间 Mac 原声会被 mute，Uniform 自己的输出不计入捕获。Windows 主机会捕获 loopback 并推给客户端，本机不播放捕获，避免把 Uniform 自己的输出录回去
3. **连接** — 客户端会自动列出附近的主机，直接点主机那一行即可；也可以展开 **手动输入地址** 填 `IP:47832`
4. 主机出现客户端后会自动开始会话 — 2 秒预缓冲后，macOS 主机和客户端同时播放；Windows 主机只向客户端发送音频

**Play on this device** 在 **设置** 里，音量和延迟播放统计在 **详情** 里；同一处还会显示 offset、RTT、buffer、underrun、native output buffer 等实时数据。

### 安装

macOS：

```sh
mygo build
open build/darwin-arm64/uniform-0.1.0-arm64.dmg
# 或直接复制
cp -R build/darwin-arm64/Uniform.app /Applications/
open /Applications/Uniform.app
```

当前构建是 ad-hoc 签名，只适合在这台 Mac 上运行；复制到另一台 Mac 时 Gatekeeper 可能拦截，需要在「系统设置 → 隐私与安全性」里允许，或者配置 Developer ID 后重新签名/公证。

iOS 模拟器：

```sh
mygo build -platform ios/simulator
xcrun simctl boot "iPhone 17 Pro" 2>/dev/null || true
xcrun simctl install booted build/ios-simulator/Uniform.app
xcrun simctl launch booted dev.uniform.app
```

iPhone 真机（`mygo.json` 已配置 Personal Team `NJ5SYLNGW7` 和 `"distribution": "development"`）：

```sh
# 构建开发版 IPA
mygo build -platform ios

# 首次连接先配对；安装时手机必须解锁
mygo devices
xcrun devicectl manage pair --device "<设备名称或 UUID>"
xcrun devicectl device install app --device "<设备名称或 UUID>" build/ios-arm64/uniform-0.1.0.ipa
xcrun devicectl device process launch --device "<设备名称或 UUID>" dev.uniform.app
```

第一次启动前，要在 iPhone 的「设置 → 通用 → VPN 与设备管理 → 开发者 App」里信任 `Apple Development` 证书，并确认已打开 Developer Mode。Personal Team 的描述文件 7 天后过期，到期后重新构建、安装即可。

### 跨设备使用

1. Mac 打开 Uniform，模式选 **监听**，点 **Start listening**；它会用 Bonjour 广播。可顺手记下 `ipconfig getifaddr en0` 的局域网 IP（当前机器是 `192.168.1.2`）作为备用。
2. 另一台设备选 **连接**，等 **附近的主机 / Nearby hosts** 出现，直接点该主机那一行。第一次会询问本地网络权限，选择允许；iOS 模拟器也可以展开 **手动输入地址** 填 `127.0.0.1:47832`。
3. 如果列表一直为空，展开 **手动输入地址** 填 `192.168.1.2:47832` 再点 **Connect to host**，并检查两台设备是否在同一 Wi-Fi、是否开启了 AP 隔离。
4. Mac 的客户端列表出现设备后会自动开始会话，2 秒预缓冲后开始播放。
5. 会话期间这台 Mac 的系统原声会被 mute，由本机和客户端延迟播放捕获到的音频。
6. Windows 当主机时，客户端要手动填 `Windows IP:47832`；Windows 主机本机不播放捕获，原声继续正常播放。
7. 蓝牙输出会显示延迟警告；判断同步精度时请用有线或内置扬声器。

### 自动发现

Apple 平台用 `internal/discovery`（Swift native module）发布和浏览 `_uniform._tcp`；Windows 用 `internal/landsd` 调用系统 DNS-SD API 广播，让 Apple 客户端能发现 Windows 主机。

- 主机点 **Start listening** 后注册服务，TXT 记录带 `v=1`；停止监听时注销。
- macOS/iOS 客户端进入 **连接** 模式后开始浏览，选中主机时优先使用局域网 IPv4，避免误连 `127.0.0.1` 或链路本地地址。
- Windows 目前只实现了广播，没有实现浏览；Windows 作为客户端时仍需手动填主机 IP。
- Apple 端没有使用纯 Go 的组播 mDNS：iOS 对原始 multicast socket 需要单独审批的 `com.apple.developer.networking.multicast` entitlement，而 Bonjour 不需要。
- `mygo.json` 的 macOS 和 iOS `infoPlist` 都声明了 `NSBonjourServices = ["_uniform._tcp"]` 和 `NSLocalNetworkUsageDescription`。

### 实时音响

「监听」面板的 **Real-time speaker / 实时音响** 开关把主机切成低延迟模式，和同步模式互斥：

- 音频按 5 ms 一包走 UDP（默认 `47832`），接收端按 20 ms 左右的目标深度播放，再用 ±0.5% 的重采样吸收两端声卡的时钟漂移。
- 接收端目前是 macOS（复用 `AVAudioSourceNode`）；多台 Mac 可以同时出声，但各自独立缓冲，不保证采样级同步。需要严格同步时用普通的监听/连接模式。
- 主机只在有接收端注册时捕获音频，最后一个接收端超时后停止捕获。
- Windows 防火墙需要放行 UDP `47832`，否则接收端注册不上；安装包不会自动加规则。
- 预期端到端延迟约 30–50 ms（5 GHz / 有线），Wi-Fi 省电、AP 隔离和蓝牙共存会明显变差。
- 接收端仍然依赖本机有可用的音频输出设备；发送端也必须有一个输出端点（HDMI、USB 声卡或虚拟声卡）才能 loopback 捕获。

### iOS

```sh
# 模拟器：构建、安装、启动
mygo build -platform ios/simulator
xcrun simctl boot "iPhone 17 Pro" 2>/dev/null || true
xcrun simctl install booted build/ios-simulator/Uniform.app
xcrun simctl launch booted dev.uniform.app

# 开发时也可以直接
mygo dev -platform ios -device "iPhone 17 Pro"
```

iOS 上进入连接模式后会自动浏览附近主机；第一次会询问本地网络权限。手动输入时填主机的局域网 IP。真机使用 `ios.team` + Xcode 自动生成的开发描述文件安装，并需要打开 Developer Mode。

锁屏/后台播放靠 `UIBackgroundModes: audio` 和 `AVAudioSession` 的 `.playback` category。来电等中断结束后，如果系统允许，播放会从当前 host 时间线恢复，不会去追赶中断期间已经过期的帧。

## 结构

```
internal/proto/        wire format：长度前缀 + JSON 控制 + 二进制 PCM
internal/clock/        单调 host clock（mach_absolute_time / 进程单调时钟）
internal/clocksync/    NTP 式 offset / RTT 估计
internal/jitter/       按帧号索引的抖动缓冲
internal/timeline/     host 时间 ↔ 音频帧
internal/host/         TCP 主机、会话、音源、系统音频 CaptureSource
internal/live/         实时音响：UDP 分包、接收缓冲、自适应重采样播放
internal/client/       TCP 客户端、时钟、接收缓冲
internal/engine/       Swift native module：Clock / Capturer（macOS）/ Player（macOS + iOS）
internal/syscapture/   Windows WASAPI loopback 系统音频捕获（Go）
internal/landsd/       Windows DNS-SD 广播（Go，dnsapi.dll）
internal/discovery/    Swift native module：Bonjour（DNS-SD）Browser / Advertiser
discovery.go           App 的自动发现集成、地址排序和附近主机列表
internal/nativeplayer/ 把 client 的 jitter buffer 喂给 AVAudioSourceNode
internal/monitor/      mygo `audio` 开发监视器（native module 不可用时回退）
locales/               UI 文案：en.json、zh-Hans.json 和生成的 catalog_gen.go
app.go                 mygo UI
```

界面语言走 mygo 的 catalog：改完 `locales/*.json` 后运行 `mygo generate` 重新生成 `locales/catalog_gen.go`。在 **设置 → Language** 里选择的语言会由 mygo 持久化。

`internal/engine` 是 mygo native module：`engine.go` 声明 Go 接口，`swift/` 是 Swift 实现，`engine_native.go` 和 `engine.mygo.swift` 由 mygo 生成，不要手改。

## 时钟和同步

所有网络时间戳、时间线和 native 渲染都使用各机器自己的**单调时钟**，单位纳秒。macOS/iOS 上通过 `mach_absolute_time`（换算成纳秒）与 `AVAudioSourceNode` 的 render timestamp 直接对齐；clock sync 只估计两台机器时钟之间的 offset，因此绝对原点不重要。

播放路径不在音频回调里调用 Go：Go 提前把 PCM 推进 native ring，Swift render callback 用设备给出的播放 host time 计算当前帧号，再从 ring 取帧。缺帧输出静音并记 underrun。

## 已知限制 / 下一步

1. Windows 已能通过系统 DNS-SD 广播，可被 Apple 客户端发现；但 Windows 端还不能浏览附近主机，作为客户端仍需手动填 IP。若 iOS 本地网络权限被拒绝，需要到系统设置里重新允许。
2. 锁屏、蓝牙/AirPlay 输出和真实来电中断仍需要在不同硬件上人工确认。
3. 用麦克风录制多设备声音，互相关测偏移；先验证两台设备 < 10 ms，再扩展三台。
4. macOS capture 尚未处理默认输出设备切换和 tap 重启；非 48 kHz 输出设备会直接报错，而不是重采样。Windows 的 WASAPI 捕获会把设备格式重采样到 48 kHz，但默认输出设备切换后同样需要重开会话。
5. native ring 目前用锁保护（开发够用）；下一步改成 lock-free SPSC，减少音频线程阻塞风险。
6. Windows 已用 WASAPI loopback 捕获系统音频，可以当主机；但客户端播放仍走开发监视器（不是 sample-accurate），而且 loopback 不能排除 Uniform 自身，Windows 主机不做本地延迟播放。
7. 跨设备时钟漂移还没有做长期校正，当前依赖 host 和 client 的单调时钟本身足够接近。
8. iOS 只实现了音频播放；控制中心/锁屏的 Now Playing 信息和远程控制还没接。
9. 实时音响接收端目前只支持 macOS；Windows 客户端还没有小缓冲播放路径。UDP `47832` 的防火墙规则没有自动安装，注册失败时接收端不会出现声音。
10. 实时音响的目标缓冲固定 20 ms，还没有按网络抖动自适应；多台接收端同时出声但在不同房间可能听到轻微偏移，这是和同步模式的有意取舍。
