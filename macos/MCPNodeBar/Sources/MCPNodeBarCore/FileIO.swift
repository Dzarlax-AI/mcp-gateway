import Darwin
import Foundation

/// Value-free file errors: messages name the operation and path, never contents.
public struct FileIOError: Error, LocalizedError, Equatable {
    public enum Kind: Equatable { case exists, failed }
    public let kind: Kind
    public let message: String
    public var errorDescription: String? { message }
}

public enum PathRules {
    /// Mirrors Go's `filepath.IsAbs(p) && filepath.Clean(p) == p`.
    public static func isCleanAbsolute(_ p: String) -> Bool {
        guard p.hasPrefix("/"), !p.unicodeScalars.contains("\0") else { return false }
        if p == "/" { return true }
        let parts = p.split(separator: "/", omittingEmptySubsequences: false).dropFirst()
        for c in parts where c.isEmpty || c == "." || c == ".." { return false }
        return true
    }
}

enum FileIO {
    static func utcStamp(_ date: Date) -> String {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = TimeZone(identifier: "UTC")!
        let c = cal.dateComponents([.year, .month, .day, .hour, .minute, .second], from: date)
        return String(format: "%04d%02d%02dT%02d%02d%02dZ", c.year!, c.month!, c.day!, c.hour!, c.minute!, c.second!)
    }

    /// O_CREAT|O_EXCL with mode 0600; fsyncs. Removes the file on write failure.
    static func createExclusive(path: String, data: Data) throws {
        let fd = open(path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0o600)
        if fd < 0 {
            let e = errno
            throw FileIOError(kind: e == EEXIST ? .exists : .failed,
                              message: e == EEXIST ? "file already exists: \(path)" : "cannot create \(path) (errno \(e))")
        }
        var ok = fchmod(fd, 0o600) == 0
        if ok {
            ok = data.withUnsafeBytes { buf -> Bool in
                var off = 0
                while off < buf.count {
                    let n = write(fd, buf.baseAddress! + off, buf.count - off)
                    if n < 0 { if errno == EINTR { continue }; return false }
                    off += n
                }
                return true
            }
        }
        if ok { ok = fsync(fd) == 0 }
        let werr = errno
        close(fd)
        if !ok {
            unlink(path)
            throw FileIOError(kind: .failed, message: "cannot write \(path) (errno \(werr))")
        }
    }

    /// Temp file (0600, O_EXCL) in the same directory, fsync, rename over `path`.
    static func replaceAtomically(path: String, data: Data) throws {
        let tmp = path + ".tmp-" + UUID().uuidString.prefix(8)
        try createExclusive(path: tmp, data: data)
        try renameInto(tmp: tmp, path: path)
    }

    /// rename(2) then fsync of the containing directory. Removes `tmp` if rename fails.
    static func renameInto(tmp: String, path: String) throws {
        if rename(tmp, path) != 0 {
            let e = errno
            unlink(tmp)
            throw FileIOError(kind: .failed, message: "cannot replace \(path) (errno \(e))")
        }
        fsyncDirectory(of: path)
    }

    static func fsyncDirectory(of path: String) {
        let fd = open((path as NSString).deletingLastPathComponent, O_RDONLY)
        if fd >= 0 { fsync(fd); close(fd) }
    }

    static func permissions(_ path: String) -> Int? {
        var st = stat()
        guard lstat(path, &st) == 0 else { return nil }
        return Int(st.st_mode & 0o7777)
    }
}
