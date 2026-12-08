import Foundation

public struct EnvPair: Equatable, Identifiable, Sendable {
    public var id = UUID()
    public var key: String
    public var value: String
    public init(key: String = "", value: String = "") { self.key = key; self.value = value }
    public static func == (a: EnvPair, b: EnvPair) -> Bool { a.key == b.key && a.value == b.value }
}

public enum SecretEnvWriter {
    public static func defaultPath(configPath: String, server: String) -> String {
        (((configPath as NSString).deletingLastPathComponent) as NSString).appendingPathComponent(server + ".env")
    }

    public static func render(_ pairs: [EnvPair]) throws -> Data {
        var text = ""
        for p in pairs {
            guard ServerDraft.envKeyValid(p.key) else { throw FileIOError(kind: .failed, message: "env: invalid variable name") }
            guard !p.value.contains("\n"), !p.value.contains("\r"), !p.value.unicodeScalars.contains("\0") else {
                throw FileIOError(kind: .failed, message: "env: value for \(p.key) must be a single line without NUL")
            }
            text += "\(p.key)=\(p.value)\n"
        }
        return Data(text.utf8)
    }

    /// Creates `path` with O_EXCL mode 0600. An existing file is replaced
    /// (temp file + rename, 0600) only when `overwrite` is true. Values are never logged.
    public static func write(to path: String, pairs: [EnvPair], overwrite: Bool) throws {
        guard PathRules.isCleanAbsolute(path) else { throw FileIOError(kind: .failed, message: "env file path must be a clean absolute path") }
        let data = try render(pairs)
        if FileManager.default.fileExists(atPath: path) || FileIO.permissions(path) != nil {
            guard overwrite else { throw FileIOError(kind: .exists, message: "file already exists: \(path)") }
            try FileIO.replaceAtomically(path: path, data: data)
        } else {
            try FileIO.createExclusive(path: path, data: data)
        }
    }
}
