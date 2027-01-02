import Accelerate
import AppKit
import CoreImage
import CoreMedia
import Dispatch
import ImageIO
import ScreenCaptureKit
import UniformTypeIdentifiers

private let maxFrameDim = 8192
private let maxFramePixels = 4096 * 2160

struct CaptureTarget: Equatable, Sendable {
    let scale: CGFloat
    var pixels: CGSize?

    func pixelSize(for size: CGSize, liveScale: CGFloat) -> CGSize {
        // A guest-side resize can leave the last client size stale. Keep only axes
        // that still round back to the corresponding window size in points.
        func dimension(_ points: CGFloat, _ actual: CGFloat?) -> CGFloat {
            if let actual, (actual / scale).rounded() == points {
                return min(actual, (points * liveScale).rounded())
            }
            return (points * min(scale, liveScale)).rounded()
        }
        return CGSize(width: dimension(size.width, pixels?.width), height: dimension(size.height, pixels?.height))
    }
}

struct CaptureSpec: Equatable, Sendable {
    let windowID: UInt32
    let pid: Int32
    let size: CGSize
    let sourceSize: CGSize
    let pixelSize: CGSize
    let popup: Bool
    let maxFPS: Int32

    @MainActor
    init(window: GuestWindow, maxFPS: Int32, target: CaptureTarget?) {
        windowID = window.id
        pid = window.pid
        size = window.bounds.size
        popup = window.isPopup
        self.maxFPS = maxFPS
        let liveScale = Self.liveDisplayScale(for: window.bounds)
        pixelSize = (target ?? CaptureTarget(scale: liveScale)).pixelSize(for: size, liveScale: liveScale)
        sourceSize = CGSize(width: (size.width * liveScale).rounded(), height: (size.height * liveScale).rounded())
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

    var configuration: SCStreamConfiguration { configuration(fps: maxFPS, screenshot: true) }

    func configuration(fps: Int32, screenshot: Bool = false) -> SCStreamConfiguration {
        // Use native pixels for a single high-quality reduction. Screenshots bypass the
        // stream encoder, and a native buffer must still fit within the frame budget.
        let native = !screenshot && pixelSize.width > size.width &&
            sourceSize.width <= CGFloat(maxFrameDim) && sourceSize.height <= CGFloat(maxFrameDim) &&
            sourceSize.width * sourceSize.height <= CGFloat(maxFramePixels)
        let rawW = native ? sourceSize.width : pixelSize.width
        let rawH = native ? sourceSize.height : pixelSize.height
        let fit = min(1, CGFloat(maxFrameDim) / rawW, CGFloat(maxFrameDim) / rawH,
                      sqrt(CGFloat(maxFramePixels) / (rawW * rawH)))
        let settings = SCStreamConfiguration()
        settings.width = max(1, Int((rawW * fit).rounded(.down)))
        settings.height = max(1, Int((rawH * fit).rounded(.down)))
        settings.minimumFrameInterval = CMTime(value: 1, timescale: max(1, fps))
        settings.queueDepth = 3
        settings.pixelFormat = kCVPixelFormatType_32BGRA
        settings.showsCursor = false
        settings.scalesToFit = rawW < sourceSize.width || rawH < sourceSize.height || fit < 1
        if #available(macOS 14.0, *) {
            settings.preservesAspectRatio = false
            settings.captureResolution = .best
            settings.ignoreShadowsSingleWindow = true
            settings.ignoreGlobalClipSingleWindow = true
        }
        return settings
    }
}

struct CapturePolicy: Equatable, Sendable {
    let active: Bool
    let windowCount: Int
    let minimized: Bool

    var multiWindow: Bool { windowCount > 1 }

    // The subscription's maxFPS still caps this policy.
    var targetFPS: Int32 {
        if minimized { return 1 }
        if !multiWindow { return .max }
        if windowCount == 2 { return active ? 45 : 6 }
        return active ? 40 : 4
    }

    var backgroundInterval: UInt64 { windowCount == 2 ? 160_000_000 : 240_000_000 }

    var jpegQuality: Double { active ? 0.88 : 0.80 }

    var refinesStaticFrames: Bool { !minimized && active }
}

final class CaptureOutput: NSObject, SCStreamOutput, SCStreamDelegate, @unchecked Sendable {
    private static let rectValueEncoding = String(cString: NSValue(rect: .zero).objCType)

    private struct LiveLayout: Equatable, Sendable {
        let crop: CGRect
        let scaleMilli: UInt32
    }

    private struct Frame: Sendable {
        let spec: CaptureSpec
        let jpegQuality: Double
        let generation: UInt64
    }

    let queue = DispatchQueue(label: "com.reims.coherence.capture", qos: .userInitiated)
    private let pngQueue = DispatchQueue(label: "com.reims.coherence.capture.png", qos: .utility)
    private let context = CIContext()
    private let srgbColorSpace = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
    private let hasPendingFrame: @Sendable () -> Bool
    private let submit: @Sendable (CaptureOutput, Data, Bool) -> Bool
    private let failure: @Sendable (AgentFailure, CaptureOutput, Bool) -> Void

    // The state lock covers generation validation and packet publication as one operation.
    private let stateLock = NSLock()
    private var spec: CaptureSpec
    private var policy: CapturePolicy
    private var lastEncodeAt: UInt64 = 0
    private var hasPublishedFrame = false
    private var lastFrame: Data?
    private var liveLayout: LiveLayout?
    private var needsFullFrame = true
    private var finished = false
    private var frameGeneration: UInt64 = 0
    private var pngGeneration: UInt64 = 0
    private var pngSettled = false
    private var pendingPNG: DispatchWorkItem?
    private var pendingImage: CGImage?

    init(spec: CaptureSpec, policy: CapturePolicy, hasPendingFrame: @escaping @Sendable () -> Bool,
         submit: @escaping @Sendable (CaptureOutput, Data, Bool) -> Bool,
         failure: @escaping @Sendable (AgentFailure, CaptureOutput, Bool) -> Void) {
        self.spec = spec
        self.policy = policy
        self.hasPendingFrame = hasPendingFrame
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
            hasPublishedFrame = false
            lastFrame = nil
        }
    }

    var currentSpec: CaptureSpec {
        stateLock.withLock { spec }
    }

    func updateSpec(_ spec: CaptureSpec) {
        stateLock.withLock {
            self.spec = spec
            lastPacket = nil
            lastFrame = nil
            frameGeneration &+= 1
            needsFullFrame = true
            lastFrame = nil
            cancelPendingPNG()
        }
    }

    func updatePolicy(_ updated: CapturePolicy) {
        stateLock.withLock {
            if policy.minimized != updated.minimized {
                frameGeneration &+= 1
                needsFullFrame = true
                cancelPendingPNG()
                if !updated.minimized {
                    lastFrame = nil
                    lastEncodeAt = 0
                }
            } else if policy.refinesStaticFrames && !updated.refinesStaticFrames {
                cancelPendingPNG()
            }
            policy = updated
        }
    }

    func markNeedsFullFrame() {
        stateLock.withLock {
            needsFullFrame = true
            cancelPendingPNG()
        }
    }

    // A delta invalidates the previous full image. A new connection cannot use
    // that image as a base, even if the window has stopped producing samples.
    func replayIfCurrent() -> Bool {
        stateLock.withLock {
            needsFullFrame = true
            guard !finished, !policy.minimized, hasPublishedFrame else { return true }
            guard let lastFrame else { return false }
            _ = submit(self, lastFrame, false)
            return true
        }
    }

    var hasFrame: Bool {
        stateLock.withLock { hasPublishedFrame }
    }

    func deliverStaticImage(_ cgImage: CGImage, spec: CaptureSpec) {
        pngQueue.async {
            let generation: UInt64? = self.stateLock.withLock {
                guard !self.finished, !self.policy.minimized,
                      !self.hasPublishedFrame, self.spec == spec else { return nil }
                return self.frameGeneration
            }
            guard let generation else { return }
            guard let packet = self.encode(cgImage, spec: spec, logicalWidth: spec.size.width, format: .png) else {
                logAgentError("Fallback screenshot for window \(spec.windowID) failed: Could not encode the image as PNG.")
                return
            }
            self.stateLock.withLock {
                guard !self.finished, !self.policy.minimized, self.spec == spec,
                      self.frameGeneration == generation, !self.hasPublishedFrame else { return }
                self.publishFull(packet, layout: nil)
            }
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sample: CMSampleBuffer, of type: SCStreamOutputType) {
        guard type == .screen else { return }
        processSample(sample)
    }

    private func processSample(_ sample: CMSampleBuffer) {
        guard sample.isValid,
              let attachments = (CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false)
                                 as? [[SCStreamFrameInfo: Any]])?.first,
              let rawStatus = attachments[.status] as? Int, let status = SCFrameStatus(rawValue: rawStatus) else {
            markNeedsFullFrame()
            return
        }
        if status != .complete && status != .started && status != .idle {
            markNeedsFullFrame()
            return
        }
        guard let buffer = sample.imageBuffer else {
            if status != .idle { markNeedsFullFrame() }
            return
        }

        let frame: Frame? = stateLock.withLock {
            guard !finished, !policy.minimized,
                  status == .complete || status == .started || (status == .idle && !hasPublishedFrame) else { return nil }
            let now = DispatchTime.now().uptimeNanoseconds
            if !policy.active, policy.multiWindow, now - lastEncodeAt < policy.backgroundInterval {
                needsFullFrame = true
                lastFrame = nil
                return nil
            }
            lastEncodeAt = now
            frameGeneration &+= 1
            return Frame(spec: spec, jpegQuality: policy.jpegQuality, generation: frameGeneration)
        }
        guard let frame else { return }
        guard encodeFrame(buffer, attachments: attachments, frame: frame, allowsDelta: status == .complete) else {
            finish()
            failure(AgentFailure("capture_failed", "Could not encode the window frame as JPEG."), self, false)
            return
        }
    }

    // Call with stateLock held. Policy changes cancel refinements without discarding a live JPEG.
    private func cancelPendingPNG() {
        pngGeneration &+= 1
        pngSettled = false
        pendingPNG?.cancel()
        pendingPNG = nil
        pendingImage = nil
    }

    // Call with stateLock held.
    private func publishFull(_ packet: Data, layout: LiveLayout?) {
        hasPublishedFrame = true
        lastFrame = packet
        liveLayout = layout
        let continuous = submit(self, packet, false)
        needsFullFrame = !continuous || layout == nil
    }

    // Call with stateLock held. A small change can update the snapshot without restarting the timer.
    private func schedulePNG(_ image: CGImage, spec: CaptureSpec, logicalWidth: CGFloat, layout: LiveLayout) {
        pendingImage = image
        guard pendingPNG == nil else { return }
        let generation = pngGeneration
        let work = DispatchWorkItem { [weak self] in
            guard let self else { return }
            while true {
                let image: CGImage? = self.stateLock.withLock {
                    guard !self.finished, self.spec == spec, self.pngGeneration == generation else { return nil }
                    defer { self.pendingImage = nil }
                    return self.pendingImage
                }
                guard let image else { return }
                let packet = self.encode(image, spec: spec, logicalWidth: logicalWidth, format: .png)
                let done = self.stateLock.withLock {
                    guard !self.finished, self.spec == spec, self.pngGeneration == generation else { return true }
                    // A patch arrived while encoding. Publishing now could replace that patch in the send queue.
                    guard self.pendingImage == nil else { return false }
                    self.pendingPNG = nil
                    guard let packet else {
                        logAgentError("Could not encode the static window frame as PNG for window \(spec.windowID).")
                        return true
                    }
                    self.publishFull(packet, layout: layout)
                    self.pngSettled = !self.needsFullFrame
                    return true
                }
                if done { return }
            }
        }
        pendingPNG = work
        pngQueue.asyncAfter(deadline: .now() + .milliseconds(280), execute: work)
    }

    private func encodeFrame(_ buffer: CVPixelBuffer, attachments: [SCStreamFrameInfo: Any],
                             frame: Frame, allowsDelta: Bool) -> Bool {
        if CVPixelBufferGetPixelFormatType(buffer) != kCVPixelFormatType_32BGRA {
            let input = CIImage(cvPixelBuffer: buffer)
            guard let image = context.createCGImage(input, from: input.extent, format: .RGBA8,
                                                    colorSpace: srgbColorSpace, deferred: false) else { return false }
            return encodeLiveImage(image, attachments: attachments, frame: frame, allowsDelta: false) { image }
        }

        guard CVPixelBufferLockBaseAddress(buffer, .readOnly) == kCVReturnSuccess else { return false }
        defer { CVPixelBufferUnlockBaseAddress(buffer, .readOnly) }

        let width = CVPixelBufferGetWidth(buffer)
        let height = CVPixelBufferGetHeight(buffer)
        let bytesPerRow = CVPixelBufferGetBytesPerRow(buffer)
        guard let baseAddress = CVPixelBufferGetBaseAddress(buffer) else { return false }
        let byteCount = bytesPerRow * height
        let bitmapInfo = CGBitmapInfo(rawValue: CGImageAlphaInfo.noneSkipFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue)
        let target = frame.spec.pixelSize
        let source = CGSize(width: width, height: height)
        if source == frame.spec.sourceSize, target != source {
            guard let scaled = CGContext(data: nil, width: Int(target.width), height: Int(target.height),
                                         bitsPerComponent: 8, bytesPerRow: 0, space: srgbColorSpace,
                                         bitmapInfo: bitmapInfo.rawValue) else { return false }
            var input = vImage_Buffer(data: baseAddress, height: vImagePixelCount(height),
                                      width: vImagePixelCount(width), rowBytes: bytesPerRow)
            var output = vImage_Buffer(data: scaled.data, height: vImagePixelCount(scaled.height),
                                       width: vImagePixelCount(scaled.width), rowBytes: scaled.bytesPerRow)
            guard vImageScale_ARGB8888(&input, &output, nil, vImage_Flags(kvImageHighQualityResampling)) == kvImageNoError,
                  let image = scaled.makeImage() else { return false }
            return encodeLiveImage(image, attachments: attachments, frame: frame, allowsDelta: allowsDelta,
                                   sourceSize: source) { image }
        }
        func makeImage(_ provider: CGDataProvider) -> CGImage? {
            CGImage(width: width, height: height, bitsPerComponent: 8, bitsPerPixel: 32,
                    bytesPerRow: bytesPerRow, space: srgbColorSpace, bitmapInfo: bitmapInfo,
                    provider: provider, decode: nil, shouldInterpolate: false, intent: .defaultIntent)
        }

        // The borrowed provider and its cropped image are used only by the synchronous JPEG encode.
        guard let provider = CGDataProvider(dataInfo: nil, data: baseAddress, size: byteCount, releaseData: { _, _, _ in }),
              let image = makeImage(provider) else { return false }
        return encodeLiveImage(image, attachments: attachments, frame: frame, allowsDelta: allowsDelta) {
            guard let pixels = CFDataCreate(nil, baseAddress.assumingMemoryBound(to: UInt8.self), byteCount),
                  let ownedProvider = CGDataProvider(data: pixels) else { return nil }
            return makeImage(ownedProvider)
        }
    }

    private func encodeLiveImage(_ bitmap: CGImage, attachments: [SCStreamFrameInfo: Any],
                                 frame: Frame, allowsDelta: Bool, sourceSize: CGSize? = nil,
                                 snapshot: () -> CGImage?) -> Bool {
        let rect = (attachments[.contentRect] as? NSDictionary).flatMap {
            CGRect(dictionaryRepresentation: $0 as CFDictionary)
        }
        let contentScale = attachments[.contentScale] as? CGFloat ?? 1
        let logicalWidth = rect.flatMap { $0.width > 0 && contentScale > 0 ? $0.width / contentScale : nil }
            ?? frame.spec.size.width

        let bounds = CGRect(x: 0, y: 0, width: bitmap.width, height: bitmap.height)
        let source = CGRect(origin: .zero, size: sourceSize ?? bounds.size)
        let transform = CGAffineTransform(scaleX: bounds.width / source.width, y: bounds.height / source.height)
        let crop: CGRect
        if let rect, !rect.isEmpty, let surfaceScale = attachments[.scaleFactor] as? CGFloat {
            // Content is in points, dirty rectangles in source pixels. Both use a top-left origin.
            crop = rect.applying(transform.scaledBy(x: surfaceScale, y: surfaceScale)).integral.intersection(bounds)
        } else {
            crop = bounds
        }
        guard !crop.isEmpty else { return false }
        let layout = LiveLayout(crop: crop, scaleMilli: UInt32((crop.width / logicalWidth * 1000).rounded()))
        func refineIfNeeded() {
            guard policy.refinesStaticFrames, !pngSettled,
                  let owned = snapshot(), let image = (crop == bounds ? owned : owned.cropping(to: crop)) else { return }
            schedulePNG(image, spec: frame.spec, logicalWidth: logicalWidth, layout: layout)
        }
        if allowsDelta,
           stateLock.withLock({ !needsFullFrame && liveLayout == layout && frameGeneration == frame.generation }),
           let dirty = dirtyRegion(attachments[.dirtyRects], in: source, transform: transform, crop: crop) {
            let dirtyArea = dirty.width * dirty.height
            let fullArea = crop.width * crop.height
            if dirtyArea * 100 <= fullArea * 55,
               !hasPendingFrame(), let image = bitmap.cropping(to: dirty.offsetBy(dx: crop.minX, dy: crop.minY)),
               let packet = encode(image, spec: frame.spec, logicalWidth: logicalWidth, format: .jpeg,
                                   jpegQuality: 0.92, patch: (layout, dirty)) {
                let accepted = stateLock.withLock {
                    guard !finished, !policy.minimized, frameGeneration == frame.generation, !needsFullFrame else {
                        return false
                    }
                    let continuous = submit(self, packet, true)
                    if continuous {
                        lastFrame = nil
                        if dirtyArea * 100 > fullArea * 5 { cancelPendingPNG() }
                        refineIfNeeded()
                    }
                    needsFullFrame = !continuous
                    return continuous
                }
                if accepted { return true }
            }
        }
        guard let image = (crop == bounds ? bitmap : bitmap.cropping(to: crop)),
              let packet = encode(image, spec: frame.spec, logicalWidth: logicalWidth, format: .jpeg,
                                  jpegQuality: frame.jpegQuality) else { return false }

        stateLock.withLock {
            guard !finished, !policy.minimized, spec == frame.spec, frameGeneration == frame.generation else { return }
            cancelPendingPNG()
            if needsFullFrame || packet != lastFrame || layout != liveLayout {
                publishFull(packet, layout: layout)
            }
            refineIfNeeded()
        }
        return true
    }

    private func dirtyRegion(_ value: Any?, in bounds: CGRect, transform: CGAffineTransform, crop: CGRect) -> CGRect? {
        guard let entries = value as? [Any], !entries.isEmpty else { return nil }
        var union = CGRect.null
        for entry in entries {
            let rect: CGRect
            if let dictionary = entry as? NSDictionary,
               let decoded = CGRect(dictionaryRepresentation: dictionary as CFDictionary) {
                rect = decoded
            } else if let boxed = entry as? NSValue, String(cString: boxed.objCType) == Self.rectValueEncoding {
                rect = boxed.rectValue
            } else {
                return nil
            }
            guard rect.origin.x.isFinite, rect.origin.y.isFinite, rect.size.width.isFinite, rect.size.height.isFinite,
                  rect.size.width >= 0, rect.size.height >= 0, bounds.contains(rect) else { return nil }
            if rect.isEmpty { continue }
            union = union.union(rect)
        }
        guard !union.isNull else { return nil }
        let clipped = union.applying(transform).intersection(crop)
        guard !clipped.isEmpty else { return nil }
        let relative = clipped.offsetBy(dx: -crop.minX, dy: -crop.minY).insetBy(dx: -8, dy: -8)
        let x = floor(relative.minX / 8) * 8
        let y = floor(relative.minY / 8) * 8
        let aligned = CGRect(x: x, y: y, width: ceil(relative.maxX / 8) * 8 - x,
                             height: ceil(relative.maxY / 8) * 8 - y)
        return aligned.intersection(CGRect(origin: .zero, size: crop.size))
    }

    private func encode(_ image: CGImage, spec: CaptureSpec, logicalWidth: CGFloat, format: UTType,
                        jpegQuality: Double? = nil, patch: (layout: LiveLayout, dirty: CGRect)? = nil) -> Data? {
        let payload = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(payload as CFMutableData, format.identifier as CFString, 1, nil) else {
            return nil
        }
        let options = jpegQuality.map { [kCGImageDestinationLossyCompressionQuality as String: $0] as CFDictionary }
        CGImageDestinationAddImage(destination, image, options)
        guard CGImageDestinationFinalize(destination) else { return nil }

        var packet = Data("RCFR".utf8)
        let width = patch.map { UInt32($0.layout.crop.width) } ?? UInt32(image.width)
        let height = patch.map { UInt32($0.layout.crop.height) } ?? UInt32(image.height)
        let scaleMilli = patch?.layout.scaleMilli ?? UInt32((Double(image.width) / Double(logicalWidth) * 1000).rounded())
        let formatWord: UInt32 = patch != nil ? 5 : (format == .jpeg ? 3 : 1)
        var words = [spec.windowID, width, height, formatWord, scaleMilli, spec.popup ? 1 : 0]
        if let dirty = patch?.dirty {
            words += [UInt32(dirty.minX), UInt32(dirty.minY), UInt32(dirty.width), UInt32(dirty.height)]
        }
        for word in words {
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
