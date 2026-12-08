// swift-tools-version:5.9
import PackageDescription

let package = Package(
    name: "MCPNodeBar",
    platforms: [.macOS(.v14)],
    products: [
        .executable(name: "MCPNodeBar", targets: ["MCPNodeBar"]),
    ],
    targets: [
        .target(name: "MCPNodeBarCore"),
        .executableTarget(name: "MCPNodeBar", dependencies: ["MCPNodeBarCore"]),
        .testTarget(name: "MCPNodeBarCoreTests", dependencies: ["MCPNodeBarCore"]),
    ]
)
