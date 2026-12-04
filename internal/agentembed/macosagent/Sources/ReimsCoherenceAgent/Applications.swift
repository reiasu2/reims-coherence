import AppKit

@MainActor
enum GuestApplications {
    static func scan(includeIcons: Bool) throws -> [GuestApp] {
        let workspace = NSWorkspace.shared
        let files = FileManager.default
        let roots = [URL(fileURLWithPath: "/Applications"),
                     files.homeDirectoryForCurrentUser.appendingPathComponent("Applications"),
                     URL(fileURLWithPath: "/System/Applications")]
        var urls = Set(workspace.runningApplications.compactMap { app in
            app.activationPolicy == .regular ? app.bundleURL : nil
        }.filter { $0.deletingLastPathComponent().pathComponents.allSatisfy { !$0.lowercased().hasSuffix(".app") } })

        for root in roots where files.fileExists(atPath: root.path) {
            var scanError: Error?
            guard let entries = files.enumerator(at: root, includingPropertiesForKeys: [.isDirectoryKey],
                                                 options: [.skipsHiddenFiles, .skipsPackageDescendants],
                                                 errorHandler: { _, error in
                                                     scanError = error
                                                     return false
                                                 }) else {
                throw AgentFailure("app_scan_failed", "Cannot scan \(root.path).")
            }
            for case let url as URL in entries where url.pathExtension.lowercased() == "app" {
                entries.skipDescendants()
                urls.insert(url.standardizedFileURL)
            }
            if let scanError { throw scanError }
        }

        return urls.compactMap { url -> GuestApp? in
            guard let bundle = Bundle(url: url), let id = bundle.bundleIdentifier else { return nil }
            let name = bundle.object(forInfoDictionaryKey: "CFBundleDisplayName") as? String
                ?? bundle.object(forInfoDictionaryKey: "CFBundleName") as? String
                ?? url.deletingPathExtension().lastPathComponent
            return GuestApp(bundleId: id, name: name, path: url.path,
                            iconPngBase64: includeIcons ? iconPNG(workspace.icon(forFile: url.path)) : nil)
        }.sorted { ($0.name, $0.path) < ($1.name, $1.path) }
    }

    static func launch(bundleID: String?, path: String?, arguments: [String]) async throws -> Int32 {
        let workspace = NSWorkspace.shared
        let url: URL?
        if let path, !path.isEmpty {
            url = URL(fileURLWithPath: (path as NSString).expandingTildeInPath)
        } else if let bundleID, !bundleID.isEmpty {
            url = workspace.urlForApplication(withBundleIdentifier: bundleID)
        } else {
            throw AgentFailure("invalid_request", "launch_app requires bundleId or path.")
        }
        guard let url else { throw AgentFailure("app_not_found", "The requested application was not found.") }
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.arguments = arguments
        let application = try await workspace.openApplication(at: url, configuration: configuration)
        return application.processIdentifier
    }

    private static func iconPNG(_ icon: NSImage) -> String? {
        guard let bitmap = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: 48, pixelsHigh: 48,
                                           bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true,
                                           isPlanar: false, colorSpaceName: .deviceRGB,
                                           bytesPerRow: 0, bitsPerPixel: 0),
              let context = NSGraphicsContext(bitmapImageRep: bitmap) else { return nil }
        NSGraphicsContext.saveGraphicsState()
        defer { NSGraphicsContext.restoreGraphicsState() }
        NSGraphicsContext.current = context
        icon.draw(in: NSRect(x: 0, y: 0, width: 48, height: 48),
                  from: .zero, operation: .copy, fraction: 1)
        return bitmap.representation(using: NSBitmapImageRep.FileType.png, properties: [:])?.base64EncodedString()
    }
}
