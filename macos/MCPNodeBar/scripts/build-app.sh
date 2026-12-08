#!/bin/bash
# Builds MCPNodeBar.app into ../build/ (ad-hoc signed, local use only).
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="0.1.0"
swift build -c release
BIN="$(swift build -c release --show-bin-path)/MCPNodeBar"
APP="build/MCPNodeBar.app"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$BIN" "$APP/Contents/MacOS/MCPNodeBar"
cat > "$APP/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleIdentifier</key><string>dev.local.mcpnodebar</string>
  <key>CFBundleName</key><string>MCPNodeBar</string>
  <key>CFBundleDisplayName</key><string>MCP Node Bar</string>
  <key>CFBundleExecutable</key><string>MCPNodeBar</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>${VERSION}</string>
  <key>CFBundleVersion</key><string>${VERSION}</string>
  <key>LSMinimumSystemVersion</key><string>14.0</string>
  <key>LSUIElement</key><true/>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
PLIST
plutil -lint "$APP/Contents/Info.plist" >/dev/null
codesign --force -s - "$APP"
codesign --verify --verbose=1 "$APP"
echo "Built $(pwd)/$APP"
