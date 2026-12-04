import AppKit
import ApplicationServices
import Dispatch
import Foundation

enum GuestMenuBar {
    private static let queue = DispatchQueue(label: "com.reims.coherence.menubar", qos: .userInitiated)

    static func list(pid: Int32) async throws -> [GuestMenuItem] {
        try await withCheckedThrowingContinuation { continuation in
            queue.async {
                continuation.resume(with: Result {
                    let reader = MenuReader(errorCode: "menu_list_failed")
                    let items = try reader.topLevelItems(pid: pid)
                    return try items.enumerated().compactMap { index, item in
                        try reader.snapshot(item, path: [index])
                    }
                })
            }
        }
    }

    @MainActor
    static func press(pid: Int32, path: [Int]) async throws {
        guard let index = path.first else {
            throw AgentFailure("menu_press_failed", "The menu path is empty.")
        }
        guard let app = NSRunningApplication(processIdentifier: pid),
              app.isActive || app.activate(options: [.activateIgnoringOtherApps]) else {
            throw AgentFailure("menu_press_failed", "Could not activate the application for the menu item.")
        }
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, Error>) in
            queue.async {
                continuation.resume(with: Result {
                    let reader = MenuReader(errorCode: "menu_press_failed")
                    let items = try reader.topLevelItems(pid: pid)
                    guard items.indices.contains(index) else {
                        throw AgentFailure("menu_press_failed", "The menu path no longer exists.")
                    }
                    var target = items[index]
                    for index in path.dropFirst() {
                        let children = try reader.attribute(target, kAXChildrenAttribute) as? [AXUIElement] ?? []
                        let items = try reader.submenuItems(children)
                        guard items.indices.contains(index) else {
                            throw AgentFailure("menu_press_failed", "The menu path no longer exists.")
                        }
                        target = items[index]
                    }
                    try reader.prepare(target)
                    try reader.check(AXUIElementPerformAction(target, kAXPressAction as CFString), operation: "press menu item")
                })
            }
        }
    }
}

private struct MenuReader {
    let errorCode: String
    private let deadline = DispatchTime.now().uptimeNanoseconds + 400_000_000

    func prepare(_ element: AXUIElement) throws {
        let now = DispatchTime.now().uptimeNanoseconds
        guard now < deadline else {
            throw AgentFailure(errorCode, "Accessibility timed out while reading the menu bar.")
        }
        let remaining = Float(deadline - now) / 1_000_000_000
        try check(AXUIElementSetMessagingTimeout(element, min(0.15, remaining)), operation: "set menu timeout")
    }

    func check(_ status: AXError, operation: String) throws {
        guard status == .success else {
            throw AgentFailure(errorCode, "Could not \(operation) (AX error \(status.rawValue)).")
        }
    }

    func attribute(_ element: AXUIElement, _ name: String) throws -> CFTypeRef? {
        try prepare(element)
        var value: CFTypeRef?
        let status = AXUIElementCopyAttributeValue(element, name as CFString, &value)
        if status == .attributeUnsupported || status == .noValue { return nil }
        try check(status, operation: "read \(name)")
        return value
    }

    func topLevelItems(pid: Int32) throws -> [AXUIElement] {
        let app = AXUIElementCreateApplication(pid)
        guard let value = try attribute(app, kAXMenuBarAttribute), CFGetTypeID(value) == AXUIElementGetTypeID() else {
            throw AgentFailure(errorCode, "The application has no accessible menu bar.")
        }
        return try attribute(value as! AXUIElement, kAXChildrenAttribute) as? [AXUIElement] ?? []
    }

    func submenuItems(_ children: [AXUIElement]) throws -> [AXUIElement] {
        guard children.count == 1, let menu = children.first,
              try attribute(menu, kAXRoleAttribute) as? String == kAXMenuRole else { return [] }
        return try attribute(menu, kAXChildrenAttribute) as? [AXUIElement] ?? []
    }

    func snapshot(_ element: AXUIElement, path: [Int]) throws -> GuestMenuItem? {
        let names = [kAXTitleAttribute, kAXEnabledAttribute, kAXRoleAttribute, kAXChildrenAttribute,
                     kAXMenuItemCmdCharAttribute, kAXMenuItemCmdModifiersAttribute]
        try prepare(element)
        var raw: CFArray?
        let status = AXUIElementCopyMultipleAttributeValues(element, names as CFArray, [], &raw)
        try check(status, operation: "read menu item attributes")
        guard let values = raw as? [AnyObject], values.count == names.count else {
            throw AgentFailure(errorCode, "Accessibility returned invalid menu item attributes.")
        }
        for (name, value) in zip(names, values) where CFGetTypeID(value) == AXValueGetTypeID() {
            let errorValue = value as! AXValue
            var error = AXError.success
            if AXValueGetValue(errorValue, .axError, &error), error != .attributeUnsupported, error != .noValue {
                try check(error, operation: "read \(name)")
            }
        }
        let title = values[0] as? String ?? ""
        if path == [0], ["", "Apple", "\u{F8FF}"].contains(title) { return nil }
        let role = values[2] as? String
        let submenu = values[3] as? [AXUIElement] ?? []
        let separator = role == "AXSeparator" || (title.isEmpty && submenu.isEmpty)
        let items = path.count < 3 ? try submenuItems(submenu) : []
        let children = try items.enumerated().compactMap { index, item in
            try snapshot(item, path: path + [index])
        }
        let shortcut: String?
        if let char = values[4] as? String, !char.isEmpty {
            let modifiers = values[5] as? Int ?? 0
            let symbols = [(4, "⌃"), (2, "⌥"), (1, "⇧"), (8, "⌘")]
            shortcut = symbols.filter { $0.0 == 8 ? modifiers & 8 == 0 : modifiers & $0.0 != 0 }
                .map { $0.1 }.joined() + char.uppercased()
        } else {
            shortcut = nil
        }
        return GuestMenuItem(title: title, enabled: values[1] as? Bool ?? false, separator: separator,
                             shortcut: shortcut, path: path, children: children.isEmpty ? nil : children)
    }
}
