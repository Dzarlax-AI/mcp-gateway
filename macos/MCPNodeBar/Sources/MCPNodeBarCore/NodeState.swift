import Foundation

public enum NodeState: Equatable, Sendable {
    case running
    case degraded
    case stopped          // unreachable or incompatible
    case socketDisabled   // no status socket configured
}

public struct ErrorItem: Equatable, Sendable {
    public var at: Date
    public var server: String?
    public var summary: String
}

public enum StateDeriver {
    public static let degradedWindow: TimeInterval = 15 * 60
    static let errorCallStatuses: Set<String> = ["tool_error", "timeout", "process_error", "process_limit", "restart_delay"]
    static let errorEventKinds: Set<String> = ["child_exited", "start_failed"]

    /// All error-like calls and events in the snapshot, newest first.
    public static func errorItems(_ s: StatusSnapshot) -> [ErrorItem] {
        var items: [ErrorItem] = []
        for c in s.recentCalls where errorCallStatuses.contains(c.status) {
            items.append(.init(at: c.at, server: c.server, summary: "\(c.tool): \(c.status)"))
        }
        for e in s.events where errorEventKinds.contains(e.kind) {
            let cat = e.category.map { " (\($0))" } ?? ""
            items.append(.init(at: e.at, server: e.server, summary: "\(e.kind)\(cat)"))
        }
        return items.sorted { $0.at > $1.at }
    }

    public static func derive(socketConfigured: Bool, snapshot: StatusSnapshot?, now: Date) -> NodeState {
        guard socketConfigured else { return .socketDisabled }
        guard let s = snapshot else { return .stopped }
        let cutoff = now.addingTimeInterval(-degradedWindow)
        if errorItems(s).contains(where: { $0.at >= cutoff }) { return .degraded }
        if s.servers.contains(where: { ($0.lastCrash ?? .distantPast) >= cutoff }) { return .degraded }
        return .running
    }

    public static func lastError(for server: String, in s: StatusSnapshot) -> ErrorItem? {
        errorItems(s).first { $0.server == server }
    }
}

public enum PollSchedule {
    public static let menuOpenInterval: TimeInterval = 5
    public static let idleInterval: TimeInterval = 30
    public static func interval(menuOpen: Bool) -> TimeInterval { menuOpen ? menuOpenInterval : idleInterval }
}

/// The node keeps calls, errors and counters in memory only: a restart empties them.
/// These strings tell the user where the visible history begins.
public enum NodeUptime {
    public static func ago(_ started: Date, now: Date) -> String {
        let s = max(0, now.timeIntervalSince(started))
        switch s {
        case ..<60: return "just now"
        case ..<3600: return "\(Int(s / 60)) min ago"
        case ..<86400: return "\(Int(s / 3600)) h ago"
        default: return "\(Int(s / 86400)) d ago"
        }
    }

    /// "Node started 13:59:16 (2 min ago)"; the date is added when it is not today.
    public static func startedLine(_ started: Date?, now: Date, calendar: Calendar = .current) -> String? {
        guard let started else { return nil }
        let today = calendar.isDate(started, inSameDayAs: now)
        let when = started.formatted(date: today ? .omitted : .abbreviated, time: .standard)
        return "Node started \(when) (\(ago(started, now: now)))"
    }

    /// Placeholder for an empty history list, naming the restart that cleared it.
    public static func emptyHistory(_ started: Date?, now: Date, calendar: Calendar = .current) -> String {
        guard let started else { return "None" }
        let today = calendar.isDate(started, inSameDayAs: now)
        return "None since node start at \(started.formatted(date: today ? .omitted : .abbreviated, time: .shortened))"
    }
}
