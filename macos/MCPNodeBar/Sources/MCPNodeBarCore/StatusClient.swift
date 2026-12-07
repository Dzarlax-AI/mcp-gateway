import Foundation
#if canImport(Darwin)
import Darwin
#endif

/// Reads GET /status from the node's Unix socket. No third-party dependencies.
public struct StatusClient: Sendable {
    public let socketPath: String
    public let timeout: TimeInterval

    public init(socketPath: String, timeout: TimeInterval = 2) {
        self.socketPath = socketPath
        self.timeout = timeout
    }

    public static let request = Data("GET /status HTTP/1.1\r\nHost: mcp-node\r\nAccept: application/json\r\nConnection: close\r\n\r\n".utf8)

    public func fetch() async throws -> StatusSnapshot {
        let client = self
        return try await Task.detached(priority: .utility) { try client.fetchSync() }.value
    }

    public func fetchSync() throws -> StatusSnapshot {
        guard !socketPath.isEmpty else { throw StatusError.socketNotConfigured }
        let deadline = Date().addingTimeInterval(timeout)
        let fd = try connectSocket()
        defer { close(fd) }
        try writeAll(fd, StatusClient.request, deadline: deadline)
        let raw = try readAll(fd, deadline: deadline)
        let resp = try HTTPResponseParser.parse(raw)
        guard resp.status == 200 else { throw StatusError.httpStatus(resp.status) }
        return try StatusDecoder.decode(resp.body)
    }

    private func connectSocket() throws -> Int32 {
        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let bytes = Array(socketPath.utf8)
        guard bytes.count < MemoryLayout.size(ofValue: addr.sun_path) else { throw StatusError.socketPathTooLong }
        withUnsafeMutableBytes(of: &addr.sun_path) { raw in
            raw.copyBytes(from: bytes)
            raw[bytes.count] = 0
        }
        var st = stat()
        guard lstat(socketPath, &st) == 0 else { throw StatusError.connectFailed(String(cString: strerror(errno))) }
        guard (st.st_mode & S_IFMT) == S_IFSOCK, st.st_uid == getuid() else {
            throw StatusError.connectFailed("socket is not owned by this user")
        }
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw StatusError.io(String(cString: strerror(errno))) }
        var one: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
        var tv = timeval(tv_sec: Int(timeout), tv_usec: Int32((timeout - Double(Int(timeout))) * 1_000_000))
        setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
        let rc = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        if rc != 0 {
            let msg = String(cString: strerror(errno))
            close(fd)
            throw StatusError.connectFailed(msg)
        }
        return fd
    }

    private func writeAll(_ fd: Int32, _ data: Data, deadline: Date) throws {
        var sent = 0
        let bytes = [UInt8](data)
        while sent < bytes.count {
            if Date() > deadline { throw StatusError.timeout }
            let n = bytes.withUnsafeBufferPointer { write(fd, $0.baseAddress! + sent, bytes.count - sent) }
            if n < 0 {
                if errno == EINTR { continue }
                if errno == EAGAIN { throw StatusError.timeout }
                throw StatusError.io(String(cString: strerror(errno)))
            }
            sent += n
        }
    }

    private func readAll(_ fd: Int32, deadline: Date) throws -> Data {
        var out = Data()
        var buf = [UInt8](repeating: 0, count: 8192)
        while true {
            let remaining = deadline.timeIntervalSinceNow
            if remaining <= 0 { throw StatusError.timeout }
            var p = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
            let pr = poll(&p, 1, Int32(max(1, remaining * 1000)))
            if pr < 0 {
                if errno == EINTR { continue }
                throw StatusError.io(String(cString: strerror(errno)))
            }
            if pr == 0 { throw StatusError.timeout }
            let n = read(fd, &buf, buf.count)
            if n < 0 {
                if errno == EINTR { continue }
                throw StatusError.io(String(cString: strerror(errno)))
            }
            if n == 0 { return out }
            out.append(buf, count: n)
            if out.count > HTTPResponseParser.maxSize { throw StatusError.responseTooLarge }
        }
    }
}
