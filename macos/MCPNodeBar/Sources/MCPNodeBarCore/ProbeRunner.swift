import Darwin
import Foundation

public struct DiscoveredTool: Equatable, Identifiable, Sendable {
    public var name: String
    public var description: String
    public var id: String { name }
    public init(name: String, description: String) { self.name = name; self.description = description }
}

public struct ProbeError: Error, LocalizedError, Equatable {
    public let message: String
    public var errorDescription: String? { message }
}

public struct ProbeRunner: Sendable {
    public static let maxDescription = 500
    public let nodeBinary: String
    public let runner: ProcessRunning
    public let timeout: TimeInterval
    public let tempRoot: String
    public static let tempPrefix = "mcpnodebar-probe-"

    public init(nodeBinary: String, runner: ProcessRunning = SystemProcessRunner(), timeout: TimeInterval = 20,
                tempRoot: String = NSTemporaryDirectory()) {
        self.nodeBinary = nodeBinary; self.runner = runner; self.timeout = timeout; self.tempRoot = tempRoot
    }

    /// Removes probe temp dirs left by a crashed run (owned by this user, not symlinks, older than `minAge`).
    @discardableResult
    public static func cleanStaleTempDirs(in root: String = NSTemporaryDirectory(), minAge: TimeInterval = 60) -> Int {
        var removed = 0
        for name in (try? FileManager.default.contentsOfDirectory(atPath: root)) ?? [] where name.hasPrefix(tempPrefix) {
            let p = (root as NSString).appendingPathComponent(name)
            var st = stat()
            guard lstat(p, &st) == 0, (st.st_mode & S_IFMT) == S_IFDIR, st.st_uid == getuid(),
                  Date().timeIntervalSince1970 - Double(st.st_mtimespec.tv_sec) >= minAge else { continue }
            if (try? FileManager.default.removeItem(atPath: p)) != nil { removed += 1 }
        }
        return removed
    }

    /// Writes the draft as one server object into a fresh 0700 temp dir, runs
    /// `mcp-node probe -server-file`, and always removes the dir.
    public func probe(_ draft: ServerDraft) throws -> [DiscoveredTool] {
        if let p = NodeBinary.problem(nodeBinary) { throw ProbeError(message: p) }
        let issues = draft.validate(requireTools: false).filter { $0.field != "name" }
        if let i = issues.first { throw ProbeError(message: i.message) }
        let dir = (tempRoot as NSString).appendingPathComponent(Self.tempPrefix + UUID().uuidString)
        guard mkdir(dir, 0o700) == 0 else { throw ProbeError(message: "cannot create a temporary directory") }
        defer { try? FileManager.default.removeItem(atPath: dir) }

        var obj: [String: Any] = ["command": draft.command]
        if !draft.args.isEmpty { obj["args"] = draft.args }
        if !draft.plainEnv.isEmpty { obj["env"] = Dictionary(draft.plainEnv.map { ($0.key, $0.value) }, uniquingKeysWith: { $1 }) }
        do {
            if draft.hasNewSecrets {
                let envPath = dir + "/secrets.env"
                try FileIO.createExclusive(path: envPath, data: SecretEnvWriter.render(draft.secretEnv))
                obj["env_file"] = envPath
            } else if let f = draft.envFile, !f.isEmpty {
                obj["env_file"] = f
            }
            let data = try JSONSerialization.data(withJSONObject: obj, options: [.sortedKeys, .withoutEscapingSlashes])
            try FileIO.createExclusive(path: dir + "/server.json", data: data)
        } catch {
            throw ProbeError(message: (error as? FileIOError)?.message ?? "cannot prepare the probe files")
        }

        let r = runner.run(executable: nodeBinary, arguments: ["probe", "-server-file", dir + "/server.json"], timeout: timeout)
        if let e = r.launchError { throw ProbeError(message: e) }
        if r.outputTooLarge { throw ProbeError(message: "Probe output too large") }
        if r.timedOut { throw ProbeError(message: "Probe timed out after \(Int(timeout)) s") }
        guard r.exitCode == 0 else {
            let t = String(decoding: r.stderr.prefix(500), as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
            throw ProbeError(message: t.isEmpty ? "Probe failed (exit \(r.exitCode))" : t)
        }
        struct Out: Decodable { struct T: Decodable { var name: String; var description: String? }; var tools: [T]? }
        guard let out = try? JSONDecoder().decode(Out.self, from: r.stdout) else {
            throw ProbeError(message: "Probe returned unreadable output")
        }
        return (out.tools ?? []).map {
            DiscoveredTool(name: $0.name, description: String(($0.description ?? "").prefix(Self.maxDescription)))
        }
    }
}
