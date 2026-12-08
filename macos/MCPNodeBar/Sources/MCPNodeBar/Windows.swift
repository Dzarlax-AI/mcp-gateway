import AppKit
import MCPNodeBarCore
import SwiftUI

struct LogsView: View {
    @ObservedObject var settings: SettingsStore
    @State private var files: [LogFile] = []
    @State private var selected: LogFile?
    @State private var text = ""

    var body: some View {
        ThemedWindow {
            VStack(alignment: .leading, spacing: 12) {
                Label("Child process stderr is not filtered and may contain secrets. Do not share this window.",
                      systemImage: "exclamationmark.triangle.fill")
                    .font(.callout)
                    .foregroundStyle(Theme.warn)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(RoundedRectangle(cornerRadius: 10).fill(Theme.warn.opacity(0.1)))
                HStack(spacing: 10) {
                    Picker("", selection: $selected) {
                        ForEach(files) { Text($0.name).tag(Optional($0)) }
                    }
                    .labelsHidden()
                    .frame(maxWidth: 320)
                    Button { reload() } label: { Label("Refresh", systemImage: "arrow.clockwise") }.buttonStyle(GhostButtonStyle())
                    Spacer()
                }
                if files.isEmpty {
                    Text("No launchd.err.log or *.stderr.log found in \(settings.effectiveLogDir)")
                        .foregroundStyle(Theme.secondary)
                }
                ScrollViewReader { proxy in
                    ScrollView {
                        Text(text)
                            .font(.system(.caption, design: .monospaced))
                            .foregroundStyle(Theme.text.opacity(0.9))
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(12)
                        Color.clear.frame(height: 1).id("end")
                    }
                    .background(RoundedRectangle(cornerRadius: 12).fill(Theme.field))
                    .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(Theme.cardBorder))
                    .onChange(of: text) { _, _ in proxy.scrollTo("end", anchor: .bottom) }
                }
            }
            .padding(20)
        }
        .frame(minWidth: 680, minHeight: 460)
        .onAppear { reload() }
        .onChange(of: selected) { _, _ in loadSelected() }
    }

    private func reload() {
        files = LogTail.availableFiles(in: settings.effectiveLogDir)
        if selected == nil || !files.contains(where: { $0 == selected }) { selected = files.first }
        loadSelected()
    }

    private func loadSelected() {
        guard let f = selected else { text = ""; return }
        text = LogTail.tail(path: f.path, maxLines: 500)
    }
}

struct SettingsView: View {
    @ObservedObject var settings: SettingsStore
    @ObservedObject var login: LoginItemModel
    @ObservedObject var status: StatusModel

    var body: some View {
        ThemedWindow {
            ScrollView {
                VStack(spacing: 16) {
                    header
                    Card(title: "Node", icon: "shippingbox") {
                        pathField("Config file", $settings.configPath, SettingsDefaults.configPath, settings.effectiveConfigPath, .file)
                        pathField("mcp-node binary", $settings.nodeBinaryPath, SettingsDefaults.nodeBinaryPath, settings.effectiveNodeBinaryPath, .executable)
                        pathField("Log directory", $settings.logDir, SettingsDefaults.logDir, settings.effectiveLogDir, .directory)
                        pathField("Status socket", $settings.statusSocketPath, "empty = off", settings.effectiveSocketPath, .socket)
                    }
                    Card(title: "launchd", icon: "gearshape.2") {
                        ThemedField(label: "Service label", text: $settings.launchdLabel, placeholder: SettingsDefaults.launchdLabel)
                        pathField("Plist", $settings.plistPath, SettingsDefaults.plistPath, settings.effectivePlistPath, .file)
                        binaryNote
                    }
                    Card(title: "Gateway", icon: "network") {
                        ThemedField(label: "Admin import URL", text: $settings.gatewayImportURL, placeholder: "empty = off",
                                    hint: settings.importURL == nil && !settings.gatewayImportURL.isEmpty ? "Not a valid https URL" : "Opened by \u{201C}Open gateway import\u{201D} after you add a server.",
                                    hintColor: settings.importURL == nil && !settings.gatewayImportURL.isEmpty ? Theme.error : Theme.secondary) {
                            IconButton(systemImage: "arrow.up.forward.app", help: "Open in browser") {
                                if let u = settings.importURL { NSWorkspace.shared.open(u) }
                            }.disabled(settings.importURL == nil)
                        }
                    }
                    Card(title: "General", icon: "switch.2") {
                        HStack {
                            VStack(alignment: .leading, spacing: 2) {
                                Text("Launch at login").font(.callout.weight(.medium))
                                Text(login.statusText).font(.caption).foregroundStyle(Theme.secondary)
                            }
                            Spacer()
                            Toggle("", isOn: Binding(get: { login.isEnabled }, set: { login.set(enabled: $0) }))
                                .toggleStyle(.switch).labelsHidden()
                        }
                        if let e = login.errorText { Text(e).font(.caption).foregroundStyle(Theme.error) }
                        Button("Open Login Items settings") { SMAppServiceHelper.openSettings() }.buttonStyle(GhostButtonStyle())
                    }
                    Text("Changes are saved automatically.").font(.caption).foregroundStyle(Theme.secondary)
                }
                .padding(20)
            }
        }
        .frame(width: 620, height: 720)
        .onAppear { login.refresh() }
    }

    private var header: some View {
        HStack(spacing: 14) {
            Image(nsImage: PlugGlyph.image(size: 30, color: NSColor(Color(hex: 0x04201C))))
                .frame(width: 52, height: 52)
                .background(RoundedRectangle(cornerRadius: 14).fill(
                    LinearGradient(colors: [Theme.accent, Theme.accentDeep], startPoint: .topLeading, endPoint: .bottomTrailing)))
            VStack(alignment: .leading, spacing: 3) {
                Text("mcp-node").font(.system(.title2, design: .rounded).weight(.bold))
                Text(subtitle).font(.callout).foregroundStyle(Theme.secondary).lineLimit(1)
            }
            Spacer()
            VStack(alignment: .trailing, spacing: 4) {
                StatusPill(text: Theme.title(for: status.state), color: Theme.color(for: status.state))
                if let started = status.snapshot?.startedAt {
                    Text("started \(NodeUptime.ago(started, now: Date()))").font(.caption).foregroundStyle(Theme.secondary)
                }
            }
        }
        .padding(16)
        .background(RoundedRectangle(cornerRadius: 16).fill(Theme.card))
        .overlay(RoundedRectangle(cornerRadius: 16).strokeBorder(Theme.cardBorder))
    }

    private var subtitle: String {
        guard let s = status.snapshot else { return status.lastError ?? "Status unavailable" }
        let tn = s.tailnet.map { $0.up ? ($0.fqdn ?? "tailnet up") : "tailnet down" } ?? "tailnet unknown"
        return "\(s.nodeName) \u{00B7} \(tn)"
    }

    @ViewBuilder private var binaryNote: some View {
        let r = NodeBinaryResolver.resolve(setting: settings.effectiveNodeBinaryPath, plistPath: settings.effectivePlistPath)
        if let w = r.warning {
            Label(w, systemImage: "exclamationmark.triangle.fill").font(.caption).foregroundStyle(Theme.warn)
        } else {
            Label("Check and Discover tools use \(r.path)", systemImage: "checkmark.seal").font(.caption).foregroundStyle(Theme.secondary)
        }
    }

    enum PathKind { case file, executable, directory, socket }

    private func pathField(_ label: String, _ text: Binding<String>, _ placeholder: String, _ resolved: String, _ kind: PathKind) -> some View {
        let (hint, color) = Self.check(resolved, kind, listening: status.snapshot != nil)
        return ThemedField(label: label, text: text, placeholder: placeholder, hint: hint, hintColor: color) {
            IconButton(systemImage: "folder", help: "Show in Finder") {
                let url = URL(fileURLWithPath: resolved)
                if FileManager.default.fileExists(atPath: resolved) { NSWorkspace.shared.activateFileViewerSelecting([url]) }
                else { NSWorkspace.shared.open(url.deletingLastPathComponent()) }
            }.disabled(resolved.isEmpty)
        }
    }

    /// Sockets are checked without following links (the status client refuses socket symlinks);
    /// files, binaries and directories follow links like the node and `NodeBinary.problem` do.
    /// `listening` is true only when the status socket answered, not when the file merely exists.
    static func check(_ path: String, _ kind: PathKind, listening: Bool = false) -> (String, Color) {
        if path.isEmpty { return (kind == .socket ? "Off: the menu shows no live status" : "Using the default", Theme.secondary) }
        var st = stat()
        let found = kind == .socket ? lstat(path, &st) == 0 : stat(path, &st) == 0
        guard found else { return ("\u{2717} Not found", Theme.error) }
        let t = st.st_mode & S_IFMT
        switch kind {
        case .file where t == S_IFREG: return ("\u{2713} Found", Theme.ok)
        case .executable where t == S_IFREG && st.st_mode & 0o111 != 0: return ("\u{2713} Executable", Theme.ok)
        case .directory where t == S_IFDIR: return ("\u{2713} Found", Theme.ok)
        case .socket where t == S_IFSOCK && listening: return ("\u{2713} Node is listening", Theme.ok)
        case .socket where t == S_IFSOCK: return ("Socket found, but the node does not answer", Theme.warn)
        default: return ("\u{2717} Exists but is not the expected kind", Theme.warn)
        }
    }
}

enum SMAppServiceHelper {
    static func openSettings() {
        if let u = URL(string: "x-apple.systempreferences:com.apple.LoginItems-Settings.extension") {
            NSWorkspace.shared.open(u)
        }
    }
}
