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
        let displays = NSScreen.screens.compactMap { screen -> (area: CGFloat, scale: CGFloat)? in
            let key = NSDeviceDescriptionKey(rawValue: "NSScreenNumber")
            guard let id = screen.deviceDescription[key] as? NSNumber else { return nil }
            let overlap = window.bounds.intersection(CGDisplayBounds(id.uint32Value))
            guard !overlap.isNull else { return nil }
            return (overlap.width * overlap.height, screen.backingScaleFactor)
        }
        scale = displays.max { $0.area < $1.area }?.scale ?? NSScreen.main?.backingScaleFactor ?? 1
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
    private var spec: CaptureSpec
    private let failure: @Sendable (AgentFailure, CaptureOutput, Bool) -> Void
    private let packetLock = NSLock()
    private var lastPacket: Data?
    private var lastFrame: Data?
    // Only the sample handler mutates this field, on queue.
    private var encodingFailed = false

    init(spec: CaptureSpec, failure: @escaping @Sendable (AgentFailure, CaptureOutput, Bool) -> Void) {
        let channel = AsyncStream<Data>.makeStream(bufferingPolicy: .bufferingNewest(1))
        frames = channel.stream
        continuation = channel.continuation
        self.spec = spec
        self.failure = failure
    }

    func stream(_ stream: SCStream, didStopWithError error: Error) {
        failure(captureError(error, code: "capture_failed"), self, true)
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
            guard !self.hasFrame, self.currentSpec == spec else { return }
            guard let packet = self.encode(cgImage, spec: spec, logicalWidth: spec.size.width) else {
                logAgentError("Fallback screenshot for window \(spec.windowID) failed: Could not encode the image as PNG.")
                return
            }
            self.publish(packet)
        }
    }

    func stream(_ stream: SCStream, didOutputSampleBuffer sample: CMSampleBuffer, of type: SCStreamOutputType) {
        guard type == .screen, !encodingFailed, sample.isValid,
              let attachments = (CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false)
                                 as? [[SCStreamFrameInfo: Any]])?.first,
              let rawStatus = attachments[.status] as? Int, let status = SCFrameStatus(rawValue: rawStatus),
              let buffer = sample.imageBuffer,
              status == .complete || status == .started || (status == .idle && !hasFrame) else { return }

        guard let packet = encode(buffer, attachments: attachments) else {
            encodingFailed = true
            failure(AgentFailure("capture_failed", "Could not encode the window frame as PNG."), self, false)
            return
        }
        publish(packet)
    }

    private func publish(_ packet: Data) {
        packetLock.lock()
        defer { packetLock.unlock() }
        guard packet != lastFrame else { return }
        lastPacket = packet
        lastFrame = packet
        continuation.yield(packet)
    }

    private func encode(_ buffer: CVPixelBuffer, attachments: [SCStreamFrameInfo: Any]) -> Data? {
        let input = CIImage(cvPixelBuffer: buffer)
        guard let bitmap = context.createCGImage(input, from: input.extent) else { return nil }
        let spec = currentSpec
        let rect = (attachments[.contentRect] as? NSDictionary).flatMap {
            CGRect(dictionaryRepresentation: $0 as CFDictionary)
        }
        let logicalWidth = rect.flatMap { $0.width > 0 ? $0.width : nil } ?? spec.size.width
        guard let rect, !rect.isEmpty, let surfaceScale = attachments[.scaleFactor] as? CGFloat else {
            return encode(bitmap, spec: spec, logicalWidth: logicalWidth)
        }
        // The frame metadata and CGImage crop both use a top-left origin.
        let bounds = CGRect(x: 0, y: 0, width: bitmap.width, height: bitmap.height)
        let clipped = rect.applying(CGAffineTransform(scaleX: surfaceScale, y: surfaceScale)).integral.intersection(bounds)
        if clipped == bounds { return encode(bitmap, spec: spec, logicalWidth: logicalWidth) }
        guard let image = bitmap.cropping(to: clipped) else { return nil }
        return encode(image, spec: spec, logicalWidth: logicalWidth)
    }

    private func encode(_ image: CGImage, spec: CaptureSpec, logicalWidth: CGFloat) -> Data? {
        let payload = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(payload as CFMutableData, UTType.png.identifier as CFString, 1, nil) else {
            return nil
        }
        CGImageDestinationAddImage(destination, image, nil)
        guard CGImageDestinationFinalize(destination) else { return nil }

        var packet = Data("RCFR".utf8)
        let effectiveScale = Double(image.width) / Double(logicalWidth)
        let scaleMilli = UInt32((effectiveScale * 1000).rounded())
        for word in [spec.windowID, UInt32(image.width), UInt32(image.height), 1, scaleMilli, spec.popup ? 1 : 0] {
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
