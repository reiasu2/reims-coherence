import ApplicationServices
import Dispatch
import Foundation
import ScreenCaptureKit

private struct Subscription {
    let pid: Int32
    let maxFPS: Int32
    let followPopups: Bool
}

@MainActor
final class AgentConnection {
    private let socket: URLSessionWebSocketTask
    private let input = GuestInput()
    private let encoder = JSONEncoder()
    private let decoder = JSONDecoder()
    private var permissions = readPermissions()
    private var catalog: WindowCatalog?
    private var subscriptions: [UInt32: Subscription] = [:]
    private var tracked: [UInt32: Int32] = [:]
    private var captures: [UInt32: WindowCapture] = [:]
    private var unavailable: Set<UInt32> = []
    private var failed: [UInt32: CaptureSpec] = [:]

    init(socket: URLSessionWebSocketTask) {
        self.socket = socket
    }

    func run() async throws {
        socket.resume()
        try await send(hello())
        try await withThrowingTaskGroup(of: Void.self) { group in
            group.addTask { try await self.receive() }
            group.addTask { try await self.poll() }
            defer {
                group.cancelAll()
                socket.cancel(with: .goingAway, reason: nil)
            }
            _ = try await group.next()
        }
    }

    func shutdown() async {
        socket.cancel(with: .goingAway, reason: nil)
        let active = Array(captures.values)
        captures.removeAll()
        for capture in active {
            await stop(capture)
        }
    }

    private func hello() -> AgentMessage {
        #if arch(arm64)
        let architecture = "arm64"
        #else
        let architecture = "x86_64"
        #endif
        let version = ProcessInfo.processInfo.operatingSystemVersion
        return AgentMessage(type: "hello", agentVersion: "0.1.0", hostName: ProcessInfo.processInfo.hostName,
                            macOSVersion: "\(version.majorVersion).\(version.minorVersion).\(version.patchVersion)",
                            arch: architecture, permissions: permissions)
    }

    private func send(_ message: AgentMessage) async throws {
        let json = try encoder.encode(message)
        try await socket.send(.string(String(decoding: json, as: UTF8.self)))
    }

    private func receive() async throws {
        while !Task.isCancelled {
            guard case let .string(json) = try await socket.receive() else {
                try await send(AgentMessage(type: "error", code: "invalid_request", message: "Expected a JSON text message."))
                continue
            }
            let command: Command
            do {
                command = try decoder.decode(Command.self, from: Data(json.utf8))
            } catch {
                try await send(AgentMessage(type: "error", code: "invalid_request", message: String(describing: error)))
                continue
            }
            let response: AgentMessage?
            do {
                response = try await respond(to: command)
            } catch {
                response = AgentMessage(type: "error", requestId: command.requestId,
                                        code: (error as? AgentFailure)?.code ?? "operation_failed",
                                        message: error.localizedDescription)
            }
            if let response { try await send(response) }
        }
    }

    private func respond(to command: Command) async throws -> AgentMessage? {
        switch command.type {
        case "ping":
            return AgentMessage(type: "pong", ts: try command.require(command.ts, "ts"))
        case "list_apps":
            return AgentMessage(type: "apps_snapshot", requestId: command.requestId,
                                apps: try GuestApplications.scan(includeIcons: command.includeIcons == true))
        case "launch_app":
            try await GuestApplications.launch(bundleID: command.bundleId, path: command.path, arguments: command.args ?? [])
        case "list_windows":
            let current = try WindowCatalog(accessibility: permissions.accessibility)
            return snapshot(current, requestID: command.requestId)
        case "subscribe_window":
            let window = try requestedWindow(command, refresh: true)
            let fps = try command.require(command.maxFps, "maxFps")
            guard fps > 0, command.format == "png" else {
                throw AgentFailure("invalid_request", "subscribe_window requires a positive maxFps and PNG format.")
            }
            guard permissions.screenRecording else {
                throw AgentFailure("permission_required", "Grant Screen Recording permission to share a window.")
            }
            subscriptions[window.id] = Subscription(pid: window.pid, maxFPS: fps, followPopups: command.followPopups == true)
            tracked[window.id] = window.pid
            failed.removeValue(forKey: window.id)
        case "unsubscribe_window":
            let id = try command.require(command.windowId, "windowId")
            subscriptions.removeValue(forKey: id)
            tracked.removeValue(forKey: id)
            input.discardWindow(id)
        case "focus_window", "resize_window", "close_window", "input_mouse", "input_key", "input_text":
            guard permissions.accessibility else {
                throw AgentFailure("permission_required", "Grant Accessibility permission to control windows and send input.")
            }
            let control = !command.type.hasPrefix("input_")
            let window = try requestedWindow(command, refresh: control)
            switch command.type {
            case "focus_window": try input.focus(window)
            case "resize_window":
                try input.resize(window, width: command.require(command.width, "width"), height: command.require(command.height, "height"))
            case "close_window": try input.close(window)
            case "input_mouse": try input.mouse(command, window: window)
            case "input_key": try input.key(command, window: window)
            case "input_text": try input.text(command.require(command.text, "text"), window: window)
            default: break
            }
        case "request_permissions":
            let options = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
            _ = AXIsProcessTrustedWithOptions(options)
            _ = CGRequestScreenCaptureAccess()
            permissions = readPermissions()
            return hello()
        default:
            throw AgentFailure("unknown_message", "Unsupported message type \(command.type).")
        }
        return nil
    }

    private func requestedWindow(_ command: Command, refresh: Bool) throws -> GuestWindow {
        let id = try command.require(command.windowId, "windowId")
        let pid = try command.require(command.pid, "pid")
        if !refresh, let window = catalog?.windows.first(where: { $0.id == id && $0.pid == pid }) { return window }
        return try WindowCatalog(accessibility: false).find(id, pid: pid)
    }

    private func poll() async throws {
        let initialApps: AgentMessage
        do {
            initialApps = AgentMessage(type: "apps_snapshot", apps: try GuestApplications.scan(includeIcons: true))
        } catch {
            initialApps = AgentMessage(type: "error", code: "app_scan_failed", message: error.localizedDescription)
        }
        try await send(initialApps)
        while !Task.isCancelled {
            let currentPermissions = readPermissions()
            if currentPermissions != permissions {
                permissions = currentPermissions
                try await send(hello())
            }
            let current = try WindowCatalog(accessibility: permissions.accessibility)
            if current != catalog {
                catalog = current
                try await send(snapshot(current))
            }
            try await reconcile(current.windows)
            try await Task.sleep(nanoseconds: 250_000_000)
        }
    }

    private func snapshot(_ current: WindowCatalog, requestID: String? = nil) -> AgentMessage {
        AgentMessage(type: "windows_snapshot", requestId: requestID, activePid: current.activePID, windows: current.windows)
    }

    private func subscription(for window: GuestWindow) -> Subscription? {
        if let direct = subscriptions[window.id], direct.pid == window.pid { return direct }
        guard window.isPopup, let owner = window.ownerWindowId, let parent = subscriptions[owner],
              parent.pid == window.pid, parent.followPopups else { return nil }
        return parent
    }

    private func reconcile(_ windows: [GuestWindow]) async throws {
        let byID = Dictionary(uniqueKeysWithValues: windows.map { ($0.id, $0) })
        for (id, pid) in tracked where byID[id]?.pid != pid {
            subscriptions.removeValue(forKey: id)
            input.discardWindow(id)
            try await send(AgentMessage(type: "window_closed", windowId: id))
        }
        let subscribed = windows.compactMap { window in subscription(for: window).map { (window, $0) } }
        tracked = Dictionary(uniqueKeysWithValues: subscribed.map { ($0.0.id, $0.0.pid) })
        let desired = permissions.screenRecording ? Dictionary(uniqueKeysWithValues: subscribed.map { window, rule in
            (window.id, CaptureSpec(window: window, maxFPS: rule.maxFPS))
        }) : [:]
        failed = failed.filter { desired[$0.key] == $0.value }
        unavailable = unavailable.filter { desired[$0] != nil }

        for (id, capture) in captures where desired[id] != capture.spec {
            captures.removeValue(forKey: id)
            await stop(capture)
        }
        let needed = desired.values.filter { captures[$0.windowID] == nil && failed[$0.windowID] != $0 }
        guard !needed.isEmpty else { return }

        let content: SCShareableContent
        do {
            content = try await SCShareableContent.excludingDesktopWindows(true, onScreenWindowsOnly: false)
        } catch {
            for spec in needed { failed[spec.windowID] = spec }
            try await send(AgentMessage(type: "error", code: "capture_list_failed", message: error.localizedDescription))
            return
        }
        let shareable = Dictionary(uniqueKeysWithValues: content.windows.map { ($0.windowID, $0) })
        for spec in needed {
            try Task.checkCancellation()
            let id = spec.windowID
            guard let window = byID[id], subscription(for: window)?.maxFPS == spec.maxFPS else { continue }
            guard let source = shareable[id], source.owningApplication?.processID == spec.pid else {
                if unavailable.insert(id).inserted {
                    try await send(AgentMessage(type: "error", code: "capture_unavailable",
                                                message: "ScreenCaptureKit cannot share window \(id) at the moment."))
                }
                continue
            }
            unavailable.remove(id)
            let output = CaptureOutput(spec: spec) { [weak self] reason, output, stopped in
                Task { await self?.captureFailed(id: id, output: output, reason: reason, stopped: stopped) }
            }
            let filter = SCContentFilter(desktopIndependentWindow: source)
            let stream = SCStream(filter: filter, configuration: spec.configuration, delegate: output)
            do {
                try stream.addStreamOutput(output, type: .screen, sampleHandlerQueue: output.queue)
                let sender = Task { [weak self] in
                    guard let self else { return }
                    await self.sendFrames(from: output, spec: spec)
                }
                captures[id] = WindowCapture(spec: spec, output: output, stream: stream, sender: sender)
                try await stream.startCapture()
            } catch {
                captures.removeValue(forKey: id)?.sender.cancel()
                failed[id] = spec
                try await send(AgentMessage(type: "error", code: "capture_failed",
                                            message: "Window \(id): \(error.localizedDescription)"))
            }
        }
    }

    private func sendFrames(from output: CaptureOutput, spec: CaptureSpec) async {
        let id = spec.windowID
        let interval = 1_000_000_000 / UInt64(spec.maxFPS)
        var lastFrame: Data?
        for await frame in output.frames {
            guard captures[id]?.output === output, let window = catalog?.windows.first(where: { $0.id == id }) else { return }
            guard subscription(for: window)?.maxFPS == spec.maxFPS, frame != lastFrame else { continue }
            let started = DispatchTime.now().uptimeNanoseconds
            do {
                try await socket.send(.data(frame))
            } catch {
                if !Task.isCancelled {
                    logAgentError("Frame send failed: \(error.localizedDescription)")
                    socket.cancel(with: .goingAway, reason: nil)
                }
                return
            }
            lastFrame = frame
            let elapsed = DispatchTime.now().uptimeNanoseconds - started
            if elapsed < interval {
                do { try await Task.sleep(nanoseconds: interval - elapsed) }
                catch { return }
            }
        }
    }

    private func captureFailed(id: UInt32, output: CaptureOutput, reason: String, stopped: Bool) async {
        guard let capture = captures[id], capture.output === output else { return }
        captures.removeValue(forKey: id)
        capture.sender.cancel()
        failed[id] = capture.spec
        if !stopped { await stop(capture) }
        do {
            try await send(AgentMessage(type: "error", code: "capture_failed", message: "Window \(id): \(reason)"))
        } catch {
            logAgentError("Could not report capture failure: \(error.localizedDescription)")
            socket.cancel(with: .goingAway, reason: nil)
        }
    }

    private func stop(_ capture: WindowCapture) async {
        capture.sender.cancel()
        do { try await capture.stream.stopCapture() }
        catch { logAgentError("Could not stop window \(capture.spec.windowID): \(error.localizedDescription)") }
    }
}

private func readPermissions() -> Permissions {
    Permissions(screenRecording: CGPreflightScreenCaptureAccess(), accessibility: AXIsProcessTrusted())
}
