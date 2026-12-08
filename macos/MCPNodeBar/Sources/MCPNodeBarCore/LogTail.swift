import Foundation

public struct LogFile: Identifiable, Equatable, Hashable, Sendable {
    public var name: String
    public var path: String
    public var id: String { path }
}

public enum LogTail {
    public static func isAllowedName(_ n: String) -> Bool {
        n == "launchd.err.log" || (n.hasSuffix(".stderr.log") && n.count > ".stderr.log".count)
    }

    /// Lists launchd.err.log and *.stderr.log regular files (symlinks skipped), sorted by name.
    public static func availableFiles(in dir: String) -> [LogFile] {
        let fm = FileManager.default
        guard let names = try? fm.contentsOfDirectory(atPath: dir) else { return [] }
        return names.filter(isAllowedName).sorted().compactMap { n in
            let path = (dir as NSString).appendingPathComponent(n)
            guard let attrs = try? fm.attributesOfItem(atPath: path),
                  attrs[.type] as? FileAttributeType == .typeRegular else { return nil }
            return LogFile(name: n, path: path)
        }
    }

    /// Last `maxLines` lines, reading at most `maxBytes` from the end.
    public static func tail(path: String, maxLines: Int = 500, maxBytes: Int = 512 * 1024) -> String {
        guard let h = FileHandle(forReadingAtPath: path) else { return "(cannot open file)" }
        defer { try? h.close() }
        do {
            let size = try h.seekToEnd()
            let start = size > UInt64(maxBytes) ? size - UInt64(maxBytes) : 0
            try h.seek(toOffset: start)
            let data = try h.read(upToCount: Int(size - start)) ?? Data()
            var lines = String(decoding: data, as: UTF8.self).components(separatedBy: "\n")
            if start > 0, !lines.isEmpty { lines.removeFirst() }  // partial first line
            if lines.last == "" { lines.removeLast() }
            return lines.suffix(maxLines).joined(separator: "\n")
        } catch {
            return "(cannot read file)"
        }
    }
}
