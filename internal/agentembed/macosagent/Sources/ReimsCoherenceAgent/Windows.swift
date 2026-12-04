import AppKit
import ApplicationServices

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

struct WindowCatalog: Equatable {
    let windows: [GuestWindow]
    let activePID: Int32

    @MainActor
    init(accessibility: Bool) throws {
        let workspace = NSWorkspace.shared
        let apps = Dictionary(uniqueKeysWithValues: workspace.runningApplications.map { ($0.processIdentifier, $0) })
        activePID = workspace.frontmostApplication?.processIdentifier ?? 0
        guard let info = CGWindowListCopyWindowInfo([.optionAll, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]] else {
            throw AgentFailure("window_list_failed", "Could not list windows in the current macOS session.")
        }
        let excludedLayers = Set([CGWindowLevelForKey(.mainMenuWindow), CGWindowLevelForKey(.statusWindow),
                                  CGWindowLevelForKey(.dockWindow), CGWindowLevelForKey(.desktopIconWindow)])
        let candidates = info.compactMap(QuartzWindow.init).filter { window in
            window.layer == 0 || (window.layer > 0 && window.onScreen && !excludedLayers.contains(window.layer))
        }
        let byProcess = Dictionary(grouping: candidates, by: \.pid)
        let classified = byProcess.compactMapValues { entries -> [GuestWindow]? in
            guard let first = entries.first, let app = apps[first.pid], app.activationPolicy == .regular else { return nil }
            let normal = entries.filter { $0.layer == 0 }
            guard let firstNormal = normal.first else { return nil }
            let ax = accessibility ? WindowAccessibility(pid: first.pid) : nil
            let matches = ax?.match(entries) ?? [:]
            let mainID = normal.first { window in
                guard let element = matches[window.id], let main = ax?.main else { return false }
                return CFEqual(element, main)
            }?.id ?? normal.first(where: \.onScreen)?.id ?? firstNormal.id

            return entries.map { window in
                let popup = window.layer > 0
                let parent = matches[window.id].flatMap { ax?.parent(of: $0) }
                let axOwner = normal.first { candidate in
                    guard candidate.id != window.id, let parent, let element = matches[candidate.id] else { return false }
                    return CFEqual(element, parent)
                }?.id
                let geometricOwner = popup ? normal.filter(\.onScreen).min { lhs, rhs in
                    let a = ownerDistance(from: window.bounds, to: lhs.bounds)
                    let b = ownerDistance(from: window.bounds, to: rhs.bounds)
                    return a == b ? lhs.id == mainID && rhs.id != mainID : a < b
                }?.id : nil
                let title = window.title.isEmpty ? matches[window.id].flatMap { WindowAccessibility.title(of: $0) } ?? "" : window.title
                return GuestWindow(id: window.id, pid: window.pid, bundleId: app.bundleIdentifier,
                                   appName: app.localizedName ?? app.bundleIdentifier ?? "", title: title,
                                   x: window.bounds.minX, y: window.bounds.minY, width: window.bounds.width,
                                   height: window.bounds.height, layer: window.layer, isPopup: popup,
                                   isMain: window.id == mainID, ownerWindowId: axOwner ?? geometricOwner)
            }
        }
        windows = classified.values.flatMap { $0 }.sorted { $0.id < $1.id }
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

struct WindowAccessibility {
    let main: AXUIElement?
    private let windows: [AXUIElement]
    private let sheets: [(element: AXUIElement, parent: AXUIElement)]

    init(pid: Int32) {
        let app = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(app, 0.25)
        let windows = Self.attribute(app, kAXWindowsAttribute) as? [AXUIElement] ?? []
        self.windows = windows
        sheets = windows.flatMap { parent in
            (Self.attribute(parent, kAXSheetsAttribute) as? [AXUIElement] ?? []).map { ($0, parent) }
        }
        main = Self.element(app, kAXMainWindowAttribute)
    }

    fileprivate func match(_ candidates: [QuartzWindow]) -> [UInt32: AXUIElement] {
        var unmatched = (windows + sheets.map(\.element)).compactMap { element -> (AXUIElement, CGRect, String?)? in
            guard let bounds = Self.bounds(of: element) else { return nil }
            return (element, bounds, Self.title(of: element))
        }
        var result: [UInt32: AXUIElement] = [:]
        for window in candidates {
            let matches = unmatched.indices.filter { index in
                let bounds = unmatched[index].1
                return abs(bounds.minX - window.bounds.minX) <= 2 && abs(bounds.minY - window.bounds.minY) <= 2
                    && abs(bounds.width - window.bounds.width) <= 2 && abs(bounds.height - window.bounds.height) <= 2
            }
            if let index = matches.first(where: { unmatched[$0].2 == window.title }) ?? matches.first {
                result[window.id] = unmatched.remove(at: index).0
            }
        }
        return result
    }

    func resolve(_ window: GuestWindow) throws -> AXUIElement {
        let candidates = windows + sheets.map(\.element)
        let matchingBounds = candidates.filter { element in
            guard let bounds = Self.bounds(of: element) else { return false }
            return abs(bounds.minX - window.x) <= 2 && abs(bounds.minY - window.y) <= 2
                && abs(bounds.width - window.width) <= 2 && abs(bounds.height - window.height) <= 2
        }
        guard let element = matchingBounds.first(where: { Self.title(of: $0) == window.title }) ?? matchingBounds.first else {
            throw AgentFailure("window_control_unavailable", "Window \(window.id) is unavailable through Accessibility.")
        }
        return element
    }

    func parent(of element: AXUIElement) -> AXUIElement? {
        sheets.first { CFEqual($0.element, element) }?.parent ?? Self.element(element, kAXParentAttribute)
    }

    static func closeButton(of element: AXUIElement) -> AXUIElement? {
        Self.element(element, kAXCloseButtonAttribute)
    }

    static func title(of element: AXUIElement) -> String? { attribute(element, kAXTitleAttribute) as? String }

    private static func attribute(_ element: AXUIElement, _ name: String) -> CFTypeRef? {
        var value: CFTypeRef?
        return AXUIElementCopyAttributeValue(element, name as CFString, &value) == .success ? value : nil
    }

    private static func element(_ element: AXUIElement, _ name: String) -> AXUIElement? {
        guard let value = attribute(element, name), CFGetTypeID(value) == AXUIElementGetTypeID() else { return nil }
        return (value as! AXUIElement)
    }

    private static func bounds(of element: AXUIElement) -> CGRect? {
        guard let position = attribute(element, kAXPositionAttribute), CFGetTypeID(position) == AXValueGetTypeID(),
              let size = attribute(element, kAXSizeAttribute), CFGetTypeID(size) == AXValueGetTypeID() else { return nil }
        var point = CGPoint.zero
        var dimensions = CGSize.zero
        guard AXValueGetValue(position as! AXValue, .cgPoint, &point),
              AXValueGetValue(size as! AXValue, .cgSize, &dimensions) else { return nil }
        return CGRect(origin: point, size: dimensions)
    }
}
