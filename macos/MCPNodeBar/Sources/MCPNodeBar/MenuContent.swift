import AppKit
import MCPNodeBarCore
import ServiceManagement
import SwiftUI

enum Fmt {
    static func time(_ d: Date) -> String { d.formatted(date: .omitted, time: .standard) }
}

struct MenuContent: View {
    @ObservedObject var model: StatusModel
    @ObservedObject var login: LoginItemModel
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        if let s = model.snapshot {
            Text("mcp-node · \(s.nodeName)")
            Text(tailnetLine(s))
            if let line = NodeUptime.startedLine(s.startedAt, now: Date()) { Text(line) }
        } else {
            Text("mcp-node · \(stateTitle)")
            if let e = model.lastError { Text(e) }
        }
        if let m = model.controlMessage { Text(m) }
        Divider()
        if let s = model.snapshot {
            if s.servers.isEmpty { Text("No servers") }
            ForEach(s.servers, id: \.name) { srv in Text(serverLine(srv, s)) }
            Divider()
            Menu("Recent calls") {
                let calls = Array(s.recentCalls.sorted { $0.at > $1.at }.prefix(20))
                if calls.isEmpty { Text(NodeUptime.emptyHistory(s.startedAt, now: Date())) }
                ForEach(Array(calls.enumerated()), id: \.offset) { _, c in
                    Text("\(Fmt.time(c.at))  \(c.server).\(c.tool)  \(c.status)  \(c.ms) ms")
                }
            }
            Menu("Errors") {
                let errs = Array(StateDeriver.errorItems(s).prefix(20))
                // The node keeps only the last 100 calls and 50 events, so an empty list proves
                // nothing about errors older than that.
                if errs.isEmpty { Text("No errors in recent history") }
                ForEach(Array(errs.enumerated()), id: \.offset) { _, e in
                    Text("\(Fmt.time(e.at))  \(e.server ?? "-")  \(e.summary)")
                }
            }
            Divider()
        }
        Button("Servers…") { open("servers") }
        Button("Logs…") { open("logs") }
        Button("Settings…") { open("settings") }
        Divider()
        Button("Restart node") { Task { await model.perform(.restart) } }
        Button("Start") { Task { await model.perform(.start) } }
        Button("Stop…") { Task { await model.perform(.stop) } }
        Divider()
        Button("Open gateway import") {
            if let u = model.settings.importURL { NSWorkspace.shared.open(u) }
        }.disabled(model.settings.importURL == nil)
        Toggle("Launch at login", isOn: Binding(get: { login.isEnabled }, set: { login.set(enabled: $0) }))
        if let e = login.errorText { Text("Login item: \(e)") }
        if login.status == .requiresApproval {
            Text("Login item: requires approval")
            Button("Open Login Items settings…") { SMAppService.openSystemSettingsLoginItems() }
        }
        Divider()
        Button("Quit") { NSApplication.shared.terminate(nil) }.keyboardShortcut("q")
    }

    private var stateTitle: String {
        switch model.state {
        case .socketDisabled: return "status socket not configured"
        case .stopped: return "stopped or unreachable"
        case .degraded: return "degraded"
        case .running: return "running"
        }
    }

    private func tailnetLine(_ s: StatusSnapshot) -> String {
        guard let t = s.tailnet else { return "Tailnet: unknown" }
        return "Tailnet: \(t.up ? "up" : "down")" + (t.fqdn.map { " · \($0)" } ?? "")
    }

    private func serverLine(_ srv: StatusSnapshot.Server, _ s: StatusSnapshot) -> String {
        let run = srv.running ? (srv.inflight > 0 ? "running (\(srv.inflight) in flight)" : "idle (running)") : "idle"
        let err = StateDeriver.lastError(for: srv.name, in: s).map { "\($0.summary) \(Fmt.time($0.at))" } ?? "—"
        return "\(srv.name)  \(run) · \(srv.callsTotal) calls · last error: \(err)"
    }

    private func open(_ id: String) {
        openWindow(id: id)
        NSApp.activate()
    }
}

struct MenuBarIcon: View {
    let state: NodeState
    var body: some View {
        Image(nsImage: Self.image(for: state))
    }

    static func label(for state: NodeState) -> String {
        switch state {
        case .running: return "running"
        case .degraded: return "degraded"
        case .stopped: return "stopped or unreachable"
        case .socketDisabled: return "status socket not configured"
        }
    }

    static func image(for state: NodeState) -> NSImage {
        let dot: NSColor? = switch state {
        case .running: .systemGreen
        case .degraded: .systemYellow
        case .stopped: .systemRed
        case .socketDisabled: nil
        }
        return PlugGlyph.menuBarImage(dot: dot, description: "mcp-node: \(label(for: state))")
    }

}
