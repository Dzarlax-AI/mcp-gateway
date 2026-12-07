import AppKit
import MCPNodeBarCore
import ServiceManagement
import SwiftUI

@MainActor
final class StatusModel: ObservableObject {
    let settings: SettingsStore
    @Published private(set) var snapshot: StatusSnapshot?
    @Published private(set) var state: NodeState = .socketDisabled
    @Published private(set) var lastError: String?
    @Published private(set) var controlMessage: String?

    private var menuOpen = false
    private var lastPoll = Date.distantPast
    private var generation = 0
    private var task: Task<Void, Never>?
    private var observers: [NSObjectProtocol] = []

    init(settings: SettingsStore) {
        self.settings = settings
        let nc = NotificationCenter.default
        observers.append(nc.addObserver(forName: NSMenu.didBeginTrackingNotification, object: nil, queue: .main) { [weak self] _ in
            Task { @MainActor in
                self?.menuOpen = true
                await self?.refresh()
            }
        })
        observers.append(nc.addObserver(forName: NSMenu.didEndTrackingNotification, object: nil, queue: .main) { [weak self] _ in
            Task { @MainActor in self?.menuOpen = false }
        })
        task = Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { return }
                let due = Date().timeIntervalSince(self.lastPoll) >= PollSchedule.interval(menuOpen: self.menuOpen)
                if due { await self.refresh() }
                try? await Task.sleep(nanoseconds: 1_000_000_000)
            }
        }
    }

    func refresh() async {
        lastPoll = Date()
        generation += 1
        let gen = generation
        let path = settings.effectiveSocketPath
        guard !path.isEmpty else {
            snapshot = nil; lastError = nil; state = .socketDisabled
            return
        }
        let result: Result<StatusSnapshot, Error>
        do {
            result = .success(try await StatusClient(socketPath: path).fetch())
        } catch {
            result = .failure(error)
        }
        // A newer refresh or a changed socket setting supersedes this result.
        guard gen == generation, path == settings.effectiveSocketPath else { return }
        switch result {
        case .success(let s):
            snapshot = s; lastError = nil
        case .failure(let error):
            snapshot = nil
            lastError = (error as? LocalizedError)?.errorDescription ?? "\(error)"
        }
        state = StateDeriver.derive(socketConfigured: true, snapshot: snapshot, now: Date())
    }

    func perform(_ action: NodeAction) async {
        if action == .stop {
            let alert = NSAlert()
            alert.messageText = "Stop mcp-node?"
            alert.informativeText = "The gateway will lose its local MCP servers until the node is started again."
            alert.addButton(withTitle: "Stop")
            alert.addButton(withTitle: "Cancel")
            NSApp.activate()
            guard alert.runModal() == .alertFirstButtonReturn else { return }
        }
        do {
            let cmd = try NodeControl.command(for: action, uid: getuid(), label: settings.effectiveLabel,
                                              plistPath: settings.effectivePlistPath)
            let r = await NodeControl.run(cmd)
            controlMessage = r.exitCode == 0 ? nil : "launchctl exit \(r.exitCode): \(r.output)"
        } catch {
            controlMessage = (error as? LocalizedError)?.errorDescription ?? "\(error)"
        }
        try? await Task.sleep(nanoseconds: 1_000_000_000)
        await refresh()
    }
}

@MainActor
final class LoginItemModel: ObservableObject {
    @Published private(set) var status: SMAppService.Status = SMAppService.mainApp.status
    @Published private(set) var errorText: String?

    var isEnabled: Bool { status == .enabled }

    var statusText: String {
        switch status {
        case .enabled: return "enabled"
        case .notRegistered: return "not registered"
        case .requiresApproval: return "requires approval in System Settings"
        case .notFound: return "not found (install the app in /Applications?)"
        @unknown default: return "unknown"
        }
    }

    func set(enabled: Bool) {
        do {
            if enabled { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() }
            errorText = nil
        } catch {
            errorText = error.localizedDescription
        }
        status = SMAppService.mainApp.status
    }

    func refresh() { status = SMAppService.mainApp.status }
}
