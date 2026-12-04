import AppKit
import Darwin
import Foundation

private struct AgentConfig: Decodable {
    let host: String
    let port: Int
    let token: String

    func endpoint() throws -> URL {
        guard !host.isEmpty, (1...65535).contains(port), !token.isEmpty else {
            throw AgentFailure("invalid_config", "config.json requires a gateway host, port and token.")
        }
        var components = URLComponents()
        components.scheme = "ws"
        components.host = host.contains(":") ? "[\(host)]" : host
        components.port = port
        components.path = "/ws"
        components.queryItems = [URLQueryItem(name: "token", value: token)]
        // Go's query parser interprets an unescaped plus as a space.
        components.percentEncodedQuery = components.percentEncodedQuery?.replacingOccurrences(of: "+", with: "%2B")
        guard let url = components.url else { throw AgentFailure("invalid_config", "Invalid gateway URL in config.json.") }
        return url
    }
}

@main
struct AgentMain {
    static let version = "0.1.11"

    @MainActor
    static func main() async {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)

        let endpoint: URL
        do {
            let path = FileManager.default.homeDirectoryForCurrentUser
                .appendingPathComponent("Library/Application Support/ReimsCoherence/config.json")
            let config = try JSONDecoder().decode(AgentConfig.self, from: Data(contentsOf: path))
            endpoint = try config.endpoint()
        } catch {
            logAgentError("Could not load Reims Coherence config: \(error.localizedDescription)")
            exit(EXIT_FAILURE)
        }

        let session = URLSession(configuration: .ephemeral)
        var backoff: UInt64 = 1
        while !Task.isCancelled {
            let startedAt = ProcessInfo.processInfo.systemUptime
            let connection = AgentConnection(socket: session.webSocketTask(with: endpoint))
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
