import Foundation

public enum NodeAction: Equatable, Sendable {
    case restart   // kickstart -k
    case stop      // bootout
    case start     // bootstrap
}

public enum NodeControlError: Error, Equatable, LocalizedError {
    case invalidLabel
    case invalidPlistPath

    public var errorDescription: String? {
        switch self {
        case .invalidLabel: return "Launchd label must contain only letters, digits, '.', '_' and '-'"
        case .invalidPlistPath: return "Plist path must be an absolute path"
        }
    }
}

public struct LaunchctlCommand: Equatable, Sendable {
    public static let executable = "/bin/launchctl"
    public var arguments: [String]
}

public struct CommandResult: Equatable, Sendable {
    public var exitCode: Int32
    public var output: String
}

public enum NodeControl {
    public static func isValidLabel(_ label: String) -> Bool {
        guard !label.isEmpty, label.count <= 128 else { return false }
        return label.unicodeScalars.allSatisfy {
            ($0.value < 128) && (CharacterSet.alphanumerics.contains($0) || "._-".unicodeScalars.contains($0))
        }
    }

    /// Builds launchctl arguments. Never uses a shell.
    public static func command(for action: NodeAction, uid: UInt32, label: String, plistPath: String) throws -> LaunchctlCommand {
        guard isValidLabel(label) else { throw NodeControlError.invalidLabel }
        let domain = "gui/\(uid)"
        switch action {
        case .restart: return .init(arguments: ["kickstart", "-k", "\(domain)/\(label)"])
        case .stop: return .init(arguments: ["bootout", "\(domain)/\(label)"])
        case .start:
            guard plistPath.hasPrefix("/") else { throw NodeControlError.invalidPlistPath }
            return .init(arguments: ["bootstrap", domain, plistPath])
        }
    }

    public static func run(_ cmd: LaunchctlCommand) async -> CommandResult {
        await Task.detached(priority: .userInitiated) { runSync(cmd) }.value
    }

    static func runSync(_ cmd: LaunchctlCommand) -> CommandResult {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: LaunchctlCommand.executable)
        p.arguments = cmd.arguments
        let pipe = Pipe()
        p.standardOutput = pipe
        p.standardError = pipe
        do { try p.run() } catch {
            return .init(exitCode: -1, output: "cannot run launchctl: \(error.localizedDescription)")
        }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        let text = String(decoding: data.prefix(4096), as: UTF8.self)
        return .init(exitCode: p.terminationStatus, output: text.trimmingCharacters(in: .whitespacesAndNewlines))
    }
}
