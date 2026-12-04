import AppKit
import ApplicationServices
import Darwin
import Dispatch

private struct QuartzWindow {
    let id: UInt32
    let pid: Int32
    let bounds: CGRect
    let layer: Int32
    let title: String
    let onScreen: Bool

    init?(_ entry: [String: Any]) {
        guard let id = entry[kCGWindowNumber as String] as? UInt32,
              let pid = entry[kCGWindowOwnerPID as String] as? Int32,
              let layer = entry[kCGWindowLayer as String] as? Int32,
              let rect = entry[kCGWindowBounds as String] as? NSDictionary,
              let bounds = CGRect(dictionaryRepresentation: rect as CFDictionary),
              bounds.width > 0, bounds.height > 0,
              (entry[kCGWindowAlpha as String] as? Double ?? 1) > 0 else { return nil }
        self.id = id
        self.pid = pid
        self.layer = layer
        self.bounds = bounds
        title = entry[kCGWindowName as String] as? String ?? ""
        onScreen = entry[kCGWindowIsOnscreen as String] as? Bool ?? false
    }
}

private func quartzWindows() throws -> [QuartzWindow] {
    guard let info = CGWindowListCopyWindowInfo([.optionAll, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]] else {
        throw AgentFailure("window_list_failed", "Could not list windows in the current macOS session.")
    }
    return info.compactMap(QuartzWindow.init)
}

private struct CatalogApplication: Sendable {
    let bundleID: String?
    let name: String
}

struct WindowCatalog: Equatable, Sendable {
    private static let scanQueue = DispatchQueue(label: "com.reims.coherence.window-scan", qos: .userInitiated)
    let windows: [GuestWindow]
    let activePID: Int32

    @MainActor
    static func scan(accessibility: Bool) async throws -> WindowCatalog {
        let workspace = NSWorkspace.shared
        let apps = applicationDetails(workspace)
        let activePID = workspace.frontmostApplication?.processIdentifier ?? 0
        return try await withCheckedThrowingContinuation { continuation in
            scanQueue.async {
                continuation.resume(with: Result {
                    try WindowCatalog(apps: apps, activePID: activePID, accessibility: accessibility)
                })
            }
        }
    }

    @MainActor
    static func quartzOnly() throws -> WindowCatalog {
        let workspace = NSWorkspace.shared
        return try WindowCatalog(apps: applicationDetails(workspace),
                                 activePID: workspace.frontmostApplication?.processIdentifier ?? 0, accessibility: false)
    }

    @MainActor
    private static func applicationDetails(_ workspace: NSWorkspace) -> [Int32: CatalogApplication] {
        let regular = workspace.runningApplications.filter { $0.activationPolicy == .regular }
        return Dictionary(uniqueKeysWithValues: regular.map { app in
            (app.processIdentifier, CatalogApplication(bundleID: app.bundleIdentifier,
                                                        name: app.localizedName ?? app.bundleIdentifier ?? ""))
        })
    }

    private init(apps: [Int32: CatalogApplication], activePID: Int32, accessibility: Bool) throws {
        self.activePID = activePID
        let budget = AXBudget()
        let excludedLayers = Set([CGWindowLevelForKey(.mainMenuWindow), CGWindowLevelForKey(.statusWindow),
                                  CGWindowLevelForKey(.dockWindow), CGWindowLevelForKey(.desktopIconWindow)])
        let candidates = try quartzWindows().filter { window in
            window.layer == 0 || (window.layer > 0 && window.onScreen && !excludedLayers.contains(window.layer))
        }
        let byProcess = Dictionary(grouping: candidates, by: \.pid)
        func classify(usingAX: Bool) -> [GuestWindow] {
            byProcess.flatMap { pid, entries -> [GuestWindow] in
                guard let app = apps[pid] else { return [] }
                return Self.classify(entries, app: app, budget: usingAX && !budget.expired ? budget : nil)
            }.sorted { $0.id < $1.id }
        }
        let classified = classify(usingAX: accessibility)
        windows = accessibility && budget.expired ? classify(usingAX: false) : classified
    }

    private static func classify(_ entries: [QuartzWindow], app: CatalogApplication, budget: AXBudget?) -> [GuestWindow] {
        let normal = entries.filter { $0.layer == 0 }
        guard let firstNormal = normal.first else { return [] }
        let ax = budget.map { WindowAccessibility(pid: firstNormal.pid, budget: $0) }
        let sheets = ax?.sheets ?? []
        let matches = ax?.match(entries, sheets: sheets.map(\.element)) ?? [:]
        let main = ax?.main
        let mainID = normal.first { window in
            guard let element = matches[window.id], let main else { return false }
            return CFEqual(element, main)
        }?.id ?? normal.first(where: \.onScreen)?.id ?? firstNormal.id

        return entries.map { window in
            let popup = window.layer > 0
            let parent = matches[window.id].flatMap { element in
                sheets.first { CFEqual($0.element, element) }?.parent ?? ax?.parent(of: element)
            }
            let axOwner = normal.first { candidate in
                guard candidate.id != window.id, let parent, let element = matches[candidate.id] else { return false }
                return CFEqual(element, parent)
            }?.id
            let geometricOwner = popup ? normal.filter(\.onScreen).min { lhs, rhs in
                let a = ownerDistance(from: window.bounds, to: lhs.bounds)
                let b = ownerDistance(from: window.bounds, to: rhs.bounds)
                return a == b ? lhs.id == mainID && rhs.id != mainID : a < b
            }?.id : nil
            let title = window.title.isEmpty ? matches[window.id].flatMap { ax?.title(of: $0) } ?? "" : window.title
            return GuestWindow(id: window.id, pid: window.pid, bundleId: app.bundleID,
                               appName: app.name, title: title,
                               x: window.bounds.minX, y: window.bounds.minY, width: window.bounds.width,
                               height: window.bounds.height, layer: window.layer, isPopup: popup,
                               isMain: window.id == mainID, ownerWindowId: axOwner ?? geometricOwner)
        }
    }

    func find(_ id: UInt32, pid: Int32) throws -> GuestWindow {
        guard let result = windows.first(where: { $0.id == id && $0.pid == pid }) else {
            throw AgentFailure("window_not_found", "Window \(id) does not belong to process \(pid).")
        }
        return result
    }
}

private func ownerDistance(from popup: CGRect, to parent: CGRect) -> Double {
    // Menus can open beyond the edge of the window that owns them.
    let dx = max(parent.minX - popup.minX, popup.minX - parent.maxX, 0)
    let dy = max(parent.minY - popup.minY, popup.minY - parent.maxY, 0)
    return dx * dx + dy * dy
}

private struct AXBudget {
    private let deadline = DispatchTime.now().uptimeNanoseconds + 150_000_000

    var expired: Bool { DispatchTime.now().uptimeNanoseconds >= deadline }

    func prepare(_ element: AXUIElement) -> Bool {
        let now = DispatchTime.now().uptimeNanoseconds
        guard now < deadline else { return false }
        let remaining = Float(deadline - now) / 1_000_000_000
        return AXUIElementSetMessagingTimeout(element, min(0.1, remaining)) == .success
    }
}

struct WindowAccessibility {
    private static let controlQueue = DispatchQueue(label: "com.reims.coherence.window-control", qos: .userInitiated)
    private typealias WindowIDLookup = @convention(c) (AXUIElement, UnsafeMutablePointer<CGWindowID>) -> AXError
    private static let windowIDLookup: WindowIDLookup? = {
        guard let framework = dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", RTLD_LAZY),
              let symbol = dlsym(framework, "_AXUIElementGetWindow") else { return nil }
        return unsafeBitCast(symbol, to: WindowIDLookup.self)
    }()

    private let app: AXUIElement
    private let budget: AXBudget
    private let windows: [AXUIElement]
    fileprivate var sheets: [(element: AXUIElement, parent: AXUIElement)] {
        windows.flatMap { parent in
            (attribute(parent, kAXSheetsAttribute) as? [AXUIElement] ?? []).map { ($0, parent) }
        }
    }

    fileprivate init(pid: Int32, budget: AXBudget) {
        let application = AXUIElementCreateApplication(pid)
        app = application
        self.budget = budget
        var value: CFTypeRef?
        if budget.prepare(application),
           AXUIElementCopyAttributeValue(application, kAXWindowsAttribute as CFString, &value) == .success {
            windows = value as? [AXUIElement] ?? []
        } else {
            windows = []
        }
    }

    fileprivate var main: AXUIElement? { element(app, kAXMainWindowAttribute) }

    fileprivate func match(_ candidates: [QuartzWindow], sheets: [AXUIElement]) -> [UInt32: AXUIElement] {
        let elements = windows + sheets
        if let lookup = Self.windowIDLookup {
            var result: [UInt32: AXUIElement] = [:]
            for element in elements {
                if let id = windowID(of: element, using: lookup) { result[id] = element }
            }
            return result
        }
        let details = windowDetails(elements)
        let byWindow = candidates.map { ($0.id, matching($0, in: details)) }
        return Dictionary(uniqueKeysWithValues: byWindow.compactMap { id, matches in
            guard matches.count == 1, let match = matches.first,
                  !byWindow.contains(where: { otherID, others in
                      otherID != id && others.contains { CFEqual($0.element, match.element) }
                  })
            else { return nil }
            return (id, match.element)
        })
    }

    static func control(_ window: GuestWindow, action: @escaping @Sendable (AXUIElement) throws -> Void) async throws {
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            controlQueue.async {
                continuation.resume(with: Result {
                    let ax = WindowAccessibility(pid: window.pid, budget: AXBudget())
                    let element = try ax.resolve(window)
                    AXUIElementSetMessagingTimeout(element, 0.1)
                    try action(element)
                })
            }
        }
    }

    private func resolve(_ window: GuestWindow) throws -> AXUIElement {
        let unavailable = AgentFailure("window_control_unavailable", "Window \(window.id) is unavailable through Accessibility.")
        if let lookup = Self.windowIDLookup {
            if let element = windows.first(where: { windowID(of: $0, using: lookup) == window.id }) { return element }
            if let sheet = sheets.first(where: { windowID(of: $0.element, using: lookup) == window.id }) {
                return sheet.element
            }
            throw unavailable
        }
        let peers = try quartzWindows().filter { $0.pid == window.pid }
        guard let target = peers.first(where: { $0.id == window.id }) else { throw unavailable }
        let details = windowDetails(windows + sheets.map(\.element))
        guard !budget.expired else { throw unavailable }
        let matches = matching(target, in: details)
        guard let match = matches.first else { throw unavailable }
        guard matches.count == 1, !peers.contains(where: { peer in
            peer.id != target.id && matching(peer, in: details).contains { CFEqual($0.element, match.element) }
        }) else {
            throw AgentFailure("ambiguous_window", "Could not uniquely identify window \(window.id) through Accessibility.")
        }
        return match.element
    }

    private func windowID(of element: AXUIElement, using lookup: WindowIDLookup) -> CGWindowID? {
        guard budget.prepare(element) else { return nil }
        var id = kCGNullWindowID
        return lookup(element, &id) == .success && id != kCGNullWindowID ? id : nil
    }

    private typealias WindowDetails = (element: AXUIElement, bounds: CGRect, title: String?)

    private func windowDetails(_ elements: [AXUIElement]) -> [WindowDetails] {
        var details: [WindowDetails] = []
        for element in elements where !budget.expired {
            guard !details.contains(where: { CFEqual($0.element, element) }), let bounds = bounds(of: element) else { continue }
            details.append((element, bounds, title(of: element)))
        }
        return details
    }

    private func matching(_ window: QuartzWindow, in details: [WindowDetails]) -> [WindowDetails] {
        let matches = details.filter { candidate in
            abs(candidate.bounds.minX - window.bounds.minX) <= 2 && abs(candidate.bounds.minY - window.bounds.minY) <= 2
                && abs(candidate.bounds.width - window.bounds.width) <= 2 && abs(candidate.bounds.height - window.bounds.height) <= 2
        }
        guard !window.title.isEmpty, matches.contains(where: { $0.title == window.title }) else { return matches }
        return matches.filter { $0.title == window.title || $0.title == nil || $0.title == "" }
    }

    fileprivate func parent(of element: AXUIElement) -> AXUIElement? { self.element(element, kAXParentAttribute) }

    static func closeButton(of element: AXUIElement) -> AXUIElement? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, kAXCloseButtonAttribute as CFString, &value) == .success,
              let value, CFGetTypeID(value) == AXUIElementGetTypeID() else { return nil }
        let button = value as! AXUIElement
        AXUIElementSetMessagingTimeout(button, 0.1)
        return button
    }

    fileprivate func title(of element: AXUIElement) -> String? { attribute(element, kAXTitleAttribute) as? String }

    private func attribute(_ element: AXUIElement, _ name: String) -> CFTypeRef? {
        guard budget.prepare(element) else { return nil }
        var value: CFTypeRef?
        return AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success ? value : nil
    }

    private func element(_ element: AXUIElement, _ name: String) -> AXUIElement? {
        guard let value = attribute(element, name), CFGetTypeID(value) == AXUIElementGetTypeID() else { return nil }
        let result = value as! AXUIElement
        return budget.prepare(result) ? result : nil
    }

    private func bounds(of element: AXUIElement) -> CGRect? {
        guard let position = attribute(element, kAXPositionAttribute), CFGetTypeID(position) == AXValueGetTypeID(),
              let size = attribute(element, kAXSizeAttribute), CFGetTypeID(size) == AXValueGetTypeID() else { return nil }
        var point = CGPoint.zero
        var dimensions = CGSize.zero
        guard AXValueGetValue(position as! AXValue, .cgPoint, &point),
              AXValueGetValue(size as! AXValue, .cgSize, &dimensions) else { return nil }
        return CGRect(origin: point, size: dimensions)
    }
}
