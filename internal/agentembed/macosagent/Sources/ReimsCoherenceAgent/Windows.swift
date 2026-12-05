import AppKit
import ApplicationServices
import Darwin
import Dispatch

private struct QuartzWindow: Equatable, Sendable {
    private static let excludedLayers = Set([CGWindowLevelForKey(.mainMenuWindow), CGWindowLevelForKey(.statusWindow),
                                             CGWindowLevelForKey(.dockWindow), CGWindowLevelForKey(.desktopIconWindow)])
    private static let ownPID = ProcessInfo.processInfo.processIdentifier
    private static let shellOwnerNames: Set<String> = ["Window Server", "Dock", "Control Center", "Notification Center"]

    let id: UInt32
    let pid: Int32
    let bounds: CGRect
    let layer: Int32
    let ownerName: String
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
        ownerName = entry[kCGWindowOwnerName as String] as? String ?? ""
        title = entry[kCGWindowName as String] as? String ?? ""
        onScreen = entry[kCGWindowIsOnscreen as String] as? Bool ?? false
    }

    var isCatalogCandidate: Bool {
        guard onScreen else { return false }
        if layer == 0 {
            return pid != Self.ownPID && !Self.shellOwnerNames.contains(ownerName) && bounds.width >= 120 && bounds.height >= 80
        }
        return layer > 0 && !Self.excludedLayers.contains(layer)
    }
}

private func quartzWindows() throws -> [QuartzWindow] {
    guard let info = CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]] else {
        throw AgentFailure("window_list_failed", "Could not list windows in the current macOS session.")
    }
    return info.compactMap(QuartzWindow.init)
}

private struct CatalogApplication: Sendable {
    let bundleID: String?
    let name: String
}

struct WindowCatalog: Equatable, Sendable {
    struct QuartzSignature: Equatable, Sendable {
        fileprivate let windows: [QuartzWindow]
        fileprivate let activePID: Int32
    }

    private static let scanQueue = DispatchQueue(label: "com.reims.coherence.window-scan", qos: .userInitiated)
    private static let shellBundleIDs: Set<String> = [
        "com.apple.dock", "com.apple.controlcenter", "com.apple.notificationcenterui",
        "com.apple.windowmanager", "com.apple.wallpaper.agent",
    ]
    let windows: [GuestWindow]
    let activePID: Int32

    @MainActor
    static func quickQuartzSignature() throws -> QuartzSignature {
        try QuartzSignature(windows: quartzWindows().filter(\.isCatalogCandidate),
                            activePID: NSWorkspace.shared.frontmostApplication?.processIdentifier ?? 0)
    }

    @MainActor
    static func scan(accessibility: Bool, quartz: QuartzSignature? = nil) async throws -> WindowCatalog {
        let workspace = NSWorkspace.shared
        let apps = applicationDetails(workspace)
        let activePID = quartz?.activePID ?? workspace.frontmostApplication?.processIdentifier ?? 0
        return try await withCheckedThrowingContinuation { continuation in
            scanQueue.async {
                continuation.resume(with: Result {
                    try WindowCatalog(apps: apps, activePID: activePID, accessibility: accessibility, quartz: quartz)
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

    private init(apps: [Int32: CatalogApplication], activePID: Int32, accessibility: Bool,
                 quartz: QuartzSignature? = nil) throws {
        self.activePID = activePID
        let budget = AXBudget()
        let windows = try quartz?.windows ?? quartzWindows().filter(\.isCatalogCandidate)
        let candidates = windows.filter { window in
            window.layer != 0 || !Self.shellBundleIDs.contains(apps[window.pid]?.bundleID?.lowercased() ?? "")
        }
        let byProcess = Dictionary(grouping: candidates, by: \.pid)
        func classify(usingAX: Bool) -> [GuestWindow] {
            byProcess.flatMap { pid, entries -> [GuestWindow] in
                guard let app = apps[pid] else { return [] }
                return Self.classify(entries, app: app, budget: usingAX && !budget.expired ? budget : nil)
            }.sorted { $0.id < $1.id }
        }
        let classified = classify(usingAX: accessibility)
        self.windows = accessibility && budget.expired ? classify(usingAX: false) : classified
    }

    private static func classify(_ entries: [QuartzWindow], app: CatalogApplication, budget: AXBudget?) -> [GuestWindow] {
        guard let pid = entries.first(where: { $0.layer == 0 })?.pid else { return [] }
        let ax = budget.map { WindowAccessibility(pid: pid, budget: $0) }
        let sheets = ax?.sheets ?? []
        let matches = ax?.match(entries, sheets: sheets.map(\.element)) ?? [:]
        let visible = entries.compactMap { window -> (window: QuartzWindow, title: String)? in
            let title = window.title.isEmpty ? matches[window.id].flatMap { ax?.title(of: $0) } ?? "" : window.title
            if window.layer == 0 && title.isEmpty && (window.bounds.width < 160 || window.bounds.height < 120) {
                return nil
            }
            return (window, title)
        }
        let normal = visible.map(\.window).filter { $0.layer == 0 }
        guard let firstNormal = normal.first else { return [] }
        let main = ax?.main
        let mainID = normal.first { window in
            guard let element = matches[window.id], let main else { return false }
            return CFEqual(element, main)
        }?.id ?? normal.first(where: \.onScreen)?.id ?? firstNormal.id

        return visible.map { window, title in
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
    private let hasNoListedWindows: Bool
    fileprivate var sheets: [(element: AXUIElement, parent: AXUIElement)] {
        windows.flatMap { parent in
            (attribute(parent, "AXSheets") as? [AXUIElement] ?? []).map { ($0, parent) }
        }
    }

    fileprivate init(pid: Int32, budget: AXBudget) {
        let application = AXUIElementCreateApplication(pid)
        app = application
        self.budget = budget
        var value: CFTypeRef?
        if budget.prepare(application) {
            let status = AXUIElementCopyAttributeValue(application, kAXWindowsAttribute as CFString, &value)
            let listed = status == .success ? value as? [AXUIElement] : nil
            windows = listed ?? []
            hasNoListedWindows = listed?.isEmpty == true || status == .attributeUnsupported || status == .noValue
        } else {
            windows = []
            hasNoListedWindows = false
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

    static func permitsFocusWithoutWindow(_ window: GuestWindow) async -> Bool {
        await withCheckedContinuation { continuation in
            controlQueue.async {
                let ax = WindowAccessibility(pid: window.pid, budget: AXBudget())
                guard ax.hasNoListedWindows else {
                    continuation.resume(returning: false)
                    return
                }
                let focusedID = ax.element(ax.app, kAXFocusedWindowAttribute).flatMap { focused in
                    Self.windowIDLookup.flatMap { ax.windowID(of: focused, using: $0) }
                }
                continuation.resume(returning: focusedID == nil || focusedID == window.id)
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
