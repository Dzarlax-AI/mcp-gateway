import AppKit
import MCPNodeBarCore
import SwiftUI

/// The app's own look for its windows: a dark slate console with a teal accent.
/// The menu bar menu stays native; only windows use this theme.
enum Theme {
    static let background = Color(hex: 0x0E1420)
    static let card = Color(hex: 0x161E2E)
    static let cardBorder = Color(hex: 0x243047)
    static let field = Color(hex: 0x0B111B)
    static let text = Color(hex: 0xE6EDF7)
    static let secondary = Color(hex: 0x8A97AD)
    static let accent = Color(hex: 0x2DD4BF)
    static let accentDeep = Color(hex: 0x0F766E)
    static let ok = Color(hex: 0x34D399)
    static let warn = Color(hex: 0xFBBF24)
    static let error = Color(hex: 0xF87171)

    static func color(for state: NodeState) -> Color {
        switch state {
        case .running: return ok
        case .degraded: return warn
        case .stopped: return error
        case .socketDisabled: return secondary
        }
    }

    static func title(for state: NodeState) -> String {
        switch state {
        case .running: return "Running"
        case .degraded: return "Degraded"
        case .stopped: return "Stopped"
        case .socketDisabled: return "No status socket"
        }
    }
}

extension Color {
    init(hex: UInt32) {
        self.init(.sRGB, red: Double((hex >> 16) & 0xFF) / 255, green: Double((hex >> 8) & 0xFF) / 255,
                  blue: Double(hex & 0xFF) / 255, opacity: 1)
    }
}

/// The plug glyph, drawn as one path so the menu bar icon and the window header match.
enum PlugGlyph {
    /// Path in a 18x18 box (y up), plug pointing to the upper right.
    static func path(in rect: NSRect) -> NSBezierPath {
        let p = NSBezierPath()
        p.appendRoundedRect(NSRect(x: 4.6, y: 6.6, width: 8.8, height: 5.6), xRadius: 2, yRadius: 2)
        p.appendRect(NSRect(x: 6.3, y: 12.0, width: 1.5, height: 3.9))
        p.appendRect(NSRect(x: 10.2, y: 12.0, width: 1.5, height: 3.9))
        p.appendRect(NSRect(x: 7.7, y: 4.4, width: 2.6, height: 2.4))
        p.appendRoundedRect(NSRect(x: 8.25, y: 1.2, width: 1.5, height: 3.6), xRadius: 0.75, yRadius: 0.75)
        var t = AffineTransform()
        t.translate(x: rect.midX, y: rect.midY)
        t.scale(rect.width / 18)
        t.rotate(byDegrees: -45)
        t.translate(x: -9, y: -9)
        p.transform(using: t)
        return p
    }

    /// Menu bar image: glyph in the menu bar's label color plus a colored status dot.
    /// Drawn on demand so the glyph follows the menu bar's light or dark appearance.
    static func menuBarImage(dot: NSColor?, description: String) -> NSImage {
        let size = NSSize(width: 18, height: 18)
        let img = NSImage(size: size, flipped: false) { rect in
            NSColor.labelColor.setFill()
            path(in: rect).fill()
            if let dot {
                let ring = NSBezierPath(ovalIn: NSRect(x: 10.6, y: 0.4, width: 7.2, height: 7.2))
                NSGraphicsContext.current?.compositingOperation = .destinationOut
                NSColor.black.setFill()
                ring.fill()
                NSGraphicsContext.current?.compositingOperation = .sourceOver
                dot.setFill()
                NSBezierPath(ovalIn: NSRect(x: 11.8, y: 1.6, width: 4.8, height: 4.8)).fill()
            }
            return true
        }
        img.isTemplate = false
        img.accessibilityDescription = description
        return img
    }

    /// Large glyph for window headers.
    static func image(size: CGFloat, color: NSColor) -> NSImage {
        NSImage(size: NSSize(width: size, height: size), flipped: false) { rect in
            color.setFill()
            path(in: rect).fill()
            return true
        }
    }
}

// MARK: - Building blocks

struct ThemedWindow<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        ZStack {
            Theme.background.ignoresSafeArea()
            content
        }
        .preferredColorScheme(.dark)
        .tint(Theme.accent)
        .foregroundStyle(Theme.text)
    }
}

struct Card<Content: View>: View {
    let title: String
    let icon: String
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack(spacing: 8) {
                Image(systemName: icon).foregroundStyle(Theme.accent)
                Text(title.uppercased()).font(.caption.weight(.semibold)).tracking(1.2).foregroundStyle(Theme.secondary)
            }
            content
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 14).fill(Theme.card))
        .overlay(RoundedRectangle(cornerRadius: 14).strokeBorder(Theme.cardBorder))
    }
}

struct StatusPill: View {
    let text: String
    let color: Color
    var body: some View {
        HStack(spacing: 6) {
            Circle().fill(color).frame(width: 8, height: 8).shadow(color: color.opacity(0.8), radius: 4)
            Text(text).font(.callout.weight(.semibold))
        }
        .padding(.horizontal, 12).padding(.vertical, 6)
        .background(Capsule().fill(color.opacity(0.14)))
        .overlay(Capsule().strokeBorder(color.opacity(0.35)))
    }
}

/// A dark, monospaced input with a caption above it.
struct ThemedField<Trailing: View>: View {
    let label: String
    @Binding var text: String
    var placeholder: String = ""
    var hint: String? = nil
    var hintColor: Color = Theme.secondary
    @ViewBuilder var trailing: Trailing

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(label).font(.callout.weight(.medium))
            HStack(spacing: 8) {
                TextField("", text: $text, prompt: Text(placeholder).foregroundStyle(Theme.secondary.opacity(0.6)))
                    .textFieldStyle(.plain)
                    .font(.system(.callout, design: .monospaced))
                    .padding(.horizontal, 10).padding(.vertical, 8)
                    .background(RoundedRectangle(cornerRadius: 8).fill(Theme.field))
                    .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.cardBorder))
                trailing
            }
            if let hint { Text(hint).font(.caption).foregroundStyle(hintColor) }
        }
    }
}

extension ThemedField where Trailing == EmptyView {
    init(label: String, text: Binding<String>, placeholder: String = "", hint: String? = nil, hintColor: Color = Theme.secondary) {
        self.init(label: label, text: text, placeholder: placeholder, hint: hint, hintColor: hintColor) { EmptyView() }
    }
}

struct IconButton: View {
    let systemImage: String
    let help: String
    let action: () -> Void
    var body: some View {
        Button(action: action) {
            Image(systemName: systemImage)
                .frame(width: 30, height: 30)
                .background(RoundedRectangle(cornerRadius: 8).fill(Theme.field))
                .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.cardBorder))
        }
        .buttonStyle(.plain)
        .help(help)
    }
}

struct AccentButtonStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.callout.weight(.semibold))
            .padding(.horizontal, 14).padding(.vertical, 7)
            .background(RoundedRectangle(cornerRadius: 8).fill(Theme.accent.opacity(configuration.isPressed ? 0.7 : 1)))
            .foregroundStyle(Color(hex: 0x04201C))
    }
}

struct GhostButtonStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.callout.weight(.medium))
            .padding(.horizontal, 14).padding(.vertical, 7)
            .background(RoundedRectangle(cornerRadius: 8).fill(Theme.field.opacity(configuration.isPressed ? 0.6 : 1)))
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.cardBorder))
    }
}

/// Compact dark input for table-like rows (arguments, env, secrets).
struct MiniField: View {
    let placeholder: String
    @Binding var text: String
    var secure = false
    var multiline = false
    var monospaced = true

    var body: some View {
        Group {
            if secure {
                SecureField("", text: $text, prompt: prompt)
            } else if multiline {
                TextField("", text: $text, prompt: prompt, axis: .vertical)
            } else {
                TextField("", text: $text, prompt: prompt)
            }
        }
        .textFieldStyle(.plain)
        .font(monospaced ? .system(.callout, design: .monospaced) : .callout)
        .padding(.horizontal, 10).padding(.vertical, 7)
        .background(RoundedRectangle(cornerRadius: 8).fill(Theme.field))
        .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.cardBorder))
    }

    private var prompt: Text { Text(placeholder).foregroundStyle(Theme.secondary.opacity(0.6)) }
}

struct Chip: View {
    let text: String
    var icon: String? = nil
    var color: Color = Theme.secondary
    var body: some View {
        HStack(spacing: 4) {
            if let icon { Image(systemName: icon) }
            Text(text)
        }
        .font(.caption.weight(.medium))
        .padding(.horizontal, 8).padding(.vertical, 3)
        .background(Capsule().fill(color.opacity(0.14)))
        .foregroundStyle(color)
    }
}

struct Banner: View {
    let text: String
    let icon: String
    let color: Color
    var body: some View {
        Label(text, systemImage: icon)
            .font(.callout)
            .foregroundStyle(color)
            .textSelection(.enabled)
            .padding(10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(RoundedRectangle(cornerRadius: 10).fill(color.opacity(0.1)))
            .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(color.opacity(0.25)))
    }
}

struct RemoveRowButton: View {
    let action: () -> Void
    var body: some View {
        Button(action: action) {
            Image(systemName: "xmark").font(.caption.weight(.bold)).foregroundStyle(Theme.secondary)
                .frame(width: 28, height: 28)
                .background(RoundedRectangle(cornerRadius: 8).fill(Theme.field))
        }
        .buttonStyle(.plain)
        .help("Remove")
    }
}

struct AddRowButton: View {
    let title: String
    let action: () -> Void
    var body: some View {
        Button(action: action) { Label(title, systemImage: "plus") }
            .buttonStyle(.plain)
            .font(.callout.weight(.medium))
            .foregroundStyle(Theme.accent)
    }
}
