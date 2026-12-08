import Foundation

public func expandTilde(_ path: String, home: String = NSHomeDirectory()) -> String {
    if path == "~" { return home }
    if path.hasPrefix("~/") { return home + String(path.dropFirst(1)) }
    return path
}

public enum SettingsKey {
    public static let configPath = "configPath"
    public static let statusSocketPath = "statusSocketPath"
    public static let launchdLabel = "launchdLabel"
    public static let plistPath = "plistPath"
    public static let nodeBinaryPath = "nodeBinaryPath"
    public static let gatewayImportURL = "gatewayImportURL"
    public static let logDir = "logDir"
}

public enum SettingsDefaults {
    public static let configPath = "~/.local/share/mcp-node/config.json"
    public static let launchdLabel = "local.mcp-node"
    public static let plistPath = "~/Library/LaunchAgents/local.mcp-node.plist"
    public static let logDir = "~/.local/share/mcp-node/logs"
    public static let nodeBinaryPath = "~/.local/share/mcp-node/bin/mcp-node"
}

/// UserDefaults-backed settings with defaults applied for empty values.
@MainActor
public final class SettingsStore: ObservableObject {
    private let defaults: UserDefaults

    @Published public var configPath: String { didSet { save(configPath, SettingsKey.configPath) } }
    @Published public var statusSocketPath: String { didSet { save(statusSocketPath, SettingsKey.statusSocketPath) } }
    @Published public var launchdLabel: String { didSet { save(launchdLabel, SettingsKey.launchdLabel) } }
    @Published public var plistPath: String { didSet { save(plistPath, SettingsKey.plistPath) } }
    @Published public var nodeBinaryPath: String { didSet { save(nodeBinaryPath, SettingsKey.nodeBinaryPath) } }
    @Published public var gatewayImportURL: String { didSet { save(gatewayImportURL, SettingsKey.gatewayImportURL) } }
    @Published public var logDir: String { didSet { save(logDir, SettingsKey.logDir) } }

    public init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        func read(_ k: String, _ d: String) -> String { defaults.string(forKey: k) ?? d }
        configPath = read(SettingsKey.configPath, SettingsDefaults.configPath)
        statusSocketPath = read(SettingsKey.statusSocketPath, "")
        launchdLabel = read(SettingsKey.launchdLabel, SettingsDefaults.launchdLabel)
        plistPath = read(SettingsKey.plistPath, SettingsDefaults.plistPath)
        nodeBinaryPath = read(SettingsKey.nodeBinaryPath, "")
        gatewayImportURL = read(SettingsKey.gatewayImportURL, "")
        logDir = read(SettingsKey.logDir, SettingsDefaults.logDir)
    }

    private func save(_ v: String, _ key: String) { defaults.set(v, forKey: key) }

    private static func nonEmpty(_ v: String, _ d: String) -> String {
        let t = v.trimmingCharacters(in: .whitespacesAndNewlines)
        return t.isEmpty ? d : t
    }

    public var effectiveSocketPath: String { expandTilde(statusSocketPath.trimmingCharacters(in: .whitespacesAndNewlines)) }
    public var effectiveLabel: String { Self.nonEmpty(launchdLabel, SettingsDefaults.launchdLabel) }
    public var effectivePlistPath: String { expandTilde(Self.nonEmpty(plistPath, SettingsDefaults.plistPath)) }
    public var effectiveLogDir: String { expandTilde(Self.nonEmpty(logDir, SettingsDefaults.logDir)) }
    public var effectiveNodeBinaryPath: String { expandTilde(Self.nonEmpty(nodeBinaryPath, SettingsDefaults.nodeBinaryPath)) }
    public var effectiveConfigPath: String { expandTilde(Self.nonEmpty(configPath, SettingsDefaults.configPath)) }

    /// http(s) URL for the gateway import page, or nil when unset or invalid.
    public var importURL: URL? {
        let t = gatewayImportURL.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !t.isEmpty, let u = URL(string: t), let s = u.scheme?.lowercased(),
              s == "http" || s == "https", u.host != nil else { return nil }
        return u
    }
}
