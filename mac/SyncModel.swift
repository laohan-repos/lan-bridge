import AppKit
import Darwin
import Foundation
import SwiftUI

struct Snapshot: Decodable {
    var id: String
    var hostname: String
    var addresses: [String]
    var devices: [Peer]
    var folders: [SharedFolder]
    var invites: [Invitation]
    var port: Int
    var pairing: PairStatus
    var listenError: String?
}

struct PairStatus: Decodable, Equatable {
    let phase: String
    let message: String
    let session: String?
}

struct Peer: Decodable, Identifiable {
    let deviceID: String
    let name: String
    let addresses: [String]
    let connected: Bool
    let address: String

    var id: String { deviceID }
    var label: String { name.isEmpty ? "对端设备" : name }
    var manualAddress: String {
        addresses.first(where: { $0.hasPrefix("tcp://") }).map { String($0.dropFirst(6)) } ?? ""
    }
}

struct SharedFolder: Decodable, Identifiable {
    let id: String
    let label: String
    let path: String
    let paused: Bool
    let state: String
    let remoteState: String
    let progress: Double
    let remotePercent: Double
    let files: Int
    let bytes: Int64
    let error: String?

    var name: String { label.isEmpty ? "共享文件夹" : label }
    var status: String {
        if paused { return "已暂停" }
        if error != nil || state == "error" { return "同步异常" }
        if state == "scanning" { return "扫描中" }
        if progress < 100 || state == "syncing" { return "正在接收" }
        switch remoteState {
        case "offline": return "等待设备上线"
        case "notSharing": return "等待对方接收"
        case "paused": return "对方已暂停"
        case "unshared": return "未共享"
        case "valid":
            if remotePercent < 100 { return "对方正在接收" }
            if state == "idle" { return "已同步" }
            return "检查中"
        default: return "检查中"
        }
    }

    var transferProgress: Double? {
        switch status {
        case "正在接收": return progress
        case "对方正在接收": return remotePercent
        default: return nil
        }
    }
}

struct Invitation: Decodable, Identifiable {
    let id: String
    let device: String
    let label: String
    var key: String { id + device }
    var name: String { label.isEmpty ? "共享文件夹" : label }
}

struct Input: Encodable {
    var id: String?
    var name: String?
    var address: String?
    var label: String?
    var path: String?
    var device: String?
    var paused: Bool?
    var password: String?
}

private struct Request: Encodable {
    let id: Int
    let operation: String
    let input: Input
}

private struct Response: Decodable {
    let id: Int
    let state: Snapshot?
    let error: String?
}

private struct SyncError: LocalizedError {
    let message: String
    var errorDescription: String? { message }
}

final class SyncBridge {
    private let queue = DispatchQueue(label: "local.lansync.bridge")
    private let process = Process()
    private let input = Pipe()
    private let output = Pipe()
    private var incoming = Data()
    private var sequence = 0
    private var started = false

    func connect(_ completion: @escaping (Result<Void, Error>) -> Void) {
        queue.async {
            let outcome = Result {
                let directory = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers", isDirectory: true)
                self.process.executableURL = directory.appendingPathComponent("lansync-service")
                self.process.arguments = Array(CommandLine.arguments.dropFirst()).filter {
                    $0.hasPrefix("--data=") || $0.hasPrefix("--sync-port=")
                }
                self.process.standardInput = self.input
                self.process.standardOutput = self.output
                self.process.standardError = FileHandle.nullDevice
                try self.process.run()
                self.started = true
                let ready = try self.readResponse()
                if let error = ready.error { throw SyncError(message: error) }
            }
            DispatchQueue.main.async { completion(outcome) }
        }
    }

    func request(_ operation: String, input: Input = Input(),
                 _ completion: @escaping (Result<Snapshot?, Error>) -> Void) {
        queue.async {
            let outcome = Result {
                guard self.started, self.process.isRunning else {
                    throw SyncError(message: "同步组件已停止，请重新打开应用。")
                }
                self.sequence += 1
                let request = Request(id: self.sequence, operation: operation, input: input)
                var encoded = try JSONEncoder().encode(request)
                encoded.append(10)
                try self.input.fileHandleForWriting.write(contentsOf: encoded)
                let response = try self.readResponse()
                if let error = response.error { throw SyncError(message: error) }
                guard response.id == request.id else {
                    throw SyncError(message: "同步组件响应顺序异常")
                }
                return response.state
            }
            DispatchQueue.main.async { completion(outcome) }
        }
    }

    private func readResponse() throws -> Response {
        let descriptor = output.fileHandleForReading.fileDescriptor
        let deadline = ProcessInfo.processInfo.systemUptime + 25
        var chunk = [UInt8](repeating: 0, count: 16_384)
        while true {
            if let end = incoming.firstIndex(of: 10) {
                let line = Data(incoming[..<end])
                incoming.removeSubrange(...end)
                return try JSONDecoder().decode(Response.self, from: line)
            }
            let remaining = deadline - ProcessInfo.processInfo.systemUptime
            guard remaining > 0 else {
                throw SyncError(message: "等待同步组件响应超时，请重新打开应用。")
            }
            var waiting = pollfd(fd: descriptor, events: Int16(POLLIN), revents: 0)
            let available = Darwin.poll(&waiting, 1, Int32(remaining * 1000))
            if available < 0 && errno == EINTR { continue }
            guard available > 0 else {
                throw SyncError(message: "无法读取同步组件的响应，请重新打开应用。")
            }
            let count = chunk.withUnsafeMutableBytes { buffer in
                Darwin.read(descriptor, buffer.baseAddress, buffer.count)
            }
            if count < 0 && errno == EINTR { continue }
            guard count > 0 else {
                throw SyncError(message: "同步组件已退出，请重新打开应用。")
            }
            incoming.append(contentsOf: chunk.prefix(count))
            guard incoming.count <= 8_388_608 else {
                throw SyncError(message: "同步组件返回的数据过大")
            }
        }
    }

    func close(_ completion: @escaping () -> Void) {
        queue.async {
            if self.started {
                try? self.input.fileHandleForWriting.close()
                self.process.waitUntilExit()
            }
            DispatchQueue.main.async(execute: completion)
        }
    }
}

final class SyncModel: ObservableObject {
    static let shared = SyncModel()
    let bridge = SyncBridge()
    @Published var snapshot: Snapshot?
    @Published var message = "正在启动同步组件…"
    @Published var startupError: String?
    @Published var working = false
    private var connected = false
    private var connecting = false
    private var refreshing = false

    func start() {
        guard !connected, !connecting else { return }
        connecting = true
        bridge.connect { result in
            self.connecting = false
            switch result {
            case .success:
                self.connected = true
                self.message = ""
                self.refresh()
            case .failure(let error):
                self.startupError = error.localizedDescription
                self.message = ""
            }
        }
    }

    func refresh() {
        guard connected, !refreshing, !working else { return }
        refreshing = true
        bridge.request("state") { result in
            self.refreshing = false
            switch result {
            case .success(let state): self.snapshot = state
            case .failure(let error): self.message = error.localizedDescription
            }
        }
    }

    func perform(_ operation: String, input: Input = Input(),
                 message: String = "", _ completion: ((String?) -> Void)? = nil) {
        guard connected, !working else { return }
        working = true
        bridge.request(operation, input: input) { result in
            self.working = false
            switch result {
            case .success:
                self.message = message
                completion?(nil)
                self.refresh()
            case .failure(let error):
                let detail = error.localizedDescription
                if let completion { completion(detail) }
                else { self.message = detail }
            }
        }
    }
}
