import Foundation

public struct ServerSummary: Equatable, Identifiable, Sendable {
    public var name: String
    public var description: String
    public var command: String
    public var toolCount: Int
    public var id: String { name }
    public var commandBasename: String { (command as NSString).lastPathComponent }
}

public enum ConfigDocumentError: Error, LocalizedError, Equatable {
    case unreadable
    case notAnObject
    case readOnly(String)
    case exists(String)
    case missing(String)
    case tooManyServers

    public var errorDescription: String? {
        switch self {
        case .unreadable: return "The config file cannot be read or is not valid JSON"
        case .notAnObject: return "The config file is not a JSON object"
        case .readOnly(let r): return "The config is read-only: \(r)"
        case .exists(let n): return "A server named \(n) already exists"
        case .missing(let n): return "No server named \(n)"
        case .tooManyServers: return "At most 64 servers are allowed"
        }
    }
}

/// config.json as a generic dictionary. Only `servers` is ever edited; every other
/// value is written back unchanged. Unknown keys anywhere make the document read-only.
public struct NodeConfigDocument {
    public static let knownTopLevel: Set<String> = [
        "node_name", "tailnet_hostname", "tsnet_state_dir", "tsnet_auth_key_file", "allowed_peer_tags",
        "allowed_peer_node_ids", "tls_key_file", "gateway_spki_sha256", "token_file", "log_dir",
        "idle_timeout", "max_processes", "status_socket", "servers",
    ]
    public static let knownServerKeys: Set<String> = [
        "description", "command", "args", "env", "env_file", "tools", "call_timeout", "max_concurrency",
    ]

    public private(set) var root: [String: Any]
    public let readOnlyReason: String?
    public var isReadOnly: Bool { readOnlyReason != nil }

    public init(data: Data) throws {
        guard let any = try? JSONSerialization.jsonObject(with: data, options: []) else { throw ConfigDocumentError.unreadable }
        guard let obj = any as? [String: Any] else { throw ConfigDocumentError.notAnObject }
        root = obj
        readOnlyReason = Self.findReadOnlyReason(obj)
    }

    public static func load(path: String) throws -> NodeConfigDocument {
        guard let d = FileManager.default.contents(atPath: path) else { throw ConfigDocumentError.unreadable }
        return try NodeConfigDocument(data: d)
    }

    private static func findReadOnlyReason(_ obj: [String: Any]) -> String? {
        let unknown = Set(obj.keys).subtracting(knownTopLevel).sorted()
        if let k = unknown.first { return "unknown top-level field \"\(k.prefix(64))\" (this app would drop it)" }
        guard let servers = obj["servers"] else { return nil }
        guard let dict = servers as? [String: Any] else { return "\"servers\" is not an object" }
        for name in dict.keys.sorted() {
            guard let s = dict[name] as? [String: Any] else { return "server \"\(name.prefix(64))\" is not an object" }
            if let k = Set(s.keys).subtracting(knownServerKeys).sorted().first {
                return "server \"\(name.prefix(64))\" has unknown field \"\(k.prefix(64))\""
            }
            if let bad = typeProblem(s) { return "server \"\(name.prefix(64))\": \(bad)" }
        }
        return nil
    }

    private static func typeProblem(_ s: [String: Any]) -> String? {
        for k in ["description", "command", "env_file", "call_timeout"] where s[k] != nil && !(s[k] is String) { return "\(k) is not a string" }
        for k in ["args", "tools"] where s[k] != nil {
            guard let a = s[k] as? [Any], a.allSatisfy({ $0 is String }) else { return "\(k) is not a list of strings" }
        }
        if let e = s["env"] {
            guard let d = e as? [String: Any], d.values.allSatisfy({ $0 is String }) else { return "env is not a string map" }
        }
        if let m = s["max_concurrency"] {
            guard let n = m as? NSNumber, CFGetTypeID(n) != CFBooleanGetTypeID(), Double(n.intValue) == n.doubleValue else {
                return "max_concurrency is not an integer"
            }
        }
        return nil
    }

    private var serverDict: [String: Any] { root["servers"] as? [String: Any] ?? [:] }

    public var servers: [ServerSummary] {
        serverDict.keys.sorted().map { name in
            let s = serverDict[name] as? [String: Any] ?? [:]
            return ServerSummary(name: name, description: s["description"] as? String ?? "", command: s["command"] as? String ?? "",
                                 toolCount: (s["tools"] as? [Any])?.count ?? 0)
        }
    }

    public func draft(for name: String) -> ServerDraft? {
        guard let s = serverDict[name] as? [String: Any] else { return nil }
        var d = ServerDraft()
        d.name = name
        d.description = s["description"] as? String ?? ""
        d.command = s["command"] as? String ?? ""
        d.args = s["args"] as? [String] ?? []
        d.plainEnv = (s["env"] as? [String: String] ?? [:]).sorted { $0.key < $1.key }.map { EnvPair(key: $0.key, value: $0.value) }
        d.envFile = (s["env_file"] as? String).flatMap { $0.isEmpty ? nil : $0 }
        d.tools = s["tools"] as? [String] ?? []
        d.callTimeout = s["call_timeout"] as? String ?? ""
        d.maxConcurrency = (s["max_concurrency"] as? NSNumber)?.intValue
        return d
    }

    // MARK: Mutations (servers only)
    public mutating func addServer(_ draft: ServerDraft) throws {
        try requireWritable()
        guard serverDict[draft.name] == nil else { throw ConfigDocumentError.exists(draft.name) }
        guard serverDict.count < 64 else { throw ConfigDocumentError.tooManyServers }
        setServer(draft)
    }

    public mutating func replaceServer(_ draft: ServerDraft) throws {
        try requireWritable()
        guard serverDict[draft.name] != nil else { throw ConfigDocumentError.missing(draft.name) }
        setServer(draft)
    }

    public mutating func removeServer(named name: String) throws {
        try requireWritable()
        var s = serverDict
        guard s.removeValue(forKey: name) != nil else { throw ConfigDocumentError.missing(name) }
        root["servers"] = s
    }

    private func requireWritable() throws {
        if let r = readOnlyReason { throw ConfigDocumentError.readOnly(r) }
    }

    private mutating func setServer(_ draft: ServerDraft) {
        var s = serverDict
        s[draft.name] = draft.serverObject()
        root["servers"] = s
    }

    public func serialized() throws -> Data {
        var d = try JSONSerialization.data(withJSONObject: root, options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes])
        d.append(0x0A)
        return d
    }
}
