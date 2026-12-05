import AppKit
import CoreImage
import CoreMedia
import Dispatch
import ImageIO
import ScreenCaptureKit
import UniformTypeIdentifiers

private let maxFrameDim = 8192
private let maxFramePixels = 4096 * 2160

struct CaptureSpec: Equatable, Sendable {
    let windowID: UInt32
    let pid: Int32
    let size: CGSize
    let scale: CGFloat
    let popup: Bool
    let maxFPS: Int32
    private let scalesToFit: Bool

    @MainActor
    init(window: GuestWindow, maxFPS: Int32, targetScale: CGFloat? = nil) {
        windowID = window.id
        pid = window.pid
        size = window.bounds.size
        popup = window.isPopup
        self.maxFPS = maxFPS
        let liveScale = Self.liveDisplayScale(for: window.bounds)
        scale = targetScale.map { min(liveScale, max(1.0, $0)) } ?? liveScale
        scalesToFit = scale < liveScale
    }

    private static func liveDisplayScale(for bounds: CGRect) -> CGFloat {
        var count: UInt32 = 0
        if CGGetActiveDisplayList(0, nil, &count) == .success, count > 0 {
            var ids = [CGDirectDisplayID](repeating: 0, count: Int(count))
            if CGGetActiveDisplayList(count, &ids, &count) == .success {
                let best = ids.prefix(Int(count)).compactMap { id -> (area: CGFloat, scale: CGFloat)? in
                    let overlap = bounds.intersection(CGDisplayBounds(id))
                    guard !overlap.isEmpty, let mode = CGDisplayCopyDisplayMode(id), mode.width > 0 else { return nil }
                    return (overlap.width * overlap.height, max(1, CGFloat(mode.pixelWidth) / CGFloat(mode.width)))
                }.max { $0.area < $1.area }
                if let best { return best.scale }
            }
        }
        if let mode = CGDisplayCopyDisplayMode(CGMainDisplayID()), mode.width > 0 {
            return max(1, CGFloat(mode.pixelWidth) / CGFloat(mode.width))
        }
        return 2
    }

    var configuration: SCStreamConfiguration { configuration(fps: maxFPS) }

    func configuration(fps: Int32) -> SCStreamConfiguration {
        let rawW = ceil(size.width * scale)
        let rawH = ceil(size.height * scale)
        let fit = min(1, CGFloat(maxFrameDim) / rawW, CGFloat(maxFrameDim) / rawH,
                      sqrt(CGFloat(maxFramePixels) / (rawW * rawH)))
        let settings = SCStreamConfiguration()
        settings.width = max(1, Int((rawW * fit).rounded(.down)))
        settings.height = max(1, Int((rawH * fit).rounded(.down)))
        settings.minimumFrameInterval = CMTime(value: 1, timescale: max(1, fps))
        settings.queueDepth = 3
        settings.pixelFormat = kCVPixelFormatType_32BGRA
        settings.showsCursor = false
        settings.scalesToFit = scalesToFit
        if #available(macOS 14.0, *) {
            settings.captureResolution = .best
            settings.ignoreShadowsSingleWindow = true
            settings.ignoreGlobalClipSingleWindow = true
        }
        return settings
    }
}

struct CapturePolicy: Equatable, Sendable {
    let active: Bool
    let multiWindow: Bool
    let minimized: Bool

    // The subscription's maxFPS still caps this policy.
    var targetFPS: Int32 {
        if minimized { return 1 }
        if !multiWindow { return .max }
        return active ? 40 : 8
    }

    var jpegQuality: Double {
        if !multiWindow { return 0.80 }
        return active ? 0.78 : 0.72
    }
}

final class CaptureOutput: NSObject, SCStreamOutput, SCStreamDelegate, @unchecked Sendable {
    private struct Frame: Sendable {
        let spec: CaptureSpec
        let jpegQuality: Double
        let refinesPNG: Bool
        let generation: UInt64
        let pngGeneration: UInt64
    }

    let queue = DispatchQueue(label: "com.reims.coherence.capture", qos: .userInitiated)
    private let pngQueue = DispatchQueue(label: "com.reims.coherence.capture.png", qos: .utility)
    private let context = CIContext()
    private let srgbColorSpace = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
    private let submit: @Sendable (CaptureOutput, Data) -> Void
    private let failure: @Sendable (AgentFailure, CaptureOutput, Bool) -> Void

    // The state lock covers generation validation and packet publication as one operation.
    private let stateLock = NSLock()
    private var spec: CaptureSpec
    private var policy: CapturePolicy
    private var lastSampleAt: UInt64 = 0
    private var lastEncodeAt: UInt64 = 0
    private var lastPacket: Data?
    private var lastFrame: Data?
    private var finished = false
    private var frameGeneration: UInt64 = 0
    private var pngGeneration: UInt64 = 0
    private var pendingPNG: DispatchWorkItem?
    private var pendingImage: CGImage?

    init(spec: CaptureSpec, policy: CapturePolicy, submit: @escaping @Sendable (CaptureOutput, Data) -> Void,
         failure: @escaping @Sendable (AgentFailure, CaptureOutput, Bool) -> Void) {
        self.spec = spec
        self.policy = policy
        self.submit = submit
        self.failure = failure
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        finish()
        failure(captureError(error, code: "capture_failed"), self, true)
    }

    func finish() {
        stateLock.withLock {
            finished = true
            cancelPendingPNG()
            lastPacket = nil
            lastFrame = nil
        }
    }

    var currentSpec: CaptureSpec {
        stateLock.withLock { spec }
    }

    func updateSpec(_ spec: CaptureSpec) {
        stateLock.withLock {
            self.spec = spec
            frameGeneration &+= 1
            cancelPendingPNG()
        }
    }

    func updatePolicy(_ updated: CapturePolicy) {
        stateLock.withLock {
            if policy.minimized != updated.minimized {
                frameGeneration &+= 1
                cancelPendingPNG()
                if !updated.minimized {
                    lastFrame = nil
                    lastSampleAt = 0
                    lastEncodeAt = 0
                }
            } else if !policy.multiWindow && updated.multiWindow {
                cancelPendingPNG()
            }
            policy = updated
        }
    }

    func replayLatestPacket() {
        stateLock.withLock {
            guard !finished, !policy.minimized else { return }
            lastFrame = nil
            if let lastPacket { submit(self, lastPacket) }
        }
    }

    var hasFrame: Bool {
        stateLock.withLock { lastPacket != nil }
    }

    func deliverStaticImage(_ cgImage: CGImage, spec: CaptureSpec) {
        pngQueue.async {
            let generation: UInt64? = self.stateLock.withLock {
                guard !self.finished, !self.policy.minimized,
                      self.lastPacket == nil, self.spec == spec else { return nil }
                return self.frameGeneration
            }
            guard let generation else { return }
            guard let packet = self.encode(cgImage, spec: spec, logicalWidth: spec.size.width, format: .png) else {
                logAgentError("Fallback screenshot for window \(spec.windowID) failed: Could not encode the image as PNG.")
                return
            }
            self.publish(packet, spec: spec, generation: generation, firstFrameOnly: true)
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sample: CMSampleBuffer, of type: SCStreamOutputType) {
        guard type == .screen, sample.isValid,
              let attachments = (CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false)
                                 as? [[SCStreamFrameInfo: Any]])?.first,
              let rawStatus = attachments[.status] as? Int, let status = SCFrameStatus(rawValue: rawStatus),
              let buffer = sample.imageBuffer else { return }

        let frame: Frame? = stateLock.withLock {
            guard !finished, !policy.minimized,
                  status == .complete || status == .started || (status == .idle && lastPacket == nil) else { return nil }
            let now = DispatchTime.now().uptimeNanoseconds
            let refinesPNG = !policy.multiWindow && now - lastSampleAt >= 120_000_000
            lastSampleAt = now
            if !policy.active && policy.multiWindow && now - lastEncodeAt < 120_000_000 { return nil }
            lastEncodeAt = now
            frameGeneration &+= 1
            cancelPendingPNG()
            return Frame(spec: spec, jpegQuality: policy.jpegQuality, refinesPNG: refinesPNG,
                         generation: frameGeneration, pngGeneration: pngGeneration)
        }
        guard let frame else { return }
        guard encodeFrame(buffer, attachments: attachments, frame: frame) else {
            finish()
            failure(AgentFailure("capture_failed", "Could not encode the window frame as JPEG."), self, false)
            return
        }
    }

    // Call with stateLock held. Policy changes cancel refinements without discarding a live JPEG.
    private func cancelPendingPNG() {
        pngGeneration &+= 1
        pendingPNG?.cancel()
        pendingPNG = nil
        pendingImage = nil
    }

    private func publish(_ packet: Data, spec: CaptureSpec, generation: UInt64, refinement: UInt64? = nil,
                         firstFrameOnly: Bool = false) {
        stateLock.withLock {
            guard !finished, !policy.minimized, self.spec == spec, frameGeneration == generation, packet != lastFrame,
                  refinement == nil || refinement == pngGeneration,
                  !firstFrameOnly || lastPacket == nil else { return }
            lastPacket = packet
            lastFrame = packet
            submit(self, packet)
        }
    }

    private func schedulePNG(_ image: CGImage, frame: Frame, logicalWidth: CGFloat) {
        stateLock.withLock {
            guard !finished, pngGeneration == frame.pngGeneration else { return }
            pendingImage = image
            let work = DispatchWorkItem { [weak self] in
                guard let self else { return }
                let image: CGImage? = self.stateLock.withLock {
                    guard !self.finished, self.pngGeneration == frame.pngGeneration else { return nil }
                    let image = self.pendingImage
                    self.pendingPNG = nil
                    self.pendingImage = nil
                    return image
                }
                guard let image else { return }
                guard let packet = self.encode(image, spec: frame.spec, logicalWidth: logicalWidth, format: .png) else {
                    logAgentError("Could not encode the static window frame as PNG for window \(frame.spec.windowID).")
                    return
                }
                self.publish(packet, spec: frame.spec, generation: frame.generation, refinement: frame.pngGeneration)
            }
            pendingPNG = work
            pngQueue.asyncAfter(deadline: .now() + .milliseconds(650), execute: work)
        }
    }

    private func encodeFrame(_ buffer: CVPixelBuffer, attachments: [SCStreamFrameInfo: Any], frame: Frame) -> Bool {
        if CVPixelBufferGetPixelFormatType(buffer) != kCVPixelFormatType_32BGRA {
            let input = CIImage(cvPixelBuffer: buffer)
            guard let image = context.createCGImage(input, from: input.extent, format: .RGBA8,
                                                    colorSpace: srgbColorSpace, deferred: false) else { return false }
            return encodeLiveImage(image, attachments: attachments, frame: frame) { image }
        }

        guard CVPixelBufferLockBaseAddress(buffer, .readOnly) == kCVReturnSuccess else { return false }
        defer { CVPixelBufferUnlockBaseAddress(buffer, .readOnly) }

        let width = CVPixelBufferGetWidth(buffer)
        let height = CVPixelBufferGetHeight(buffer)
        let bytesPerRow = CVPixelBufferGetBytesPerRow(buffer)
        guard let baseAddress = CVPixelBufferGetBaseAddress(buffer) else { return false }
        let byteCount = bytesPerRow * height
        let bitmapInfo = CGBitmapInfo(rawValue: CGImageAlphaInfo.noneSkipFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue)
        func makeImage(_ provider: CGDataProvider) -> CGImage? {
            CGImage(width: width, height: height, bitsPerComponent: 8, bitsPerPixel: 32,
                    bytesPerRow: bytesPerRow, space: srgbColorSpace, bitmapInfo: bitmapInfo,
                    provider: provider, decode: nil, shouldInterpolate: false, intent: .defaultIntent)
        }

        // The borrowed provider and its cropped image are used only by the synchronous JPEG encode.
        guard let provider = CGDataProvider(dataInfo: nil, data: baseAddress, size: byteCount, releaseData: { _, _, _ in }),
              let image = makeImage(provider) else { return false }
        return encodeLiveImage(image, attachments: attachments, frame: frame) {
            guard let pixels = CFDataCreate(nil, baseAddress.assumingMemoryBound(to: UInt8.self), byteCount),
                  let ownedProvider = CGDataProvider(data: pixels) else { return nil }
            return makeImage(ownedProvider)
        }
    }

    private func encodeLiveImage(_ bitmap: CGImage, attachments: [SCStreamFrameInfo: Any], frame: Frame,
                                 snapshot: () -> CGImage?) -> Bool {
        let rect = (attachments[.contentRect] as? NSDictionary).flatMap {
            CGRect(dictionaryRepresentation: $0 as CFDictionary)
        }
        let contentScale = attachments[.contentScale] as? CGFloat ?? 1
        let logicalWidth = rect.flatMap { $0.width > 0 && contentScale > 0 ? $0.width / contentScale : nil }
            ?? frame.spec.size.width

        let bounds = CGRect(x: 0, y: 0, width: bitmap.width, height: bitmap.height)
        let crop: CGRect
        if let rect, !rect.isEmpty, let surfaceScale = attachments[.scaleFactor] as? CGFloat {
            // The frame metadata and CGImage crop both use a top-left origin.
            crop = rect.applying(CGAffineTransform(scaleX: surfaceScale, y: surfaceScale)).integral.intersection(bounds)
        } else {
            crop = bounds
        }
        guard let image = (crop == bounds ? bitmap : bitmap.cropping(to: crop)),
              let packet = encode(image, spec: frame.spec, logicalWidth: logicalWidth, format: .jpeg,
                                  jpegQuality: frame.jpegQuality) else { return false }

        publish(packet, spec: frame.spec, generation: frame.generation)
        if frame.refinesPNG, stateLock.withLock({ !finished && pngGeneration == frame.pngGeneration }),
           let owned = snapshot(), let pngImage = (crop == bounds ? owned : owned.cropping(to: crop)) {
            schedulePNG(pngImage, frame: frame, logicalWidth: logicalWidth)
        }
        return true
    }

    private func encode(_ image: CGImage, spec: CaptureSpec, logicalWidth: CGFloat, format: UTType,
                        jpegQuality: Double? = nil) -> Data? {
        let payload = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(payload as CFMutableData, format.identifier as CFString, 1, nil) else {
            return nil
        }
        let options = jpegQuality.map { [kCGImageDestinationLossyCompressionQuality as String: $0] as CFDictionary }
        CGImageDestinationAddImage(destination, image, options)
        guard CGImageDestinationFinalize(destination) else { return nil }

        var packet = Data("RCFR".utf8)
        let effectiveScale = Double(image.width) / Double(logicalWidth)
        let scaleMilli = UInt32((effectiveScale * 1000).rounded())
        let formatWord: UInt32 = format == .jpeg ? 3 : 1
        for word in [spec.windowID, UInt32(image.width), UInt32(image.height), formatWord, scaleMilli, spec.popup ? 1 : 0] {
            var bigEndian = word.bigEndian
            withUnsafeBytes(of: &bigEndian) { packet.append(contentsOf: $0) }
        }
        packet.append(payload as Data)
        return packet
    }
}

func captureError(_ error: Error, code: String) -> AgentFailure {
    if !CGPreflightScreenCaptureAccess() || (error as? SCStreamError)?.code == .userDeclined {
        return AgentFailure("screen_recording_denied", "Grant Screen Recording permission to share a window.")
    }
    return AgentFailure(code, error.localizedDescription)
}

@MainActor
final class WindowCapture {
    var spec: CaptureSpec { output.currentSpec }
    let output: CaptureOutput
    let stream: SCStream
    var policy: CapturePolicy {
        didSet {
            if oldValue != policy { output.updatePolicy(policy) }
        }
    }
    var desiredFPS: Int32 { min(spec.maxFPS, policy.targetFPS) }
    var appliedFPS: Int32
    var configUpdateTask: Task<Void, Never>?
    var updatingConfiguration = false
    var fallback: Task<Void, Never>?
    var startupFailure: (error: AgentFailure, stopped: Bool)?

    init(output: CaptureOutput, stream: SCStream, policy: CapturePolicy, appliedFPS: Int32) {
        self.output = output
        self.stream = stream
        self.policy = policy
        self.appliedFPS = appliedFPS
    }

    func updateConfiguration(spec: CaptureSpec, fps: Int32) async throws {
        // Keep the ScreenCaptureKit objects on the main actor while awaiting the callback.
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            stream.updateConfiguration(spec.configuration(fps: fps)) { error in
                if let error { continuation.resume(throwing: error) }
                else { continuation.resume() }
            }
        }
    }
}
