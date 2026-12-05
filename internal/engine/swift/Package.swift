// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "Engine",
    platforms: [.macOS(.v13), .iOS(.v17)],
    products: [.library(name: "Engine", type: .dynamic, targets: ["Engine"])],
    dependencies: [],
    targets: [
        .target(name: "Engine"),
    ],
    swiftLanguageModes: [.v5]
)
