import AppKit
import ApplicationServices
import Dispatch
import Foundation
import ScreenCaptureKit

private struct Subscription: Equatable {
    let pid: Int32
    let maxFPS: Int32
    let followPopups: Bool
    var target: CaptureTarget?
}

private extension Command {
    var captureTarget: CaptureTarget? {
        guard let targetScaleMilli, targetScaleMilli > 0 else { return nil }
        let scale = min(4.0, max(1.0, CGFloat(targetScaleMilli) / 1000.0))
        guard let targetPixelWidth, let targetPixelHeight, targetPixelWidth > 0, targetPixelHeight > 0 else {
            return CaptureTarget(scale: scale)
        }
        return CaptureTarget(scale: scale, pixels: CGSize(width: Int(targetPixelWidth), height: Int(targetPixelHeight)))
    }
}

private struct CaptureRetry {
    let count: Int
    let nextAttempt: DispatchTime?
}

private final class FrameSocketHandshake: NSObject, URLSessionWebSocketDelegate {
    let opened: AsyncStream<Void>
    private let signal: AsyncStream<Void>.Continuation

    override init() {
        let channel = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        opened = channel.stream
        signal = channel.continuation
    }

    func urlSession(_ session: URLSession, webSocketTask: URLSessionWebSocketTask, didOpenWithProtocol protocol: String?) {
        signal.yield()
        signal.finish()
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: Error?) {
        signal.finish()
    }

    func finish() { signal.finish() }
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
            if (command.type == "resize_window" && (command.captureTarget != nil || tail.captureTarget == nil))
                || (command.type == "input_mouse" && command.kind == "move" && tail.kind == "move") {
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

private final class FrameScheduler: @unchecked Sendable {
    let ready: AsyncStream<Void>
    private let signal: AsyncStream<Void>.Continuation
    private let lock = NSLock()
    private var sources: [UInt32: ObjectIdentifier] = [:]
    private var pendingFrames: [UInt32: Data] = [:]
    private var frameOrder: [UInt32] = []
    private var sentPriority = false

    init() {
        let channel = AsyncStream<Void>.makeStream(bufferingPolicy: .bufferingNewest(1))
        ready = channel.stream
        signal = channel.continuation
    }

    func wake() { signal.yield() }

    func register(windowID: UInt32, output: CaptureOutput) -> Bool {
        lock.withLock {
            guard sources[windowID] == nil else { return false }
            sources[windowID] = ObjectIdentifier(output)
            frameOrder.append(windowID)
            return true
        }
    }

    func hasPendingFrame(windowID: UInt32) -> Bool {
        lock.withLock { pendingFrames[windowID] != nil }
    }

    // A delta can only follow a frame that has left the queue.
    func enqueueFrame(windowID: UInt32, output: CaptureOutput, data: Data, isDelta: Bool) -> Bool {
        lock.withLock {
            guard sources[windowID] == ObjectIdentifier(output) else { return false }
            let replaced = pendingFrames[windowID] != nil
            if isDelta && replaced { return false }
            pendingFrames[windowID] = data
            signal.yield()
            return !replaced
        }
    }

    func dequeue(preferredWindowID: UInt32?, activeWindows: Set<UInt32>) -> (id: UInt32, data: Data)? {
        lock.withLock {
            guard !pendingFrames.isEmpty else { return nil }
            let preferred = preferredWindowID.flatMap { pendingFrames[$0] == nil ? nil : $0 }
                ?? frameOrder.first { activeWindows.contains($0) && pendingFrames[$0] != nil }
            // Give a different window a round-robin turn whenever priority just won.
            let next = sentPriority
                ? frameOrder.first { $0 != preferred && pendingFrames[$0] != nil } ?? preferred
                : preferred ?? frameOrder.first { pendingFrames[$0] != nil }
            guard let id = next, let index = frameOrder.firstIndex(of: id),
                  let data = pendingFrames.removeValue(forKey: id) else { return nil }
            frameOrder.remove(at: index)
            frameOrder.append(id)
            sentPriority = id == preferred
            return (id, data)
        }
    }

    func remove(_ id: UInt32) {
        lock.withLock {
            sources.removeValue(forKey: id)
            pendingFrames.removeValue(forKey: id)
            frameOrder.removeAll { $0 == id }
        }
    }

    func finish() {
        lock.withLock {
            sources.removeAll()
            pendingFrames.removeAll()
            frameOrder.removeAll()
            signal.finish()
        }
    }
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
    private let framesURL: URL?
    private let session: URLSession
    private let dropURL: @Sendable (String, Int) -> URL?
    private let input = GuestInput()
    private let encoder = JSONEncoder()
    private let decoder = JSONDecoder()
    private let frameScheduler = FrameScheduler()
    private var permissions = readPermissions()
    private var stageManagerEnabled = readStageManagerEnabled()
    private var catalog: WindowCatalog?
    private var lastQuartzSignature: WindowCatalog.QuartzSignature?
    private var lastFullScanAt: UInt64 = 0
    private var subscriptions: [UInt32: Subscription] = [:]
    private var lastSentCursor: String?
    private var lastCursorCheckAt: UInt64 = 0
    private var backgroundTasks: [UUID: Task<Void, Never>] = [:]
    private var frameConnectionTask: Task<Void, Never>?
    private var frameSocket: URLSessionWebSocketTask?
    private var frameSocketReady = false
    private var useControlForFrames: Bool
    private var subscriptionRevision = 0
    private var tracked: [UInt32: Int32] = [:]
    private var minimizedWindows: Set<UInt32> = []
    private var captures: [UInt32: WindowCapture] = [:] {
        didSet { updateCapturePolicies() }
    }
    private var preferredWindowID: UInt32? {
        didSet {
            if oldValue != preferredWindowID { updateCapturePolicies() }
        }
    }
    private var awaitingSubscriptionAck: UInt32?
    private var starting: [UInt32: Task<Void, Error>] = [:]
    private var retries: [UInt32: CaptureRetry] = [:]

    init(socket: URLSessionWebSocketTask, framesURL: URL?, session: URLSession,
         dropURL: @escaping @Sendable (String, Int) -> URL?) {
        self.socket = socket
        self.framesURL = framesURL
        self.session = session
        self.dropURL = dropURL
        useControlForFrames = framesURL == nil
    }

    func run() async throws {
        // A single drop can carry ten 32 MiB files plus Base64 and JSON overhead.
        socket.maximumMessageSize = 448 * 1024 * 1024
        socket.resume()
        try await send(hello())
        if let framesURL {
            frameConnectionTask = Task { await connectFrames(to: framesURL) }
        }
        let commands = CommandQueue()
        let windowLists = CommandQueue()
        try await withThrowingTaskGroup(of: Void.self) { group in
            group.addTask { try await self.receive(commands, windowLists: windowLists) }
            group.addTask { try await self.process(commands) }
            group.addTask { try await self.process(windowLists) }
            group.addTask { try await self.poll() }
            group.addTask { await self.pumpFrames() }
            defer {
                group.cancelAll()
                cancelFrameConnection()
                socket.cancel(with: .goingAway, reason: nil)
            }
            _ = try await group.next()
        }
    }

    func shutdown() async {
        cancelFrameConnection()
        socket.cancel(with: .goingAway, reason: nil)
        let background = Array(backgroundTasks.values)
        backgroundTasks.removeAll()
        for task in background { task.cancel() }
        let pending = Array(starting.values)
        for task in pending { task.cancel() }
        await frameConnectionTask?.value
        frameConnectionTask = nil
        for task in background { await task.value }
        for task in pending { _ = await task.result }
        frameScheduler.finish()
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
            if command.type == "ping" || command.type == "list_menu_bar" {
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
        defer {
            if command.type == "subscribe_window" { awaitingSubscriptionAck = nil }
        }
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
            activateFrames(for: id, replay: true)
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
                let taskID = UUID()
                backgroundTasks[taskID] = Task {
                    defer { backgroundTasks.removeValue(forKey: taskID) }
                    guard !Task.isCancelled else { return }
                    let response: AgentMessage
                    do {
                        let menus = try await GuestMenuBar.list(pid: pid)
                        response = AgentMessage(type: "menu_bar_snapshot", requestId: requestID, pid: pid, menus: menus)
                    } catch {
                        let code = (error as? AgentFailure)?.code ?? "operation_failed"
                        response = AgentMessage(type: "error", requestId: requestID, code: code, message: error.localizedDescription)
                    }
                    guard !Task.isCancelled else { return }
                    do { try await send(response) }
                    catch { logAgentError("Could not report menu bar result: \(error.localizedDescription)") }
                }
                return nil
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
            let subscription = Subscription(pid: window.pid, maxFPS: fps, followPopups: command.followPopups == true,
                                            target: command.captureTarget)
            let spec = CaptureSpec(window: window, maxFPS: fps, target: subscription.target)
            // The first caller already reports the result of an in-progress attempt.
            while let pending = starting[window.id] { _ = await pending.result }
            try Task.checkCancellation()
            awaitingSubscriptionAck = window.id
            try await startCapture(spec, subscribing: (subscription, deadline))
            preferredWindowID = window.id
            return CommandAckMessage(requestId: requestID, windowId: window.id)
        case "unsubscribe_window":
            let id = try command.require(command.windowId, "windowId")
            subscriptions.removeValue(forKey: id)
            if subscriptions.isEmpty { lastSentCursor = nil }
            subscriptionRevision += 1
            tracked.removeValue(forKey: id)
            minimizedWindows.remove(id)
            frameScheduler.remove(id)
            if preferredWindowID == id { preferredWindowID = nil }
            retries.removeValue(forKey: id)
            input.discardWindow(id)
        case "window_visibility":
            let id = try command.require(command.windowId, "windowId")
            if command.minimized == true {
                guard minimizedWindows.insert(id).inserted else { return nil }
                frameScheduler.remove(id)
                captures[id]?.fallback?.cancel()
            } else {
                guard minimizedWindows.remove(id) != nil else { return nil }
            }
            updateCapturePolicies()
            if awaitingSubscriptionAck != id, !minimizedWindows.contains(id) {
                activateFrames(for: id)
            }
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
            backgroundTasks[taskID] = Task {
                defer { backgroundTasks.removeValue(forKey: taskID) }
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
        case "resize_window":
            let window = try requestedWindow(command, refresh: true)
            let width = try command.require(command.width, "width")
            let height = try command.require(command.height, "height")
            if let target = command.captureTarget, let subscription = subscriptions[window.id],
               subscription.pid == window.pid, subscription.target != target {
                subscriptions[window.id]?.target = target
                subscriptionRevision += 1
                retries.removeValue(forKey: window.id)
            }
            // Crossing monitors or dragging one physical pixel can leave the point size unchanged.
            if width == window.width && height == window.height { return nil }
            guard permissions.accessibility else {
                throw AgentFailure("permission_required", "Grant Accessibility permission to resize windows.")
            }
            try await input.resize(window, width: width, height: height)
        case "focus_window", "close_window", "input_mouse", "input_key", "input_text":
            guard permissions.accessibility else {
                throw AgentFailure("permission_required", "Grant Accessibility permission to control windows and send input.")
            }
            let control = !command.type.hasPrefix("input_")
            let window = try requestedWindow(command, refresh: control)
            switch command.type {
            case "focus_window":
                preferredWindowID = window.id
                try await input.focus(window)
                if let requestID = command.requestId {
                    return CommandAckMessage(requestId: requestID, windowId: window.id)
                }
            case "close_window":
                let requestID = try command.require(command.requestId, "requestId")
                try await input.close(window)
                frameScheduler.remove(window.id)
                if preferredWindowID == window.id { preferredWindowID = nil }
                return CommandAckMessage(requestId: requestID, windowId: window.id)
            case "input_mouse":
                if command.kind == "down" {
                    preferredWindowID = window.id
                    try? await input.focus(window, confirmKeyboardFocus: false)
                } else if command.kind == "scroll" {
                    preferredWindowID = window.id
                    await input.prepareForScroll(window)
                } else if command.kind == "move", !window.isPopup {
                    preferredWindowID = window.id
                }
                try input.mouse(command, window: window)
            case "input_key":
                preferredWindowID = window.id
                try await input.focus(window)
                try input.key(command)
            case "input_text":
                let value = try command.require(command.text, "text")
                preferredWindowID = window.id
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
                if currentStageManager != stageManagerEnabled { lastQuartzSignature = nil }
                stageManagerEnabled = currentStageManager
                try await send(hello())
            }
            let revision = subscriptionRevision
            let signature = try WindowCatalog.quickQuartzSignature()
            let now = DispatchTime.now().uptimeNanoseconds
            if catalog == nil || signature != lastQuartzSignature || now &- lastFullScanAt >= 2_500_000_000 {
                lastQuartzSignature = signature
                lastFullScanAt = now
                let current = try await WindowCatalog.scan(accessibility: permissions.accessibility, quartz: signature)
                if current != catalog {
                    catalog = current
                    updateCapturePolicies()
                    try await send(snapshot(current))
                }
            }
            if let catalog, revision == subscriptionRevision { try await reconcile(catalog.windows) }
            try await Task.sleep(nanoseconds: 250_000_000)
        }
    }

    private func updatePermissions(_ current: Permissions) {
        if !permissions.screenRecording && current.screenRecording { retries.removeAll() }
        if permissions.accessibility != current.accessibility || permissions.screenRecording != current.screenRecording {
            lastQuartzSignature = nil
        }
        permissions = current
    }

    private func snapshot(_ current: WindowCatalog, requestID: String? = nil) -> AgentMessage {
        AgentMessage(type: "windows_snapshot", requestId: requestID, activePid: current.activePID, windows: current.windows)
    }

    private func subscription(for window: GuestWindow) -> Subscription? {
        if let direct = subscriptions[window.id], direct.pid == window.pid { return direct }
        guard window.isPopup, let owner = window.ownerWindowId, var parent = subscriptions[owner],
              parent.pid == window.pid, parent.followPopups else { return nil }
        parent.target?.pixels = nil
        return parent
    }

    private func capturePriorities(adding windowID: UInt32? = nil) -> (active: UInt32?, windowCount: Int) {
        var ids = Set(captures.keys)
        if let windowID { ids.insert(windowID) }
        let visible = ids.subtracting(minimizedWindows)
        let preferred = preferredWindowID.flatMap { visible.contains($0) ? $0 : nil }
        let main = catalog?.windows.first { $0.isMain && $0.pid == catalog?.activePID && visible.contains($0.id) }
        let foreground = catalog?.windows.first { $0.pid == catalog?.activePID && visible.contains($0.id) }
        return (preferred ?? main?.id ?? foreground?.id ?? visible.min(), ids.count)
    }

    private func updateCapturePolicies() {
        let priorities = capturePriorities()
        for (id, capture) in captures {
            let previousFPS = capture.desiredFPS
            capture.policy = CapturePolicy(active: id == priorities.active, windowCount: priorities.windowCount,
                                           minimized: minimizedWindows.contains(id))
            if capture.desiredFPS != previousFPS { scheduleConfigurationUpdate(capture) }
        }
    }

    private func scheduleConfigurationUpdate(_ capture: WindowCapture) {
        let id = capture.spec.windowID
        guard starting[id] == nil, !capture.updatingConfiguration else { return }
        // Only replace a pending debounce. An in-flight update must finish before another can start.
        capture.configUpdateTask?.cancel()
        capture.configUpdateTask = nil
        let desiredFPS = capture.desiredFPS
        guard desiredFPS != capture.appliedFPS else { return }
        capture.configUpdateTask = Task {
            if desiredFPS < capture.appliedFPS {
                do { try await Task.sleep(nanoseconds: 150_000_000) }
                catch { return }
            }
            guard !Task.isCancelled else { return }
            capture.updatingConfiguration = true
            do {
                try await capture.updateConfiguration(spec: capture.spec, fps: desiredFPS)
                capture.appliedFPS = desiredFPS
            } catch {
                if !Task.isCancelled {
                    logAgentError("Could not set window \(id) capture rate to \(desiredFPS) fps: \(error.localizedDescription)")
                }
            }
            capture.updatingConfiguration = false
            capture.configUpdateTask = nil
            if !Task.isCancelled, capture.desiredFPS != desiredFPS { scheduleConfigurationUpdate(capture) }
        }
    }

    private func reconcile(_ windows: [GuestWindow]) async throws {
        let byID = Dictionary(uniqueKeysWithValues: windows.map { ($0.id, $0) })
        let closed = tracked.keys.filter { byID[$0]?.pid != tracked[$0] }
        if let preferredWindowID, byID[preferredWindowID] == nil || closed.contains(preferredWindowID) {
            self.preferredWindowID = nil
        }
        for id in closed {
            subscriptions.removeValue(forKey: id)
            minimizedWindows.remove(id)
            frameScheduler.remove(id)
            input.discardWindow(id)
        }
        if subscriptions.isEmpty { lastSentCursor = nil }
        let subscribed = windows.compactMap { window in subscription(for: window).map { (window, $0) } }
        tracked = Dictionary(uniqueKeysWithValues: subscribed.map { ($0.0.id, $0.0.pid) })
        let desired = permissions.screenRecording ? Dictionary(uniqueKeysWithValues: subscribed.map { window, rule in
            (window.id, CaptureSpec(window: window, maxFPS: rule.maxFPS, target: rule.target))
        }) : [:]
        retries = retries.filter { tracked[$0.key] != nil }

        let obsolete = captures.filter { starting[$0.key] == nil && desired[$0.key]?.pid != $0.value.spec.pid }
        for id in obsolete.keys {
            removeCapture(id)
        }
        for capture in obsolete.values {
            await stop(capture)
        }
        for id in closed {
            try await send(AgentMessage(type: "window_closed", windowId: id))
        }
        for (window, rule) in subscribed {
            try Task.checkCancellation()
            let id = window.id
            guard let spec = desired[id], captures[id]?.spec != spec, starting[id] == nil,
                  permissions.screenRecording, subscription(for: window) == rule else { continue }
            if let retry = retries[id] {
                guard let next = retry.nextAttempt, next <= DispatchTime.now() else { continue }
            }
            do {
                try await startCapture(spec)
                // A direct subscription enables delivery after its ACK is sent.
                if awaitingSubscriptionAck != id { activateFrames(for: id) }
            } catch let error as AgentFailure {
                try await send(AgentMessage(type: "error", code: error.code, message: "Window \(id): \(error.message)"))
            }
        }
    }

    private func startCapture(_ spec: CaptureSpec, subscribing subscription: (rule: Subscription, deadline: DispatchTime)? = nil) async throws {
        let id = spec.windowID
        let task = Task {
            defer {
                starting.removeValue(forKey: id)
                if !Task.isCancelled, let capture = captures[id], capture.configUpdateTask == nil {
                    scheduleConfigurationUpdate(capture)
                }
            }
            try checkSubscriptionDeadline(subscription?.deadline)
            if let existing = captures[id], existing.spec != spec, existing.spec.windowID == id,
               existing.spec.pid == spec.pid, CGPreflightScreenCaptureAccess() {
                existing.configUpdateTask?.cancel()
                await existing.configUpdateTask?.value
                existing.configUpdateTask = nil
                try Task.checkCancellation()
                let fps = min(spec.maxFPS, existing.policy.targetFPS)
                do {
                    try await existing.updateConfiguration(spec: spec, fps: fps)
                    if let failure = existing.startupFailure { throw failure.error }
                    existing.output.updateSpec(spec)
                    existing.appliedFPS = fps
                } catch {
                    logAgentError("Could not update capture for window \(id): \(error.localizedDescription)")
                }
            }
            if captures[id]?.spec != spec || !CGPreflightScreenCaptureAccess() {
                if let previous = removeCapture(id) {
                    await stop(previous, streamStopped: previous.startupFailure?.stopped == true)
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
        let priorities = capturePriorities(adding: id)
        let policy = CapturePolicy(active: id == priorities.active, windowCount: priorities.windowCount,
                                   minimized: minimizedWindows.contains(id))
        let fps = min(spec.maxFPS, policy.targetFPS)
        let output = CaptureOutput(spec: spec, policy: policy, hasPendingFrame: { [frameScheduler] in
            frameScheduler.hasPendingFrame(windowID: id)
        }, submit: { [frameScheduler] output, data, isDelta in
            frameScheduler.enqueueFrame(windowID: id, output: output, data: data, isDelta: isDelta)
        }) { [weak self] error, output, stopped in
            Task { await self?.captureFailed(id: id, output: output, error: error, stopped: stopped) }
        }
        let filter = SCContentFilter(desktopIndependentWindow: source)
        let stream = SCStream(filter: filter, configuration: spec.configuration(fps: fps), delegate: output)
        let capture = WindowCapture(output: output, stream: stream, policy: policy, appliedFPS: fps)
        captures[id] = capture
        do {
            try stream.addStreamOutput(output, type: .screen, sampleHandlerQueue: output.queue)
            try await stream.startCapture()
        } catch {
            removeCapture(id)
            output.finish()
            throw captureError(error, code: "capture_failed")
        }
        if let failure = capture.startupFailure {
            removeCapture(id)
            await stop(capture, streamStopped: failure.stopped)
            throw failure.error
        }
        if let deadline, DispatchTime.now() >= deadline {
            removeCapture(id)
            await stop(capture)
            throw AgentFailure("subscription_expired", "The window subscription expired before capture was ready.")
        }
        if #available(macOS 14.0, *) {
            capture.fallback = Task { [weak self] in
                do {
                    try await Task.sleep(nanoseconds: 250_000_000)
                    guard self?.captures[id]?.output === output, self?.minimizedWindows.contains(id) == false,
                          !output.hasFrame else { return }
                    let screenshotSpec = output.currentSpec
                    let image = try await SCScreenshotManager.captureImage(contentFilter: filter, configuration: screenshotSpec.configuration)
                    try Task.checkCancellation()
                    guard self?.captures[id]?.output === output else { return }
                    output.deliverStaticImage(image, spec: screenshotSpec)
                } catch {
                    if !Task.isCancelled {
                        logAgentError("Fallback screenshot for window \(id) failed: \(error.localizedDescription)")
                    }
                }
            }
        }
    }

    private func activateFrames(for id: UInt32, replay: Bool = false) {
        guard let capture = captures[id], tracked[id] == capture.spec.pid, !minimizedWindows.contains(id) else { return }
        guard frameScheduler.register(windowID: id, output: capture.output) || replay else { return }
        guard !capture.output.replayIfCurrent() else { return }
        // Drop queued deltas before retiring their source. The subscription stays
        // tracked so reconcile starts a fresh stream even for a static window.
        removeCapture(id)
        let taskID = UUID()
        backgroundTasks[taskID] = Task {
            defer { backgroundTasks.removeValue(forKey: taskID) }
            await stop(capture)
        }
    }

    private func recordCaptureFailure(_ id: UInt32, error: AgentFailure) {
        let count = (retries[id]?.count ?? 0) + 1
        // The initial failure schedules retry one. The fifth retry is the last.
        let delay = count <= 5 && error.code != "screen_recording_denied" ? 1 << min(count - 1, 3) : nil
        retries[id] = CaptureRetry(count: count, nextAttempt: delay.map { DispatchTime.now() + .seconds($0) })
    }

    private func connectFrames(to url: URL) async {
        var hasOpened = false
        var backoff: UInt64 = 500_000_000
        while !Task.isCancelled {
            let handshake = FrameSocketHandshake()
            let frameSession = URLSession(configuration: .ephemeral, delegate: handshake, delegateQueue: nil)
            let attempt = frameSession.webSocketTask(with: url)
            frameSocket = attempt
            attempt.resume()
            let timeout = Task {
                do { try await Task.sleep(nanoseconds: 5_000_000_000) }
                catch { return }
                handshake.finish()
            }
            var opened = false
            for await _ in handshake.opened { opened = true }
            timeout.cancel()

            if opened, !Task.isCancelled {
                let openedAt = DispatchTime.now()
                if hasOpened {
                    // Replay resets the delta chain before the new socket can drain the queue.
                    if let awaitingSubscriptionAck { frameScheduler.remove(awaitingSubscriptionAck) }
                    for id in Array(captures.keys) where awaitingSubscriptionAck != id {
                        activateFrames(for: id, replay: true)
                    }
                }
                hasOpened = true
                frameSocketReady = true
                frameScheduler.wake()
                do {
                    // Detect a remote close even when no windows are producing frames.
                    while !Task.isCancelled { _ = try await attempt.receive() }
                } catch {
                    if !Task.isCancelled {
                        logAgentError("Frame connection ended: \(error.localizedDescription)")
                    }
                }
                if DispatchTime.now() >= openedAt + .seconds(2) { backoff = 500_000_000 }
            }

            frameSocketReady = false
            frameSocket = nil
            attempt.cancel(with: .goingAway, reason: nil)
            frameSession.invalidateAndCancel()
            guard !Task.isCancelled else { return }
            if !hasOpened {
                useControlForFrames = true
                frameScheduler.wake()
                return
            }
            do { try await Task.sleep(nanoseconds: backoff) }
            catch { return }
            backoff = min(backoff * 2, 2_000_000_000)
        }
    }

    private func cancelFrameConnection() {
        frameConnectionTask?.cancel()
        frameSocket?.cancel(with: .goingAway, reason: nil)
    }

    private func pumpFrames() async {
        for await _ in frameScheduler.ready {
            while !Task.isCancelled {
                guard let activeSocket = useControlForFrames ? socket : (frameSocketReady ? frameSocket : nil)
                else { break }
                let activeWindows = Set(captures.compactMap { $0.value.spec.pid == catalog?.activePID ? $0.key : nil })
                guard let frame = frameScheduler.dequeue(preferredWindowID: preferredWindowID, activeWindows: activeWindows)
                else { break }
                guard let capture = captures[frame.id], tracked[frame.id] == capture.spec.pid,
                      !minimizedWindows.contains(frame.id) else { continue }
                do {
                    try await activeSocket.send(.data(frame.data))
                } catch {
                    guard !Task.isCancelled else { return }
                    capture.output.markNeedsFullFrame()
                    logAgentError("Frame send failed: \(error.localizedDescription)")
                    if activeSocket === socket {
                        socket.cancel(with: .goingAway, reason: nil)
                        return
                    }
                    if frameSocket === activeSocket {
                        frameSocketReady = false
                        frameSocket = nil
                        activeSocket.cancel()
                    }
                    continue
                }
                if captures[frame.id] === capture, tracked[frame.id] == capture.spec.pid {
                    retries.removeValue(forKey: frame.id)
                }
            }
        }
    }

    @discardableResult
    private func removeCapture(_ id: UInt32) -> WindowCapture? {
        frameScheduler.remove(id)
        return captures.removeValue(forKey: id)
    }

    private func captureFailed(id: UInt32, output: CaptureOutput, error: AgentFailure, stopped: Bool) async {
        guard let capture = captures[id], capture.output === output else { return }
        if starting[id] != nil {
            capture.startupFailure = (error, stopped)
            return
        }
        removeCapture(id)
        if tracked[id] == capture.spec.pid { recordCaptureFailure(id, error: error) }
        await stop(capture, streamStopped: stopped)
        do {
            try await send(AgentMessage(type: "error", code: error.code, message: "Window \(id): \(error.message)"))
        } catch {
            logAgentError("Could not report capture failure: \(error.localizedDescription)")
            socket.cancel(with: .goingAway, reason: nil)
        }
    }

    private func stop(_ capture: WindowCapture, streamStopped: Bool = false) async {
        capture.fallback?.cancel()
        capture.output.finish()
        capture.configUpdateTask?.cancel()
        await capture.configUpdateTask?.value
        capture.configUpdateTask = nil
        if !streamStopped {
            do { try await capture.stream.stopCapture() }
            catch { logAgentError("Could not stop window \(capture.spec.windowID): \(error.localizedDescription)") }
        }
        await capture.fallback?.value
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
