import AppKit

private struct CreationError: LocalizedError {
    let message: String
    var errorDescription: String? { message }
}

private func createFile(using helper: URL, in folder: URL, name: String, package: String) throws {
    let process = Process()
    let errors = Pipe()
    process.executableURL = helper
    process.arguments = ["-open", "-dir", folder.path, "-package", package, "--", name]
    process.standardOutput = FileHandle.nullDevice
    process.standardError = errors
    try process.run()
    let output = errors.fileHandleForReading.readDataToEndOfFile()
    process.waitUntilExit()

    guard process.terminationStatus == 0 else {
        let detail = String(decoding: output, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
        if detail.hasPrefix("already exists:") {
            throw CreationError(message: "Файл с таким именем уже есть. Введи другое имя.")
        }
        if detail.hasPrefix("multiple Go packages") {
            throw CreationError(message: "В папке несколько Go-пакетов. Укажи package вручную.")
        }
        throw CreationError(message: detail.isEmpty ? "Не удалось создать файл." : detail)
    }
}

@MainActor
private func chooseFolder(startingAt folder: URL) -> URL? {
    let picker = NSOpenPanel()
    picker.directoryURL = folder
    picker.canChooseFiles = false
    picker.canChooseDirectories = true
    picker.allowsMultipleSelection = false
    picker.prompt = "Выбрать"
    return picker.runModal() == .OK ? picker.url : nil
}

@MainActor
private func prompt(using helper: URL, startingAt directory: URL) {
    var folder = directory
    var name = ""
    var package = ""
    var error: String?

    while true {
        let dialog = NSAlert()
        dialog.messageText = "Новый Go-файл"
        dialog.informativeText = (folder.path as NSString).abbreviatingWithTildeInPath
        dialog.icon = NSImage(systemSymbolName: "doc.badge.plus", accessibilityDescription: nil)
        dialog.addButton(withTitle: "Создать")
        dialog.addButton(withTitle: "Отмена").keyEquivalent = "\u{1b}"
        dialog.addButton(withTitle: "Папка…").keyEquivalent = ""

        let nameField = NSTextField(string: name)
        nameField.placeholderString = "Имя файла, например handler.go"
        nameField.setAccessibilityLabel("Имя файла")
        let packageField = NSTextField(string: package)
        packageField.placeholderString = "package определяется автоматически"
        packageField.setAccessibilityLabel("Имя пакета")

        let fields = NSStackView(views: [nameField, packageField])
        fields.orientation = .vertical
        fields.alignment = .leading
        fields.spacing = 8
        nameField.widthAnchor.constraint(equalToConstant: 320).isActive = true
        packageField.widthAnchor.constraint(equalTo: nameField.widthAnchor).isActive = true
        if let error {
            let label = NSTextField(wrappingLabelWithString: error)
            label.textColor = .systemRed
            label.widthAnchor.constraint(equalTo: nameField.widthAnchor).isActive = true
            fields.addArrangedSubview(label)
        }
        fields.frame = NSRect(origin: .zero, size: fields.fittingSize)
        dialog.accessoryView = fields
        dialog.layout()
        dialog.window.initialFirstResponder = nameField
        dialog.window.makeFirstResponder(nameField)

        let button = dialog.runModal()
        dialog.window.makeFirstResponder(nil)
        name = nameField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
        package = packageField.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)

        switch button {
        case .alertFirstButtonReturn:
            guard !name.isEmpty else {
                error = "Введи имя будущего файла."
                continue
            }
            do {
                try createFile(using: helper, in: folder, name: name, package: package)
                return
            } catch let failure {
                error = failure.localizedDescription
            }
        case .alertThirdButtonReturn:
            if let picked = chooseFolder(startingAt: folder) {
                folder = picked
                error = nil
            }
        default:
            return
        }
    }
}

@main
private struct NewGoFile {
    @MainActor
    static func main() {
        let directory = CommandLine.arguments.dropFirst().first { $0.hasPrefix("/") }
        let folder = directory.map { URL(fileURLWithPath: $0, isDirectory: true).standardizedFileURL }
            ?? FileManager.default.homeDirectoryForCurrentUser
        let helper = Bundle.main.bundleURL.deletingLastPathComponent().appendingPathComponent("zed-go")
        let previousApplication = NSWorkspace.shared.frontmostApplication
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        app.finishLaunching()
        app.activate()
        prompt(using: helper, startingAt: folder)
        if app.isActive, let previousApplication, previousApplication != .current {
            app.yieldActivation(to: previousApplication)
            previousApplication.activate()
        }
    }
}
