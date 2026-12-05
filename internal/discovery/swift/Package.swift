// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "Discovery",
    platforms: [.macOS(.v13), .iOS(.v17)],
    products: [.library(name: "Discovery", type: .dynamic, targets: ["Discovery"])],
    dependencies: [],
    targets: [
        .target(name: "Discovery"),
    ],
    swiftLanguageModes: [.v5]
)
