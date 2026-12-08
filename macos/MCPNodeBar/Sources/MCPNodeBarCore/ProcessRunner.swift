import Darwin
import Foundation

public struct ProcessOutput: Equatable, Sendable {
    public var exitCode: Int32
    public var stdout: Data
    public var stderr: Data
    public var timedOut: Bool
    public var launchError: String?
    /// stdout exceeded the cap; `stdout` is then incomplete and must not be parsed.
    public var outputTooLarge: Bool
    public init(exitCode: Int32 = 0, stdout: Data = Data(), stderr: Data = Data(), timedOut: Bool = false,
                launchError: String? = nil, outputTooLarge: Bool = false) {
        self.exitCode = exitCode; self.stdout = stdout; self.stderr = stderr
        self.timedOut = timedOut; self.launchError = launchError; self.outputTooLarge = outputTooLarge
    }
}

/// Runs an executable with an argument array (never a shell).
public protocol ProcessRunning: Sendable {
    func run(executable: String, arguments: [String], timeout: TimeInterval) -> ProcessOutput
}

private final class PipeReader: @unchecked Sendable {
    private let fd: Int32
    private let cap: Int
    private(set) var data = Data()
    private(set) var overflow = false
    init(fd: Int32, cap: Int) { self.fd = fd; self.cap = cap }

    /// Reads until EOF; excess bytes are drained and dropped so the child never blocks.
    func readAll() {
        var buf = [UInt8](repeating: 0, count: 16384)
        while true {
            let n = read(fd, &buf, buf.count)
            if n < 0 { if errno == EINTR { continue }; break }
            if n == 0 { break }
            if data.count + n <= cap { data.append(contentsOf: buf[0..<n]) } else { overflow = true }
        }
        close(fd)
    }
}

/// posix_spawn based runner: the child leads its own process group so a timeout
/// can kill the whole group. Pipes are drained by background threads until EOF.
public struct SystemProcessRunner: ProcessRunning {
    public static let stdoutCap = 4 << 20
    public static let stderrCap = 1 << 20
    public init() {}

    public func run(executable: String, arguments: [String], timeout: TimeInterval) -> ProcessOutput {
        var o = [Int32](repeating: 0, count: 2), e = [Int32](repeating: 0, count: 2)
        guard pipe(&o) == 0 else { return ProcessOutput(exitCode: -1, launchError: "cannot create a pipe") }
        guard pipe(&e) == 0 else { close(o[0]); close(o[1]); return ProcessOutput(exitCode: -1, launchError: "cannot create a pipe") }
        var fa: posix_spawn_file_actions_t? = nil
        posix_spawn_file_actions_init(&fa)
        posix_spawn_file_actions_adddup2(&fa, o[1], 1)
        posix_spawn_file_actions_adddup2(&fa, e[1], 2)
        posix_spawn_file_actions_addopen(&fa, 0, "/dev/null", O_RDONLY, 0)
        for fd in o + e { posix_spawn_file_actions_addclose(&fa, fd) }
        var attr: posix_spawnattr_t? = nil
        posix_spawnattr_init(&attr)
        posix_spawnattr_setflags(&attr, Int16(POSIX_SPAWN_SETPGROUP))
        posix_spawnattr_setpgroup(&attr, 0)
        defer { posix_spawn_file_actions_destroy(&fa); posix_spawnattr_destroy(&attr) }

        let argv: [UnsafeMutablePointer<CChar>?] = ([executable] + arguments).map { strdup($0) } + [nil]
        let envp: [UnsafeMutablePointer<CChar>?] = ProcessInfo.processInfo.environment.map { strdup("\($0.key)=\($0.value)") } + [nil]
        defer { argv.forEach { free($0) }; envp.forEach { free($0) } }
        var pid: pid_t = 0
        let rc = posix_spawn(&pid, executable, &fa, &attr, argv, envp)
        close(o[1]); close(e[1])
        guard rc == 0 else {
            close(o[0]); close(e[0])
            return ProcessOutput(exitCode: -1, launchError: "cannot run \(executable)")
        }

        let outR = PipeReader(fd: o[0], cap: Self.stdoutCap), errR = PipeReader(fd: e[0], cap: Self.stderrCap)
        let readers = DispatchGroup()
        for r in [outR, errR] { DispatchQueue.global().async(group: readers) { r.readAll() } }
        let exited = DispatchSemaphore(value: 0)
        let statusBox = StatusBox()
        DispatchQueue.global().async {
            var st: Int32 = 0
            while waitpid(pid, &st, 0) < 0 && errno == EINTR {}
            statusBox.value = st
            exited.signal()
        }
        func killGroup() {
            if getpgid(pid) == pid { kill(-pid, SIGKILL) } else { kill(pid, SIGKILL) }
        }
        var timedOut = false
        if exited.wait(timeout: .now() + timeout) == .timedOut {
            timedOut = true
            killGroup()
            _ = exited.wait(timeout: .now() + 5)
        }
        // A grandchild that kept the pipe open would block EOF: kill the group.
        if readers.wait(timeout: .now() + 2) == .timedOut {
            kill(-pid, SIGKILL)
            _ = readers.wait(timeout: .now() + 2)
        }
        let st = statusBox.value
        let code: Int32 = (st & 0x7f) == 0 ? (st >> 8) & 0xff : 128 + (st & 0x7f)
        return ProcessOutput(exitCode: code, stdout: outR.data, stderr: errR.data, timedOut: timedOut,
                             outputTooLarge: outR.overflow)
    }
}

private final class StatusBox: @unchecked Sendable { var value: Int32 = 0 }
