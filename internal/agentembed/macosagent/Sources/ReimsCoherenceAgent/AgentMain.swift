import AppKit
import Darwin
import Foundation

private struct AgentConfig: Decodable, Sendable {
    let host: String
    let port: Int
    let token: String

    func endpoint(sessionID: String) throws -> URL {
        guard !host.isEmpty, (1...65535).contains(port), !token.isEmpty else {
            throw AgentFailure("invalid_config", "config.json requires a gateway host, port and token.")
        }
        guard let url = gatewayURL(scheme: "ws", path: "/ws", sessionID: sessionID) else {
            throw AgentFailure("invalid_config", "Invalid gateway URL in config.json.")
        }
        return url
    }

    func framesEndpoint(sessionID: String) -> URL? {
        gatewayURL(scheme: "ws", path: "/ws/frames", sessionID: sessionID)
    }

    func dropFileURL(dropID: String, index: Int) -> URL? {
        gatewayURL(scheme: "http", path: "/agent/drop/\(dropID)/\(index)")
    }

    private func gatewayURL(scheme: String, path: String, sessionID: String? = nil) -> URL? {
        var components = URLComponents()
        components.scheme = scheme
        components.host = host.contains(":") ? "[\(host)]" : host
        components.port = port
        components.path = path
        var query = [URLQueryItem(name: "token", value: token)]
        if let sessionID { query.append(URLQueryItem(name: "sessionId", value: sessionID)) }
        components.queryItems = query
        // Go's query parser interprets an unescaped plus as a space.
        components.percentEncodedQuery = components.percentEncodedQuery?.replacingOccurrences(of: "+", with: "%2B")
        return components.url
    }
}

@main
struct AgentMain {
    static let version = "0.1.20"

    @MainActor
    static func main() {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)

        let config: AgentConfig
        do {
            let path = FileManager.default.homeDirectoryForCurrentUser
                .appendingPathComponent("Library/Application Support/ReimsCoherence/config.json")
            config = try JSONDecoder().decode(AgentConfig.self, from: Data(contentsOf: path))
        } catch {
            logAgentError("Could not load Reims Coherence config: \(error.localizedDescription)")
            exit(EXIT_FAILURE)
        }

        Task.detached(priority: .utility) {
            GuestInput.cleanupDroppedFiles()
        }
        Task { @MainActor in
            do {
                try await runGatewayLoop(config: config)
            } catch {
                logAgentError("Could not load Reims Coherence config: \(error.localizedDescription)")
                exit(EXIT_FAILURE)
            }
            app.terminate(nil)
        }
        app.run()
    }

    @MainActor
    private static func runGatewayLoop(config: AgentConfig) async throws {
        let session = URLSession(configuration: .ephemeral)
        var backoff: UInt64 = 1
        while !Task.isCancelled {
            let startedAt = ProcessInfo.processInfo.systemUptime
            let sessionID = UUID().uuidString
            let endpoint = try config.endpoint(sessionID: sessionID)
            let socket = session.webSocketTask(with: endpoint)
            let framesURL = config.framesEndpoint(sessionID: sessionID)
            let connection = AgentConnection(socket: socket, framesURL: framesURL, session: session) { dropID, index in
                config.dropFileURL(dropID: dropID, index: index)
            }
            do { try await connection.run() }
            catch { logAgentError("Gateway connection ended (\((error as NSError).domain) \((error as NSError).code)).") }
            await connection.shutdown()
            if ProcessInfo.processInfo.systemUptime - startedAt >= 30 { backoff = 1 }
            do { try await Task.sleep(nanoseconds: backoff * 1_000_000_000) }
            catch { return }
            backoff = min(backoff * 2, 30)
        }
    }
}
