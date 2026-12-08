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
        ThemedWindow {
            VStack(alignment: .leading, spacing: 14) {
                header
                if let e = model.loadError { Banner(text: e, icon: "xmark.octagon.fill", color: Theme.error) }
                if let r = model.document?.readOnlyReason {
                    Banner(text: "Editing is disabled: \(r).", icon: "lock.fill", color: Theme.warn)
                }
                if let w = model.binary.warning { Banner(text: w, icon: "exclamationmark.triangle.fill", color: Theme.warn) }
                if let n = model.notice { Banner(text: n, icon: "info.circle.fill", color: Theme.accent) }
                ScrollView {
                    LazyVStack(spacing: 10) {
                        let servers = model.document?.servers ?? []
                        if servers.isEmpty && model.loadError == nil { emptyState }
                        ForEach(servers) { s in serverCard(s) }
                    }
                }
            }
            .padding(20)
        }
        .frame(minWidth: 640, minHeight: 460)
        .onAppear { model.reload() }
        .sheet(item: $target, onDismiss: { model.reload() }) { t in
            ServerEditorView(model: model, status: status, editing: t.editing)
        }
    }

    private var header: some View {
        HStack(spacing: 14) {
            Image(systemName: "server.rack")
                .font(.system(size: 22, weight: .semibold))
                .foregroundStyle(Color(hex: 0x04201C))
                .frame(width: 48, height: 48)
                .background(RoundedRectangle(cornerRadius: 13).fill(
                    LinearGradient(colors: [Theme.accent, Theme.accentDeep], startPoint: .topLeading, endPoint: .bottomTrailing)))
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 8) {
                    Text("Servers").font(.system(.title2, design: .rounded).weight(.bold))
                    if let n = model.document?.servers.count { Chip(text: "\(n)", color: Theme.accent) }
                }
                Text(model.settings.effectiveConfigPath).font(.system(.caption, design: .monospaced))
                    .foregroundStyle(Theme.secondary).lineLimit(1).truncationMode(.middle)
            }
            Spacer()
            Button { model.reload() } label: { Label("Reload", systemImage: "arrow.clockwise") }
                .buttonStyle(GhostButtonStyle())
            Button { target = EditorTarget(editing: nil) } label: { Label("Add server", systemImage: "plus") }
                .buttonStyle(AccentButtonStyle())
                .disabled(!canEdit || model.busy)
                .opacity(!canEdit || model.busy ? 0.5 : 1)
        }
    }

    private var emptyState: some View {
        VStack(spacing: 10) {
            Image(nsImage: PlugGlyph.image(size: 40, color: NSColor(Theme.secondary)))
            Text("No servers yet").font(.headline)
            Text("Add a local stdio MCP server, discover its tools, then import it in the gateway admin.")
                .font(.callout).foregroundStyle(Theme.secondary).multilineTextAlignment(.center)
        }
        .frame(maxWidth: .infinity)
        .padding(32)
        .background(RoundedRectangle(cornerRadius: 14).strokeBorder(Theme.cardBorder, style: StrokeStyle(lineWidth: 1, dash: [5])))
    }

    private func serverCard(_ s: ServerSummary) -> some View {
        let live = status.snapshot?.servers.first { $0.name == s.name }
        let selected = selection == s.name
        return HStack(alignment: .top, spacing: 12) {
            Circle().fill(liveColor(live)).frame(width: 10, height: 10)
                .shadow(color: liveColor(live).opacity(0.7), radius: 4)
                .padding(.top, 5)
            VStack(alignment: .leading, spacing: 6) {
                HStack(spacing: 8) {
                    Text(s.name).font(.headline)
                    Text(liveText(live)).font(.caption).foregroundStyle(Theme.secondary)
                }
                if !s.description.isEmpty {
                    Text(s.description).font(.callout).foregroundStyle(Theme.secondary).lineLimit(2)
                }
                HStack(spacing: 6) {
                    Chip(text: s.commandBasename, icon: "terminal")
                    Chip(text: "\(s.toolCount) tools", icon: "wrench.and.screwdriver", color: s.toolCount == 0 ? Theme.warn : Theme.accent)
                    if let l = live {
                        Chip(text: "\(l.callsTotal) calls", icon: "arrow.left.arrow.right")
                        if l.errorsTotal > 0 { Chip(text: "\(l.errorsTotal) errors", icon: "exclamationmark.triangle", color: Theme.error) }
                    }
                }
            }
            Spacer()
            HStack(spacing: 6) {
                IconButton(systemImage: "pencil", help: "Edit") { target = EditorTarget(editing: s.name) }
                    .disabled(!canEdit || model.busy)
                IconButton(systemImage: "trash", help: "Remove") { Task { await model.remove(s.name) } }
                    .disabled(!canEdit || model.busy)
            }
        }
        .padding(14)
        .background(RoundedRectangle(cornerRadius: 14).fill(Theme.card))
        .overlay(RoundedRectangle(cornerRadius: 14).strokeBorder(selected ? Theme.accent.opacity(0.7) : Theme.cardBorder))
        .contentShape(Rectangle())
        .onTapGesture(count: 2) { if canEdit && !model.busy { target = EditorTarget(editing: s.name) } }
        .onTapGesture { selection = s.name }
    }

    private func liveColor(_ l: StatusSnapshot.Server?) -> Color {
        guard let l else { return Theme.secondary }
        if l.inflight > 0 { return Theme.accent }
        return l.running ? Theme.ok : Theme.secondary
    }

    private func liveText(_ l: StatusSnapshot.Server?) -> String {
        guard let l else { return status.snapshot == nil ? "no live status" : "not loaded by the node" }
        if l.inflight > 0 { return "\(l.inflight) call(s) in flight" }
        if l.running { return "running" }
        if let u = l.lastUsed { return "idle \u{00B7} last used \(NodeUptime.ago(u, now: Date()))" }
        return "idle"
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
        ThemedWindow {
            if let saved { savedView(saved) } else { formView }
        }
        .frame(minWidth: 680, minHeight: 640)
        .onAppear(perform: load)
    }

    // MARK: Form
    private var formView: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                Image(systemName: editing == nil ? "plus.square.on.square" : "pencil.and.outline")
                    .font(.system(size: 18, weight: .semibold)).foregroundStyle(Theme.accent)
                Text(editing.map { "Edit \u{201C}\($0)\u{201D}" } ?? "Add server")
                    .font(.system(.title3, design: .rounded).weight(.bold))
                Spacer()
            }
            .padding(.horizontal, 20).padding(.vertical, 14)
            Divider().overlay(Theme.cardBorder)
            ScrollView {
                VStack(spacing: 14) {
                    Card(title: "Server", icon: "shippingbox") {
                        ThemedField(label: "Name", text: $name, placeholder: "e.g. steam",
                                    hint: editing != nil ? "The name cannot be changed: it is the gateway record\u{2019}s identity." : nil)
                            .disabled(editing != nil).opacity(editing != nil ? 0.7 : 1)
                        ThemedField(label: "Description", text: $descriptionText, placeholder: "Shown in the gateway admin")
                        ThemedField(label: "Command", text: $command, placeholder: "/absolute/path/to/server",
                                    hint: "Launchers that download code at run time (npx, pnpx, bunx, uvx, npm exec, pnpm dlx, yarn dlx) are refused.") {
                            Button("Choose\u{2026}", action: chooseCommand).buttonStyle(GhostButtonStyle())
                        }
                    }
                    Card(title: "Arguments", icon: "text.alignleft") {
                        Text("One row each; empty and multi-line values are kept as typed.").font(.caption).foregroundStyle(Theme.secondary)
                        ForEach($argRows) { $r in
                            HStack(spacing: 8) {
                                MiniField(placeholder: "argument", text: $r.value, multiline: true)
                                RemoveRowButton { argRows.removeAll { $0.id == r.id } }
                            }
                        }
                        AddRowButton(title: "Add argument") { argRows.append(ArgRow(value: "")) }
                    }
                    Card(title: "Environment", icon: "list.bullet.rectangle") {
                        Text("Stored in config.json; values are kept exactly, including spaces.").font(.caption).foregroundStyle(Theme.secondary)
                        ForEach($envRows) { $p in
                            HStack(spacing: 8) {
                                MiniField(placeholder: "KEY", text: $p.key).frame(width: 190)
                                MiniField(placeholder: "value", text: $p.value, multiline: true)
                                RemoveRowButton { envRows.removeAll { $0.id == p.id } }
                            }
                        }
                        AddRowButton(title: "Add variable") { envRows.append(EnvPair()) }
                    }
                    Card(title: "Secrets", icon: "key.horizontal") {
                        Text("Stored only in a 0600 env file, never in config.json. The node trims leading and trailing whitespace of each line.")
                            .font(.caption).foregroundStyle(Theme.secondary)
                        if let f = existingEnvFile, secrets.isEmpty {
                            Banner(text: "Existing env file kept: \(f). Values are never shown. Adding rows replaces all of its contents.",
                                   icon: "lock.doc", color: Theme.accent)
                        }
                        ForEach($secrets) { $p in
                            HStack(spacing: 8) {
                                MiniField(placeholder: "KEY", text: $p.key).frame(width: 190)
                                MiniField(placeholder: "value", text: $p.value, secure: true)
                                RemoveRowButton { secrets.removeAll { $0.id == p.id } }
                            }
                        }
                        AddRowButton(title: "Add secret") { secrets.append(EnvPair()) }
                    }
                    Card(title: "Limits", icon: "gauge.with.dots.needle.33percent") {
                        HStack(alignment: .top, spacing: 12) {
                            ThemedField(label: "Call timeout", text: $callTimeout, placeholder: "default", hint: "e.g. 30s")
                            ThemedField(label: "Max concurrency", text: $concText, placeholder: "default", hint: "1\u{2013}64")
                        }
                    }
                    Card(title: "Tools", icon: "wrench.and.screwdriver") { toolsSection }
                }
                .padding(20)
            }
            Divider().overlay(Theme.cardBorder)
            footer
        }
    }

    private var toolsSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 10) {
                Button(action: discover) {
                    HStack(spacing: 6) {
                        if discovering { ProgressView().controlSize(.small) } else { Image(systemName: "sparkle.magnifyingglass") }
                        Text(discovering ? "Discovering\u{2026}" : "Discover tools")
                    }
                }
                .buttonStyle(AccentButtonStyle())
                .disabled(discovering || !probeIssues.isEmpty)
                .opacity(discovering || !probeIssues.isEmpty ? 0.5 : 1)
                Spacer()
                if !known.isEmpty {
                    Text("\(checked.count) of \(known.count) selected").font(.caption).foregroundStyle(Theme.secondary)
                    Button("All") { checked.formUnion(known.map(\.name)) }.buttonStyle(GhostButtonStyle())
                    Button("None") { checked.removeAll() }.buttonStyle(GhostButtonStyle())
                }
            }
            Text("Discovery starts the server once, lists its tools and never calls one. Secrets go through a temporary 0600 file that is deleted afterwards.")
                .font(.caption).foregroundStyle(Theme.secondary)
            if let e = probeError { Banner(text: e, icon: "xmark.octagon.fill", color: Theme.error) }
            VStack(spacing: 6) {
                ForEach(known) { t in toolRow(t) }
            }
            HStack(spacing: 8) {
                MiniField(placeholder: "Add a tool name manually", text: $manualTool).onSubmit(addManual)
                Button("Add", action: addManual).buttonStyle(GhostButtonStyle())
                    .disabled(manualTool.trimmingCharacters(in: .whitespaces).isEmpty)
            }
        }
    }

    private func toolRow(_ t: DiscoveredTool) -> some View {
        let on = checked.contains(t.name)
        return Button {
            if on { checked.remove(t.name) } else { checked.insert(t.name) }
        } label: {
            HStack(alignment: .top, spacing: 10) {
                Image(systemName: on ? "checkmark.square.fill" : "square")
                    .font(.system(size: 16)).foregroundStyle(on ? Theme.accent : Theme.secondary)
                VStack(alignment: .leading, spacing: 2) {
                    Text(t.name).font(.system(.callout, design: .monospaced).weight(.medium)).foregroundStyle(Theme.text)
                    if !t.description.isEmpty {
                        Text(t.description).font(.caption).foregroundStyle(Theme.secondary).lineLimit(2).multilineTextAlignment(.leading)
                    }
                }
                Spacer()
            }
            .padding(10)
            .background(RoundedRectangle(cornerRadius: 10).fill(on ? Theme.accent.opacity(0.08) : Theme.field))
            .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(on ? Theme.accent.opacity(0.4) : Theme.cardBorder))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }

    private var footer: some View {
        VStack(alignment: .leading, spacing: 8) {
            ForEach(Array(issues.enumerated()), id: \.offset) { _, i in
                Label(i.message, systemImage: "exclamationmark.triangle").font(.caption).foregroundStyle(Theme.warn)
            }
            if editing != nil && checked.isEmpty {
                Label("No tool is selected: this server will allow nothing until tools are added.", systemImage: "info.circle")
                    .font(.caption).foregroundStyle(Theme.secondary)
            }
            if let e = saveError { Banner(text: e, icon: "xmark.octagon.fill", color: Theme.error) }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(GhostButtonStyle()).keyboardShortcut(.cancelAction)
                Button(saving ? "Saving\u{2026}" : "Save\u{2026}") { Task { await save() } }
                    .buttonStyle(AccentButtonStyle())
                    .disabled(saving || !issues.isEmpty)
                    .opacity(saving || !issues.isEmpty ? 0.5 : 1)
                    .keyboardShortcut(.defaultAction)
            }
        }
        .padding(.horizontal, 20).padding(.vertical, 14)
        .background(Theme.card)
    }

    // MARK: Saved
    private func savedView(_ o: SaveOutcome) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                HStack(spacing: 12) {
                    Image(systemName: "checkmark.circle.fill").font(.system(size: 34)).foregroundStyle(Theme.ok)
                    VStack(alignment: .leading, spacing: 2) {
                        Text("Saved \u{201C}\(name)\u{201D}").font(.system(.title3, design: .rounded).weight(.bold))
                        Text("mcp-node check passed on the new config.").font(.callout).foregroundStyle(Theme.secondary)
                    }
                }
                Card(title: "Files", icon: "doc.on.doc") {
                    VStack(alignment: .leading, spacing: 4) {
                        Text("Backup of the previous config").font(.caption).foregroundStyle(Theme.secondary)
                        Text(o.backupPath).font(.system(.caption, design: .monospaced)).textSelection(.enabled)
                    }
                    if let p = o.envFilePath {
                        VStack(alignment: .leading, spacing: 4) {
                            Text("Secrets file (0600)").font(.caption).foregroundStyle(Theme.secondary)
                            Text(p).font(.system(.caption, design: .monospaced)).textSelection(.enabled)
                        }
                    }
                }
                Card(title: "Step 1 \u{00B7} Restart the node", icon: "arrow.clockwise") {
                    Text("The running node keeps the old config until it restarts.").font(.callout).foregroundStyle(Theme.secondary)
                    HStack(spacing: 10) {
                        Button("Restart node") {
                            Task {
                                await status.perform(.restart)
                                restartMessage = status.controlMessage ?? "Restart requested."
                            }
                        }.buttonStyle(AccentButtonStyle())
                        if let m = restartMessage { Text(m).font(.caption).foregroundStyle(Theme.secondary) }
                    }
                }
                Card(title: "Step 2 \u{00B7} Import in the gateway", icon: "network") {
                    Text("New servers are imported disabled. Run Check and enable them in the admin.").font(.callout).foregroundStyle(Theme.secondary)
                    Button("Open gateway import") { if let u = model.settings.importURL { NSWorkspace.shared.open(u) } }
                        .buttonStyle(GhostButtonStyle())
                        .disabled(model.settings.importURL == nil)
                    if model.settings.importURL == nil {
                        Text("Set the admin import URL in Settings to enable this.").font(.caption).foregroundStyle(Theme.secondary)
                    }
                }
                HStack { Spacer(); Button("Done") { dismiss() }.buttonStyle(AccentButtonStyle()).keyboardShortcut(.defaultAction) }
            }
            .padding(24)
        }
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
