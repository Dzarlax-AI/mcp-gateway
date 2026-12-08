import XCTest
@testable import MCPNodeBarCore

enum Fixture {
    static let now = ISO8601DateFormatter().date(from: "2026-12-07T12:00:00Z")!

    static func json(version: Int = 1, extra: String = "", callAt: String = "2026-12-07T11:59:00Z",
                     callStatus: String = "ok", crash: String = "null") -> Data {
        Data("""
        {"version": \(version), "node_name": "synthetic", "started_at": "2026-12-07T10:00:00.123456789Z",
         "future_top": {"a": 1}\(extra),
         "tailnet": {"up": true, "fqdn": "node.example.ts.net", "extra": 1},
         "servers": [{"name": "alpha", "running": false, "inflight": 0, "last_used": "2026-12-07T11:00:00Z",
                      "last_crash": \(crash == "null" ? "null" : "\"\(crash)\""), "calls_total": 12, "errors_total": 1, "tools": 5}],
         "recent_calls": [{"at": "\(callAt)", "server": "alpha", "tool": "t1", "status": "\(callStatus)", "ms": 120}],
         "events": [{"at": "2026-12-07T11:00:00Z", "kind": "child_started", "server": "alpha", "category": "idle"}]}
        """.utf8)
    }
}

final class DecodeTests: XCTestCase {
    func testDecodesContractV1() throws {
        let s = try StatusDecoder.decode(Fixture.json())
        XCTAssertEqual(s.nodeName, "synthetic")
        XCTAssertEqual(s.tailnet?.fqdn, "node.example.ts.net")
        XCTAssertEqual(s.servers.first?.callsTotal, 12)
        XCTAssertNil(s.servers.first?.lastCrash)
        XCTAssertEqual(s.recentCalls.first?.ms, 120)
        XCTAssertNotNil(s.startedAt)
    }

    func testToleratesUnknownFieldsAndNullSlices() throws {
        let extra = #", "more": [1,2]"#
        XCTAssertNoThrow(try StatusDecoder.decode(Fixture.json(extra: extra)))
        let s = try StatusDecoder.decode(Data(#"{"version":1,"node_name":"n","servers":null,"recent_calls":null,"events":null}"#.utf8))
        XCTAssertTrue(s.servers.isEmpty)
    }

    func testRejectsVersion2() {
        XCTAssertThrowsError(try StatusDecoder.decode(Fixture.json(version: 2))) {
            XCTAssertEqual($0 as? StatusError, .unsupportedVersion(2))
        }
    }

    func testRejectsGarbage() {
        XCTAssertThrowsError(try StatusDecoder.decode(Data("nope".utf8))) {
            XCTAssertEqual($0 as? StatusError, .invalidJSON)
        }
    }
}

final class StateTests: XCTestCase {
    func testRunning() throws {
        let s = try StatusDecoder.decode(Fixture.json())
        XCTAssertEqual(StateDeriver.derive(socketConfigured: true, snapshot: s, now: Fixture.now), .running)
    }

    func testDegradedByRecentErrorCall() throws {
        let s = try StatusDecoder.decode(Fixture.json(callStatus: "tool_error"))
        XCTAssertEqual(StateDeriver.derive(socketConfigured: true, snapshot: s, now: Fixture.now), .degraded)
        XCTAssertEqual(StateDeriver.lastError(for: "alpha", in: s)?.summary, "t1: tool_error")
    }

    func testOldErrorIsNotDegraded() throws {
        let s = try StatusDecoder.decode(Fixture.json(callAt: "2026-12-07T11:30:00Z", callStatus: "timeout"))
        XCTAssertEqual(StateDeriver.derive(socketConfigured: true, snapshot: s, now: Fixture.now), .running)
    }

    func testDegradedByRecentCrash() throws {
        let s = try StatusDecoder.decode(Fixture.json(crash: "2026-12-07T11:50:00Z"))
        XCTAssertEqual(StateDeriver.derive(socketConfigured: true, snapshot: s, now: Fixture.now), .degraded)
    }

    func testDeniedAndBusyAreNotErrors() throws {
        for st in ["denied", "busy", "canceled"] {
            let s = try StatusDecoder.decode(Fixture.json(callStatus: st))
            XCTAssertEqual(StateDeriver.derive(socketConfigured: true, snapshot: s, now: Fixture.now), .running)
        }
    }

    func testStoppedAndDisabled() {
        XCTAssertEqual(StateDeriver.derive(socketConfigured: true, snapshot: nil, now: Fixture.now), .stopped)
        XCTAssertEqual(StateDeriver.derive(socketConfigured: false, snapshot: nil, now: Fixture.now), .socketDisabled)
    }

    func testPollIntervals() {
        XCTAssertEqual(PollSchedule.interval(menuOpen: true), 5)
        XCTAssertEqual(PollSchedule.interval(menuOpen: false), 30)
    }
}

final class ControlTests: XCTestCase {
    func testArguments() throws {
        XCTAssertEqual(try NodeControl.command(for: .restart, uid: 501, label: "local.mcp-node", plistPath: "/p").arguments,
                       ["kickstart", "-k", "gui/501/local.mcp-node"])
        XCTAssertEqual(try NodeControl.command(for: .stop, uid: 501, label: "local.mcp-node", plistPath: "/p").arguments,
                       ["bootout", "gui/501/local.mcp-node"])
        XCTAssertEqual(try NodeControl.command(for: .start, uid: 501, label: "local.mcp-node", plistPath: "/Users/x/a.plist").arguments,
                       ["bootstrap", "gui/501", "/Users/x/a.plist"])
        XCTAssertEqual(LaunchctlCommand.executable, "/bin/launchctl")
    }

    func testRejectsBadInput() {
        XCTAssertThrowsError(try NodeControl.command(for: .stop, uid: 1, label: "a b; rm", plistPath: "/p"))
        XCTAssertThrowsError(try NodeControl.command(for: .stop, uid: 1, label: "x/../y", plistPath: "/p"))
        XCTAssertThrowsError(try NodeControl.command(for: .start, uid: 1, label: "ok", plistPath: "rel.plist"))
    }

    func testTilde() {
        XCTAssertEqual(expandTilde("~/a/b", home: "/h"), "/h/a/b")
        XCTAssertEqual(expandTilde("/abs", home: "/h"), "/abs")
    }
}

final class HTTPTests: XCTestCase {
    func testContentLength() throws {
        let raw = Data("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\n\r\n{}".utf8)
        let r = try HTTPResponseParser.parse(raw)
        XCTAssertEqual(r.status, 200)
        XCTAssertEqual(String(decoding: r.body, as: UTF8.self), "{}")
    }

    func testChunked() throws {
        let raw = Data("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\n".utf8)
        XCTAssertEqual(String(decoding: try HTTPResponseParser.parse(raw).body, as: UTF8.self), "abcde")
    }

    func testNoLengthReadsToEOF() throws {
        let raw = Data("HTTP/1.1 404 Not Found\r\n\r\nnope".utf8)
        let r = try HTTPResponseParser.parse(raw)
        XCTAssertEqual(r.status, 404)
        XCTAssertEqual(String(decoding: r.body, as: UTF8.self), "nope")
    }

    func testMalformed() {
        XCTAssertThrowsError(try HTTPResponseParser.parse(Data("garbage".utf8)))
        XCTAssertThrowsError(try HTTPResponseParser.parse(Data("HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nshort".utf8)))
        XCTAssertThrowsError(try HTTPResponseParser.parse(Data("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nab".utf8)))
    }
}

final class LogTests: XCTestCase {
    func testFilterAndTail() throws {
        let dir = NSTemporaryDirectory() + "mcpnb-logs-\(getpid())"
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: dir) }
        let lines = (1...800).map { "line \($0)" }.joined(separator: "\n") + "\n"
        try lines.write(toFile: dir + "/launchd.err.log", atomically: true, encoding: .utf8)
        try "x".write(toFile: dir + "/alpha.stderr.log", atomically: true, encoding: .utf8)
        try "x".write(toFile: dir + "/other.log", atomically: true, encoding: .utf8)
        XCTAssertEqual(LogTail.availableFiles(in: dir).map(\.name), ["alpha.stderr.log", "launchd.err.log"])
        let t = LogTail.tail(path: dir + "/launchd.err.log", maxLines: 500)
        let out = t.components(separatedBy: "\n")
        XCTAssertEqual(out.count, 500)
        XCTAssertEqual(out.last, "line 800")
        XCTAssertEqual(out.first, "line 301")
    }
}

final class SocketTests: XCTestCase {
    func testFetchOverUnixSocket() throws {
        let path = "/tmp/mcpnb-\(getpid()).sock"
        unlink(path)
        defer { unlink(path) }
        let lfd = socket(AF_UNIX, SOCK_STREAM, 0)
        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let bytes = Array(path.utf8)
        withUnsafeMutableBytes(of: &addr.sun_path) { $0.copyBytes(from: bytes); $0[bytes.count] = 0 }
        let rc = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { Darwin.bind(lfd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        XCTAssertEqual(rc, 0)
        listen(lfd, 1)
        let body = Fixture.json()
        let server = Thread {
            let c = accept(lfd, nil, nil)
            var buf = [UInt8](repeating: 0, count: 1024)
            _ = read(c, &buf, buf.count)
            let head = Data("HTTP/1.1 200 OK\r\nContent-Length: \(body.count)\r\nConnection: close\r\n\r\n".utf8)
            let all = [UInt8](head + body)
            _ = all.withUnsafeBufferPointer { write(c, $0.baseAddress, all.count) }
            close(c)
        }
        server.start()
        defer { close(lfd) }
        let s = try StatusClient(socketPath: path).fetchSync()
        XCTAssertEqual(s.nodeName, "synthetic")
    }

    func testMissingSocket() {
        XCTAssertThrowsError(try StatusClient(socketPath: "/tmp/mcpnb-does-not-exist.sock").fetchSync())
        XCTAssertThrowsError(try StatusClient(socketPath: "").fetchSync()) {
            XCTAssertEqual($0 as? StatusError, .socketNotConfigured)
        }
    }
}

final class NodeUptimeTests: XCTestCase {
    let now = Date(timeIntervalSince1970: 1_800_000_000)
    var utc: Calendar { var c = Calendar(identifier: .gregorian); c.timeZone = TimeZone(identifier: "UTC")!; return c }

    func testAgo() {
        XCTAssertEqual(NodeUptime.ago(now.addingTimeInterval(-20), now: now), "just now")
        XCTAssertEqual(NodeUptime.ago(now.addingTimeInterval(-150), now: now), "2 min ago")
        XCTAssertEqual(NodeUptime.ago(now.addingTimeInterval(-7300), now: now), "2 h ago")
        XCTAssertEqual(NodeUptime.ago(now.addingTimeInterval(-3 * 86400), now: now), "3 d ago")
        XCTAssertEqual(NodeUptime.ago(now.addingTimeInterval(30), now: now), "just now")
    }

    func testLinesNameTheRestart() throws {
        XCTAssertNil(NodeUptime.startedLine(nil, now: now))
        XCTAssertEqual(NodeUptime.emptyHistory(nil, now: now), "None")
        let line = try XCTUnwrap(NodeUptime.startedLine(now.addingTimeInterval(-120), now: now, calendar: utc))
        XCTAssertTrue(line.hasPrefix("Node started ") && line.hasSuffix("(2 min ago)"), line)
        XCTAssertTrue(NodeUptime.emptyHistory(now.addingTimeInterval(-120), now: now, calendar: utc).hasPrefix("None since node start at "))
    }
}
