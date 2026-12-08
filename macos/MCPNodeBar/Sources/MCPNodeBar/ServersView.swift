import AppKit
import MCPNodeBarCore
import SwiftUI

@MainActor
final class ServersModel: ObservableObject {
    let settings: SettingsStore
    @Published private(set) var document: NodeConfigDocument?
    @Published private(set) var loadError: String?
    @Published var notice: String?
    /// True while a remove runs; mutation buttons stay disabled until it finishes.
    @Published private(set) var busy = false

    init(settings: SettingsStore) { self.settings = settings }

    /// The plist's ProgramArguments[0] wins over Settings so check/probe match the running node.
    var binary: ResolvedBinary {
        NodeBinaryResolver.resolve(setting: settings.effectiveNodeBinaryPath, plistPath: settings.effectivePlistPath)
    }
    var checker: NodeConfigChecker { NodeConfigChecker(nodeBinary: binary.path) }

    func reload() {
        do { document = try NodeConfigDocument.load(path: settings.effectiveConfigPath); loadError = nil }
        catch { document = nil; loadError = (error as? LocalizedError)?.errorDescription ?? "\(error)" }
    }

    func remove(_ name: String) async {
        let alert = NSAlert()
        alert.messageText = "Remove server \"\(name)\"?"
        alert.informativeText = "The server is removed from config.json (a backup is made and mcp-node check runs; the config is restored if it fails). Its env file is NOT deleted. The gateway record must be deleted in the admin."
        alert.addButton(withTitle: "Remove")
        alert.addButton(withTitle: "Cancel")
        NSApp.activate()
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        busy = true
        defer { busy = false }
        let path = settings.effectiveConfigPath, checker = self.checker
        let result: Result<SaveOutcome, Error> = await Task.detached {
            Result { try ServerEditor.apply(.remove(name), configPath: path, checker: checker) }
        }.value
        switch result {
        case .success(let o):
            notice = "Removed \"\(name)\". Backup: \(o.backupPath). Its env file was kept. Restart the node to apply, and delete the gateway record in the admin."
        case .failure(let e):
            notice = "Remove failed: \((e as? LocalizedError)?.errorDescription ?? "\(e)")"
        }
        reload()
    }
}

struct EditorTarget: Identifiable {
    let id = UUID()
    let editing: String?
}

struct ServersView: View {
    @ObservedObject var settings: SettingsStore
    @ObservedObject var status: StatusModel
    @StateObject private var model: ServersModel
    @State private var target: EditorTarget?
    @State private var selection: String?

    init(settings: SettingsStore, status: StatusModel) {
        self.settings = settings
        self.status = status
        _model = StateObject(wrappedValue: ServersModel(settings: settings))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let e = model.loadError {
                Label(e, systemImage: "xmark.octagon.fill").foregroundStyle(.red)
            }
            if let r = model.document?.readOnlyReason {
                Label("Editing is disabled: \(r).", systemImage: "lock.fill").foregroundStyle(.orange)
            }
            if let w = model.binary.warning {
                Label(w, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange).font(.callout)
            }
            if let n = model.notice { Text(n).font(.callout).textSelection(.enabled) }
            List(selection: $selection) {
                ForEach(model.document?.servers ?? []) { s in
                    VStack(alignment: .leading, spacing: 2) {
                        HStack {
                            Text(s.name).bold()
                            Text("\(s.commandBasename) · \(s.toolCount) tools").foregroundStyle(.secondary)
                        }
                        if !s.description.isEmpty { Text(s.description).font(.caption).foregroundStyle(.secondary).lineLimit(2) }
                    }
                    .tag(s.name)
                }
            }
            .frame(minHeight: 200)
            HStack {
                Button("Add…") { target = EditorTarget(editing: nil) }.disabled(!canEdit || model.busy)
                Button("Edit…") { if let s = selection { target = EditorTarget(editing: s) } }.disabled(!canEdit || model.busy || selection == nil)
                Button("Remove…") { if let s = selection { Task { await model.remove(s) } } }.disabled(!canEdit || model.busy || selection == nil)
                Spacer()
                Button("Reload") { model.reload() }
            }
        }
        .padding()
        .frame(minWidth: 560, minHeight: 360)
        .onAppear { model.reload() }
        .sheet(item: $target, onDismiss: { model.reload() }) { t in
            ServerEditorView(model: model, status: status, editing: t.editing)
        }
    }

    private var canEdit: Bool { model.document != nil && !(model.document?.isReadOnly ?? true) }
}

struct ArgRow: Identifiable, Equatable {
    let id = UUID()
    var value: String
}

struct ServerEditorView: View {
    @ObservedObject var model: ServersModel
    @ObservedObject var status: StatusModel
    let editing: String?
    @Environment(\.dismiss) private var dismiss

    @State private var name = ""
    @State private var descriptionText = ""
    @State private var command = ""
    @State private var argRows: [ArgRow] = []
    @State private var envRows: [EnvPair] = []
    @State private var secrets: [EnvPair] = []
    @State private var existingEnvFile: String?
    @State private var callTimeout = ""
    @State private var concText = ""
    @State private var known: [DiscoveredTool] = []
    @State private var checked: Set<String> = []
    @State private var manualTool = ""
    @State private var discovering = false
    @State private var probeError: String?
    @State private var saving = false
    @State private var saveError: String?
    @State private var saved: SaveOutcome?
    @State private var restartMessage: String?
    @State private var loaded = false
    @State private var originalDraft: ServerDraft?


    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if let saved { savedView(saved) } else { formView }
        }
        .frame(minWidth: 620, minHeight: 560)
        .onAppear(perform: load)
    }

    // MARK: Form
    private var formView: some View {
        VStack(alignment: .leading, spacing: 0) {
            Form {
                Section("Server") {
                    TextField("Name", text: $name).disabled(editing != nil)
                    TextField("Description", text: $descriptionText)
                    HStack {
                        TextField("Command (absolute path)", text: $command)
                        Button("Choose…", action: chooseCommand)
                    }
                    Text("Launchers that download code at run time (npx, pnpx, bunx, uvx, npm exec, pnpm dlx, yarn dlx) are refused.")
                        .font(.caption).foregroundStyle(.secondary)
                    VStack(alignment: .leading) {
                        Text("Arguments (one row each; empty and multi-line values are kept as typed)").font(.caption)
                        ForEach($argRows) { $r in
                            HStack {
                                TextField("argument", text: $r.value, axis: .vertical).font(.system(.body, design: .monospaced))
                                Button { argRows.removeAll { $0.id == r.id } } label: { Image(systemName: "minus.circle") }
                                    .buttonStyle(.borderless)
                            }
                        }
                        Button("Add argument") { argRows.append(ArgRow(value: "")) }
                    }
                    VStack(alignment: .leading) {
                        Text("Plain environment (stored in config.json; values kept exactly, including spaces)").font(.caption)
                        ForEach($envRows) { $p in
                            HStack {
                                TextField("KEY", text: $p.key).frame(width: 180)
                                TextField("value", text: $p.value, axis: .vertical)
                                Button { envRows.removeAll { $0.id == p.id } } label: { Image(systemName: "minus.circle") }
                                    .buttonStyle(.borderless)
                            }
                        }
                        Button("Add variable") { envRows.append(EnvPair()) }
                    }
                }
                Section("Secret environment (stored only in a 0600 env file)") {
                    if let f = existingEnvFile, secrets.isEmpty {
                        Text("Existing env file kept: \(f). Values are never shown. Add rows below to replace all its contents.")
                            .font(.caption).foregroundStyle(.secondary)
                    }
                    ForEach($secrets) { $p in
                        HStack {
                            TextField("KEY", text: $p.key).frame(width: 180)
                            SecureField("value", text: $p.value)
                            Button { secrets.removeAll { $0.id == p.id } } label: { Image(systemName: "minus.circle") }
                                .buttonStyle(.borderless)
                        }
                    }
                    Button("Add secret") { secrets.append(EnvPair()) }
                    Text("Secrets are stored in a 0600 env file. The node trims leading and trailing whitespace of each line, so trailing spaces in a value are lost.")
                        .font(.caption).foregroundStyle(.secondary)
                }
                Section("Limits") {
                    TextField("Call timeout (e.g. 30s, empty = default)", text: $callTimeout)
                    TextField("Max concurrency (1-64, empty = default)", text: $concText)
                }
                Section("Tools") { toolsSection }
            }
            .formStyle(.grouped)
            Divider()
            footer
        }
    }

    private var toolsSection: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Button(discovering ? "Discovering…" : "Discover tools", action: discover)
                    .disabled(discovering || !probeIssues.isEmpty)
                if discovering { ProgressView().controlSize(.small) }
                Spacer()
                Button("Select all") { checked.formUnion(known.map(\.name)) }.disabled(known.isEmpty)
                Button("Select none") { checked.removeAll() }.disabled(known.isEmpty)
            }
            Text("Discovery starts the server once, lists its tools and never calls one. Secret values are passed through a temporary 0600 file that is deleted afterwards.")
                .font(.caption).foregroundStyle(.secondary)
            if let e = probeError { Text(e).foregroundStyle(.red).font(.callout).textSelection(.enabled) }
            ForEach(known) { t in
                Toggle(isOn: Binding(get: { checked.contains(t.name) }, set: { on in
                    if on { checked.insert(t.name) } else { checked.remove(t.name) }
                })) {
                    VStack(alignment: .leading) {
                        Text(t.name)
                        if !t.description.isEmpty { Text(t.description).font(.caption).foregroundStyle(.secondary).lineLimit(2) }
                    }
                }
            }
            HStack {
                TextField("Add tool name manually", text: $manualTool).onSubmit(addManual)
                Button("Add", action: addManual).disabled(manualTool.trimmingCharacters(in: .whitespaces).isEmpty)
            }
        }
    }

    private var footer: some View {
        VStack(alignment: .leading, spacing: 6) {
            ForEach(Array(issues.enumerated()), id: \.offset) { _, i in
                Label(i.message, systemImage: "exclamationmark.triangle").font(.caption).foregroundStyle(.orange)
            }
            if editing != nil && checked.isEmpty {
                Label("No tool is selected: this server will allow nothing until tools are added.", systemImage: "info.circle")
                    .font(.caption).foregroundStyle(.secondary)
            }
            if let e = saveError { Text(e).foregroundStyle(.red).font(.callout).textSelection(.enabled) }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                Button(saving ? "Saving…" : "Save…") { Task { await save() } }
                    .disabled(saving || !issues.isEmpty)
                    .keyboardShortcut(.defaultAction)
            }
        }
        .padding()
    }

    // MARK: Saved
    private func savedView(_ o: SaveOutcome) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            Label("Saved \"\(name)\"; mcp-node check passed.", systemImage: "checkmark.circle.fill").foregroundStyle(.green)
            Text("Backup of the previous config: \(o.backupPath)").font(.caption).textSelection(.enabled)
            if let p = o.envFilePath { Text("Secrets file (0600): \(p)").font(.caption).textSelection(.enabled) }
            Divider()
            Text("Restart node now?").bold()
            Text("The running node keeps the old config until it restarts.").font(.caption)
            HStack {
                Button("Restart node") {
                    Task {
                        await status.perform(.restart)
                        restartMessage = status.controlMessage ?? "Restart requested."
                    }
                }
                if let m = restartMessage { Text(m).font(.caption) }
            }
            Divider()
            Text("Next: import in gateway").bold()
            Text("New servers are imported disabled in the gateway. Run Check and enable them in the admin.").font(.caption)
            Button("Open gateway import") { if let u = model.settings.importURL { NSWorkspace.shared.open(u) } }
                .disabled(model.settings.importURL == nil)
            if model.settings.importURL == nil { Text("Set the admin import URL in Settings to enable this.").font(.caption).foregroundStyle(.secondary) }
            Spacer()
            HStack { Spacer(); Button("Done") { dismiss() }.keyboardShortcut(.defaultAction) }
        }
        .padding()
    }

    // MARK: Logic
    private func load() {
        guard !loaded else { return }
        loaded = true
        guard let n = editing, let d = model.document?.draft(for: n) else { return }
        originalDraft = d
        name = d.name; descriptionText = d.description; command = d.command
        argRows = d.args.map { ArgRow(value: $0) }
        envRows = d.plainEnv
        existingEnvFile = d.envFile
        callTimeout = d.callTimeout
        concText = d.maxConcurrency.map(String.init) ?? ""
        known = d.tools.map { DiscoveredTool(name: $0, description: "") }
        checked = Set(d.tools)
    }

    /// nil when the field is not a valid integer.
    private var parsedConcurrency: Int?? {
        let t = concText.trimmingCharacters(in: .whitespaces)
        if t.isEmpty { return .some(nil) }
        if let o = originalDraft?.maxConcurrency, String(o) == t { return .some(o) }
        if let v = Int(t) { return .some(v) }
        return nil
    }

    private var draft: ServerDraft {
        var d = ServerDraft()
        d.name = name.trimmingCharacters(in: .whitespaces)
        d.description = descriptionText
        d.command = command.trimmingCharacters(in: .whitespaces)
        d.args = argRows.map(\.value)
        d.plainEnv = envRows.filter { !($0.key.isEmpty && $0.value.isEmpty) }
        d.secretEnv = secrets.filter { !($0.key.isEmpty && $0.value.isEmpty) }
        d.envFile = existingEnvFile
        d.tools = known.map(\.name).filter { checked.contains($0) }
        d.callTimeout = callTimeout.trimmingCharacters(in: .whitespaces)
        if case .some(let v) = parsedConcurrency { d.maxConcurrency = v }
        return d
    }

    private var issues: [ValidationIssue] {
        var out = draft.validate(requireTools: editing == nil)
        if parsedConcurrency == nil { out.append(.init("max_concurrency", "Max concurrency must be a whole number")) }
        return out
    }

    private var probeIssues: [ValidationIssue] {
        draft.validate(requireTools: false).filter { ["command", "args", "env", "secrets", "env_file"].contains($0.field) }
    }

    private func chooseCommand() {
        let p = NSOpenPanel()
        p.canChooseFiles = true
        p.canChooseDirectories = false
        p.allowsMultipleSelection = false
        p.message = "Choose the server executable"
        if p.runModal() == .OK, let u = p.url { command = u.path }
    }

    private func addManual() {
        let t = manualTool.trimmingCharacters(in: .whitespaces)
        guard !t.isEmpty else { return }
        if !known.contains(where: { $0.name == t }) { known.append(DiscoveredTool(name: t, description: "")) }
        checked.insert(t)
        manualTool = ""
    }

    private func discover() {
        probeError = nil
        discovering = true
        let d = draft
        let runner = ProbeRunner(nodeBinary: model.binary.path)
        Task {
            let result: Result<[DiscoveredTool], Error> = await Task.detached { Result { try runner.probe(d) } }.value
            discovering = false
            switch result {
            case .success(let tools):
                if tools.isEmpty { probeError = "The server reported no tools." }
                let existing = Set(known.map(\.name))
                var merged = tools
                merged.append(contentsOf: known.filter { k in !tools.contains(where: { $0.name == k.name }) && existing.contains(k.name) })
                known = merged
            case .failure(let e):
                probeError = (e as? LocalizedError)?.errorDescription ?? "\(e)"
            }
        }
    }

    private func save() async {
        saveError = nil
        let d = draft
        let path = model.settings.effectiveConfigPath
        let isNew = editing == nil
        var info = "\(isNew ? "Add" : "Update") server \"\(d.name)\"\nCommand: \(d.command)\nTools: \(d.tools.count) (\(d.tools.prefix(6).joined(separator: ", "))\(d.tools.count > 6 ? ", …" : ""))"
        if d.hasNewSecrets { info += "\nSecrets: \(d.secretEnv.count) variable(s) written to a 0600 env file (values not shown)" }
        let warnings = ServerEditor.secretWarnings(d, configPath: path)
        if !warnings.isEmpty { info += "\n\nWARNING:\n" + warnings.joined(separator: "\n") }
        info += "\n\nA backup of config.json is made first, mcp-node check runs on the new config before it replaces the live one. Nothing is restarted yet."
        let alert = NSAlert()
        alert.messageText = "Save changes to config.json?"
        alert.informativeText = info
        alert.addButton(withTitle: warnings.isEmpty ? "Save" : "Save and replace")
        alert.addButton(withTitle: "Cancel")
        NSApp.activate()
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        let overwrite = !warnings.isEmpty
        saving = true
        let checker = model.checker
        let op: EditorOperation = isNew ? .add(d) : .edit(d)
        let result: Result<SaveOutcome, Error> = await Task.detached {
            Result { try ServerEditor.apply(op, configPath: path, checker: checker, overwriteSecrets: overwrite) }
        }.value
        saving = false
        switch result {
        case .success(let o):
            secrets = []
            saved = o
            model.reload()
        case .failure(let e):
            saveError = (e as? LocalizedError)?.errorDescription ?? "\(e)"
        }
    }
}
