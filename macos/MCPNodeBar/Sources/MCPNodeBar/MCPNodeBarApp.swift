import MCPNodeBarCore
import SwiftUI

@main
struct MCPNodeBarApp: App {
    @StateObject private var settings: SettingsStore
    @StateObject private var model: StatusModel
    @StateObject private var login = LoginItemModel()

    init() {
        ProbeRunner.cleanStaleTempDirs()
        let s = SettingsStore()
        _settings = StateObject(wrappedValue: s)
        _model = StateObject(wrappedValue: StatusModel(settings: s))
    }

    var body: some Scene {
        MenuBarExtra {
            MenuContent(model: model, login: login)
        } label: {
            MenuBarIcon(state: model.state)
        }
        .menuBarExtraStyle(.menu)

        Window("mcp-node logs", id: "logs") {
            LogsView(settings: settings)
        }
        .windowStyle(.hiddenTitleBar)
        Window("mcp-node servers", id: "servers") {
            ServersView(settings: settings, status: model)
        }
        .windowStyle(.hiddenTitleBar)
        Window("mcp-node settings", id: "settings") {
            SettingsView(settings: settings, login: login, status: model)
        }
        .windowStyle(.hiddenTitleBar)
        .windowResizability(.contentSize)
    }
}
