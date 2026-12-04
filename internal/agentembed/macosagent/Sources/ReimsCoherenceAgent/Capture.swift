import AppKit
import CoreImage
import CoreMedia
import Dispatch
import ImageIO
import ScreenCaptureKit
import UniformTypeIdentifiers

private let maxFrameDim = 8192
private let maxFramePixels = 4096 * 2160

struct CaptureSpec: Equatable {
    let windowID: UInt32
    let pid: Int32
    let size: CGSize
    let scale: CGFloat
    let popup: Bool
    let maxFPS: Int32

    @MainActor
    init(window: GuestWindow, maxFPS: Int32) {
        windowID = window.id
        pid = window.pid
        size = window.bounds.size
        popup = window.isPopup
        self.maxFPS = maxFPS
        scale = Self.liveDisplayScale(for: window.bounds)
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

    var configuration: SCStreamConfiguration {
        let rawW = ceil(size.width * scale)
        let rawH = ceil(size.height * scale)
        let fit = min(1, CGFloat(maxFrameDim) / rawW, CGFloat(maxFrameDim) / rawH,
                      sqrt(CGFloat(maxFramePixels) / (rawW * rawH)))
        let settings = SCStreamConfiguration()
        settings.width = max(1, Int((rawW * fit).rounded(.down)))
        settings.height = max(1, Int((rawH * fit).rounded(.down)))
        settings.minimumFrameInterval = CMTime(value: 1, timescale: maxFPS)
        settings.pixelFormat = kCVPixelFormatType_32BGRA
        settings.showsCursor = false
        settings.scalesToFit = false
        if #available(macOS 14.0, *) {
            settings.captureResolution = .best
            settings.ignoreShadowsSingleWindow = true
            settings.ignoreGlobalClipSingleWindow = true
        }
        return settings
    }
}

final class CaptureOutput: NSObject, SCStreamOutput, SCStreamDelegate, @unchecked Sendable {
    let queue = DispatchQueue(label: "com.reims.coherence.capture", qos: .userInitiated)
    let frames: AsyncStream<Data>
    private let continuation: AsyncStream<Data>.Continuation
    private let context = CIContext()
    private let srgbColorSpace = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
    private var spec: CaptureSpec
    private let failure: @Sendable (AgentFailure, CaptureOutput, Bool) -> Void
    private let packetLock = NSLock()
    private var lastPacket: Data?
    private var lastFrame: Data?
    // Capture and debounce state are confined to queue.
    private var finished = false
    private var pendingPNG: DispatchWorkItem?
    private var pendingImage: CGImage?

    init(spec: CaptureSpec, failure: @escaping @Sendable (AgentFailure, CaptureOutput, Bool) -> Void) {
        let channel = AsyncStream<Data>.makeStream(bufferingPolicy: .bufferingNewest(1))
        frames = channel.stream
        continuation = channel.continuation
        self.spec = spec
        self.failure = failure
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        finish()
        failure(captureError(error, code: "capture_failed"), self, true)
    }

    func finish() {
        queue.async { self.finishOnQueue() }
    }

    private func finishOnQueue() {
        finished = true
        pendingPNG?.cancel()
        pendingPNG = nil
        pendingImage = nil
        continuation.finish()
    }

    var currentSpec: CaptureSpec {
        packetLock.lock()
        defer { packetLock.unlock() }
        return spec
    }

    func updateSpec(_ spec: CaptureSpec) {
        packetLock.lock()
        defer { packetLock.unlock() }
        self.spec = spec
    }

    func replayLatestPacket() {
        packetLock.lock()
        defer { packetLock.unlock() }
        lastFrame = nil
        if let lastPacket { continuation.yield(lastPacket) }
    }

    var hasFrame: Bool {
        packetLock.lock()
        defer { packetLock.unlock() }
        return lastPacket != nil
    }

    func deliverStaticImage(_ cgImage: CGImage, spec: CaptureSpec) {
        queue.async {
            guard !self.finished, !self.hasFrame, self.currentSpec == spec else { return }
            guard let packet = self.encode(cgImage, spec: spec, logicalWidth: spec.size.width, format: .png) else {
                logAgentError("Fallback screenshot for window \(spec.windowID) failed: Could not encode the image as PNG.")
                return
            }
            self.publish(packet, spec: spec)
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sample: CMSampleBuffer, of type: SCStreamOutputType) {
        guard type == .screen, !finished, sample.isValid,
              let attachments = (CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false)
                                 as? [[SCStreamFrameInfo: Any]])?.first,
              let rawStatus = attachments[.status] as? Int, let status = SCFrameStatus(rawValue: rawStatus),
              let buffer = sample.imageBuffer,
              status == .complete || status == .started || (status == .idle && !hasFrame) else { return }

        let spec = currentSpec
        guard let (image, logicalWidth) = frameImage(buffer, attachments: attachments, spec: spec),
              let packet = encode(image, spec: spec, logicalWidth: logicalWidth, format: .jpeg) else {
            finishOnQueue()
            failure(AgentFailure("capture_failed", "Could not encode the window frame as JPEG."), self, false)
            return
        }
        publish(packet, spec: spec)
        pendingPNG?.cancel()
        pendingImage = image
        let work = DispatchWorkItem { [weak self] in
            guard let self, let image = self.pendingImage else { return }
            self.pendingImage = nil
            self.pendingPNG = nil
            guard self.currentSpec == spec else { return }
            guard let packet = self.encode(image, spec: spec, logicalWidth: logicalWidth, format: .png) else {
                self.finishOnQueue()
                self.failure(AgentFailure("capture_failed", "Could not encode the static window frame as PNG."), self, false)
                return
            }
            self.publish(packet, spec: spec)
        }
        pendingPNG = work
        queue.asyncAfter(deadline: .now() + .milliseconds(180), execute: work)
    }

    private func publish(_ packet: Data, spec: CaptureSpec) {
        packetLock.lock()
        defer { packetLock.unlock() }
        guard self.spec == spec, packet != lastFrame else { return }
        lastPacket = packet
        lastFrame = packet
        continuation.yield(packet)
    }

    private func frameImage(_ buffer: CVPixelBuffer, attachments: [SCStreamFrameInfo: Any],
                            spec: CaptureSpec) -> (CGImage, CGFloat)? {
        guard let bitmap = directImage(buffer) ?? {
            let input = CIImage(cvPixelBuffer: buffer)
            return context.createCGImage(input, from: input.extent)
        }() else { return nil }
        let rect = (attachments[.contentRect] as? NSDictionary).flatMap {
            CGRect(dictionaryRepresentation: $0 as CFDictionary)
        }
        let logicalWidth = rect.flatMap { $0.width > 0 ? $0.width : nil } ?? spec.size.width
        guard let rect, !rect.isEmpty, let surfaceScale = attachments[.scaleFactor] as? CGFloat else {
            return (bitmap, logicalWidth)
        }
        // The frame metadata and CGImage crop both use a top-left origin.
        let bounds = CGRect(x: 0, y: 0, width: bitmap.width, height: bitmap.height)
        let clipped = rect.applying(CGAffineTransform(scaleX: surfaceScale, y: surfaceScale)).integral.intersection(bounds)
        if clipped == bounds { return (bitmap, logicalWidth) }
        guard let image = bitmap.cropping(to: clipped) else { return nil }
        return (image, logicalWidth)
    }

    private func directImage(_ buffer: CVPixelBuffer) -> CGImage? {
        guard CVPixelBufferGetPixelFormatType(buffer) == kCVPixelFormatType_32BGRA,
              CVPixelBufferLockBaseAddress(buffer, .readOnly) == kCVReturnSuccess else { return nil }
        defer { CVPixelBufferUnlockBaseAddress(buffer, .readOnly) }

        let width = CVPixelBufferGetWidth(buffer)
        let height = CVPixelBufferGetHeight(buffer)
        let bytesPerRow = CVPixelBufferGetBytesPerRow(buffer)
        guard width > 0, height > 0, bytesPerRow >= width * 4,
              let baseAddress = CVPixelBufferGetBaseAddress(buffer) else { return nil }

        let pixelData = Data(bytes: baseAddress, count: bytesPerRow * height)
        guard let provider = CGDataProvider(data: pixelData as CFData) else { return nil }
        let bitmapInfo = CGBitmapInfo(rawValue: CGImageAlphaInfo.noneSkipFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue)
        return CGImage(width: width, height: height, bitsPerComponent: 8, bitsPerPixel: 32,
                       bytesPerRow: bytesPerRow, space: srgbColorSpace, bitmapInfo: bitmapInfo,
                       provider: provider, decode: nil, shouldInterpolate: false, intent: .defaultIntent)
    }

    private func encode(_ image: CGImage, spec: CaptureSpec, logicalWidth: CGFloat, format: UTType) -> Data? {
        let payload = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(payload as CFMutableData, format.identifier as CFString, 1, nil) else {
            return nil
        }
        let options = format == .jpeg ? [kCGImageDestinationLossyCompressionQuality as String: 0.78] as CFDictionary : nil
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
    var sender: Task<Void, Never>?
    var startupFailure: (error: AgentFailure, stopped: Bool)?

    init(output: CaptureOutput, stream: SCStream) {
        self.output = output
        self.stream = stream
    }
}
