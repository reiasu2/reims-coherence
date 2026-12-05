import AppKit
import ApplicationServices
import Dispatch
import Foundation
import ScreenCaptureKit

private struct Subscription {
    let pid: Int32
    let maxFPS: Int32
    let followPopups: Bool
}

private struct CaptureRetry {
    let count: Int
    let nextAttempt: DispatchTime?
}

private final class CommandQueue: @unchecked Sendable {
    typealias Entry = (command: Command, enqueuedAt: DispatchTime)

    let ready: AsyncStream<Void>
    private let signal: AsyncStream<Void>.Continuation
    private let lock = NSLock()
    private var pending: [Entry] = []

    init() {
        let channel = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        ready = channel.stream
        signal = channel.continuation
    }

    func enqueue(_ command: Command) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        let entry = (command: command, enqueuedAt: DispatchTime.now())
        if let tail = pending.last?.command, tail.windowId == command.windowId, tail.type == command.type {
            if command.type == "resize_window" || (command.type == "input_mouse" && command.kind == "move" && tail.kind == "move") {
                pending[pending.count - 1] = entry
                return true
            }
            if command.type == "input_mouse", command.kind == "scroll", tail.kind == "scroll",
               tail.pid == command.pid, (tail.modifiers ?? []) == (command.modifiers ?? []),
               let merged = command.mergingScroll(after: tail) {
                pending[pending.count - 1] = (merged, entry.enqueuedAt)
                return true
            }
            if command.type == "input_mouse", command.kind == "scroll", tail.kind == "move",
               pending.count >= 2 {
                let previous = pending[pending.count - 2].command
                if previous.type == "input_mouse", previous.kind == "scroll",
                   previous.windowId == command.windowId, previous.pid == command.pid,
                   (previous.modifiers ?? []) == (command.modifiers ?? []),
                   let merged = command.mergingScroll(after: previous) {
                    pending.removeLast()
                    pending[pending.count - 1] = (merged, entry.enqueuedAt)
                    return true
                }
            }
        }
        guard pending.count < 256 else { return false }
        pending.append(entry)
        signal.yield()
        return true
    }

    func dequeue() -> Entry? {
        lock.lock()
        defer { lock.unlock() }
        return pending.isEmpty ? nil : pending.removeFirst()
    }

    func finish() { signal.finish() }
}

@MainActor
final class AgentConnection {
    private static let cursorImages: [(name: String, hotSpot: NSPoint, size: NSSize, tiff: Data)] = {
        let cursors: [(String, NSCursor)] = [
            ("arrow", .arrow),
            ("ibeam", .iBeam),
            ("ibeam", .iBeamCursorForVerticalLayout),
            ("pointer", .pointingHand),
            ("ew-resize", .resizeLeftRight),
            ("ew-resize", .resizeLeft),
            ("ew-resize", .resizeRight),
            ("ns-resize", .resizeUpDown),
            ("ns-resize", .resizeUp),
            ("ns-resize", .resizeDown),
            ("crosshair", .crosshair),
            ("not-allowed", .operationNotAllowed),
        ]
        return cursors.compactMap { name, cursor in
            let image = cursor.image
            guard let tiff = image.tiffRepresentation else { return nil }
            return (name, cursor.hotSpot, image.size, tiff)
        }
    }()

    private let socket: URLSessionWebSocketTask
    private let session: URLSession
    private let dropURL: @Sendable (String, Int) -> URL?
    private let input = GuestInput()
    private let encoder = JSONEncoder()
    private let decoder = JSONDecoder()
    private var permissions = readPermissions()
    private var stageManagerEnabled = readStageManagerEnabled()
    private var catalog: WindowCatalog?
    private var subscriptions: [UInt32: Subscription] = [:]
    private var lastSentCursor: String?
    private var lastCursorCheckAt: UInt64 = 0
    private var dropTasks: [UUID: Task<Void, Never>] = [:]
    private var subscriptionRevision = 0
    private var tracked: [UInt32: Int32] = [:]
    private var captures: [UInt32: WindowCapture] = [:]
    private var starting: [UInt32: Task<Void, Error>] = [:]
    private var retries: [UInt32: CaptureRetry] = [:]

    init(socket: URLSessionWebSocketTask, session: URLSession, dropURL: @escaping @Sendable (String, Int) -> URL?) {
        self.socket = socket
        self.session = session
        self.dropURL = dropURL
    }

    func run() async throws {
        // A single drop can carry ten 32 MiB files plus Base64 and JSON overhead.
        socket.maximumMessageSize = 448 * 1024 * 1024
        socket.resume()
        try await send(hello())
        let commands = CommandQueue()
        let windowLists = CommandQueue()
        try await withThrowingTaskGroup(of: Void.self) { group in
            group.addTask { try await self.receive(commands, windowLists: windowLists) }
            group.addTask { try await self.process(commands) }
            group.addTask { try await self.process(windowLists) }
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
        let drops = Array(dropTasks.values)
        dropTasks.removeAll()
        for task in drops { task.cancel() }
        let pending = Array(starting.values)
        for task in pending { task.cancel() }
        for task in drops { await task.value }
        for task in pending { _ = await task.result }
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
        return AgentMessage(type: "hello", agentVersion: AgentMain.version, hostName: ProcessInfo.processInfo.hostName,
                            macOSVersion: "\(version.majorVersion).\(version.minorVersion).\(version.patchVersion)",
                            arch: architecture, permissions: permissions, stageManagerEnabled: stageManagerEnabled)
    }

    private func send(_ message: some Encodable) async throws {
        let json = try encoder.encode(message)
        try await socket.send(.string(String(decoding: json, as: UTF8.self)))
    }

    private func currentCursorName() -> String {
        guard let cursor = NSCursor.currentSystem else { return "arrow" }
        let image = cursor.image
        let hotSpot = cursor.hotSpot
        let size = image.size
        let candidates = Self.cursorImages.filter { $0.hotSpot == hotSpot && $0.size == size }
        guard !candidates.isEmpty, let tiff = image.tiffRepresentation else { return "arrow" }
        return candidates.first { $0.tiff == tiff }?.name ?? "arrow"
    }

    private func sendCursorChange() async throws {
        guard !subscriptions.isEmpty else { return }
        lastCursorCheckAt = DispatchTime.now().uptimeNanoseconds
        let name = currentCursorName()
        guard name != lastSentCursor else { return }
        lastSentCursor = name
        try await send(AgentMessage(type: "cursor_changed", cursor: name))
    }

    private func receive(_ commands: CommandQueue, windowLists: CommandQueue) async throws {
        defer {
            commands.finish()
            windowLists.finish()
        }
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
            if command.type == "ping" {
                try await handle(command)
            } else {
                let queue = command.type == "list_windows" ? windowLists : commands
                if !queue.enqueue(command) {
                    try await send(AgentMessage(type: "error", requestId: command.requestId, windowId: command.windowId,
                                                code: "command_queue_full", message: "Too many pending commands."))
                }
            }
        }
    }

    private func process(_ commands: CommandQueue) async throws {
        for await _ in commands.ready {
            while let entry = commands.dequeue() {
                try Task.checkCancellation()
                try await handle(entry.command, enqueuedAt: entry.enqueuedAt)
            }
        }
    }

    private func handle(_ command: Command, enqueuedAt: DispatchTime = .now()) async throws {
        let response: (any Encodable)?
        do {
            response = try await respond(to: command, enqueuedAt: enqueuedAt)
        } catch {
            let code = (error as? AgentFailure)?.code ?? "operation_failed"
            response = AgentMessage(type: "error", requestId: command.requestId, windowId: command.windowId, code: code,
                                    message: error.localizedDescription)
        }
        guard let response else {
            if command.type == "input_mouse", command.kind != "scroll",
               DispatchTime.now().uptimeNanoseconds - lastCursorCheckAt >= 60_000_000 {
                try await sendCursorChange()
            }
            return
        }
        try await send(response)
        if let ack = response as? CommandAckMessage, let id = ack.windowId, command.type == "subscribe_window" {
            captures[id]?.output.replayLatestPacket()
            sendFrames(for: id)
        }
    }

    private func respond(to command: Command, enqueuedAt: DispatchTime) async throws -> (any Encodable)? {
        switch command.type {
        case "ping":
            return AgentMessage(type: "pong", ts: try command.require(command.ts, "ts"))
        case "list_apps":
            return AgentMessage(type: "apps_snapshot", requestId: command.requestId,
                                apps: try GuestApplications.scan(includeIcons: command.includeIcons == true))
        case "launch_app":
            let requestID = try command.require(command.requestId, "requestId")
            let pid = try await GuestApplications.launch(bundleID: command.bundleId, path: command.path, arguments: command.args ?? [])
            return CommandAckMessage(requestId: requestID, pid: pid)
        case "list_windows":
            let current = try await WindowCatalog.scan(accessibility: permissions.accessibility)
            return snapshot(current, requestID: command.requestId)
        case "list_menu_bar", "press_menu_item":
            guard permissions.accessibility else {
                throw AgentFailure("permission_required", "Grant Accessibility permission to control the menu bar.")
            }
            let requestID = try command.require(command.requestId, "requestId")
            let pid = try command.require(command.pid, "pid")
            if command.type == "list_menu_bar" {
                let menus = try await GuestMenuBar.list(pid: pid)
                return AgentMessage(type: "menu_bar_snapshot", requestId: requestID, pid: pid, menus: menus)
            }
            try await GuestMenuBar.press(pid: pid, path: command.require(command.menuPath, "path"))
            return CommandAckMessage(requestId: requestID, pid: pid)
        case "subscribe_window":
            let deadline = enqueuedAt + .seconds(5)
            try checkSubscriptionDeadline(deadline)
            let requestID = try command.require(command.requestId, "requestId")
            let window = try requestedWindow(command, refresh: true)
            let fps = try command.require(command.maxFps, "maxFps")
            guard fps > 0, command.format == "png" else {
                throw AgentFailure("invalid_request", "subscribe_window requires a positive maxFps and PNG format.")
            }
            let subscription = Subscription(pid: window.pid, maxFPS: fps, followPopups: command.followPopups == true)
            let spec = CaptureSpec(window: window, maxFPS: fps)
            // The first caller already reports the result of an in-progress attempt.
            while let pending = starting[window.id] { _ = await pending.result }
            try Task.checkCancellation()
            try await startCapture(spec, subscribing: (subscription, deadline))
            return CommandAckMessage(requestId: requestID, windowId: window.id)
        case "unsubscribe_window":
            let id = try command.require(command.windowId, "windowId")
            subscriptions.removeValue(forKey: id)
            if subscriptions.isEmpty { lastSentCursor = nil }
            subscriptionRevision += 1
            tracked.removeValue(forKey: id)
            retries.removeValue(forKey: id)
            input.discardWindow(id)
        case "drop_files":
            guard permissions.accessibility else {
                throw AgentFailure("permission_required", "Grant Accessibility permission to control windows and send input.")
            }
            let requestID = try command.require(command.requestId, "requestId")
            let files = try command.require(command.files, "files")
            guard (1...10).contains(files.count) else {
                throw AgentFailure("invalid_request", "drop_files requires between 1 and 10 files.")
            }
            let window = try requestedWindow(command, refresh: true)
            let taskID = UUID()
            dropTasks[taskID] = Task {
                defer { dropTasks.removeValue(forKey: taskID) }
                let response: any Encodable
                do {
                    try await input.dropFiles(files, dropID: command.dropId, window: window, session: session, dropURL: dropURL)
                    response = CommandAckMessage(requestId: requestID, windowId: window.id)
                } catch {
                    let code = (error as? AgentFailure)?.code ?? "operation_failed"
                    response = AgentMessage(type: "error", requestId: requestID, windowId: window.id, code: code,
                                            message: error.localizedDescription)
                }
                guard !Task.isCancelled else { return }
                do { try await send(response) }
                catch { logAgentError("Could not report file drop result: \(error.localizedDescription)") }
            }
        case "focus_window", "resize_window", "close_window", "input_mouse", "input_key", "input_text":
            guard permissions.accessibility else {
                throw AgentFailure("permission_required", "Grant Accessibility permission to control windows and send input.")
            }
            let control = !command.type.hasPrefix("input_")
            let window = try requestedWindow(command, refresh: control)
            switch command.type {
            case "focus_window":
                try await input.focus(window)
                if let requestID = command.requestId {
                    return CommandAckMessage(requestId: requestID, windowId: window.id)
                }
            case "resize_window":
                try await input.resize(window, width: command.require(command.width, "width"), height: command.require(command.height, "height"))
            case "close_window":
                let requestID = try command.require(command.requestId, "requestId")
                try await input.close(window)
                return CommandAckMessage(requestId: requestID, windowId: window.id)
            case "input_mouse":
                if command.kind == "down" {
                    try? await input.focus(window, confirmKeyboardFocus: false)
                } else if command.kind == "scroll" {
                    await input.prepareForScroll(window)
                }
                try input.mouse(command, window: window)
            case "input_key":
                try await input.focus(window)
                try input.key(command)
            case "input_text":
                let value = try command.require(command.text, "text")
                try await input.focus(window)
                try input.text(value)
            default: break
            }
        case "request_permissions":
            let options = [kAXTrustedCheckOptionPrompt.takeUnretainedValue() as String: true] as CFDictionary
            _ = AXIsProcessTrustedWithOptions(options)
            _ = CGRequestScreenCaptureAccess()
            if !readPermissions().screenRecording {
                // Trigger ScreenCaptureKit TCC registration so the app appears in Screen Recording settings.
                _ = try? await SCShareableContent.excludingDesktopWindows(true, onScreenWindowsOnly: false)
            }
            let current = readPermissions()
            updatePermissions(current)
            if !current.screenRecording || !current.accessibility {
                let page = current.screenRecording ? "Privacy_Accessibility" : "Privacy_ScreenCapture"
                let pane: String
                if #available(macOS 13, *) {
                    pane = "com.apple.settings.PrivacySecurity.extension"
                } else {
                    pane = "com.apple.preference.security"
                }
                let url = URL(string: "x-apple.systempreferences:\(pane)?\(page)")!
                if !NSWorkspace.shared.open(url) {
                    logAgentError("Could not open System Settings for \(page).")
                }
            }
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
        return try WindowCatalog.quartzOnly().find(id, pid: pid)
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
            try await sendCursorChange()
            let currentPermissions = readPermissions()
            let currentStageManager = readStageManagerEnabled()
            if currentPermissions != permissions || currentStageManager != stageManagerEnabled {
                updatePermissions(currentPermissions)
                stageManagerEnabled = currentStageManager
                try await send(hello())
            }
            let revision = subscriptionRevision
            let current = try await WindowCatalog.scan(accessibility: permissions.accessibility)
            if current != catalog {
                catalog = current
                try await send(snapshot(current))
            }
            if revision == subscriptionRevision { try await reconcile(current.windows) }
            try await Task.sleep(nanoseconds: 250_000_000)
        }
    }

    private func updatePermissions(_ current: Permissions) {
        if !permissions.screenRecording && current.screenRecording { retries.removeAll() }
        permissions = current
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
        let closed = tracked.keys.filter { byID[$0]?.pid != tracked[$0] }
        for id in closed {
            subscriptions.removeValue(forKey: id)
            input.discardWindow(id)
        }
        if subscriptions.isEmpty { lastSentCursor = nil }
        let subscribed = windows.compactMap { window in subscription(for: window).map { (window, $0) } }
        tracked = Dictionary(uniqueKeysWithValues: subscribed.map { ($0.0.id, $0.0.pid) })
        let desired = permissions.screenRecording ? Dictionary(uniqueKeysWithValues: subscribed.map { window, rule in
            (window.id, CaptureSpec(window: window, maxFPS: rule.maxFPS))
        }) : [:]
        retries = retries.filter { tracked[$0.key] != nil }

        let obsolete = captures.filter { starting[$0.key] == nil && desired[$0.key]?.pid != $0.value.spec.pid }
        for id in obsolete.keys {
            captures.removeValue(forKey: id)
        }
        for id in closed {
            try await send(AgentMessage(type: "window_closed", windowId: id))
        }
        for capture in obsolete.values {
            await stop(capture)
        }
        for (window, rule) in subscribed {
            try Task.checkCancellation()
            let id = window.id
            guard let spec = desired[id], captures[id]?.spec != spec, starting[id] == nil,
                  permissions.screenRecording, subscription(for: window)?.maxFPS == rule.maxFPS else { continue }
            if let retry = retries[id] {
                guard let next = retry.nextAttempt, next <= DispatchTime.now() else { continue }
            }
            do {
                try await startCapture(spec)
                sendFrames(for: id)
            } catch let error as AgentFailure {
                try await send(AgentMessage(type: "error", code: error.code, message: "Window \(id): \(error.message)"))
            }
        }
    }

    private func startCapture(_ spec: CaptureSpec, subscribing subscription: (rule: Subscription, deadline: DispatchTime)? = nil) async throws {
        let id = spec.windowID
        let task = Task {
            defer { starting.removeValue(forKey: id) }
            try checkSubscriptionDeadline(subscription?.deadline)
            if let existing = captures[id], existing.spec != spec, existing.spec.windowID == id,
               existing.spec.pid == spec.pid, CGPreflightScreenCaptureAccess() {
                do {
                    try await existing.stream.updateConfiguration(spec.configuration)
                    if let failure = existing.startupFailure { throw failure.error }
                    existing.output.updateSpec(spec)
                } catch {
                    logAgentError("Could not update capture for window \(id): \(error.localizedDescription)")
                }
            }
            if captures[id]?.spec != spec || !CGPreflightScreenCaptureAccess() {
                if let previous = captures.removeValue(forKey: id), previous.startupFailure?.stopped != true {
                    await stop(previous)
                }
                do {
                    try await openCapture(spec, deadline: subscription?.deadline)
                } catch let error as AgentFailure {
                    if tracked[id] == spec.pid { recordCaptureFailure(id, error: error) }
                    throw error
                }
            }
            if let subscription {
                subscriptions[id] = subscription.rule
                subscriptionRevision += 1
                tracked[id] = spec.pid
                retries.removeValue(forKey: id)
            }
        }
        starting[id] = task
        try await withTaskCancellationHandler {
            try await task.value
        } onCancel: {
            task.cancel()
        }
    }

    private func openCapture(_ spec: CaptureSpec, deadline: DispatchTime?) async throws {
        let id = spec.windowID
        guard CGPreflightScreenCaptureAccess() else {
            throw AgentFailure("screen_recording_denied", "Grant Screen Recording permission to share a window.")
        }
        let content: SCShareableContent
        do {
            content = try await SCShareableContent.excludingDesktopWindows(true, onScreenWindowsOnly: false)
        } catch {
            throw captureError(error, code: "capture_list_failed")
        }
        try Task.checkCancellation()
        try checkSubscriptionDeadline(deadline)
        guard let source = content.windows.first(where: { $0.windowID == id && $0.owningApplication?.processID == spec.pid }) else {
            throw AgentFailure("capture_unavailable", "ScreenCaptureKit cannot share window \(id) at the moment.")
        }
        let output = CaptureOutput(spec: spec) { [weak self] error, output, stopped in
            Task { await self?.captureFailed(id: id, output: output, error: error, stopped: stopped) }
        }
        let filter = SCContentFilter(desktopIndependentWindow: source)
        let stream = SCStream(filter: filter, configuration: spec.configuration, delegate: output)
        let capture = WindowCapture(output: output, stream: stream)
        captures[id] = capture
        do {
            try stream.addStreamOutput(output, type: .screen, sampleHandlerQueue: output.queue)
            try await stream.startCapture()
        } catch {
            captures.removeValue(forKey: id)
            output.finish()
            throw captureError(error, code: "capture_failed")
        }
        if let failure = capture.startupFailure {
            captures.removeValue(forKey: id)
            if !failure.stopped { await stop(capture) }
            throw failure.error
        }
        if let deadline, DispatchTime.now() >= deadline {
            captures.removeValue(forKey: id)
            await stop(capture)
            throw AgentFailure("subscription_expired", "The window subscription expired before capture was ready.")
        }
        if #available(macOS 14.0, *) {
            Task { [weak self] in
                do {
                    try await Task.sleep(nanoseconds: 250_000_000)
                    guard self?.captures[id]?.output === output, !output.hasFrame else { return }
                    let screenshotSpec = output.currentSpec
                    let image = try await SCScreenshotManager.captureImage(contentFilter: filter, configuration: screenshotSpec.configuration)
                    guard self?.captures[id]?.output === output else { return }
                    output.deliverStaticImage(image, spec: screenshotSpec)
                } catch {
                    logAgentError("Fallback screenshot for window \(id) failed: \(error.localizedDescription)")
                }
            }
        }
    }

    private func sendFrames(for id: UInt32) {
        guard let capture = captures[id], capture.sender == nil else { return }
        let output = capture.output
        let spec = capture.spec
        capture.sender = Task { [weak self] in
            guard let self else { return }
            await self.sendFrames(from: output, spec: spec)
        }
    }

    private func recordCaptureFailure(_ id: UInt32, error: AgentFailure) {
        let count = (retries[id]?.count ?? 0) + 1
        // The initial failure schedules retry one. The fifth retry is the last.
        let delay = count <= 5 && error.code != "screen_recording_denied" ? 1 << min(count - 1, 3) : nil
        retries[id] = CaptureRetry(count: count, nextAttempt: delay.map { DispatchTime.now() + .seconds($0) })
    }

    private func sendFrames(from output: CaptureOutput, spec: CaptureSpec) async {
        let id = spec.windowID
        for await frame in output.frames {
            guard let capture = captures[id], capture.output === output else { return }
            guard tracked[id] == spec.pid else { continue }
            do {
                try await socket.send(.data(frame))
            } catch {
                if !Task.isCancelled {
                    logAgentError("Frame send failed: \(error.localizedDescription)")
                    socket.cancel(with: .goingAway, reason: nil)
                }
                return
            }
            if captures[id]?.output === output { retries.removeValue(forKey: id) }
        }
    }

    private func captureFailed(id: UInt32, output: CaptureOutput, error: AgentFailure, stopped: Bool) async {
        guard let capture = captures[id], capture.output === output else { return }
        if starting[id] != nil {
            capture.startupFailure = (error, stopped)
            return
        }
        captures.removeValue(forKey: id)
        capture.sender?.cancel()
        if tracked[id] == capture.spec.pid { recordCaptureFailure(id, error: error) }
        if !stopped { await stop(capture) }
        do {
            try await send(AgentMessage(type: "error", code: error.code, message: "Window \(id): \(error.message)"))
        } catch {
            logAgentError("Could not report capture failure: \(error.localizedDescription)")
            socket.cancel(with: .goingAway, reason: nil)
        }
    }

    private func stop(_ capture: WindowCapture) async {
        capture.sender?.cancel()
        capture.output.finish()
        do { try await capture.stream.stopCapture() }
        catch { logAgentError("Could not stop window \(capture.spec.windowID): \(error.localizedDescription)") }
    }
}

private func checkSubscriptionDeadline(_ deadline: DispatchTime?) throws {
    if let deadline, DispatchTime.now() >= deadline {
        throw AgentFailure("subscription_expired", "The window subscription expired before capture was ready.")
    }
}

private func readPermissions() -> Permissions {
    Permissions(screenRecording: CGPreflightScreenCaptureAccess(), accessibility: AXIsProcessTrusted())
}

private func readStageManagerEnabled() -> Bool {
    UserDefaults(suiteName: "com.apple.WindowManager")?.bool(forKey: "GloballyEnabled") == true
}
