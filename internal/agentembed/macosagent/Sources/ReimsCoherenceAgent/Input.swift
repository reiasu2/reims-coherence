import AppKit
import ApplicationServices
import Carbon
import Darwin
import Dispatch
import Foundation

private final class DroppedFileReservations: @unchecked Sendable {
    private let lock = NSLock()
    private var paths: Set<String> = []
    private var cleanupProtectedPaths: Set<String>?

    func beginCleanup() {
        lock.withLock { cleanupProtectedPaths = paths }
    }

    func endCleanup() {
        lock.withLock { cleanupProtectedPaths = nil }
    }

    func reserve(_ url: URL) -> (descriptor: Int32, error: Int32) {
        let path = url.standardizedFileURL.path
        return lock.withLock {
            guard !paths.contains(path) else { return (-1, EEXIST) }
            let descriptor = open(path, O_WRONLY | O_CREAT | O_EXCL, mode_t(0o600))
            guard descriptor >= 0 else { return (descriptor, errno) }
            paths.insert(path)
            cleanupProtectedPaths?.insert(path)
            return (descriptor, 0)
        }
    }

    func release(_ urls: [URL]) {
        lock.withLock { paths.subtract(urls.map { $0.standardizedFileURL.path }) }
    }

    func removeIfUnreserved(_ path: String) -> Bool {
        lock.withLock { cleanupProtectedPaths?.contains(path) == false && unlink(path) == 0 }
    }
}

@MainActor
final class GuestInput {
    nonisolated private static let droppedFileReservations = DroppedFileReservations()
    nonisolated private static let droppedFileCleanupLock = NSLock()
    private let source = CGEventSource(stateID: .hidSystemState)
    private var buttonsDown: [UInt32: Set<String>] = [:]
    private var lastMouseLocation: CGPoint?
    private var lastFocusedWindowID: UInt32?
    private var lastUnoccludedAt: UInt64 = 0
    private var lastScrollFocusWindowID: UInt32?
    private var lastScrollFocusAt: UInt64 = 0
    private static let shellOwnerNames: Set<String> = ["Window Server", "Dock", "Control Center", "Notification Center"]
    private static let shellBundleIDs: Set<String> = [
        "com.apple.dock", "com.apple.controlcenter", "com.apple.notificationcenterui",
        "com.apple.windowmanager", "com.apple.wallpaper.agent",
    ]

    func discardWindow(_ id: UInt32) {
        buttonsDown.removeValue(forKey: id)
        if lastFocusedWindowID == id {
            lastFocusedWindowID = nil
            lastUnoccludedAt = 0
        }
        if lastScrollFocusWindowID == id { lastScrollFocusWindowID = nil }
    }

    private func isFrontmostApp(pid: Int32) -> Bool {
        NSWorkspace.shared.frontmostApplication?.processIdentifier == pid
            || NSRunningApplication(processIdentifier: pid)?.isActive == true
    }

    private func isWindowUnoccluded(_ window: GuestWindow) -> Bool {
        guard let windows = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID)
                as? [[String: Any]] else { return false }
        let ownPID = ProcessInfo.processInfo.processIdentifier
        for entry in windows {
            if entry[kCGWindowNumber as String] as? UInt32 == window.id { return true }
            guard entry[kCGWindowIsOnscreen as String] as? Bool ?? true,
                  entry[kCGWindowLayer as String] as? Int32 == 0,
                  (entry[kCGWindowAlpha as String] as? Double ?? 1) > 0,
                  let pid = entry[kCGWindowOwnerPID as String] as? Int32, pid != ownPID,
                  let rect = entry[kCGWindowBounds as String] as? NSDictionary,
                  let bounds = CGRect(dictionaryRepresentation: rect as CFDictionary),
                  bounds.width >= 120, bounds.height >= 80,
                  !bounds.intersection(window.bounds).isEmpty,
                  !Self.shellOwnerNames.contains(entry[kCGWindowOwnerName as String] as? String ?? ""),
                  let ownerApp = NSRunningApplication(processIdentifier: pid), ownerApp.activationPolicy == .regular,
                  !Self.shellBundleIDs.contains((ownerApp.bundleIdentifier ?? "").lowercased())
            else { continue }
            if pid == window.pid, (entry[kCGWindowName as String] as? String ?? "").isEmpty { continue }
            return false
        }
        return false
    }

    func prepareForScroll(_ window: GuestWindow) async {
        // Never query CGWindowListCopyWindowInfo or sleep/poll on every wheel tick.
        if lastFocusedWindowID == window.id && isFrontmostApp(pid: window.pid) { return }
        let now = DispatchTime.now().uptimeNanoseconds
        if lastScrollFocusWindowID == window.id && now &- lastScrollFocusAt < 1_000_000_000 { return }
        lastScrollFocusWindowID = window.id
        lastScrollFocusAt = now
        try? await focus(window, confirmKeyboardFocus: false)
    }

    func focus(_ window: GuestWindow, confirmKeyboardFocus: Bool = true) async throws {
        if lastFocusedWindowID == window.id && isFrontmostApp(pid: window.pid) {
            if DispatchTime.now().uptimeNanoseconds &- lastUnoccludedAt < 1_000_000_000 { return }
            if isWindowUnoccluded(window) {
                lastUnoccludedAt = DispatchTime.now().uptimeNanoseconds
                return
            }
        }
        guard let app = NSRunningApplication(processIdentifier: window.pid) else {
            throw AgentFailure("focus_failed", "Could not activate the application for window \(window.id).")
        }
        lastFocusedWindowID = nil
        lastUnoccludedAt = 0
        if !isFrontmostApp(pid: window.pid) {
            _ = app.activate(options: [.activateIgnoringOtherApps])
        }
        do {
            try await WindowAccessibility.control(window) { element in
                _ = AXUIElementSetAttributeValue(element, kAXMainAttribute as CFString, kCFBooleanTrue)
                let raised = AXUIElementPerformAction(element, kAXRaiseAction as CFString)
                if confirmKeyboardFocus { try check(raised, operation: "raise", window: window) }
            }
        } catch {
            if confirmKeyboardFocus {
                logAgentError("Could not raise window \(window.id) through Accessibility: \(error.localizedDescription)")
            }
        }
        let deadline = (DispatchTime.now() + .milliseconds(200)).uptimeNanoseconds
        while true {
            try Task.checkCancellation()
            if isFrontmostApp(pid: window.pid) && isWindowUnoccluded(window) {
                lastFocusedWindowID = window.id
                lastUnoccludedAt = DispatchTime.now().uptimeNanoseconds
                return
            }
            let now = DispatchTime.now().uptimeNanoseconds
            guard now < deadline else { break }
            try await Task.sleep(nanoseconds: min(10_000_000, deadline - now))
        }
        guard isFrontmostApp(pid: window.pid) else {
            throw AgentFailure("focus_failed", "The application for window \(window.id) is not active.")
        }
        guard confirmKeyboardFocus else { return }

        let unoccluded = isWindowUnoccluded(window)
        var confirmed = unoccluded
        if !confirmed {
            do {
                try await WindowAccessibility.control(window) { element in
                    let application = AXUIElementCreateApplication(window.pid)
                    AXUIElementSetMessagingTimeout(application, 0.1)
                    guard isFocused(element, in: application) else {
                        throw AgentFailure("focus_failed", "Accessibility did not confirm keyboard focus.")
                    }
                }
                confirmed = true
            } catch let error as AgentFailure where error.code == "window_control_unavailable" {
                confirmed = await WindowAccessibility.permitsFocusWithoutWindow(window)
            } catch {
                confirmed = false
            }
        }
        try Task.checkCancellation()
        let frontmost = isFrontmostApp(pid: window.pid)
        let stillUnoccluded = unoccluded || (frontmost && !confirmed && isWindowUnoccluded(window))
        guard frontmost, confirmed || stillUnoccluded else {
            throw AgentFailure("focus_failed", "Could not confirm keyboard focus for window \(window.id).")
        }
        lastFocusedWindowID = window.id
        lastUnoccludedAt = stillUnoccluded ? DispatchTime.now().uptimeNanoseconds : 0
    }

    func resize(_ window: GuestWindow, width: Double, height: Double) async throws {
        guard width > 0, height > 0 else {
            throw AgentFailure("invalid_request", "Window dimensions must be positive.")
        }
        let displays = NSScreen.screens.compactMap { screen -> (area: CGFloat, visibleRect: CGRect)? in
            let key = NSDeviceDescriptionKey(rawValue: "NSScreenNumber")
            guard let id = screen.deviceDescription[key] as? NSNumber else { return nil }
            let bounds = CGDisplayBounds(id.uint32Value)
            let overlap = window.bounds.intersection(bounds)
            guard !overlap.isEmpty else { return nil }
            let visible = screen.visibleFrame
            let visibleRect = CGRect(x: bounds.minX + (visible.minX - screen.frame.minX),
                                     y: bounds.minY + (screen.frame.maxY - visible.maxY),
                                     width: visible.width, height: visible.height)
            return (overlap.width * overlap.height, visibleRect)
        }
        let visibleRect = displays.max { $0.area < $1.area }?.visibleRect
        do {
            try await WindowAccessibility.control(window) { element in
                let attribute = kAXSizeAttribute as CFString
                var settable = DarwinBoolean(false)
                try check(AXUIElementIsAttributeSettable(element, attribute, &settable), operation: "check resize capability for", window: window)
                guard settable.boolValue else { return }
                if let visibleRect, window.x + width > visibleRect.maxX || window.y + height > visibleRect.maxY {
                    var position = CGPoint(x: max(visibleRect.minX, min(window.x, visibleRect.maxX - width)),
                                           y: max(visibleRect.minY, min(window.y, visibleRect.maxY - height)))
                    if let value = AXValueCreate(.cgPoint, &position) {
                        _ = AXUIElementSetAttributeValue(element, kAXPositionAttribute as CFString, value)
                    }
                }
                var size = CGSize(width: visibleRect.map { min(width, $0.width) } ?? width,
                                  height: visibleRect.map { min(height, $0.height) } ?? height)
                guard let value = AXValueCreate(.cgSize, &size) else {
                    throw AgentFailure("resize_failed", "Could not encode the requested window size.")
                }
                try check(AXUIElementSetAttributeValue(element, attribute, value), operation: "resize", window: window)
            }
        } catch let error as AgentFailure where error.code == "window_control_unavailable" {
            return
        }
    }

    func close(_ window: GuestWindow) async throws {
        try await WindowAccessibility.control(window) { element in
            guard let button = WindowAccessibility.closeButton(of: element) else {
                throw AgentFailure("close_failed", "Window \(window.id) has no accessible close button.")
            }
            try check(AXUIElementPerformAction(button, kAXPressAction as CFString), operation: "close", window: window)
        }
        let deadline = (DispatchTime.now() + .milliseconds(500)).uptimeNanoseconds
        while true {
            guard let windows = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID)
                    as? [[String: Any]] else {
                throw AgentFailure("window_list_failed", "Could not verify whether window \(window.id) closed.")
            }
            if !windows.contains(where: { ($0[kCGWindowNumber as String] as? UInt32) == window.id }) { return }
            let now = DispatchTime.now().uptimeNanoseconds
            guard now < deadline else {
                throw AgentFailure("window_still_open", "Window remained open and may require confirmation in macOS.")
            }
            try await Task.sleep(nanoseconds: min(50_000_000, deadline - now))
        }
    }

    func mouse(_ command: Command, window: GuestWindow) throws {
        guard let source else { throw AgentFailure("input_failed", "Could not create a HID event source.") }
        let kind = try command.require(command.kind, "kind")
        let location = CGPoint(x: window.x + (try command.require(command.x, "x")),
                               y: window.y + (try command.require(command.y, "y")))
        let button = command.button ?? "left"
        let event: CGEvent?
        if kind == "scroll" {
            event = CGEvent(scrollWheelEvent2Source: source, units: .pixel, wheelCount: 2,
                            wheel1: command.deltaY ?? 0, wheel2: command.deltaX ?? 0, wheel3: 0)
        } else {
            let held = buttonsDown[window.id, default: []]
            let draggedButton = kind == "move" ? ["left", "right", "middle"].first(where: held.contains) : nil
            let mouseButton: CGMouseButton
            let events: (down: CGEventType, up: CGEventType, drag: CGEventType)
            switch draggedButton ?? button {
            case "left": (mouseButton, events) = (.left, (.leftMouseDown, .leftMouseUp, .leftMouseDragged))
            case "right": (mouseButton, events) = (.right, (.rightMouseDown, .rightMouseUp, .rightMouseDragged))
            case "middle": (mouseButton, events) = (.center, (.otherMouseDown, .otherMouseUp, .otherMouseDragged))
            default: throw AgentFailure("invalid_request", "Unknown mouse button \(button).")
            }
            let type: CGEventType
            switch kind {
            case "move": type = draggedButton == nil ? .mouseMoved : events.drag
            case "down": type = events.down
            case "up": type = events.up
            default: throw AgentFailure("invalid_request", "Unknown mouse event \(kind).")
            }
            event = CGEvent(mouseEventSource: source, mouseType: type, mouseCursorPosition: location, mouseButton: mouseButton)
        }
        guard let event else { throw AgentFailure("input_failed", "Could not create a mouse event.") }
        event.location = location
        event.flags = eventFlags(command.modifiers ?? [])
        if kind == "down" || kind == "up" {
            event.setIntegerValueField(.mouseEventClickState, value: command.clickCount ?? 1)
            if kind == "down" {
                buttonsDown[window.id, default: []].insert(button)
            } else {
                buttonsDown[window.id]?.remove(button)
            }
        }
        if kind == "down" || (kind == "scroll" && (lastMouseLocation.map {
            hypot(location.x - $0.x, location.y - $0.y) > 1.0
        } ?? true)) {
            CGEvent(mouseEventSource: source, mouseType: .mouseMoved, mouseCursorPosition: location, mouseButton: .left)?
                .post(tap: .cghidEventTap)
        }
        event.post(tap: .cghidEventTap)
        lastMouseLocation = location
    }

    func key(_ command: Command) throws {
        guard let source else { throw AgentFailure("input_failed", "Could not create a HID event source.") }
        let kind = try command.require(command.kind, "kind")
        guard kind == "down" || kind == "up" else {
            throw AgentFailure("invalid_request", "Unknown key event \(kind).")
        }
        let vk = try command.require(command.vkCode, "vkCode")
        let key: Int?
        switch vk {
        case 0x0D: key = command.extended == true ? kVK_ANSI_KeypadEnter : kVK_Return
        case 0x10: key = command.scanCode == 0x36 ? kVK_RightShift : kVK_Shift
        case 0x11: key = command.extended == true ? kVK_RightControl : kVK_Control
        case 0x12: key = command.extended == true ? kVK_RightOption : kVK_Option
        default: key = windowsKeys[vk]
        }
        guard let key else {
            throw AgentFailure("unsupported_key", "Windows virtual key \(vk) has no macOS mapping.")
        }
        guard let event = CGEvent(keyboardEventSource: source, virtualKey: CGKeyCode(key), keyDown: kind == "down") else {
            throw AgentFailure("input_failed", "Could not create a keyboard event.")
        }
        event.flags = eventFlags(command.modifiers ?? [])
        switch vk {
        case 0x10...0x12, 0x14, 0x5B, 0x5C, 0xA0...0xA5: event.type = .flagsChanged
        default: break
        }
        event.post(tap: .cghidEventTap)
    }

    func dropFiles(_ files: [DroppedFile], dropID: String?, window: GuestWindow, session: URLSession,
                   dropURL: @Sendable (String, Int) -> URL?) async throws {
        guard let source,
              let down = CGEvent(keyboardEventSource: source, virtualKey: CGKeyCode(kVK_ANSI_V), keyDown: true),
              let up = CGEvent(keyboardEventSource: source, virtualKey: CGKeyCode(kVK_ANSI_V), keyDown: false) else {
            throw AgentFailure("input_failed", "Could not create paste keyboard events.")
        }
        let urls = try await Self.saveDroppedFiles(files, dropID: dropID, session: session, dropURL: dropURL)
        defer { Self.droppedFileReservations.release(urls) }
        Task.detached(priority: .utility) {
            GuestInput.cleanupDroppedFiles(keeping: Set(urls))
        }
        try Task.checkCancellation()
        try await focus(window, confirmKeyboardFocus: false)
        let pasteboard = NSPasteboard.general
        pasteboard.clearContents()
        guard pasteboard.writeObjects(urls as [NSURL]) else {
            throw AgentFailure("drop_failed", "Could not add dropped files to the pasteboard.")
        }
        down.flags = .maskCommand
        up.flags = .maskCommand
        down.post(tap: .cghidEventTap)
        up.post(tap: .cghidEventTap)
    }

    nonisolated static func cleanupDroppedFiles(keeping: Set<URL> = []) {
        droppedFileCleanupLock.lock()
        defer { droppedFileCleanupLock.unlock() }
        // A drop can finish while cleanup is still working from its directory snapshot.
        droppedFileReservations.beginCleanup()
        defer { droppedFileReservations.endCleanup() }

        let fileManager = FileManager.default
        let directory = fileManager.homeDirectoryForCurrentUser
            .appendingPathComponent("Downloads/ReimsCoherenceDrop", isDirectory: true)
        guard let directoryValues = try? directory.resourceValues(forKeys: [.isDirectoryKey, .isSymbolicLinkKey]),
              directoryValues.isDirectory == true, directoryValues.isSymbolicLink != true else { return }

        let keys: Set<URLResourceKey> = [.isRegularFileKey, .isSymbolicLinkKey, .contentModificationDateKey, .fileSizeKey]
        guard let urls = try? fileManager.contentsOfDirectory(at: directory, includingPropertiesForKeys: Array(keys),
                                                              options: [.skipsHiddenFiles]) else { return }
        let keptPaths = Set(keeping.map { $0.standardizedFileURL.path })
        let cutoff = Date().addingTimeInterval(-7 * 24 * 60 * 60)
        let sizeLimit = 500 * 1024 * 1024
        var totalSize = 0
        var candidates: [(path: String, modified: Date, size: Int)] = []
        for url in urls {
            guard let values = try? url.resourceValues(forKeys: keys), values.isRegularFile == true,
                  values.isSymbolicLink != true, let size = values.fileSize else { continue }
            totalSize += size
            let path = url.standardizedFileURL.path
            if !keptPaths.contains(path), let modified = values.contentModificationDate {
                candidates.append((path, modified, size))
            }
        }
        for file in candidates.sorted(by: { $0.modified < $1.modified }) {
            guard file.modified < cutoff || totalSize > sizeLimit else { break }
            if droppedFileReservations.removeIfUnreserved(file.path) {
                totalSize -= file.size
            }
        }
    }

    nonisolated private static func saveDroppedFiles(_ files: [DroppedFile], dropID: String?, session: URLSession,
                                                     dropURL: @Sendable (String, Int) -> URL?) async throws -> [URL] {
        let fileManager = FileManager.default
        let directory = fileManager.homeDirectoryForCurrentUser
            .appendingPathComponent("Downloads/ReimsCoherenceDrop", isDirectory: true)
        try fileManager.createDirectory(at: directory, withIntermediateDirectories: true)
        var urls: [URL] = []
        var complete = false
        defer {
            if !complete {
                for url in urls where unlink(url.path) != 0 {
                    logAgentError("Could not remove incomplete dropped file \(url.lastPathComponent): errno \(errno).")
                }
                droppedFileReservations.release(urls)
            }
        }
        let maxSize = 32 * 1024 * 1024
        for (index, file) in files.enumerated() {
            try Task.checkCancellation()
            let download: URL?
            if let dropID, !dropID.isEmpty {
                guard let url = dropURL(dropID, index) else {
                    throw AgentFailure("invalid_request", "Could not construct the dropped file URL.")
                }
                download = try await downloadDroppedFile(from: url, session: session, maxSize: maxSize)
            } else {
                download = nil
            }
            defer {
                if let download { try? fileManager.removeItem(at: download) }
            }
            try Task.checkCancellation()
            let component = ["", ".", ".."].contains(file.name) ? "file" : URL(fileURLWithPath: file.name).lastPathComponent
            let cleaned = component.replacingOccurrences(of: "/", with: "file")
                .replacingOccurrences(of: ":", with: "file").replacingOccurrences(of: "\0", with: "file")
            let name = ["", ".", ".."].contains(cleaned) ? "file" : cleaned
            var url = directory.appendingPathComponent(name, isDirectory: false)
            let stem = url.deletingPathExtension().lastPathComponent
            let ext = url.pathExtension.isEmpty ? "" : ".\(url.pathExtension)"
            var suffix = 2
            while true {
                let (descriptor, error) = droppedFileReservations.reserve(url)
                if descriptor >= 0 {
                    urls.append(url)
                    let handle = FileHandle(fileDescriptor: descriptor, closeOnDealloc: true)
                    if let download {
                        // The exclusive open reserves the name before replacing it with the download.
                        if rename(download.path, url.path) != 0 {
                            let error = errno
                            guard error == EXDEV else { throw NSError(domain: NSPOSIXErrorDomain, code: Int(error)) }
                            let source = try FileHandle(forReadingFrom: download)
                            while let chunk = try source.read(upToCount: 64 * 1024), !chunk.isEmpty {
                                try Task.checkCancellation()
                                try handle.write(contentsOf: chunk)
                            }
                            try source.close()
                        }
                    } else {
                        guard let base64 = file.dataBase64, let data = Data(base64Encoded: base64), data.count <= maxSize else {
                            throw AgentFailure("invalid_request", "Each dropped file must be valid Base64 and at most 32 MiB.")
                        }
                        try handle.write(contentsOf: data)
                    }
                    try handle.close()
                    break
                }
                guard error == EEXIST else { throw NSError(domain: NSPOSIXErrorDomain, code: Int(error)) }
                url = directory.appendingPathComponent("\(stem)-\(suffix)\(ext)", isDirectory: false)
                suffix += 1
            }
        }
        complete = true
        return urls
    }

    nonisolated private static func downloadDroppedFile(from url: URL, session: URLSession, maxSize: Int) async throws -> URL {
        let (download, response) = try await session.download(from: url)
        do {
            guard (response as? HTTPURLResponse)?.statusCode == 200 else {
                throw AgentFailure("drop_failed", "The gateway did not return HTTP 200 for the dropped file.")
            }
            let size = try download.resourceValues(forKeys: [.fileSizeKey]).fileSize
            guard let size, size <= maxSize else {
                throw AgentFailure("invalid_request", "Each dropped file must be at most 32 MiB.")
            }
            return download
        } catch {
            try? FileManager.default.removeItem(at: download)
            throw error
        }
    }

    func text(_ value: String) throws {
        guard let source else { throw AgentFailure("input_failed", "Could not create a HID event source.") }
        let units = Array(value.utf16)
        var start = 0
        while start < units.count {
            let limit = min(start + 20, units.count)
            // Keep surrogate pairs intact across Quartz's 20 UTF-16 unit limit.
            let end = limit < units.count && (0xD800...0xDBFF).contains(units[limit - 1]) ? limit - 1 : limit
            guard let down = CGEvent(keyboardEventSource: source, virtualKey: 0, keyDown: true),
                  let up = CGEvent(keyboardEventSource: source, virtualKey: 0, keyDown: false) else {
                throw AgentFailure("input_failed", "Could not create a Unicode keyboard event.")
            }
            units.withUnsafeBufferPointer { buffer in
                let string = buffer.baseAddress?.advanced(by: start)
                down.keyboardSetUnicodeString(stringLength: end - start, unicodeString: string)
                up.keyboardSetUnicodeString(stringLength: end - start, unicodeString: string)
            }
            down.post(tap: .cghidEventTap)
            up.post(tap: .cghidEventTap)
            start = end
        }
    }
}

private func isFocused(_ window: AXUIElement, in application: AXUIElement) -> Bool {
    var focused: CFTypeRef?
    return AXUIElementCopyAttributeValue(application, kAXFocusedWindowAttribute as CFString, &focused) == .success
        && focused.map { CFEqual($0, window) } == true
}

private func check(_ result: AXError, operation: String, window: GuestWindow) throws {
    guard result == .success else {
        throw AgentFailure("window_control_failed", "Could not \(operation) window \(window.id) (AX error \(result.rawValue)).")
    }
}

private func eventFlags(_ modifiers: [String]) -> CGEventFlags {
    var flags: CGEventFlags = []
    for modifier in modifiers {
        switch modifier {
        case "cmd": flags.insert(.maskCommand)
        case "ctrl": flags.insert(.maskControl)
        case "alt": flags.insert(.maskAlternate)
        case "shift": flags.insert(.maskShift)
        default: break
        }
    }
    return flags
}

private let windowsKeys: [UInt32: Int] = [
    0x08: kVK_Delete, 0x09: kVK_Tab, 0x0C: kVK_ANSI_KeypadClear, 0x14: kVK_CapsLock, 0x1B: kVK_Escape,
    0x20: kVK_Space, 0x21: kVK_PageUp, 0x22: kVK_PageDown, 0x23: kVK_End, 0x24: kVK_Home,
    0x25: kVK_LeftArrow, 0x26: kVK_UpArrow, 0x27: kVK_RightArrow, 0x28: kVK_DownArrow,
    0x2D: kVK_Help, 0x2E: kVK_ForwardDelete,
    0x30: kVK_ANSI_0, 0x31: kVK_ANSI_1, 0x32: kVK_ANSI_2, 0x33: kVK_ANSI_3, 0x34: kVK_ANSI_4,
    0x35: kVK_ANSI_5, 0x36: kVK_ANSI_6, 0x37: kVK_ANSI_7, 0x38: kVK_ANSI_8, 0x39: kVK_ANSI_9,
    0x41: kVK_ANSI_A, 0x42: kVK_ANSI_B, 0x43: kVK_ANSI_C, 0x44: kVK_ANSI_D, 0x45: kVK_ANSI_E,
    0x46: kVK_ANSI_F, 0x47: kVK_ANSI_G, 0x48: kVK_ANSI_H, 0x49: kVK_ANSI_I, 0x4A: kVK_ANSI_J,
    0x4B: kVK_ANSI_K, 0x4C: kVK_ANSI_L, 0x4D: kVK_ANSI_M, 0x4E: kVK_ANSI_N, 0x4F: kVK_ANSI_O,
    0x50: kVK_ANSI_P, 0x51: kVK_ANSI_Q, 0x52: kVK_ANSI_R, 0x53: kVK_ANSI_S, 0x54: kVK_ANSI_T,
    0x55: kVK_ANSI_U, 0x56: kVK_ANSI_V, 0x57: kVK_ANSI_W, 0x58: kVK_ANSI_X, 0x59: kVK_ANSI_Y, 0x5A: kVK_ANSI_Z,
    0x5B: kVK_Command, 0x5C: kVK_RightCommand,
    0x60: kVK_ANSI_Keypad0, 0x61: kVK_ANSI_Keypad1, 0x62: kVK_ANSI_Keypad2, 0x63: kVK_ANSI_Keypad3,
    0x64: kVK_ANSI_Keypad4, 0x65: kVK_ANSI_Keypad5, 0x66: kVK_ANSI_Keypad6, 0x67: kVK_ANSI_Keypad7,
    0x68: kVK_ANSI_Keypad8, 0x69: kVK_ANSI_Keypad9, 0x6A: kVK_ANSI_KeypadMultiply,
    0x6B: kVK_ANSI_KeypadPlus, 0x6D: kVK_ANSI_KeypadMinus, 0x6E: kVK_ANSI_KeypadDecimal, 0x6F: kVK_ANSI_KeypadDivide,
    0x70: kVK_F1, 0x71: kVK_F2, 0x72: kVK_F3, 0x73: kVK_F4, 0x74: kVK_F5,
    0x75: kVK_F6, 0x76: kVK_F7, 0x77: kVK_F8, 0x78: kVK_F9, 0x79: kVK_F10,
    0x7A: kVK_F11, 0x7B: kVK_F12, 0x7C: kVK_F13, 0x7D: kVK_F14, 0x7E: kVK_F15,
    0x7F: kVK_F16, 0x80: kVK_F17, 0x81: kVK_F18, 0x82: kVK_F19, 0x83: kVK_F20,
    0x90: kVK_ANSI_KeypadClear,
    0xA0: kVK_Shift, 0xA1: kVK_RightShift, 0xA2: kVK_Control, 0xA3: kVK_RightControl,
    0xA4: kVK_Option, 0xA5: kVK_RightOption,
    0xAD: kVK_Mute, 0xAE: kVK_VolumeDown, 0xAF: kVK_VolumeUp,
    0xBA: kVK_ANSI_Semicolon, 0xBB: kVK_ANSI_Equal, 0xBC: kVK_ANSI_Comma, 0xBD: kVK_ANSI_Minus,
    0xBE: kVK_ANSI_Period, 0xBF: kVK_ANSI_Slash, 0xC0: kVK_ANSI_Grave,
    0xDB: kVK_ANSI_LeftBracket, 0xDC: kVK_ANSI_Backslash, 0xDD: kVK_ANSI_RightBracket,
    0xDE: kVK_ANSI_Quote, 0xE2: kVK_ISO_Section,
]
