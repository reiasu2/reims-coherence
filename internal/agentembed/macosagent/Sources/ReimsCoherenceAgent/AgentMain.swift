import AppKit
import Darwin
import Foundation

private struct AgentConfig: Decodable, Sendable {
    let host: String
    let port: Int
    let token: String

    func endpoint() throws -> URL {
        guard !host.isEmpty, (1...65535).contains(port), !token.isEmpty else {
            throw AgentFailure("invalid_config", "config.json requires a gateway host, port and token.")
        }
        guard let url = gatewayURL(scheme: "ws", path: "/ws") else {
            throw AgentFailure("invalid_config", "Invalid gateway URL in config.json.")
        }
        return url
    }

    func dropFileURL(dropID: String, index: Int) -> URL? {
        gatewayURL(scheme: "http", path: "/agent/drop/\(dropID)/\(index)")
    }

    private func gatewayURL(scheme: String, path: String) -> URL? {
        var components = URLComponents()
        components.scheme = scheme
        components.host = host.contains(":") ? "[\(host)]" : host
        components.port = port
        components.path = path
        components.queryItems = [URLQueryItem(name: "token", value: token)]
        // Go's query parser interprets an unescaped plus as a space.
        components.percentEncodedQuery = components.percentEncodedQuery?.replacingOccurrences(of: "+", with: "%2B")
        return components.url
    }
}

@main
struct AgentMain {
    static let version = "0.1.16"

    @MainActor
    static func main() {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)

        let config: AgentConfig
        let endpoint: URL
        do {
            let path = FileManager.default.homeDirectoryForCurrentUser
                .appendingPathComponent("Library/Application Support/ReimsCoherence/config.json")
            config = try JSONDecoder().decode(AgentConfig.self, from: Data(contentsOf: path))
            endpoint = try config.endpoint()
        } catch {
            logAgentError("Could not load Reims Coherence config: \(error.localizedDescription)")
            exit(EXIT_FAILURE)
        }

        Task { @MainActor in
            await runGatewayLoop(config: config, endpoint: endpoint)
            app.terminate(nil)
        }
        app.run()
    }

    @MainActor
    private static func runGatewayLoop(config: AgentConfig, endpoint: URL) async {
        let session = URLSession(configuration: .ephemeral)
        var backoff: UInt64 = 1
        while !Task.isCancelled {
            let startedAt = ProcessInfo.processInfo.systemUptime
            let connection = AgentConnection(socket: session.webSocketTask(with: endpoint), session: session) { dropID, index in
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
