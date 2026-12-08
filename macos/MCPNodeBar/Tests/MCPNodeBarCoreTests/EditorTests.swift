import XCTest
@testable import MCPNodeBarCore

class TempCase: XCTestCase {
    var dir = ""
    var exe = ""
    override func setUpWithError() throws {
        dir = NSTemporaryDirectory() + "mcpnb-test-" + UUID().uuidString
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        exe = dir + "/server-bin"
        try Data("#!/bin/sh\n".utf8).write(to: URL(fileURLWithPath: exe))
        chmod(exe, 0o755)
    }
    override func tearDownWithError() throws { try? FileManager.default.removeItem(atPath: dir) }

    func perms(_ p: String) -> Int { FileIO.permissions(p) ?? -1 }

    var configJSON: String {
        """
        {"allowed_peer_node_ids":["nA","nB"],"allowed_peer_tags":["tag:g"],"gateway_spki_sha256":["\(String(repeating: "a", count: 64))"],
         "idle_timeout":"10m0s","log_dir":"/x/logs","max_processes":8,"node_name":"n1","status_socket":"/x/status.sock",
         "tailnet_hostname":"n1","tls_key_file":"/x/tls.key","token_file":"/x/token","tsnet_auth_key_file":"/x/auth","tsnet_state_dir":"/x/ts",
         "servers":{"alpha":{"command":"\(exe)","tools":["t1","t2"],"description":"A","call_timeout":"45s","max_concurrency":2,
                             "env":{"A":"1"},"env_file":"\(dir)/alpha.env","args":["--x"]}}}
        """
    }

    @discardableResult func writeConfig(_ s: String? = nil) throws -> String {
        let p = dir + "/config.json"
        try Data((s ?? configJSON).utf8).write(to: URL(fileURLWithPath: p))
        chmod(p, 0o600)
        return p
    }

    func draft(_ name: String = "beta") -> ServerDraft {
        var d = ServerDraft()
        d.name = name; d.command = exe; d.tools = ["x"]
        return d
    }
}

struct FakeChecker: ConfigChecking {
    var message: String?
    func check(configPath: String) -> String? { message }
}

final class FakeRunner: ProcessRunning, @unchecked Sendable {
    var result = ProcessOutput()
    var onRun: ((String, [String]) -> Void)?
    var lastArgs: [String] = []
    func run(executable: String, arguments: [String], timeout: TimeInterval) -> ProcessOutput {
        lastArgs = arguments
        onRun?(executable, arguments)
        return result
    }
}

final class DocumentTests: TempCase {
    func testRoundTripPreservesUnrelatedFields() throws {
        let doc = try NodeConfigDocument(data: Data(configJSON.utf8))
        XCTAssertFalse(doc.isReadOnly)
        let back = try JSONSerialization.jsonObject(with: doc.serialized()) as! [String: Any]
        let orig = try JSONSerialization.jsonObject(with: Data(configJSON.utf8)) as! [String: Any]
        XCTAssertTrue(NSDictionary(dictionary: back).isEqual(to: orig))
        XCTAssertEqual(back["status_socket"] as? String, "/x/status.sock")
        XCTAssertEqual(back["idle_timeout"] as? String, "10m0s")
        XCTAssertEqual(back["allowed_peer_node_ids"] as? [String], ["nA", "nB"])
        XCTAssertEqual(try doc.serialized().last, 0x0A)
    }

    func testUnknownKeysMakeReadOnly() throws {
        let top = try NodeConfigDocument(data: Data(#"{"node_name":"n","future":1,"servers":{}}"#.utf8))
        XCTAssertTrue(top.isReadOnly)
        XCTAssertTrue(top.readOnlyReason!.contains("future"))
        let srv = try NodeConfigDocument(data: Data(#"{"servers":{"a":{"command":"/x","mystery":true}}}"#.utf8))
        XCTAssertTrue(srv.isReadOnly)
        var d = srv
        XCTAssertThrowsError(try d.addServer(draft()))
    }

    func testAddEditRemove() throws {
        var doc = try NodeConfigDocument(data: Data(configJSON.utf8))
        try doc.addServer(draft("beta"))
        XCTAssertEqual(doc.servers.map(\.name), ["alpha", "beta"])
        XCTAssertThrowsError(try doc.addServer(draft("beta")))
        var e = doc.draft(for: "alpha")!
        XCTAssertEqual(e.callTimeout, "45s"); XCTAssertEqual(e.maxConcurrency, 2); XCTAssertEqual(e.args, ["--x"])
        e.tools = ["t1"]
        try doc.replaceServer(e)
        XCTAssertEqual(doc.servers.first?.toolCount, 1)
        XCTAssertEqual(doc.draft(for: "alpha")?.envFile, dir + "/alpha.env")
        try doc.removeServer(named: "alpha")
        XCTAssertEqual(doc.servers.map(\.name), ["beta"])
        XCTAssertThrowsError(try doc.removeServer(named: "alpha"))
        XCTAssertEqual(doc.root["node_name"] as? String, "n1")
    }
}

final class ValidationTests: TempCase {
    func testValid() { XCTAssertEqual(draft().validate(), []) }

    func testCases() {
        var d = draft(); d.name = "-bad"; XCTAssertFalse(d.validate().filter { $0.field == "name" }.isEmpty)
        d = draft(); d.name = "a b"; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.command = "bin/server"; XCTAssertFalse(d.validate().filter { $0.field == "command" }.isEmpty)
        d = draft(); d.command = dir + "/../server-bin"; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.command = dir + "/missing"; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.tools = []; XCTAssertFalse(d.validate().isEmpty)
        XCTAssertTrue(d.validate(requireTools: false).isEmpty)
        d = draft(); d.tools = ["ok", "bad name"]; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.tools = ["_x"]; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.tools = ["a", "a"]; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.callTimeout = "abc"; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.callTimeout = "0s"; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.callTimeout = "1m30s"; XCTAssertTrue(d.validate().isEmpty)
        d = draft(); d.maxConcurrency = 0; XCTAssertTrue(d.validate().isEmpty); XCTAssertNil(d.serverObject()["max_concurrency"])
        d = draft(); d.maxConcurrency = -1; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.maxConcurrency = 65; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.maxConcurrency = 64; XCTAssertTrue(d.validate().isEmpty)
        d = draft(); d.plainEnv = [EnvPair(key: "1X", value: "v")]; XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.plainEnv = [EnvPair(key: "K", value: "v")]; d.secretEnv = [EnvPair(key: "K", value: "s")]
        XCTAssertFalse(d.validate().isEmpty)
        d = draft(); d.args = ["a\0b"]; XCTAssertFalse(d.validate().isEmpty)
    }

    func testLaunchersRefused() throws {
        for base in ["npx", "pnpx", "bunx", "uvx"] {
            let p = dir + "/" + base
            try Data("#!/bin/sh\n".utf8).write(to: URL(fileURLWithPath: p)); chmod(p, 0o755)
            var d = draft(); d.command = p
            XCTAssertTrue(d.validate().contains { $0.message.contains("Policy reminder") }, base)
        }
        for (base, args) in [("npm", ["exec", "x"]), ("npm", ["--yes", "exec", "x"]), ("pnpm", ["dlx", "x"]), ("yarn", ["dlx", "x"])] {
            let p = dir + "/" + base
            try Data("#!/bin/sh\n".utf8).write(to: URL(fileURLWithPath: p)); chmod(p, 0o755)
            var d = draft(); d.command = p; d.args = args
            XCTAssertTrue(d.validate().contains { $0.message.contains("Policy reminder") }, base)
        }
        var ok = draft(); ok.command = dir + "/npm"; ok.args = ["run", "start"]
        XCTAssertTrue(ok.validate().isEmpty)
    }

}

final class SecretEnvTests: TempCase {
    func testCreateAndRefuseOverwrite() throws {
        let p = dir + "/s.env"
        try SecretEnvWriter.write(to: p, pairs: [EnvPair(key: "TOKEN", value: "synthetic=1")], overwrite: false)
        XCTAssertEqual(perms(p), 0o600)
        XCTAssertEqual(try String(contentsOfFile: p), "TOKEN=synthetic=1\n")
        XCTAssertThrowsError(try SecretEnvWriter.write(to: p, pairs: [EnvPair(key: "TOKEN", value: "n")], overwrite: false))
        XCTAssertEqual(try String(contentsOfFile: p), "TOKEN=synthetic=1\n")
        try SecretEnvWriter.write(to: p, pairs: [EnvPair(key: "TOKEN", value: "new")], overwrite: true)
        XCTAssertEqual(try String(contentsOfFile: p), "TOKEN=new\n")
        XCTAssertEqual(perms(p), 0o600)
        XCTAssertThrowsError(try SecretEnvWriter.write(to: p, pairs: [EnvPair(key: "K", value: "a\nb")], overwrite: true))
        XCTAssertThrowsError(try SecretEnvWriter.write(to: p, pairs: [EnvPair(key: "bad key", value: "a")], overwrite: true))
    }
}

final class WriterTests: TempCase {
    func testSuccessBackupAndPermissions() throws {
        let p = try writeConfig()
        var doc = try NodeConfigDocument.load(path: p)
        try doc.addServer(draft())
        let backup = try ConfigWriter.write(doc.serialized(), to: p, checker: FakeChecker(), now: Date(timeIntervalSince1970: 0))
        XCTAssertTrue(backup.hasSuffix(".bak-19700101T000000Z"))
        XCTAssertEqual(perms(backup), 0o600)
        XCTAssertEqual(perms(p), 0o600)
        XCTAssertEqual(try String(contentsOfFile: backup), configJSON)
        XCTAssertEqual(try NodeConfigDocument.load(path: p).servers.count, 2)
        let leftovers = try FileManager.default.contentsOfDirectory(atPath: dir).filter { $0.contains(".tmp-") }
        XCTAssertTrue(leftovers.isEmpty)
    }

    func testEditorFailureRemovesNewSecretsFile() throws {
        let p = try writeConfig()
        var d = draft(); d.secretEnv = [EnvPair(key: "K", value: "v")]
        XCTAssertThrowsError(try ServerEditor.apply(.add(d), configPath: p, checker: FakeChecker(message: "nope")))
        XCTAssertNil(FileIO.permissions(dir + "/beta.env"))
    }

    func testEditorSecretsAndOverwriteGuard() throws {
        let p = try writeConfig()
        var d = draft(); d.secretEnv = [EnvPair(key: "K", value: "v")]
        let o = try ServerEditor.apply(.add(d), configPath: p, checker: FakeChecker())
        XCTAssertEqual(o.envFilePath, dir + "/beta.env")
        XCTAssertEqual(perms(dir + "/beta.env"), 0o600)
        let doc = try NodeConfigDocument.load(path: p)
        XCTAssertEqual(doc.draft(for: "beta")?.envFile, dir + "/beta.env")
        XCTAssertFalse(try String(contentsOfFile: p).contains("\"v\""))
        // editing with new secrets requires overwrite
        var e = doc.draft(for: "beta")!; e.secretEnv = [EnvPair(key: "K", value: "w")]
        XCTAssertThrowsError(try ServerEditor.apply(.edit(e), configPath: p, checker: FakeChecker())) {
            guard case .needsConfirmation = $0 as! ServerEditorError else { return XCTFail() }
        }
        XCTAssertThrowsError(try ServerEditor.apply(.edit(e), configPath: p, checker: FakeChecker(message: "x"), overwriteSecrets: true))
        XCTAssertEqual(try String(contentsOfFile: dir + "/beta.env"), "K=v\n")   // untouched after failed check
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: dir).filter { $0.contains(".tmp-") }, [])
        _ = try ServerEditor.apply(.edit(e), configPath: p, checker: FakeChecker(), overwriteSecrets: true)
        XCTAssertEqual(try String(contentsOfFile: dir + "/beta.env"), "K=w\n")
        // remove keeps env file
        _ = try ServerEditor.apply(.remove("beta"), configPath: p, checker: FakeChecker())
        XCTAssertNotNil(FileIO.permissions(dir + "/beta.env"))
    }

    func testEditorRefusesReadOnlyAndInvalid() throws {
        let p = try writeConfig(#"{"node_name":"n","extra":1,"servers":{}}"#)
        XCTAssertThrowsError(try ServerEditor.apply(.add(draft()), configPath: p, checker: FakeChecker()))
        let q = try writeConfig()
        var d = draft(); d.tools = []
        XCTAssertThrowsError(try ServerEditor.apply(.add(d), configPath: q, checker: FakeChecker()))
    }

    func testCheckerUsesArgumentArray() {
        let r = FakeRunner()
        r.result = ProcessOutput(exitCode: 1, stderr: Data("servers.x.tools: required".utf8))
        let msg = NodeConfigChecker(nodeBinary: "/bin/mcp-node", runner: r).check(configPath: "/c.json")
        XCTAssertEqual(r.lastArgs, ["check", "-config", "/c.json"])
        XCTAssertEqual(msg, "servers.x.tools: required")
    }
}

final class ProbeTests: TempCase {
    func testParsesAndCapsDescriptions() throws {
        let r = FakeRunner()
        let long = String(repeating: "d", count: 900)
        r.result = ProcessOutput(stdout: Data(#"{"tools":[{"name":"a","description":"\#(long)"},{"name":"b","description":""}]}"#.utf8))
        let tools = try ProbeRunner(nodeBinary: exe, runner: r).probe(draft())
        XCTAssertEqual(tools.map(\.name), ["a", "b"])
        XCTAssertEqual(tools[0].description.count, 500)
        XCTAssertEqual(r.lastArgs.first, "probe"); XCTAssertEqual(r.lastArgs[1], "-server-file"); XCTAssertEqual(r.lastArgs.count, 3)
    }

    func testTempFilesPrivateAndRemoved() throws {
        let r = FakeRunner()
        var seenDir = ""
        r.result = ProcessOutput(stdout: Data(#"{"tools":[]}"#.utf8))
        r.onRun = { [self] _, args in
            let file = args[2]
            seenDir = (file as NSString).deletingLastPathComponent
            XCTAssertEqual(perms(seenDir), 0o700)
            XCTAssertEqual(perms(file), 0o600)
            XCTAssertEqual(perms(seenDir + "/secrets.env"), 0o600)
            let obj = try! JSONSerialization.jsonObject(with: Data(contentsOf: URL(fileURLWithPath: file))) as! [String: Any]
            XCTAssertEqual(obj["env_file"] as? String, seenDir + "/secrets.env")
            XCTAssertNil(obj["tools"])
            XCTAssertFalse(String(data: try! Data(contentsOf: URL(fileURLWithPath: file)), encoding: .utf8)!.contains("S3CRET"))
            XCTAssertEqual(try? String(contentsOfFile: seenDir + "/secrets.env"), "TOKEN=S3CRET\n")
        }
        var d = draft(); d.secretEnv = [EnvPair(key: "TOKEN", value: "S3CRET")]
        _ = try ProbeRunner(nodeBinary: exe, runner: r).probe(d)
        XCTAssertFalse(seenDir.isEmpty)
        XCTAssertFalse(FileManager.default.fileExists(atPath: seenDir))
    }

    func testFailureAndTimeoutMessagesAndCleanup() {
        let r = FakeRunner()
        var seenDir = ""
        r.onRun = { _, a in seenDir = (a[2] as NSString).deletingLastPathComponent }
        r.result = ProcessOutput(timedOut: true)
        XCTAssertThrowsError(try ProbeRunner(nodeBinary: exe, runner: r).probe(draft())) {
            XCTAssertTrue(($0 as! ProbeError).message.contains("timed out"))
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: seenDir))
        r.result = ProcessOutput(exitCode: 1, stderr: Data("probe: server failed to start or initialize".utf8))
        XCTAssertThrowsError(try ProbeRunner(nodeBinary: exe, runner: r).probe(draft())) {
            XCTAssertEqual(($0 as! ProbeError).message, "probe: server failed to start or initialize")
        }
        r.result = ProcessOutput(stdout: Data("garbage".utf8))
        XCTAssertThrowsError(try ProbeRunner(nodeBinary: exe, runner: r).probe(draft()))
        var bad = draft(); bad.command = "relative"
        XCTAssertThrowsError(try ProbeRunner(nodeBinary: exe, runner: r).probe(bad))
    }

}
