import AVFoundation
import CoreAudioTypes
import Foundation
#if os(macOS)
import CoreAudio
#endif

// The implementation of package engine on Apple's platforms.

// MARK: - Time

// mach_absolute_time counts in timebase ticks; audio timestamps use it, the
// clock and APIS use nanoseconds.
private let machTimebase: mach_timebase_info_data_t = {
    var info = mach_timebase_info_data_t()
    mach_timebase_info(&info)
    return info
}()

func hostTimeNS(_ ticks: UInt64) -> Int64 {
    guard machTimebase.denom != 0 else { return Int64(ticks) }
    return Int64(Double(ticks) * Double(machTimebase.numer) / Double(machTimebase.denom))
}

// MARK: - Clock

final class NativeClock: Clock {
    func now() -> Int64 {
        Int64(clock_gettime_nsec_np(CLOCK_UPTIME_RAW))
    }
}

func makeClock() throws -> any Clock { NativeClock() }

// MARK: - Player

// NativePlayer renders the client's jitter buffer with AVAudioSourceNode.
//
// Go pushes PCM ahead of the play position into a frame-indexed ring. The
// render callback maps the audio device's playback timestamp through the
// session timeline to an absolute frame and copies that frame to the output.
// Nothing on the real-time thread calls into Go.
func makePlayer() throws -> any Player { NativePlayer() }

final class NativePlayer: Player, @unchecked Sendable {
    private let lock = NSLock()

    private var rate = 48000
    private var channels = 2
    private var capacityFrames: Int64 = 48000 * 2
    private var storage: UnsafeMutablePointer<Int16>?

    private var epochNS: Int64 = 0
    private var startFrame: Int64 = 0
    private var hasTimeline = false
    private var writeEnd: Int64 = 0
    private var nextRead: Int64 = 0
    private var lastRender: Int64 = 0

    private var playing = false
    private var volume: Double = 1
    private var underruns: Int64 = 0
    private var lateFrames: Int64 = 0
    private var droppedFrames: Int64 = 0

    private var configured = false
    private var closed = false
    private var engine: AVAudioEngine?
    private var source: AVAudioSourceNode?

    private var observers: [NSObjectProtocol] = []
    private var resumeAfterInterruption = false

    func configure(rate: Int, channels: Int, capacityMS: Int) throws {
        guard rate > 0, channels > 0 else { throw EngineError.notConfigured }

        lock.lock()
        if closed {
            lock.unlock()
            throw NativeError.closed
        }
        let oldEngine = stopEngineLocked()
        storage?.deallocate()
        storage = nil
        self.rate = rate
        self.channels = channels
        let ms = max(250, min(capacityMS > 0 ? capacityMS : 2000, 15000))
        self.capacityFrames = Int64(rate) * Int64(ms) / 1000
        self.storage = UnsafeMutablePointer<Int16>.allocate(capacity: Int(capacityFrames) * channels)
        self.storage?.initialize(repeating: 0, count: Int(capacityFrames) * channels)
        self.configured = true
        self.playing = false
        self.hasTimeline = false
        self.writeEnd = 0
        self.nextRead = 0
        self.lastRender = 0
        self.underruns = 0
        self.lateFrames = 0
        self.droppedFrames = 0
        lock.unlock()

        oldEngine?.stop()
    }

    func setTimeline(epochNS: Int64, startFrame: Int64) {
        lock.lock()
        defer { lock.unlock() }
        if hasTimeline && self.epochNS == epochNS && self.startFrame == startFrame {
            return
        }
        self.epochNS = epochNS
        self.startFrame = startFrame
        self.hasTimeline = true
        self.writeEnd = startFrame
        self.nextRead = startFrame
        self.lastRender = startFrame
        self.underruns = 0
        self.lateFrames = 0
        self.droppedFrames = 0
    }

    func push(firstFrame: Int64, pcm: Data) throws -> Int {
        lock.lock()
        defer { lock.unlock() }
        guard configured, !closed, let storage else { throw EngineError.notConfigured }
        guard channels > 0 else { return 0 }

        let frames = Int64(pcm.count / 2 / channels)
        guard frames > 0 else { return 0 }

        // The producer may not write frames the render callback has already
        // passed, nor overwrite unread frames by running more than one ring
        // ahead of the read position.
        let windowStart = max(nextRead, startFrame)
        let windowEnd = windowStart + capacityFrames
        var sourceFrame = Int64(0)
        var frame = firstFrame
        var count = frames

        if frame < windowStart {
            let skip = windowStart - frame
            if skip >= count {
                lateFrames += count
                return 0
            }
            sourceFrame = skip
            frame = windowStart
            count -= skip
            lateFrames += skip
        }
        if frame >= windowEnd {
            droppedFrames += count
            return 0
        }
        count = min(count, windowEnd - frame)
        if count <= 0 {
            droppedFrames += frames
            return 0
        }
        if frame > writeEnd {
            let gap = frame - writeEnd
            if gap >= capacityFrames {
                // A client can join a session long after its first frame:
                // the frames it holds are then more than a ring ahead of
                // startFrame. Rebase the window at them instead of
                // dropping every push; the render callback outputs
                // silence for the frames before the window.
                nextRead = max(nextRead, frame)
                writeEnd = frame
            } else {
                clearFrames(from: writeEnd, count: gap, storage: storage)
                writeEnd = frame
            }
        }

        pcm.withUnsafeBytes { raw in
            let src = raw.bindMemory(to: Int16.self)
            var f = frame
            var s = sourceFrame
            let end = sourceFrame + count
            while s < end {
                let slot = Int(f % capacityFrames)
                let srcBase = Int(s) * channels
                let dstBase = slot * channels
                for c in 0..<channels {
                    storage[dstBase + c] = src[srcBase + c]
                }
                f += 1
                s += 1
            }
        }
        writeEnd = max(writeEnd, frame + count)
        return Int(count)
    }

    func start() throws {
        lock.lock()
        if closed {
            lock.unlock()
            throw NativeError.closed
        }
        guard configured else {
            lock.unlock()
            throw EngineError.notConfigured
        }
        if playing {
            lock.unlock()
            return
        }
        let rate = self.rate
        let channels = self.channels
        let existing = self.engine
        lock.unlock()

        if let existing, existing.isRunning {
            lock.lock()
            playing = true
            lock.unlock()
            return
        }

        guard let format = AVAudioFormat(standardFormatWithSampleRate: Double(rate), channels: AVAudioChannelCount(channels)) else {
            throw EngineError.notConfigured
        }
        #if os(iOS)
        try activateSession(rate: rate)
        installObservers()
        #endif
        let audioEngine: AVAudioEngine
        if let existing {
            audioEngine = existing
        } else {
            audioEngine = AVAudioEngine()
            let source = AVAudioSourceNode(format: format) { [weak self] isSilence, timestamp, frameCount, outputData in
                guard let self else {
                    NativePlayer.silence(outputData)
                    isSilence.pointee = true
                    return noErr
                }
                return self.render(
                    isSilence: isSilence,
                    timestamp: timestamp,
                    frameCount: Int(frameCount),
                    outputData: outputData
                )
            }
            audioEngine.attach(source)
            audioEngine.connect(source, to: audioEngine.mainMixerNode, format: format)

            lock.lock()
            self.engine = audioEngine
            self.source = source
            lock.unlock()
        }

        audioEngine.prepare()
        do {
            try audioEngine.start()
        } catch {
            if let source = self.source {
                audioEngine.detach(source)
            }
            lock.lock()
            self.engine = nil
            self.source = nil
            lock.unlock()
            throw error
        }
        lock.lock()
        playing = true
        lock.unlock()
    }

    func pause() {
        lock.lock()
        playing = false
        lock.unlock()
    }

    func setVolume(volume: Double) {
        lock.lock()
        self.volume = max(0, min(volume, 1))
        lock.unlock()
    }

    func playhead() -> Int64 {
        lock.lock()
        defer { lock.unlock() }
        guard hasTimeline else { return startFrame }
        return max(startFrame, frame(atHostNS: Int64(clock_gettime_nsec_np(CLOCK_UPTIME_RAW))))
    }

    func stats() -> PlayerStats {
        lock.lock()
        let buffered = max(0, writeEnd - lastRender)
        var playhead = startFrame
        if hasTimeline {
            playhead = max(startFrame, frame(atHostNS: Int64(clock_gettime_nsec_np(CLOCK_UPTIME_RAW))))
        }
        let stats = PlayerStats(
            playing: playing,
            renderFrame: lastRender,
            bufferedFrames: buffered,
            underruns: underruns,
            lateFrames: lateFrames,
            droppedFrames: droppedFrames,
            playheadFrame: playhead,
            outputName: "",
            outputType: "",
            outputLatencyMS: 0,
            bluetooth: false
        )
        lock.unlock()

        #if os(iOS)
        let session = AVAudioSession.sharedInstance()
        if let output = session.currentRoute.outputs.first {
            var result = stats
            result.outputName = output.portName
            result.outputType = Self.routeName(output.portType)
            result.bluetooth = Self.isBluetooth(output.portType)
            result.outputLatencyMS = (session.outputLatency + session.ioBufferDuration) * 1000
            return result
        }
        #endif
        return stats
    }

    func close() throws {
        lock.lock()
        if closed {
            lock.unlock()
            return
        }
        closed = true
        playing = false
        resumeAfterInterruption = false
        let freed = storage
        storage = nil
        let engine = stopEngineLocked()
        let observers = self.observers
        self.observers = []
        lock.unlock()

        engine?.stop()
        freed?.deallocate()
        for observer in observers {
            NotificationCenter.default.removeObserver(observer)
        }
        #if os(iOS)
        try? AVAudioSession.sharedInstance().setActive(false, options: .notifyOthersOnDeactivation)
        #endif
    }

    // stopEngineLocked detaches the graph and returns the engine to stop
    // outside the lock.
    private func stopEngineLocked() -> AVAudioEngine? {
        let engine = self.engine
        if let engine, let source {
            engine.detach(source)
        }
        self.engine = nil
        self.source = nil
        return engine
    }

    private func clearFrames(from frame: Int64, count: Int64, storage: UnsafeMutablePointer<Int16>) {
        guard count > 0 else { return }
        // A gap near the wrap point may take two memsets.
        let first = min(count, capacityFrames - frame % capacityFrames)
        storage.advanced(by: Int(frame % capacityFrames) * channels).update(repeating: 0, count: Int(first) * channels)
        if count > first {
            storage.update(repeating: 0, count: Int(count - first) * channels)
        }
    }

    private func render(
        isSilence: UnsafeMutablePointer<ObjCBool>,
        timestamp: UnsafePointer<AudioTimeStamp>,
        frameCount: Int,
        outputData: UnsafeMutablePointer<AudioBufferList>
    ) -> OSStatus {
        let buffers = UnsafeMutableAudioBufferListPointer(outputData)
        let frames = max(0, frameCount)
        var missing = false

        lock.lock()
        let outChannels = channels
        let gain = Float(volume)
        guard let storage, playing, hasTimeline, frames > 0 else {
            lock.unlock()
            NativePlayer.silence(outputData)
            isSilence.pointee = true
            return noErr
        }

        let hostNS = NativePlayer.hostTime(timestamp)
        if hostNS < epochNS {
            lock.unlock()
            NativePlayer.silence(outputData)
            isSilence.pointee = true
            return noErr
        }
        let frame = self.frame(atHostNS: hostNS)
        lastRender = frame

        var channelOffset = 0
        for buffer in buffers {
            guard let data = buffer.mData?.assumingMemoryBound(to: Float32.self) else { continue }
            let bufferChannels = max(1, Int(buffer.mNumberChannels))
            let n = Int(buffer.mDataByteSize) / MemoryLayout<Float32>.size
            for i in 0..<n {
                let channel = channelOffset + i % bufferChannels
                let outputFrame = i / bufferChannels
                var sample: Int16 = 0
                let absolute = frame + Int64(outputFrame)
                if absolute < writeEnd && absolute >= nextRead {
                    let slot = Int(absolute % capacityFrames)
                    if channel < outChannels {
                        sample = storage[slot * outChannels + channel]
                    }
                } else if absolute >= writeEnd {
                    missing = true
                }
                data[i] = Float(sample) / 32768 * gain
            }
            channelOffset += bufferChannels
        }
        nextRead = max(nextRead, frame + Int64(frames))
        if missing {
            underruns += 1
        }
        lock.unlock()

        isSilence.pointee = false
        return noErr
    }

    private func frame(atHostNS hostNS: Int64) -> Int64 {
        let elapsed = Double(hostNS - epochNS) / 1_000_000_000
        return startFrame + Int64((elapsed * Double(rate)).rounded(.down))
    }

    // hostTime reads the playback timestamp of the first sample in the
    // buffer, in the clock's nanoseconds, falling back to now when the
    // device gives none.
    private static func hostTime(_ timestamp: UnsafePointer<AudioTimeStamp>) -> Int64 {
        let ts = timestamp.pointee
        if ts.mFlags.contains(.hostTimeValid), ts.mHostTime != 0 {
            return hostTimeNS(ts.mHostTime)
        }
        return Int64(clock_gettime_nsec_np(CLOCK_UPTIME_RAW))
    }

    private static func silence(_ outputData: UnsafeMutablePointer<AudioBufferList>) {
        let buffers = UnsafeMutableAudioBufferListPointer(outputData)
        for buffer in buffers {
            if let data = buffer.mData {
                memset(data, 0, Int(buffer.mDataByteSize))
            }
        }
    }

    #if os(iOS)
    // activateSession makes playback survive the lock screen and the
    // silent switch, and lets the system route it to Bluetooth or AirPlay.
    private func activateSession(rate: Int) throws {
        let session = AVAudioSession.sharedInstance()
        try session.setCategory(.playback, mode: .default, options: [])
        try session.setPreferredSampleRate(Double(rate))
        try? session.setPreferredIOBufferDuration(0.010)
        try session.setActive(true)
    }

    private func installObservers() {
        lock.lock()
        let needed = observers.isEmpty
        lock.unlock()
        guard needed else { return }

        let center = NotificationCenter.default
        var tokens: [NSObjectProtocol] = []
        tokens.append(center.addObserver(
            forName: AVAudioSession.interruptionNotification,
            object: nil,
            queue: nil
        ) { [weak self] note in
            self?.interruption(note)
        })
        lock.lock()
        observers.append(contentsOf: tokens)
        lock.unlock()
    }

    private func interruption(_ note: Notification) {
        guard let info = note.userInfo,
              let raw = info[AVAudioSessionInterruptionTypeKey] as? UInt,
              let type = AVAudioSession.InterruptionType(rawValue: raw) else { return }

        lock.lock()
        let engine = self.engine
        switch type {
        case .began:
            resumeAfterInterruption = playing || (engine?.isRunning ?? false)
            playing = false
            lock.unlock()
            engine?.pause()
        case .ended:
            let rawOption = info[AVAudioSessionInterruptionOptionKey] as? UInt ?? 0
            let options = AVAudioSession.InterruptionOptions(rawValue: rawOption)
            let resume = resumeAfterInterruption && options.contains(.shouldResume) && !closed
            resumeAfterInterruption = false
            lock.unlock()
            if resume {
                try? start()
            }
        @unknown default:
            lock.unlock()
        }
    }

    private static func routeName(_ port: AVAudioSession.Port) -> String {
        switch port {
        case .builtInSpeaker: return "Speaker"
        case .builtInReceiver: return "Receiver"
        case .headphones: return "Headphones"
        case .bluetoothA2DP, .bluetoothHFP, .bluetoothLE: return "Bluetooth"
        case .airPlay: return "AirPlay"
        case .usbAudio: return "USB"
        case .carAudio: return "Car audio"
        case .lineOut: return "Line out"
        default: return port.rawValue
        }
    }

    private static func isBluetooth(_ port: AVAudioSession.Port) -> Bool {
        switch port {
        case .bluetoothA2DP, .bluetoothHFP, .bluetoothLE: return true
        default: return false
        }
    }
    #endif
}

// MARK: - Capture

// makeCapturer taps all system output except Uniform's own process. The tap
// is exposed through a private aggregate device; an IOProc converts its
// float32 frames to the 48 kHz stereo int16 the wire format uses.
func makeCapturer() throws -> any Capturer {
    #if os(macOS)
    if #available(macOS 14.2, *) {
        return NativeCapturer()
    }
    #endif
    throw NativeError.unsupported
}

#if os(macOS)
final class NativeCapturer: Capturer, @unchecked Sendable {
    private let lock = NSLock()
    private var tapID: AudioObjectID = 0
    private var aggregateID: AudioObjectID = 0
    private var procID: AudioDeviceIOProcID?
    private var continuation: AsyncThrowingStream<Chunk, Error>.Continuation?
    private var running = false
    private var closed = false

    func chunks() -> AsyncThrowingStream<Chunk, Error> {
        var continuation: AsyncThrowingStream<Chunk, Error>.Continuation!
        // Keep about a second; if Go stops reading, old audio is useless.
        let stream = AsyncThrowingStream(Chunk.self, bufferingPolicy: .bufferingNewest(64)) { continuation = $0 }

        lock.lock()
        if closed {
            lock.unlock()
            continuation.finish(throwing: NativeError.closed)
            return stream
        }
        if running {
            lock.unlock()
            continuation.finish(throwing: EngineError.busy)
            return stream
        }
        self.continuation = continuation
        lock.unlock()

        continuation.onTermination = { [weak self] _ in self?.stop() }
        do {
            try start(continuation)
            lock.lock()
            if closed {
                lock.unlock()
                // Close raced with the tap setup: release what start made.
                stop()
            } else {
                running = true
                lock.unlock()
            }
        } catch {
            lock.lock()
            self.continuation = nil
            lock.unlock()
            continuation.finish(throwing: error)
        }
        return stream
    }

    func close() throws {
        lock.lock()
        if closed {
            lock.unlock()
            return
        }
        closed = true
        lock.unlock()
        stop()
    }

    private func start(_ continuation: AsyncThrowingStream<Chunk, Error>.Continuation) throws {
        guard #available(macOS 14.2, *) else { throw NativeError.unsupported }

        let output = try NativeCapturer.defaultOutputDevice()
        let outputUID = try NativeCapturer.deviceUID(output)
        let own = NativeCapturer.ownProcessObject()

        let description = CATapDescription(stereoGlobalTapButExcludeProcesses: own == 0 ? [] : [own])
        description.uuid = UUID()
        description.name = "Uniform"
        // The tapped system audio is played by the synced clients, not by
        // this Mac.
        description.muteBehavior = .muted

        var tap: AudioObjectID = 0
        var status = AudioHardwareCreateProcessTap(description, &tap)
        guard status == noErr else {
            throw NativeCapturer.error(status, "creating the process tap")
        }

        // The wire format is 48 kHz stereo. A tap follows the output
        // device's rate, so refuse an unusual device instead of sending
        // audio at the wrong speed.
        let tapFormat = NativeCapturer.format(of: tap)
        guard tapFormat.mSampleRate == 48000, tapFormat.mChannelsPerFrame == 2 else {
            AudioHardwareDestroyProcessTap(tap)
            throw NSError(
                domain: "Uniform",
                code: 1,
                userInfo: [NSLocalizedDescriptionKey: "unsupported capture format: \(tapFormat.mSampleRate) Hz, \(tapFormat.mChannelsPerFrame) channels"]
            )
        }

        let aggregateUID = "uniform-\(UUID().uuidString)"
        let aggregate: [String: Any] = [
            kAudioAggregateDeviceNameKey: "Uniform capture",
            kAudioAggregateDeviceUIDKey: aggregateUID,
            kAudioAggregateDeviceMainSubDeviceKey: outputUID,
            kAudioAggregateDeviceIsPrivateKey: true,
            kAudioAggregateDeviceIsStackedKey: false,
            kAudioAggregateDeviceTapAutoStartKey: true,
            kAudioAggregateDeviceSubDeviceListKey: [[kAudioSubDeviceUIDKey: outputUID]],
            kAudioAggregateDeviceTapListKey: [[
                kAudioSubTapDriftCompensationKey: true,
                kAudioSubTapUIDKey: description.uuid.uuidString,
            ]],
        ]
        var aggregateID: AudioDeviceID = 0
        status = AudioHardwareCreateAggregateDevice(aggregate as CFDictionary, &aggregateID)
        guard status == noErr else {
            AudioHardwareDestroyProcessTap(tap)
            throw NativeCapturer.error(status, "creating the aggregate device")
        }

        var procID: AudioDeviceIOProcID?
        status = AudioDeviceCreateIOProcIDWithBlock(&procID, aggregateID, nil) { [weak self] _, inputData, inputTime, _, _ in
            self?.receive(inputData: inputData, inputTime: inputTime)
        }
        guard status == noErr, let procID else {
            AudioHardwareDestroyAggregateDevice(aggregateID)
            AudioHardwareDestroyProcessTap(tap)
            throw NativeCapturer.error(status, "creating the audio IOProc")
        }

        status = AudioDeviceStart(aggregateID, procID)
        guard status == noErr else {
            AudioDeviceDestroyIOProcID(aggregateID, procID)
            AudioHardwareDestroyAggregateDevice(aggregateID)
            AudioHardwareDestroyProcessTap(tap)
            throw NativeCapturer.error(status, "starting the aggregate device")
        }

        lock.lock()
        tapID = tap
        self.aggregateID = aggregateID
        self.procID = procID
        self.continuation = continuation
        lock.unlock()
    }

    private func stop() {
        lock.lock()
        let tap = tapID
        let aggregate = aggregateID
        let proc = procID
        let continuation = self.continuation
        tapID = 0
        aggregateID = 0
        procID = nil
        self.continuation = nil
        running = false
        lock.unlock()

        if let proc, aggregate != 0 {
            AudioDeviceStop(aggregate, proc)
            AudioDeviceDestroyIOProcID(aggregate, proc)
        }
        if aggregate != 0 {
            AudioHardwareDestroyAggregateDevice(aggregate)
        }
        if tap != 0, #available(macOS 14.2, *) {
            AudioHardwareDestroyProcessTap(tap)
        }
        continuation?.finish()
    }

    private func receive(inputData: UnsafePointer<AudioBufferList>, inputTime: UnsafePointer<AudioTimeStamp>) {
        lock.lock()
        let continuation = running ? self.continuation : nil
        lock.unlock()
        guard let continuation else { return }

        let stamp = inputTime.pointee
        let hostNS: Int64
        if stamp.mFlags.contains(.hostTimeValid), stamp.mHostTime != 0 {
            hostNS = hostTimeNS(stamp.mHostTime)
        } else {
            hostNS = Int64(clock_gettime_nsec_np(CLOCK_UPTIME_RAW))
        }

        let buffers = UnsafeMutableAudioBufferListPointer(
            UnsafeMutableRawPointer(mutating: inputData).assumingMemoryBound(to: AudioBufferList.self)
        )
        for buffer in buffers {
            guard let data = buffer.mData?.assumingMemoryBound(to: Float32.self) else { continue }
            let channels = max(1, Int(buffer.mNumberChannels))
            let count = Int(buffer.mDataByteSize) / MemoryLayout<Float32>.size
            let frames = count / channels
            guard frames > 0 else { continue }

            var pcm = [Int16](repeating: 0, count: frames * 2)
            if channels == 1 {
                for frame in 0..<frames {
                    let sample = NativeCapturer.pcm(data[frame])
                    pcm[frame * 2] = sample
                    pcm[frame * 2 + 1] = sample
                }
            } else {
                for frame in 0..<frames {
                    let base = frame * channels
                    pcm[frame * 2] = NativeCapturer.pcm(data[base])
                    pcm[frame * 2 + 1] = NativeCapturer.pcm(data[base + 1])
                }
            }
            let samples = pcm.withUnsafeBytes { Data($0) }
            continuation.yield(Chunk(hostNS: hostNS, samples: samples))
        }
    }

    private static func pcm(_ sample: Float32) -> Int16 {
        let value = Double(sample) * 32767
        if value <= -32768 { return -32768 }
        if value >= 32767 { return 32767 }
        return Int16(value.rounded())
    }

    private static func defaultOutputDevice() throws -> AudioDeviceID {
        var address = AudioObjectPropertyAddress(
            mSelector: kAudioHardwarePropertyDefaultOutputDevice,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var device: AudioDeviceID = 0
        var size = UInt32(MemoryLayout<AudioDeviceID>.size)
        let status = AudioObjectGetPropertyData(AudioObjectID(kAudioObjectSystemObject), &address, 0, nil, &size, &device)
        guard status == noErr else {
            throw error(status, "reading the default output device")
        }
        return device
    }

    @available(macOS 14.2, *)
    private static func format(of tap: AudioObjectID) -> AudioStreamBasicDescription {
        var address = AudioObjectPropertyAddress(
            mSelector: kAudioTapPropertyFormat,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var format = AudioStreamBasicDescription()
        var size = UInt32(MemoryLayout<AudioStreamBasicDescription>.size)
        let status = AudioObjectGetPropertyData(tap, &address, 0, nil, &size, &format)
        if status != noErr {
            return AudioStreamBasicDescription()
        }
        return format
    }

    private static func deviceUID(_ device: AudioDeviceID) throws -> String {
        var address = AudioObjectPropertyAddress(
            mSelector: kAudioDevicePropertyDeviceUID,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var uid: CFString = "" as CFString
        var size = UInt32(MemoryLayout<CFString>.size)
        let status = AudioObjectGetPropertyData(device, &address, 0, nil, &size, &uid)
        guard status == noErr else {
            throw error(status, "reading the output device UID")
        }
        return uid as String
    }

    private static func ownProcessObject() -> AudioObjectID {
        var pid = getpid()
        var address = AudioObjectPropertyAddress(
            mSelector: kAudioHardwarePropertyTranslatePIDToProcessObject,
            mScope: kAudioObjectPropertyScopeGlobal,
            mElement: kAudioObjectPropertyElementMain
        )
        var object: AudioObjectID = 0
        var size = UInt32(MemoryLayout<AudioObjectID>.size)
        let status = AudioObjectGetPropertyData(
            AudioObjectID(kAudioObjectSystemObject),
            &address,
            UInt32(MemoryLayout<pid_t>.size),
            &pid,
            &size,
            &object
        )
        return status == noErr ? object : 0
    }

    private static func error(_ status: OSStatus, _ what: String) -> NSError {
        NSError(
            domain: NSOSStatusErrorDomain,
            code: Int(status),
            userInfo: [NSLocalizedDescriptionKey: "\(what) failed (\(status))"]
        )
    }
}
#endif
