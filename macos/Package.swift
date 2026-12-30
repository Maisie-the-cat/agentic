// swift-tools-version: 5.9
import PackageDescription

// Native macOS (Apple silicon first) SwiftUI client for the agentic
// server. A plain SwiftPM package — no Xcode project to keep in sync —
// so CI can build and test it with `swift build` / `swift test` on a
// macOS runner, and `build-app.sh` can wrap the release executable in
// a double-clickable Agentic.app bundle. The app also opens directly
// in Xcode (File > Open this folder) for development.
//
// macOS 14 is the floor: NavigationSplitView, Swift Charts, the
// modern file importer/exporter and two-parameter onChange all need
// it. Apple silicon is the target architecture (CI builds arm64
// explicitly); nothing here is Intel-incompatible in principle.
let package = Package(
    name: "AgenticMac",
    platforms: [
        .macOS(.v14)
    ],
    products: [
        .library(name: "AgenticCore", targets: ["AgenticCore"]),
        .executable(name: "AgenticMac", targets: ["AgenticMac"]),
    ],
    targets: [
        // Models, API client, Keychain storage and formatting.
        // Foundation/Security only, no SwiftUI, so it is unit-testable
        // without a UI.
        .target(name: "AgenticCore"),
        .executableTarget(
            name: "AgenticMac",
            dependencies: ["AgenticCore"]
        ),
        .testTarget(
            name: "AgenticCoreTests",
            dependencies: ["AgenticCore"]
        ),
    ]
)
