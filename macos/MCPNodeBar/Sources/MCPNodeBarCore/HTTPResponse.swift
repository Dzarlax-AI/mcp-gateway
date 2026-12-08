import Foundation

public struct HTTPResponse: Equatable, Sendable {
    public var status: Int
    public var headers: [String: String]   // lowercased names
    public var body: Data
}

/// Minimal HTTP/1.1 response parser for a connection read until EOF.
public enum HTTPResponseParser {
    public static let maxSize = 1 << 20

    public static func parse(_ data: Data) throws -> HTTPResponse {
        guard data.count <= maxSize else { throw StatusError.responseTooLarge }
        let sep = Data("\r\n\r\n".utf8)
        guard let r = data.range(of: sep) else { throw StatusError.malformedResponse }
        guard let head = String(data: data[data.startIndex..<r.lowerBound], encoding: .utf8) else {
            throw StatusError.malformedResponse
        }
        var lines = head.components(separatedBy: "\r\n")
        let statusLine = lines.removeFirst()
        let parts = statusLine.split(separator: " ", maxSplits: 2, omittingEmptySubsequences: true)
        guard parts.count >= 2, parts[0].hasPrefix("HTTP/1."), let code = Int(parts[1]) else {
            throw StatusError.malformedResponse
        }
        var headers: [String: String] = [:]
        for line in lines {
            guard let i = line.firstIndex(of: ":") else { throw StatusError.malformedResponse }
            let name = line[..<i].trimmingCharacters(in: .whitespaces).lowercased()
            headers[name] = line[line.index(after: i)...].trimmingCharacters(in: .whitespaces)
        }
        let rest = Data(data[r.upperBound...])
        let body: Data
        if let te = headers["transfer-encoding"]?.lowercased(), te.contains("chunked") {
            body = try decodeChunked(rest)
        } else if let cl = headers["content-length"] {
            guard let n = Int(cl), n >= 0, n <= maxSize else { throw StatusError.malformedResponse }
            guard rest.count >= n else { throw StatusError.malformedResponse }
            body = rest.prefix(n)
        } else {
            body = rest
        }
        return HTTPResponse(status: code, headers: headers, body: body)
    }

    static func decodeChunked(_ data: Data) throws -> Data {
        var out = Data()
        var idx = data.startIndex
        let crlf = Data("\r\n".utf8)
        while true {
            guard let lineEnd = data.range(of: crlf, in: idx..<data.endIndex) else { throw StatusError.malformedResponse }
            guard let sizeStr = String(data: data[idx..<lineEnd.lowerBound], encoding: .utf8) else { throw StatusError.malformedResponse }
            let hex = sizeStr.split(separator: ";", maxSplits: 1).first.map(String.init) ?? ""
            guard let size = Int(hex.trimmingCharacters(in: .whitespaces), radix: 16), size >= 0, size <= maxSize else {
                throw StatusError.malformedResponse
            }
            idx = lineEnd.upperBound
            if size == 0 { return out }
            guard data.distance(from: idx, to: data.endIndex) - 2 >= size else { throw StatusError.malformedResponse }
            let end = data.index(idx, offsetBy: size)
            out.append(data[idx..<end])
            guard data[end..<data.index(end, offsetBy: 2)] == crlf else { throw StatusError.malformedResponse }
            idx = data.index(end, offsetBy: 2)
            guard out.count <= maxSize else { throw StatusError.responseTooLarge }
        }
    }
}
