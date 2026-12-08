import Darwin
import Foundation

public enum EditorOperation: Sendable {
    case add(ServerDraft)
    case edit(ServerDraft)
    case remove(String)
}

public struct SaveOutcome: Equatable, Sendable {
    public var backupPath: String
    public var envFilePath: String?
}

public enum ServerEditorError: Error, LocalizedError, Equatable {
    case invalid([ValidationIssue])
    /// The secrets target needs explicit confirmation (existing file or shared path).
    case needsConfirmation([String])
    case other(String)

    public var errorDescription: String? {
        switch self {
        case .invalid(let i): return i.map(\.message).joined(separator: "\n")
        case .needsConfirmation(let w): return "Confirmation required:\n" + w.joined(separator: "\n")
        case .other(let m): return m
        }
    }
}

public enum ServerEditor {
    /// Secrets env file target for a draft with new secrets.
    public static func envFilePath(for draft: ServerDraft, configPath: String) -> String {
        if let f = draft.envFile, !f.isEmpty { return f }
        return SecretEnvWriter.defaultPath(configPath: configPath, server: draft.name)
    }

    /// Warnings that need explicit consent before new secrets are written: the target file
    /// already exists (it is replaced) or another server references the same path.
    public static func secretWarnings(_ draft: ServerDraft, configPath: String) -> [String] {
        guard draft.hasNewSecrets else { return [] }
        let target = envFilePath(for: draft, configPath: configPath)
        var out: [String] = []
        if FileIO.permissions(target) != nil {
            out.append("The secrets file \(target) already exists and its whole content will be replaced.")
        }
        if let doc = try? NodeConfigDocument.load(path: configPath) {
            for s in doc.servers where s.name != draft.name && doc.draft(for: s.name)?.envFile == target {
                out.append("Server \"\(s.name)\" also uses \(target); it will get the new secrets too.")
            }
        }
        return out
    }

    /// backup -> candidate check -> (secrets rename) -> atomic config rename. The live config and
    /// any existing secrets file are untouched until `mcp-node check` passes on the candidate.
    /// Serializes editor mutations within this process; cross-process edits are caught by the
    /// `expectedOriginal` comparison in `ConfigWriter.write`.
    private static let mutationLock = NSLock()

    public static func apply(_ op: EditorOperation, configPath: String, checker: ConfigChecking,
                             overwriteSecrets: Bool = false, now: Date = Date()) throws -> SaveOutcome {
        mutationLock.lock()
        defer { mutationLock.unlock() }
        if let p = checker.preflight() { throw ServerEditorError.other(p) }
        var doc: NodeConfigDocument
        guard let originalData = FileManager.default.contents(atPath: configPath) else {
            throw ServerEditorError.other(ConfigDocumentError.unreadable.errorDescription ?? "cannot read config")
        }
        do { doc = try NodeConfigDocument(data: originalData) }
        catch { throw ServerEditorError.other((error as? LocalizedError)?.errorDescription ?? "cannot read config") }

        var checkDoc = doc
        var envTarget: String?
        var envTmp: String?
        var previousEnv: Data?
        var envPlaced = false
        func cleanup() {
            if envPlaced, let t = envTarget {
                if let old = previousEnv { try? FileIO.replaceAtomically(path: t, data: old) } else { unlink(t) }
            } else if let tmp = envTmp { unlink(tmp) }
        }

        do {
            switch op {
            case .remove(let name):
                try doc.removeServer(named: name)
                checkDoc = doc
            case .add(var d), .edit(var d):
                var isAdd = false
                if case .add = op { isAdd = true }
                let issues = d.validate(requireTools: isAdd)
                guard issues.isEmpty else { throw ServerEditorError.invalid(issues) }
                if d.hasNewSecrets {
                    let target = envFilePath(for: d, configPath: configPath)
                    let warnings = secretWarnings(d, configPath: configPath)
                    if !warnings.isEmpty && !overwriteSecrets { throw ServerEditorError.needsConfirmation(warnings) }
                    if FileIO.permissions(target) != nil {
                        guard let prev = FileManager.default.contents(atPath: target) else {
                            throw ServerEditorError.other("The existing secrets file \(target) cannot be read; aborting without changes")
                        }
                        previousEnv = prev
                    }
                    let tmp = target + ".tmp-" + UUID().uuidString.prefix(8)
                    try FileIO.createExclusive(path: tmp, data: SecretEnvWriter.render(d.secretEnv))
                    envTarget = target; envTmp = tmp
                    var cd = d; cd.envFile = tmp
                    d.envFile = target
                    if isAdd { try checkDoc.addServer(cd) } else { try checkDoc.replaceServer(cd) }
                } else {
                    checkDoc = doc
                    if isAdd { try checkDoc.addServer(d) } else { try checkDoc.replaceServer(d) }
                }
                if isAdd { try doc.addServer(d) } else { try doc.replaceServer(d) }
                if !d.hasNewSecrets { checkDoc = doc }
            }
            let backup = try ConfigWriter.write(try doc.serialized(), checkData: try checkDoc.serialized(), to: configPath,
                                                checker: checker, expectedOriginal: originalData, now: now) {
                if let tmp = envTmp, let t = envTarget {
                    try FileIO.renameInto(tmp: tmp, path: t)
                    envPlaced = true
                }
            }
            return SaveOutcome(backupPath: backup, envFilePath: envTarget)
        } catch {
            cleanup()
            if error is ServerEditorError { throw error }
            throw ServerEditorError.other((error as? LocalizedError)?.errorDescription ?? "\(error)")
        }
    }
}
