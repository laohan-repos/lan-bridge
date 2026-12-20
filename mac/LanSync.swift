import AppKit
import SwiftUI

@main
struct LanSyncApp: App {
    @NSApplicationDelegateAdaptor(DesktopDelegate.self) private var delegate
    @StateObject private var model = SyncModel.shared

    var body: some Scene {
        WindowGroup("局域同步") {
            WorkspaceView(model: model)
                .frame(minWidth: 810, idealWidth: 990, minHeight: 560, idealHeight: 665)
        }
        .commands {
            CommandGroup(replacing: .newItem) {}
        }
    }
}

final class DesktopDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.activate(ignoringOtherApps: true)
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        SyncModel.shared.bridge.close { sender.reply(toApplicationShouldTerminate: true) }
        return .terminateLater
    }
}

enum Editor: Identifiable {
    case device(Peer?)
    case folder
    case receive(Invitation)

    var id: String {
        switch self {
        case .device(let peer): return peer?.id ?? "new-device"
        case .folder: return "new-folder"
        case .receive(let invite): return invite.key
        }
    }

    var title: String {
        switch self {
        case .device(let peer): return peer == nil ? "添加设备" : "编辑设备"
        case .folder: return "添加同步文件夹"
        case .receive: return "接收文件夹"
        }
    }
}

struct Removal: Identifiable {
    let id: String
    let route: String
    let title: String
    let detail: String
}

private let accent = Color(red: 0.08, green: 0.43, blue: 0.34)

struct WorkspaceView: View {
    @ObservedObject var model: SyncModel
    @State private var editor: Editor?
    @State private var removal: Removal?
    private let refreshTimer = Timer.publish(every: 2.5, on: .main, in: .common).autoconnect()

    var body: some View {
        VStack(spacing: 0) {
            ScrollView {
                VStack(alignment: .leading, spacing: 21) {
                    header
                    if let error = model.startupError {
                        Label(error, systemImage: "exclamationmark.triangle").foregroundColor(.red)
                    } else if let state = model.snapshot {
                        identity(state)
                        if let error = state.listenError {
                            Label(error, systemImage: "exclamationmark.triangle").foregroundColor(.red)
                        }
                        if !state.invites.isEmpty { invitations(state) }
                        HStack(alignment: .top, spacing: 16) {
                            folders(state).frame(maxWidth: .infinity, alignment: .topLeading)
                                .layoutPriority(1)
                            devices(state).frame(minWidth: 260, idealWidth: 310, maxWidth: 340, alignment: .topLeading)
                        }
                    } else {
                        ProgressView().frame(maxWidth: .infinity, minHeight: 205)
                    }
                }
                .padding(25)
            }
            Divider()
            HStack {
                Text(model.message.isEmpty ? "局域网直连" : model.message)
                    .lineLimit(2)
                Spacer()
                Text("局域同步 v0.2.0")
            }
            .font(.caption)
            .foregroundColor(.secondary)
            .padding(.horizontal, 25)
            .padding(.vertical, 10)
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .tint(accent)
        .onAppear { model.start() }
        .onReceive(refreshTimer) { _ in model.refresh() }
        .sheet(item: $editor) { form in
            EditorView(model: model, editor: form)
        }
        .alert(item: $removal) { action in
            Alert(title: Text(action.title), message: Text(action.detail),
                  primaryButton: .destructive(Text("确认"), action: {
                      model.perform(action.route, input: Input(id: action.id), message: "已更新同步配置")
                  }),
                  secondaryButton: .cancel(Text("取消")))
        }
    }

    private var header: some View {
        HStack {
            Image(systemName: "arrow.left.arrow.right")
                .font(.system(size: 23, weight: .semibold))
                .foregroundColor(accent)
                .frame(width: 44, height: 44)
                .background(accent.opacity(0.12), in: RoundedRectangle(cornerRadius: 11))
            Text("同步工作台")
                .font(.system(size: 30, weight: .semibold))
                .accessibilityAddTraits(.isHeader)
            Spacer()
            Button {
                model.perform("scan", message: "已完成本地扫描")
            } label: {
                Label("立即扫描", systemImage: "arrow.clockwise")
            }
            .disabled(model.working || model.snapshot?.folders.isEmpty != false)
        }
    }

    private func identity(_ state: Snapshot) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Label("本机设备", systemImage: "desktopcomputer")
                    .font(.subheadline.weight(.semibold))
                Spacer()
                Text(state.addresses.map { "\($0):\(state.port)" }.joined(separator: "  ·  "))
                    .font(.system(.caption, design: .monospaced))
                    .lineLimit(2)
            }
            .foregroundColor(.white.opacity(0.8))
            Text(state.hostname.isEmpty ? "这台电脑" : state.hostname)
                .font(.title2.weight(.semibold))
                .foregroundColor(.white)
                .lineLimit(2)
            HStack(alignment: .center, spacing: 10) {
                Text("设备码").foregroundColor(.white.opacity(0.8))
                Text(state.id)
                    .font(.system(.caption, design: .monospaced))
                    .foregroundColor(.white)
                    .textSelection(.enabled)
                    .lineLimit(2)
                Spacer()
                Button("复制设备码") {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(state.id, forType: .string)
                    model.message = "已复制本机设备码"
                }
                .controlSize(.regular)
            }
        }
        .padding(17)
        .background(Color(red: 0.08, green: 0.23, blue: 0.19), in: RoundedRectangle(cornerRadius: 12))
        .accessibilityElement(children: .contain)
    }

    private func invitations(_ state: Snapshot) -> some View {
        VStack(alignment: .leading, spacing: 9) {
            Text("待接收的文件夹").font(.headline)
            ForEach(state.invites, id: \.key) { invite in
                HStack {
                    Label(invite.name, systemImage: "tray.and.arrow.down")
                    Text(state.devices.first(where: { $0.id == invite.device })?.label ?? invite.device.prefix(7).description)
                        .foregroundColor(.secondary)
                    Spacer()
                    Button("选择位置并接收") { editor = .receive(invite) }
                }
                .padding(12)
                .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 9))
            }
        }
    }

    private func folders(_ state: Snapshot) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("同步文件夹").font(.headline)
                Spacer()
                Button {
                    editor = .folder
                } label: {
                    Label("添加文件夹", systemImage: "plus")
                }
                .buttonStyle(.borderedProminent)
                .disabled(state.devices.isEmpty)
            }
            if state.folders.isEmpty {
                empty(symbol: "folder", title: "还没有同步文件夹",
                      caption: state.devices.isEmpty ? "先添加另一台设备" : "选择共享目录，或接收对方的邀请")
            }
            ForEach(state.folders) { folder in
                VStack(alignment: .leading, spacing: 7) {
                    HStack {
                        Label(folder.name, systemImage: "folder")
                            .font(.headline)
                        Spacer()
                        badge(folder.status, active: folder.status == "已同步", error: folder.error != nil)
                    }
                    Text(folder.path).font(.caption).lineLimit(2)
                        .foregroundColor(.secondary).textSelection(.enabled)
                    if let progress = folder.transferProgress {
                        ProgressView(value: max(0, min(100, progress)), total: 100)
                    }
                    Text("\(folder.files) 个文件 · \(ByteCountFormatter.string(fromByteCount: folder.bytes, countStyle: .file))")
                        .font(.caption).foregroundColor(.secondary)
                    if let error = folder.error { Text(error).font(.caption).foregroundColor(.red) }
                    HStack {
                        Button("打开") { model.perform("folder/open", input: Input(id: folder.id)) }
                        Button("历史版本") { model.perform("folder/versions", input: Input(id: folder.id)) }
                        Button(folder.paused ? "恢复" : "暂停") {
                            model.perform("folder/pause", input: Input(id: folder.id, paused: !folder.paused))
                        }
                        Spacer()
                        Button("停止同步") {
                            removal = Removal(id: folder.id, route: "folder/remove",
                                              title: "停止同步「\(folder.name)」？",
                                              detail: "两台电脑上的现有文件会保留。")
                        }
                    }
                    .controlSize(.small)
                    .disabled(model.working)
                }
                .padding(12)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
            }
        }
    }

    private func devices(_ state: Snapshot) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("连接的设备").font(.headline)
                Spacer()
                Button {
                    editor = .device(nil)
                } label: {
                    Label("添加设备", systemImage: "plus")
                }
            }
            if state.devices.isEmpty {
                empty(symbol: "laptopcomputer", title: "还没有配对设备",
                      caption: "在两台电脑上互相添加设备码")
            }
            ForEach(state.devices) { peer in
                VStack(alignment: .leading, spacing: 7) {
                    HStack {
                        Label(peer.label, systemImage: "laptopcomputer").font(.headline)
                        Spacer()
                        badge(peer.connected ? "已连接" : "未连接", active: peer.connected)
                    }
                    Text(peer.address.isEmpty ? peer.id.prefix(7).description : peer.address)
                        .font(.system(.caption, design: .monospaced)).foregroundColor(.secondary)
                    HStack {
                        Button("编辑") { editor = .device(peer) }
                        Button("移除") {
                            removal = Removal(id: peer.id, route: "device/remove",
                                              title: "移除「\(peer.label)」？",
                                              detail: "已共享的文件夹会停止与这台设备同步。")
                        }
                    }
                    .controlSize(.small)
                    .disabled(model.working)
                }
                .padding(12)
                .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
            }
        }
    }

    private func badge(_ label: String, active: Bool = false, error: Bool = false) -> some View {
        let color: Color = error ? .red : active ? accent : .secondary
        return Text(label).font(.caption).foregroundColor(color)
            .padding(.horizontal, 8).padding(.vertical, 4)
            .background(color.opacity(0.12), in: Capsule())
            .fixedSize()
    }

    private func empty(symbol: String, title: String, caption: String) -> some View {
        VStack(spacing: 8) {
            Image(systemName: symbol).font(.title2).foregroundColor(accent)
            Text(title).font(.subheadline.weight(.semibold))
            Text(caption).font(.caption).foregroundColor(.secondary)
        }
        .multilineTextAlignment(.center)
        .frame(maxWidth: .infinity, minHeight: 140)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 9))
    }
}
