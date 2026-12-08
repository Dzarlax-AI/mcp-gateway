import Darwin
import Foundation

public struct ValidationIssue: Equatable, Sendable {
    public var field: String
    public var message: String
    public init(_ field: String, _ message: String) { self.field = field; self.message = message }
}

public struct ServerDraft: Equatable, Sendable {
    public var name = ""
    public var description = ""
    public var command = ""
    public var args: [String] = []
    public var plainEnv: [EnvPair] = []
    /// New secret values. When non-empty they replace the env_file contents.
    public var secretEnv: [EnvPair] = []
    /// Existing env_file (kept unless secrets are replaced).
    public var envFile: String?
    public var tools: [String] = []
    public var callTimeout = ""
    /// nil or 0 = default (key omitted); anything else is written verbatim.
    public var maxConcurrency: Int?

    public init() {}

    public var hasNewSecrets: Bool { !secretEnv.isEmpty }

    // MARK: Limits and rules (mirror internal/node/config.go)
    public static let maxTools = 256
    public static let maxDescriptionBytes = 1024
    static let nameRE = try! NSRegularExpression(pattern: "^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")
    static let toolRE = try! NSRegularExpression(pattern: "^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$")
    static let envKeyRE = try! NSRegularExpression(pattern: "^[A-Za-z_][A-Za-z0-9_]*$")
    static let launcherNames: Set<String> = ["npx", "pnpx", "bunx", "uvx"]
    static let shellNames: Set<String> = ["sh", "bash", "zsh", "dash", "ksh", "fish"]
    /// Global flags of npm/pnpm/yarn/bun/uv that take a separate value (skipped to find the subcommand).
    static let valuedFlags: Set<String> = [
        "--prefix", "--userconfig", "--globalconfig", "--cache", "--registry", "--workspace", "-w", "--loglevel",
        "--scope", "--tag", "--otp", "--dir", "-C", "--filter", "-F", "--config", "--cwd", "--directory",
        "--project", "--config-file", "--cache-dir", "--python", "-p", "--color", "--workspace-dir", "--package", "-c",
    ]

    static func matches(_ re: NSRegularExpression, _ s: String) -> Bool {
        re.firstMatch(in: s, range: NSRange(s.startIndex..., in: s)) != nil
            && !s.contains("\n")   // `$` would otherwise accept a trailing newline
    }

    public static func nameValid(_ s: String) -> Bool { matches(nameRE, s) }
    public static func toolNameValid(_ s: String) -> Bool { matches(toolRE, s) }
    public static func envKeyValid(_ s: String) -> Bool { matches(envKeyRE, s) }

    /// Accepts exactly what Go's `time.ParseDuration` accepts (decimals, ns/us/µs/μs/ms/s/m/h,
    /// combined, optional sign) and requires a positive result after truncation to whole ns.
    public static func durationValid(_ str: String) -> Bool {
        let units: [String: Double] = ["ns": 1, "us": 1e3, "µs": 1e3, "μs": 1e3, "ms": 1e6, "s": 1e9, "m": 60e9, "h": 3600e9]
        var chars = Array(str.unicodeScalars)[...]
        var negative = false
        if let f = chars.first, f == "-" || f == "+" { negative = f == "-"; chars = chars.dropFirst() }
        if chars.count == 1, chars.first == "0" { return false }
        if chars.isEmpty { return false }
        var total: Double = 0
        func isDigit(_ u: Unicode.Scalar) -> Bool { u.value >= 48 && u.value <= 57 }
        while !chars.isEmpty {
            var pre = "", post = ""
            while let c = chars.first, isDigit(c) { pre.unicodeScalars.append(c); chars = chars.dropFirst() }
            if chars.first == "." {
                chars = chars.dropFirst()
                while let c = chars.first, isDigit(c) { post.unicodeScalars.append(c); chars = chars.dropFirst() }
            }
            if pre.isEmpty && post.isEmpty { return false }
            var unit = ""
            while let c = chars.first, c != ".", !isDigit(c) { unit.unicodeScalars.append(c); chars = chars.dropFirst() }
            guard let mult = units[unit], let v = Double((pre.isEmpty ? "0" : pre) + "." + (post.isEmpty ? "0" : post)) else { return false }
            let part = (v * mult).rounded(.towardZero)
            if !part.isFinite || part > 9.2e18 { return false }
            total += part
            if total > 9.2e18 { return false }
        }
        return !negative && total >= 1
    }

    /// Advisory policy reminder (not a security boundary): the node docs require pinned local
    /// executables, so launchers that fetch or run code at run time are refused.
    public static func launcherProblem(command: String, args: [String]) -> String? {
        problem(command: command, args: args, depth: 0)
    }

    private static func names(of path: String) -> Set<String> {
        let resolved = URL(fileURLWithPath: path).resolvingSymlinksInPath().path
        return [(path as NSString).lastPathComponent.lowercased(), (resolved as NSString).lastPathComponent.lowercased()]
    }

    private static func reminder(_ what: String) -> String {
        "Policy reminder: \(what) fetches or runs code at run time. mcp-node expects a pinned local executable; install the server and use its absolute path."
    }

    /// Index of the first non-flag argument, skipping flags that take a value.
    private static func subcommandIndex(_ args: [String]) -> Int? {
        var i = 0
        while i < args.count {
            let a = args[i]
            if a.hasPrefix("-") {
                i += valuedFlags.contains(a) ? 2 : 1
            } else { return i }
        }
        return nil
    }

    private static func problem(command: String, args: [String], depth: Int) -> String? {
        let n = names(of: command)
        if let l = n.first(where: { launcherNames.contains($0) }) { return reminder(l) }
        if n.contains("env"), depth < 4 {
            var i = 0
            while i < args.count {
                let a = args[i]
                if a == "-u" || a == "-C" || a == "-S" || a == "-P" { i += 2 } else if a.hasPrefix("-") || a.contains("=") { i += 1 } else { break }
            }
            if i < args.count { return problem(command: args[i], args: Array(args[(i + 1)...]), depth: depth + 1) }
            return nil
        }
        if !n.isDisjoint(with: shellNames), args.contains(where: { $0 == "-c" || ($0.hasPrefix("-") && !$0.hasPrefix("--") && $0.dropFirst().contains("c")) }) {
            return reminder("a shell command string (-c)")
        }
        let sub = subcommandIndex(args)
        let subName = sub.map { args[$0] }
        let rest = sub.map { Array(args[($0 + 1)...]) } ?? []
        let table: [(String, Set<String>)] = [("npm", ["exec", "x"]), ("pnpm", ["dlx"]), ("yarn", ["dlx"]), ("bun", ["x"])]
        for (tool, subs) in table where n.contains(tool) {
            if let s = subName, subs.contains(s) { return reminder("\(tool) \(s)") }
        }
        if n.contains("uv") {
            if subName == "tool", let j = subcommandIndex(rest), rest[j] == "run" { return reminder("uv tool run") }
            if subName == "run", rest.contains(where: { $0 == "--with" || $0.hasPrefix("--with=") || $0 == "--with-requirements" || $0.hasPrefix("--with-requirements=") }) {
                return reminder("uv run --with")
            }
        }
        return nil
    }

    /// `requireTools` is false for probe candidates.
    public func validate(requireTools: Bool = true) -> [ValidationIssue] {
        var out: [ValidationIssue] = []
        if !Self.nameValid(name) { out.append(.init("name", "Name must match ^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")) }
        if description.utf8.count > Self.maxDescriptionBytes {
            out.append(.init("description", "Description must be at most \(Self.maxDescriptionBytes) bytes"))
        }
        out.append(contentsOf: commandIssues())
        if args.contains(where: { $0.unicodeScalars.contains("\0") }) { out.append(.init("args", "Arguments must not contain NUL")) }
        var seen = Set<String>()
        for p in plainEnv + secretEnv {
            if !Self.envKeyValid(p.key) {
                out.append(.init("env", "Invalid environment variable name"))
            } else if !seen.insert(p.key).inserted {
                out.append(.init("env", "Duplicate environment variable \(p.key)"))
            }
        }
        for p in plainEnv where p.value.unicodeScalars.contains("\0") {
            out.append(.init("env", "Value of \(p.key) must not contain NUL"))
        }
        for p in secretEnv where p.value.unicodeScalars.contains("\0") || p.value.contains("\n") || p.value.contains("\r") {
            out.append(.init("secrets", "Secret \(p.key) must be a single line without NUL"))
        }
        if let f = envFile, !f.isEmpty {
            if !PathRules.isCleanAbsolute(f) {
                out.append(.init("env_file", "env_file must be a clean absolute path"))
            } else if !hasNewSecrets, !Self.privateFileOK(f) {
                out.append(.init("env_file", "env_file must exist as a regular file you own with mode 0600 or stricter"))
            }
        }
        if requireTools {
            if tools.isEmpty { out.append(.init("tools", "Select at least one tool")) }
        }
        if tools.count > Self.maxTools { out.append(.init("tools", "At most \(Self.maxTools) tools")) }
        var seenTools = Set<String>()
        for t in tools {
            if !Self.toolNameValid(t) {
                out.append(.init("tools", "Invalid tool name: \(t.prefix(60))"))
            } else if !seenTools.insert(t).inserted {
                out.append(.init("tools", "Duplicate tool: \(t)"))
            }
        }
        if !callTimeout.isEmpty && !Self.durationValid(callTimeout) {
            out.append(.init("call_timeout", "Call timeout must be a positive duration such as 30s, 2m or 1h"))
        }
        if let m = maxConcurrency, m != 0, !(1...64).contains(m) {
            out.append(.init("max_concurrency", "Concurrency must be between 1 and 64 (empty or 0 = default)"))
        }
        return out
    }

    static func privateFileOK(_ path: String) -> Bool {
        var st = stat()
        return lstat(path, &st) == 0 && (st.st_mode & S_IFMT) == S_IFREG && st.st_mode & 0o177 == 0 && st.st_uid == getuid()
    }

    private func commandIssues() -> [ValidationIssue] {
        guard PathRules.isCleanAbsolute(command) else { return [.init("command", "Command must be a clean absolute path")] }
        if let p = Self.launcherProblem(command: command, args: args) { return [.init("command", p)] }
        var st = stat()
        guard stat(command, &st) == 0, (st.st_mode & S_IFMT) == S_IFREG, st.st_mode & 0o111 != 0 else {
            return [.init("command", "Command must be an existing executable file")]
        }
        if st.st_mode & 0o022 != 0 { return [.init("command", "Command must not be group or world writable")] }
        if st.st_uid != getuid() && st.st_uid != 0 { return [.init("command", "Command must be owned by the current user or root")] }
        return []
    }

    /// JSON object for `servers.<name>`; omits empty optional fields.
    public func serverObject() -> [String: Any] {
        var o: [String: Any] = ["command": command, "tools": tools]
        if let m = maxConcurrency, m != 0 { o["max_concurrency"] = m }
        if !description.isEmpty { o["description"] = description }
        if !args.isEmpty { o["args"] = args }
        if !plainEnv.isEmpty { o["env"] = Dictionary(plainEnv.map { ($0.key, $0.value) }, uniquingKeysWith: { $1 }) }
        if let f = envFile, !f.isEmpty { o["env_file"] = f }
        if !callTimeout.isEmpty { o["call_timeout"] = callTimeout }
        return o
    }
}
