import XCTest
@testable import MCPNodeBarCore

final class HardeningWriterTests: TempCase {
    func testCheckFailureLeavesLiveFileUntouched() throws {
        let p = try writeConfig()
        let before = try Data(contentsOf: URL(fileURLWithPath: p))
        let ino = try FileManager.default.attributesOfItem(atPath: p)[.systemFileNumber] as! Int
        var doc = try NodeConfigDocument.load(path: p)
        try doc.addServer(draft())
        XCTAssertThrowsError(try ConfigWriter.write(doc.serialized(), to: p, checker: FakeChecker(message: "servers.beta.command: bad"))) {
            XCTAssertTrue(($0 as! ConfigWriteError).errorDescription!.contains("servers.beta.command: bad"))
        }
        XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: p)), before)
        XCTAssertEqual(try FileManager.default.attributesOfItem(atPath: p)[.systemFileNumber] as! Int, ino)
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: dir).sorted(), ["config.json", "server-bin"])
    }

    func testCheckerSeesCandidateNotLive() throws {
        let p = try writeConfig()
        final class Spy: ConfigChecking, @unchecked Sendable {
            var seen: [String] = []; var livePath = ""
            func check(configPath: String) -> String? {
                XCTAssertNotEqual(configPath, livePath)
                XCTAssertEqual(FileIO.permissions(configPath), 0o600)
                seen.append((try? String(contentsOfFile: configPath)) ?? ""); return nil
            }
        }
        let spy = Spy(); spy.livePath = p
        var doc = try NodeConfigDocument.load(path: p); try doc.addServer(draft())
        try ConfigWriter.write(doc.serialized(), to: p, checker: spy)
        XCTAssertTrue(spy.seen[0].contains("\"beta\""))
    }

    func testMissingCheckerBinary() throws {
        let p = try writeConfig()
        let before = try Data(contentsOf: URL(fileURLWithPath: p))
        let c = NodeConfigChecker(nodeBinary: dir + "/no-such-node")
        XCTAssertThrowsError(try ServerEditor.apply(.add(draft()), configPath: p, checker: c)) {
            XCTAssertTrue(($0 as! ServerEditorError).errorDescription!.contains("not found"))
        }
        XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: p)), before)
        XCTAssertEqual(try FileManager.default.contentsOfDirectory(atPath: dir).count, 2)
    }

    func testBackupPruningKeepsNewestTenOfOurPattern() throws {
        let p = try writeConfig()
        for i in 1...12 { try Data("x".utf8).write(to: URL(fileURLWithPath: String(format: "%@.bak-2020%02d01T000000Z", p, i))) }
        try Data("m".utf8).write(to: URL(fileURLWithPath: p + ".bak-manual"))
        var doc = try NodeConfigDocument.load(path: p); try doc.addServer(draft())
        try ConfigWriter.write(doc.serialized(), to: p, checker: FakeChecker(), now: Date())
        let names = try FileManager.default.contentsOfDirectory(atPath: dir)
        XCTAssertEqual(names.filter { $0.hasPrefix("config.json.bak-2") }.count, 10)
        XCTAssertTrue(names.contains("config.json.bak-manual"))
        XCTAssertFalse(names.contains("config.json.bak-20200101T000000Z"))
    }

    func testUnreadableExistingEnvAborts() throws {
        if getuid() == 0 { throw XCTSkip("root can read anything") }
        let p = try writeConfig()
        let env = dir + "/beta.env"
        try Data("K=old\n".utf8).write(to: URL(fileURLWithPath: env)); chmod(env, 0o000)
        defer { chmod(env, 0o600) }
        var d = draft(); d.secretEnv = [EnvPair(key: "K", value: "n")]
        let before = try Data(contentsOf: URL(fileURLWithPath: p))
        XCTAssertThrowsError(try ServerEditor.apply(.add(d), configPath: p, checker: FakeChecker(), overwriteSecrets: true)) {
            XCTAssertTrue(($0 as! ServerEditorError).errorDescription!.contains("cannot be read"))
        }
        XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: p)), before)
    }

    func testSharedEnvPathAndExistingDefaultWarn() throws {
        let p = try writeConfig()
        var shared = draft("gamma"); shared.envFile = dir + "/alpha.env"; shared.secretEnv = [EnvPair(key: "K", value: "v")]
        XCTAssertTrue(ServerEditor.secretWarnings(shared, configPath: p).contains { $0.contains("\"alpha\"") })
        XCTAssertThrowsError(try ServerEditor.apply(.add(shared), configPath: p, checker: FakeChecker()))
        try Data("K=1\n".utf8).write(to: URL(fileURLWithPath: dir + "/delta.env")); chmod(dir + "/delta.env", 0o600)
        var fresh = draft("delta"); fresh.secretEnv = [EnvPair(key: "K", value: "v")]
        XCTAssertTrue(ServerEditor.secretWarnings(fresh, configPath: p).contains { $0.contains("already exists") })
        XCTAssertThrowsError(try ServerEditor.apply(.add(fresh), configPath: p, checker: FakeChecker()))
    }

    func testNewSecretsCheckedAtTempPathAndPlacedAfterCheck() throws {
        let p = try writeConfig()
        final class Spy: ConfigChecking, @unchecked Sendable {
            var envAtCheck = ""; var finalExists = true; var final = ""
            func check(configPath: String) -> String? {
                let doc = try! NodeConfigDocument.load(path: configPath)
                envAtCheck = doc.draft(for: "beta")!.envFile!
                finalExists = FileIO.permissions(final) != nil
                XCTAssertEqual(FileIO.permissions(envAtCheck), 0o600)
                return nil
            }
        }
        let spy = Spy(); spy.final = dir + "/beta.env"
        var d = draft(); d.secretEnv = [EnvPair(key: "K", value: "v")]
        _ = try ServerEditor.apply(.add(d), configPath: p, checker: spy)
        XCTAssertNotEqual(spy.envAtCheck, dir + "/beta.env")
        XCTAssertFalse(spy.finalExists)
        XCTAssertEqual(try String(contentsOfFile: dir + "/beta.env"), "K=v\n")
        XCTAssertFalse(FileManager.default.fileExists(atPath: spy.envAtCheck))
    }

    func testStructuredArgsAndEnvRoundTrip() throws {
        let p = try writeConfig()
        var doc = try NodeConfigDocument.load(path: p)
        var d = doc.draft(for: "alpha")!
        d.args = ["", "a\nb", "  spaced  "]
        d.plainEnv = [EnvPair(key: "A", value: "  v \n w ")]
        d.envFile = nil
        XCTAssertTrue(d.validate().isEmpty)
        try doc.replaceServer(d)
        let q = try writeConfig(String(decoding: doc.serialized(), as: UTF8.self))
        let back = try NodeConfigDocument.load(path: q).draft(for: "alpha")!
        XCTAssertEqual(back.args, ["", "a\nb", "  spaced  "])
        XCTAssertEqual(back.plainEnv.first?.value, "  v \n w ")
        XCTAssertEqual(back.callTimeout, "45s"); XCTAssertEqual(back.maxConcurrency, 2)
    }

    func testVerbatimTimeoutConcurrencyAndEmptyTools() throws {
        let cfg = configJSON.replacingOccurrences(of: "\"tools\":[\"t1\",\"t2\"]", with: "\"tools\":[]")
            .replacingOccurrences(of: "\"call_timeout\":\"45s\"", with: "\"call_timeout\":\".5s\"")
            .replacingOccurrences(of: ",\"max_concurrency\":2", with: "")
        var doc = try NodeConfigDocument(data: Data(cfg.utf8))
        XCTAssertFalse(doc.isReadOnly)
        var d = doc.draft(for: "alpha")!
        XCTAssertNil(d.maxConcurrency); XCTAssertEqual(d.callTimeout, ".5s")
        d.envFile = nil
        XCTAssertTrue(d.validate(requireTools: false).isEmpty)
        d.description = "edited"
        try doc.replaceServer(d)
        let o = (doc.root["servers"] as! [String: Any])["alpha"] as! [String: Any]
        XCTAssertNil(o["max_concurrency"]); XCTAssertEqual(o["call_timeout"] as? String, ".5s")
        XCTAssertEqual((o["tools"] as? [Any])?.count, 0)
        let p = try writeConfig(cfg)
        _ = try ServerEditor.apply(.edit(d), configPath: p, checker: FakeChecker())
    }

    func testEnvFileMustExistPrivate() throws {
        var d = draft(); d.envFile = dir + "/nope.env"
        XCTAssertTrue(d.validate().contains { $0.field == "env_file" })
        try Data("K=1\n".utf8).write(to: URL(fileURLWithPath: dir + "/ok.env")); chmod(dir + "/ok.env", 0o644)
        d.envFile = dir + "/ok.env"
        XCTAssertTrue(d.validate().contains { $0.field == "env_file" })
        chmod(dir + "/ok.env", 0o600)
        XCTAssertTrue(d.validate().isEmpty)
    }

    func testPlistBinaryResolution() throws {
        let plist = dir + "/n.plist"
        let data = try PropertyListSerialization.data(fromPropertyList: ["ProgramArguments": ["/opt/other/mcp-node", "serve"]], format: .xml, options: 0)
        try data.write(to: URL(fileURLWithPath: plist))
        let r = NodeBinaryResolver.resolve(setting: "/a/mcp-node", plistPath: plist)
        XCTAssertEqual(r.path, "/opt/other/mcp-node"); XCTAssertNotNil(r.warning)
        XCTAssertNil(NodeBinaryResolver.resolve(setting: "/opt/other/mcp-node", plistPath: plist).warning)
        XCTAssertEqual(NodeBinaryResolver.resolve(setting: "/a/mcp-node", plistPath: dir + "/missing.plist"),
                       ResolvedBinary(path: "/a/mcp-node", warning: nil))
    }
}

final class LauncherAndDurationTests: TempCase {
    func link(_ name: String, to target: String) throws -> String {
        let p = dir + "/" + name
        try FileManager.default.createSymbolicLink(atPath: p, withDestinationPath: target)
        return p
    }
    func script(_ name: String) throws -> String {
        let p = dir + "/" + name
        try Data("#!/bin/sh\n".utf8).write(to: URL(fileURLWithPath: p)); chmod(p, 0o755); return p
    }
    func refused(_ cmd: String, _ args: [String] = []) -> Bool { ServerDraft.launcherProblem(command: cmd, args: args) != nil }

    func testLaunchers() throws {
        let npx = try script("npx")
        XCTAssertTrue(refused(try link("innocent", to: npx)))
        XCTAssertTrue(refused(dir + "/NPX"))
        XCTAssertTrue(refused(dir + "/UvX"))
        XCTAssertTrue(refused("/usr/bin/env", ["npx", "-y", "x"]))
        XCTAssertTrue(refused("/usr/bin/env", ["-i", "A=1", npx]))
        XCTAssertTrue(refused("/bin/sh", ["-c", "echo hi"]))
        XCTAssertTrue(refused("/bin/bash", ["-lc", "x"]))
        XCTAssertTrue(refused("/bin/zsh", ["-c", "x"]))
        XCTAssertFalse(refused("/bin/sh", ["script.sh"]))
        let npm = dir + "/npm", uv = dir + "/uv"
        XCTAssertTrue(refused(npm, ["--prefix", "/x", "exec", "pkg"]))
        XCTAssertTrue(refused(npm, ["--registry=https://r", "x", "pkg"]))
        XCTAssertFalse(refused(npm, ["--prefix", "exec", "run", "start"]))
        XCTAssertTrue(refused(uv, ["run", "--with", "pkg", "server"]))
        XCTAssertTrue(refused(uv, ["--directory", "/p", "run", "--with=pkg", "s"]))
        XCTAssertTrue(refused(uv, ["tool", "run", "x"]))
        XCTAssertFalse(refused(uv, ["run", "server.py"]))
        XCTAssertFalse(refused("/usr/bin/env", ["python3", "s.py"]))
    }

    func testGoDurations() {
        for ok in ["30s", "1m30s", ".5s", "1.s", "1.5h", "100ms", "5ns", "2us", "2µs", "2μs", "+3s", "1h2m3.5s", "0.001ms"] {
            XCTAssertTrue(ServerDraft.durationValid(ok), ok)
        }
        for bad in ["", "0", "0s", "-1s", "1", "s", "1d", "1 s", ".s", "1.2.3s", "0.4ns", "abc", "1s2"] {
            XCTAssertFalse(ServerDraft.durationValid(bad), bad)
        }
    }
}

final class HardeningProcessTests: TempCase {
    func testTimeoutKillsProcessGroup() throws {
        let pidFile = dir + "/child.pid"
        let t0 = Date()
        let out = SystemProcessRunner().run(executable: "/bin/sh", arguments: ["-c", "sleep 30 & echo $! > \(pidFile); wait"], timeout: 1)
        XCTAssertTrue(out.timedOut)
        XCTAssertLessThan(Date().timeIntervalSince(t0), 8)
        let pid = pid_t(try String(contentsOfFile: pidFile).trimmingCharacters(in: .whitespacesAndNewlines))!
        var alive = true
        for _ in 0..<40 { if kill(pid, 0) != 0 { alive = false; break }; Thread.sleep(forTimeInterval: 0.05) }
        XCTAssertFalse(alive, "grandchild survived the group kill")
    }

    func testLargeOutputAndErrors() {
        let big = SystemProcessRunner().run(executable: "/usr/bin/head", arguments: ["-c", "300000", "/dev/zero"], timeout: 10)
        XCTAssertEqual(big.stdout.count, 300000); XCTAssertFalse(big.outputTooLarge)
        let both = SystemProcessRunner().run(executable: "/bin/sh", arguments: ["-c", "head -c 200000 /dev/zero >&2; echo out"], timeout: 10)
        XCTAssertEqual(String(decoding: both.stdout, as: UTF8.self), "out\n"); XCTAssertEqual(both.stderr.count, 200000)
        let huge = SystemProcessRunner().run(executable: "/usr/bin/head", arguments: ["-c", "\(SystemProcessRunner.stdoutCap + 1000)", "/dev/zero"], timeout: 20)
        XCTAssertTrue(huge.outputTooLarge)
        let ok = SystemProcessRunner().run(executable: "/bin/echo", arguments: ["hi"], timeout: 5)
        XCTAssertEqual(String(decoding: ok.stdout, as: UTF8.self), "hi\n"); XCTAssertEqual(ok.exitCode, 0)
        XCTAssertEqual(SystemProcessRunner().run(executable: "/bin/sh", arguments: ["-c", "exit 3"], timeout: 5).exitCode, 3)
        XCTAssertNotNil(SystemProcessRunner().run(executable: "/nonexistent", arguments: [], timeout: 1).launchError)
    }

    func testProbeParsesLargeOutputAndRejectsTooLarge() throws {
        let r = FakeRunner()
        let tools = (0..<1500).map { "{\"name\":\"tool_\($0)\",\"description\":\"\(String(repeating: "d", count: 100))\"}" }.joined(separator: ",")
        r.result = ProcessOutput(stdout: Data("{\"tools\":[\(tools)]}".utf8))
        XCTAssertGreaterThan(r.result.stdout.count, 64 * 1024)
        XCTAssertEqual(try ProbeRunner(nodeBinary: exe, runner: r).probe(draft()).count, 1500)
        r.result = ProcessOutput(outputTooLarge: true)
        XCTAssertThrowsError(try ProbeRunner(nodeBinary: exe, runner: r).probe(draft())) {
            XCTAssertTrue(($0 as! ProbeError).message.contains("too large"))
        }
    }

    func testMissingNodeBinaryForProbe() {
        XCTAssertThrowsError(try ProbeRunner(nodeBinary: dir + "/none", runner: FakeRunner()).probe(draft())) {
            XCTAssertTrue(($0 as! ProbeError).message.contains("not found"))
        }
    }

    func testStaleProbeDirCleanup() throws {
        let stale = dir + "/" + ProbeRunner.tempPrefix + "abc"
        try FileManager.default.createDirectory(atPath: stale, withIntermediateDirectories: true)
        try Data("x".utf8).write(to: URL(fileURLWithPath: stale + "/server.json"))
        let other = dir + "/unrelated"
        try FileManager.default.createDirectory(atPath: other, withIntermediateDirectories: true)
        XCTAssertEqual(ProbeRunner.cleanStaleTempDirs(in: dir, minAge: 3600), 0)
        XCTAssertEqual(ProbeRunner.cleanStaleTempDirs(in: dir, minAge: 0), 1)
        XCTAssertFalse(FileManager.default.fileExists(atPath: stale))
        XCTAssertTrue(FileManager.default.fileExists(atPath: other))
    }
}

final class ConflictTests: TempCase {
    /// Simulates another edit landing while `mcp-node check` runs on the candidate.
    struct MutatingChecker: ConfigChecking {
        let livePath: String
        let replacement: Data
        func check(configPath: String) -> String? {
            try? replacement.write(to: URL(fileURLWithPath: livePath))
            return nil
        }
    }

    func backups() throws -> [String] {
        try FileManager.default.contentsOfDirectory(atPath: dir).filter { $0.contains(".bak-") || $0.contains(".tmp-") }
    }

    func testEditDuringCheckIsNotOverwritten() throws {
        let p = try writeConfig()
        let concurrent = Data(configJSON.replacingOccurrences(of: "\"node_name\":\"n1\"", with: "\"node_name\":\"other\"").utf8)
        XCTAssertThrowsError(try ServerEditor.apply(.remove("alpha"), configPath: p,
                                                    checker: MutatingChecker(livePath: p, replacement: concurrent))) { e in
            XCTAssertTrue((e as? LocalizedError)?.errorDescription?.contains("changed by someone else") ?? false)
        }
        XCTAssertEqual(FileManager.default.contents(atPath: p), concurrent)
        XCTAssertEqual(try backups(), [])
    }

    func testStaleExpectedOriginalIsRefused() throws {
        let p = try writeConfig()
        XCTAssertThrowsError(try ConfigWriter.write(Data("{}".utf8), to: p, checker: FakeChecker(message: nil),
                                                    expectedOriginal: Data("{\"stale\":1}".utf8))) { e in
            XCTAssertEqual(e as? ConfigWriteError, .conflict)
        }
        XCTAssertEqual(FileManager.default.contents(atPath: p), Data(configJSON.utf8))
        XCTAssertEqual(try backups(), [])
    }

    func testSecretsFileNotPlacedOnConflict() throws {
        let p = try writeConfig()
        var d = draft()
        d.secretEnv = [EnvPair(key: "TOKEN", value: "synthetic")]
        let concurrent = Data(configJSON.replacingOccurrences(of: "\"max_processes\":8", with: "\"max_processes\":9").utf8)
        XCTAssertThrowsError(try ServerEditor.apply(.add(d), configPath: p,
                                                    checker: MutatingChecker(livePath: p, replacement: concurrent)))
        XCTAssertNil(FileIO.permissions(ServerEditor.envFilePath(for: d, configPath: p)))
        XCTAssertEqual(try backups(), [])
    }
}
