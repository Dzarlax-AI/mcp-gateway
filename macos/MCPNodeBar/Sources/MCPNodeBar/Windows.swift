import AppKit
import MCPNodeBarCore
import SwiftUI

struct LogsView: View {
    @ObservedObject var settings: SettingsStore
    @State private var files: [LogFile] = []
    @State private var selected: LogFile?
    @State private var text = ""

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Label("Child process stderr is not filtered and may contain secrets. Do not share this window.",
                  systemImage: "exclamationmark.triangle.fill")
                .foregroundStyle(.orange)
                .font(.callout)
            HStack {
                Picker("File", selection: $selected) {
                    ForEach(files) { Text($0.name).tag(Optional($0)) }
                }
                .frame(maxWidth: 360)
                Button("Refresh") { reload() }
            }
            if files.isEmpty {
                Text("No launchd.err.log or *.stderr.log found in \(settings.effectiveLogDir)")
                    .foregroundStyle(.secondary)
            }
            ScrollViewReader { proxy in
                ScrollView {
                    Text(text)
                        .font(.system(.caption, design: .monospaced))
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                    Color.clear.frame(height: 1).id("end")
                }
                .onChange(of: text) { _, _ in proxy.scrollTo("end", anchor: .bottom) }
            }
        }
        .padding()
        .frame(minWidth: 640, minHeight: 420)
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

    var body: some View {
        Form {
            Section("Node") {
                TextField("Config path", text: $settings.configPath, prompt: Text(SettingsDefaults.configPath))
                TextField("Status socket path (empty = off)", text: $settings.statusSocketPath)
                TextField("mcp-node binary (used by the server editor)", text: $settings.nodeBinaryPath, prompt: Text(SettingsDefaults.nodeBinaryPath))
                TextField("Log directory", text: $settings.logDir)
            }
            Section("launchd") {
                TextField("Label", text: $settings.launchdLabel)
                TextField("Plist path", text: $settings.plistPath)
            }
            Section("Gateway") {
                TextField("Admin import URL (empty = off)", text: $settings.gatewayImportURL)
            }
            Section("Launch at login") {
                Toggle("Launch at login", isOn: Binding(get: { login.isEnabled }, set: { login.set(enabled: $0) }))
                Text("Status: \(login.statusText)")
                if let e = login.errorText { Text("Error: \(e)").foregroundStyle(.red) }
                Button("Open Login Items settings") { SMAppServiceHelper.openSettings() }
            }
        }
        .formStyle(.grouped)
        .frame(width: 560)
        .padding()
        .onAppear { login.refresh() }
    }
}

enum SMAppServiceHelper {
    static func openSettings() {
        if let u = URL(string: "x-apple.systempreferences:com.apple.LoginItems-Settings.extension") {
            NSWorkspace.shared.open(u)
        }
    }
}
