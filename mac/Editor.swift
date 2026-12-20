import AppKit
import SwiftUI

struct EditorView: View {
    @ObservedObject var model: SyncModel
    let editor: Editor
    @Environment(\.dismiss) private var dismiss
    @State private var code = ""
    @State private var name = ""
    @State private var address = ""
    @State private var path = ""
    @State private var target = ""
    @State private var error: String?
    @State private var password = ""
    @State private var waiting = false
    @State private var previousSession: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(editor.title).font(.title2.weight(.semibold))
            switch editor {
            case .pair:
                Text("在两台电脑上输入同一个密码。")
                SecureField("配对密码（6 至 64 个字符）", text: $password)
                    .accessibilityLabel("配对密码")
                    .disabled(waiting)
                if waiting {
                    HStack(spacing: 9) {
                        ProgressView().controlSize(.small)
                        Text(model.snapshot?.pairing.phase == "waiting"
                             ? model.snapshot?.pairing.message ?? "正在等待另一台电脑…"
                             : "正在等待另一台电脑…")
                    }
                    .font(.callout)
                }
            case .device(let peer):
                input("对端设备码", "粘贴另一台电脑的完整设备码", text: $code)
                    .disabled(peer != nil)
                input("设备名称", "例如 Windows", text: $name)
                input("局域网地址（可选）", "例如 192.168.1.20:46282", text: $address)
                Text("请在两台电脑上互相添加设备码。")
                    .font(.caption).foregroundColor(.secondary)
            case .folder:
                input("文件夹名称", "例如 项目文件", text: $name)
                Picker("共享给", selection: $target) {
                    ForEach(model.snapshot?.devices ?? []) { peer in
                        Text(peer.label).tag(peer.id)
                    }
                }
                folderPath
            case .receive(let invite):
                Text(invite.name).foregroundColor(.secondary)
                folderPath
            }
            if let error { Text(error).font(.callout).foregroundColor(.red) }
            HStack {
                Spacer()
                Button("取消") { cancel() }
                    .keyboardShortcut(.cancelAction)
                    .disabled(model.working)
                Button(editor.id == "password-pair" ? "开始配对" : "保存") { save() }
                    .keyboardShortcut(.defaultAction)
                    .disabled(model.working || waiting)
            }
        }
        .padding(22)
        .frame(width: 465)
        .onAppear {
            switch editor {
            case .pair: break
            case .device(let peer):
                code = peer?.id ?? ""
                name = peer?.label ?? ""
                address = peer?.manualAddress ?? ""
            case .folder:
                target = model.snapshot?.devices.first?.id ?? ""
            case .receive(let invite):
                target = invite.device
            }
        }
        .interactiveDismissDisabled(waiting || model.working)
        .onChange(of: model.snapshot?.pairing) { status in
            guard waiting, let status, status.session != previousSession else { return }
            if status.phase == "paired" {
                waiting = false
                model.message = status.message
                dismiss()
            } else if status.phase == "expired" {
                waiting = false
                error = status.message
            }
        }
    }

    private var folderPath: some View {
        VStack(alignment: .leading, spacing: 7) {
            Text("本机文件夹").font(.subheadline.weight(.semibold))
            HStack {
                TextField("输入完整路径", text: $path).accessibilityLabel("本机文件夹")
                Button("浏览…") {
                    let picker = NSOpenPanel()
                    picker.title = "选择要同步的本机文件夹"
                    picker.canChooseDirectories = true
                    picker.canChooseFiles = false
                    picker.canCreateDirectories = true
                    picker.allowsMultipleSelection = false
                    if picker.runModal() == .OK, let url = picker.url { path = url.path }
                }
            }
            Text("添加、修改和删除会双向同步。首次接收时可以选择空文件夹。")
                .font(.caption).foregroundColor(.secondary)
        }
    }

    private func input(_ title: String, _ placeholder: String, text: Binding<String>) -> some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(title).font(.subheadline.weight(.semibold))
            TextField(placeholder, text: text).accessibilityLabel(title)
        }
    }

    private func save() {
        error = nil
        let route: String
        let data: Input
        switch editor {
        case .pair:
            previousSession = model.snapshot?.pairing.session
            model.perform("pair/start", input: Input(password: password)) { result in
                if let result { error = result }
                else {
                    password = ""
                    waiting = true
                }
            }
            return
        case .device:
            route = "device/save"
            data = Input(id: code, name: name, address: address)
        case .folder:
            route = "folder/add"
            data = Input(label: name, path: path, device: target)
        case .receive(let invite):
            route = "folder/accept"
            data = Input(id: invite.id, path: path, device: invite.device)
        }
        model.perform(route, input: data, message: "已保存") { result in
            if let result { error = result }
            else { dismiss() }
        }
    }

    private func cancel() {
        if waiting {
            model.perform("pair/cancel") { _ in dismiss() }
        } else {
            dismiss()
        }
    }
}
