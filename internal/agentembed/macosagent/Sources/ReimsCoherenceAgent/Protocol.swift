import CoreGraphics
import Foundation

struct AgentFailure: LocalizedError {
    let code: String
    let message: String

    init(_ code: String, _ message: String) {
        self.code = code
        self.message = message
    }

    var errorDescription: String? { message }
}

struct DroppedFile: Decodable, Sendable {
    let name: String
    let size: Int64?
    let dataBase64: String?
}

struct GuestMenuItem: Encodable, Sendable {
    let title: String
    let enabled: Bool
    let separator: Bool
    let shortcut: String?
    let path: [Int]
    let children: [GuestMenuItem]?

    private enum CodingKeys: String, CodingKey {
        case title, enabled, separator, shortcut, path, children
    }

    func encode(to encoder: Encoder) throws {
        var values = encoder.container(keyedBy: CodingKeys.self)
        try values.encode(title, forKey: .title)
        try values.encode(enabled, forKey: .enabled)
        if separator { try values.encode(separator, forKey: .separator) }
        try values.encodeIfPresent(shortcut, forKey: .shortcut)
        try values.encode(path, forKey: .path)
        try values.encodeIfPresent(children, forKey: .children)
    }
}

struct Command: Decodable, Sendable {
    private enum TargetPath: Decodable, Sendable {
        case application(String)
        case menu([Int])

        init(from decoder: Decoder) throws {
            let value = try decoder.singleValueContainer()
            do {
                self = .application(try value.decode(String.self))
            } catch DecodingError.typeMismatch {
                self = .menu(try value.decode([Int].self))
            }
        }
    }

    private enum CodingKeys: String, CodingKey {
        case type, requestId, ts, includeIcons, bundleId, args, windowId, pid, followPopups, maxFps, format, minimized
        case width, height, targetScaleMilli, targetPixelWidth, targetPixelHeight
        case kind, x, y, button, clickCount, deltaX, deltaY, modifiers, vkCode, scanCode, extended, text, files, dropId
        case targetPath = "path"
    }

    let type: String
    let requestId: String?
    let ts: Int64?
    let includeIcons: Bool?
    let bundleId: String?
    private let targetPath: TargetPath?
    let args: [String]?
    let windowId: UInt32?
    let minimized: Bool?
    let pid: Int32?
    let followPopups: Bool?
    let maxFps: Int32?
    let format: String?
    let targetScaleMilli: Int32?
    let targetPixelWidth: Int32?
    let targetPixelHeight: Int32?
    let width: Double?
    let height: Double?
    let kind: String?
    let x: Double?
    let y: Double?
    let button: String?
    let clickCount: Int64?
    private(set) var deltaX: Int32?
    private(set) var deltaY: Int32?
    let modifiers: [String]?
    let vkCode: UInt32?
    let scanCode: UInt32?
    let extended: Bool?
    let text: String?
    let files: [DroppedFile]?
    let dropId: String?

    func mergingScroll(after previous: Command) -> Command? {
        // Keep both events when their sum cannot fit in a Quartz wheel delta.
        let (x, xOverflow) = (previous.deltaX ?? 0).addingReportingOverflow(deltaX ?? 0)
        let (y, yOverflow) = (previous.deltaY ?? 0).addingReportingOverflow(deltaY ?? 0)
        guard !xOverflow, !yOverflow else { return nil }
        var merged = self
        merged.deltaX = x
        merged.deltaY = y
        return merged
    }

    var path: String? {
        guard case let .application(path)? = targetPath else { return nil }
        return path
    }

    var menuPath: [Int]? {
        guard case let .menu(path)? = targetPath else { return nil }
        return path
    }

    func require<T>(_ value: T?, _ field: String) throws -> T {
        guard let value else { throw AgentFailure("invalid_request", "\(type) requires \(field).") }
        return value
    }
}

struct Permissions: Encodable, Equatable {
    let screenRecording: Bool
    let accessibility: Bool
}

struct GuestApp: Encodable {
    let bundleId: String
    let name: String
    let path: String
    let iconPngBase64: String?
}

struct GuestWindow: Encodable, Equatable, Sendable {
    let id: UInt32
    let pid: Int32
    let bundleId: String?
    let appName: String
    let title: String
    let x: Double
    let y: Double
    let width: Double
    let height: Double
    let layer: Int32
    let isPopup: Bool
    let isMain: Bool
    let ownerWindowId: UInt32?

    var bounds: CGRect { CGRect(x: x, y: y, width: width, height: height) }
}

struct AgentMessage: Encodable {
    let type: String
    var requestId: String? = nil
    var agentVersion: String? = nil
    var hostName: String? = nil
    var macOSVersion: String? = nil
    var arch: String? = nil
    var permissions: Permissions? = nil
    let stageManagerEnabled: Bool?
    var apps: [GuestApp]? = nil
    var activePid: Int32? = nil
    var windows: [GuestWindow]? = nil
    var windowId: UInt32? = nil
    var ts: Int64? = nil
    var code: String? = nil
    var message: String? = nil
    let cursor: String?
    let pid: Int32?
    let menus: [GuestMenuItem]?

    init(type: String, requestId: String? = nil, agentVersion: String? = nil, hostName: String? = nil,
         macOSVersion: String? = nil, arch: String? = nil, permissions: Permissions? = nil,
         stageManagerEnabled: Bool? = nil,
         apps: [GuestApp]? = nil, activePid: Int32? = nil, windows: [GuestWindow]? = nil,
         windowId: UInt32? = nil, ts: Int64? = nil, code: String? = nil, message: String? = nil,
         cursor: String? = nil, pid: Int32? = nil, menus: [GuestMenuItem]? = nil) {
        self.type = type
        self.requestId = requestId
        self.agentVersion = agentVersion
        self.hostName = hostName
        self.macOSVersion = macOSVersion
        self.arch = arch
        self.permissions = permissions
        self.stageManagerEnabled = stageManagerEnabled
        self.apps = apps
        self.activePid = activePid
        self.windows = windows
        self.windowId = windowId
        self.ts = ts
        self.code = code
        self.message = message
        self.cursor = cursor
        self.pid = pid
        self.menus = menus
    }
}

struct CommandAckMessage: Encodable {
    let type = "command_ack"
    let requestId: String
    let ok = true
    var pid: Int32? = nil
    var windowId: UInt32? = nil
    var code: String? = nil
    var message: String? = nil
}

func logAgentError(_ message: String) {
    FileHandle.standardError.write(Data("\(message)\n".utf8))
}
