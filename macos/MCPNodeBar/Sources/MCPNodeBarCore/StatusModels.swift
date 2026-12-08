import Foundation

/// Status contract v1 served by mcp-node on GET /status. Unknown fields are ignored.
public struct StatusSnapshot: Decodable, Equatable, Sendable {
    public struct Tailnet: Decodable, Equatable, Sendable {
        public var up: Bool
        public var fqdn: String?
    }

    public struct Server: Decodable, Equatable, Sendable {
        public var name: String
        public var running: Bool
        public var inflight: Int
        public var lastUsed: Date?
        public var lastCrash: Date?
        public var callsTotal: Int
        public var errorsTotal: Int
        public var tools: Int?
    }

    public struct Call: Decodable, Equatable, Sendable {
        public var at: Date
        public var server: String
        public var tool: String
        public var status: String
        public var ms: Int
    }

    public struct Event: Decodable, Equatable, Sendable {
        public var at: Date
        public var kind: String
        public var server: String?
        public var category: String?
    }

    public static let supportedVersion = 1

    public var version: Int
    public var nodeName: String
    public var startedAt: Date?
    public var tailnet: Tailnet?
    public var servers: [Server]
    public var recentCalls: [Call]
    public var events: [Event]

    private enum CodingKeys: String, CodingKey {
        case version, nodeName, startedAt, tailnet, servers, recentCalls, events
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decode(Int.self, forKey: .version)
        nodeName = try c.decodeIfPresent(String.self, forKey: .nodeName) ?? ""
        startedAt = try c.decodeIfPresent(Date.self, forKey: .startedAt)
        tailnet = try c.decodeIfPresent(Tailnet.self, forKey: .tailnet)
        // Go encodes nil slices as null.
        servers = try c.decodeIfPresent([Server].self, forKey: .servers) ?? []
        recentCalls = try c.decodeIfPresent([Call].self, forKey: .recentCalls) ?? []
        events = try c.decodeIfPresent([Event].self, forKey: .events) ?? []
    }

    public init(version: Int = 1, nodeName: String, startedAt: Date? = nil, tailnet: Tailnet? = nil,
                servers: [Server] = [], recentCalls: [Call] = [], events: [Event] = []) {
        self.version = version
        self.nodeName = nodeName
        self.startedAt = startedAt
        self.tailnet = tailnet
        self.servers = servers
        self.recentCalls = recentCalls
        self.events = events
    }
}

public enum StatusError: Error, Equatable, LocalizedError {
    case unsupportedVersion(Int)
    case invalidJSON
    case socketNotConfigured
    case socketPathTooLong
    case connectFailed(String)
    case timeout
    case io(String)
    case httpStatus(Int)
    case malformedResponse
    case responseTooLarge

    public var errorDescription: String? {
        switch self {
        case .unsupportedVersion(let v): return "Unsupported status version \(v) (this app understands 1)"
        case .invalidJSON: return "Status response is not valid"
        case .socketNotConfigured: return "Status socket is not configured"
        case .socketPathTooLong: return "Socket path is too long"
        case .connectFailed(let m): return "Cannot connect: \(m)"
        case .timeout: return "Status request timed out"
        case .io(let m): return "Socket error: \(m)"
        case .httpStatus(let s): return "Node answered HTTP \(s)"
        case .malformedResponse: return "Malformed HTTP response"
        case .responseTooLarge: return "Status response too large"
        }
    }
}

public enum StatusDecoder {
    private struct VersionProbe: Decodable { let version: Int }

    public static func decode(_ data: Data) throws -> StatusSnapshot {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = .custom { d in
            let s = try d.singleValueContainer().decode(String.self)
            let frac = ISO8601DateFormatter()
            frac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            if let date = frac.date(from: s) { return date }
            let plain = ISO8601DateFormatter()
            plain.formatOptions = [.withInternetDateTime]
            if let date = plain.date(from: s) { return date }
            throw DecodingError.dataCorrupted(.init(codingPath: d.codingPath, debugDescription: "bad date"))
        }
        let probe: VersionProbe
        do { probe = try decoder.decode(VersionProbe.self, from: data) } catch { throw StatusError.invalidJSON }
        guard probe.version == StatusSnapshot.supportedVersion else {
            throw StatusError.unsupportedVersion(probe.version)
        }
        do { return try decoder.decode(StatusSnapshot.self, from: data) } catch { throw StatusError.invalidJSON }
    }
}
