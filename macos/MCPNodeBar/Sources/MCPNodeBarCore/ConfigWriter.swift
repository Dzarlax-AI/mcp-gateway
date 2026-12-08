import Darwin
import Foundation

/// Runs `mcp-node check -config <path>`. Returns nil on success or the (value-free) error text.
public protocol ConfigChecking: Sendable {
    func check(configPath: String) -> String?
    /// Non-nil when the checker cannot run at all (for example a missing binary).
    func preflight() -> String?
}

public extension ConfigChecking {
    func preflight() -> String? { nil }
}

public enum NodeBinary {
    public static func problem(_ path: String) -> String? {
        var st = stat()
        guard stat(path, &st) == 0, (st.st_mode & S_IFMT) == S_IFREG, st.st_mode & 0o111 != 0 else {
            return "mcp-node binary not found or not executable at \(path); set it in Settings"
        }
        return nil
    }
}

public struct ResolvedBinary: Equatable, Sendable {
    public var path: String
    public var warning: String?
}

public enum NodeBinaryResolver {
    /// Prefers `ProgramArguments[0]` of the launchd plist (what actually runs the node);
    /// falls back to the setting when the plist cannot be read.
    public static func resolve(setting: String, plistPath: String) -> ResolvedBinary {
        guard let data = FileManager.default.contents(atPath: plistPath),
              let plist = try? PropertyListSerialization.propertyList(from: data, options: [], format: nil) as? [String: Any],
              let first = (plist["ProgramArguments"] as? [Any])?.first as? String, first.hasPrefix("/") else {
            return ResolvedBinary(path: setting, warning: nil)
        }
        if first == setting { return ResolvedBinary(path: setting, warning: nil) }
        return ResolvedBinary(path: first, warning: "The launchd plist runs \(first) but Settings names \(setting). Using the plist binary for check and probe.")
    }
}

public struct NodeConfigChecker: ConfigChecking {
    public let nodeBinary: String
    public let runner: ProcessRunning
    public let timeout: TimeInterval
    public init(nodeBinary: String, runner: ProcessRunning = SystemProcessRunner(), timeout: TimeInterval = 20) {
        self.nodeBinary = nodeBinary; self.runner = runner; self.timeout = timeout
    }

    public func preflight() -> String? { NodeBinary.problem(nodeBinary) }

    public func check(configPath: String) -> String? {
        let r = runner.run(executable: nodeBinary, arguments: ["check", "-config", configPath], timeout: timeout)
        if let e = r.launchError { return e }
        if r.timedOut { return "mcp-node check timed out" }
        if r.exitCode == 0 { return nil }
        let text = String(decoding: r.stderr.prefix(2000), as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        return text.isEmpty ? "mcp-node check failed (exit \(r.exitCode))" : text
    }
}

public enum ConfigWriteError: Error, LocalizedError, Equatable {
    case io(String)
    /// The checker rejected the candidate; the live config was never touched.
    case checkFailed(message: String)
    /// The live config changed after it was read; nothing was replaced.
    case conflict

    public var errorDescription: String? {
        switch self {
        case .io(let m): return m
        case .checkFailed(let m): return "mcp-node check rejected the new config; the live config was not changed.\n\(m)"
        case .conflict: return "config.json was changed by someone else while saving; nothing was replaced. Reload and try again."
        }
    }
}

public enum ConfigWriter {
    public static let keepBackups = 10

    /// Candidate temp file (0600, same dir) -> `check` on the candidate -> `beforeCommit` ->
    /// atomic rename over the live file -> directory fsync. The live file is untouched until
    /// the check passes. `checkData` (optional) is checked instead of `data`; it must differ
    /// from `data` only in paths that are made equal by `beforeCommit`.
    /// `expectedOriginal` is the content the new document was built from: the write is refused
    /// with `.conflict` if the live file differs from it, before the backup and again right
    /// before the commit (an external edit made while `check` ran is never overwritten).
    /// Returns the backup path (a 0600 copy of the previous file, newest 10 are kept).
    @discardableResult
    public static func write(_ data: Data, checkData: Data? = nil, to path: String, checker: ConfigChecking,
                             expectedOriginal: Data? = nil,
                             now: Date = Date(), beforeCommit: (() throws -> Void)? = nil) throws -> String {
        if let p = checker.preflight() { throw ConfigWriteError.io(p) }
        guard let original = FileManager.default.contents(atPath: path) else {
            throw ConfigWriteError.io("cannot read the current config at \(path)")
        }
        if let expected = expectedOriginal, expected != original { throw ConfigWriteError.conflict }
        let stamp = FileIO.utcStamp(now)
        var backup = path + ".bak-" + stamp
        var n = 0
        while true {
            do { try FileIO.createExclusive(path: backup, data: original); break }
            catch let e as FileIOError where e.kind == .exists && n < 100 { n += 1; backup = path + ".bak-" + stamp + "-\(n)" }
            catch { throw ConfigWriteError.io((error as? FileIOError)?.message ?? "cannot create backup") }
        }
        func tempFile(_ d: Data) throws -> String {
            let t = path + ".tmp-" + UUID().uuidString.prefix(8)
            do { try FileIO.createExclusive(path: t, data: d) }
            catch { throw ConfigWriteError.io((error as? FileIOError)?.message ?? "cannot write a temporary config") }
            return t
        }
        var candidate: String
        do { candidate = try tempFile(checkData ?? data) } catch { unlink(backup); throw error }
        if let failure = checker.check(configPath: candidate) {
            unlink(candidate); unlink(backup)
            throw ConfigWriteError.checkFailed(message: failure)
        }
        do {
            if checkData != nil && checkData != data {
                unlink(candidate)
                candidate = try tempFile(data)
            }
            guard FileManager.default.contents(atPath: path) == original else { throw ConfigWriteError.conflict }
            try beforeCommit?()
            try FileIO.renameInto(tmp: candidate, path: path)
        } catch {
            unlink(candidate); unlink(backup)
            if let e = error as? ConfigWriteError { throw e }
            throw ConfigWriteError.io((error as? LocalizedError)?.errorDescription ?? "cannot replace the config")
        }
        prune(path)
        return backup
    }

    /// Deletes all but the newest `keepBackups` files named exactly `<config>.bak-<UTC stamp>[-n]`.
    static func prune(_ path: String) {
        let dir = (path as NSString).deletingLastPathComponent, base = (path as NSString).lastPathComponent
        guard let names = try? FileManager.default.contentsOfDirectory(atPath: dir),
              let re = try? NSRegularExpression(pattern: "^" + NSRegularExpression.escapedPattern(for: base) + "\\.bak-[0-9]{8}T[0-9]{6}Z(-[0-9]{1,3})?$") else { return }
        let mine = names.filter { re.firstMatch(in: $0, range: NSRange($0.startIndex..., in: $0)) != nil }.sorted(by: >)
        for old in mine.dropFirst(keepBackups) { unlink(dir + "/" + old) }
    }
}
