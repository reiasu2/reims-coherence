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

struct Command: Decodable {
    let type: String
    let requestId: String?
    let ts: Int64?
    let includeIcons: Bool?
    let bundleId: String?
    let path: String?
    let args: [String]?
    let windowId: UInt32?
    let pid: Int32?
    let followPopups: Bool?
    let maxFps: Int32?
    let format: String?
    let width: Double?
    let height: Double?
    let kind: String?
    let x: Double?
    let y: Double?
    let button: String?
    let clickCount: Int64?
    let deltaX: Int32?
    let deltaY: Int32?
    let modifiers: [String]?
    let vkCode: UInt32?
    let scanCode: UInt32?
    let extended: Bool?
    let text: String?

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

    init(type: String, requestId: String? = nil, agentVersion: String? = nil, hostName: String? = nil,
         macOSVersion: String? = nil, arch: String? = nil, permissions: Permissions? = nil,
         stageManagerEnabled: Bool? = nil,
         apps: [GuestApp]? = nil, activePid: Int32? = nil, windows: [GuestWindow]? = nil,
         windowId: UInt32? = nil, ts: Int64? = nil, code: String? = nil, message: String? = nil,
         cursor: String? = nil) {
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
