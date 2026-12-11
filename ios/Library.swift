import SwiftUI
import Photos

struct Photo: Identifiable {
    let asset: PHAsset
    let name, hash, state: String
    let size: Int
    var id: String { asset.localIdentifier }
}
struct Entry: Decodable, Identifiable {
    let id, name: String
    var path: String?
    var webUrl: String?
    var size: Int?
}
struct Copies: Decodable, Identifiable {
    let id: String
    let files: [Entry]
    let savings: Int
}
func decode<T: Decodable>(_ value: Any, as type: T.Type) throws -> T {
    try JSONDecoder().decode(type, from: JSONSerialization.data(withJSONObject: value))
}
func bytes(_ value: Int) -> String {
    ByteCountFormatter.string(fromByteCount: Int64(value), countStyle: .file)
}

@MainActor final class Library: ObservableObject {
    @Published var signInURL: URL?
    @Published var connected = false
    @Published var busy = false
    @Published var progress = ""
    @Published var alert: String?
    @Published var photos: [Photo] = []
    @Published var selected = Set<String>()
    @Published var destination = ""
    @Published var rename = false
    @Published var groups: [Copies] = []
    @Published var revision = ""
    @Published var scope: [Entry] = []
    @Published var recycle = Set<String>()
    @Published var retry = Set<String>()
    @Published var finished = false
    private var stopped = false
    private var initialized = false

    func run(_ action: @escaping @MainActor () async throws -> Void) {
        guard !busy else { return }
        busy = true
        stopped = false
        progress = "Starting…"
        Task {
            defer { busy = false; progress = "" }
            do {
                if !initialized { try Drive.initialize(); initialized = true }
                _ = try await Drive.call("resetCancel")
                try await action()
            } catch { alert = stopped ? "Stopped. Refresh before continuing." : error.localizedDescription }
        }
    }
    func stop() {
        stopped = true
        progress = "Stopping…"
        Task { _ = try? await Drive.call("cancel") }
    }
    func login() async throws {
        progress = "Finish Microsoft sign-in in Safari, then return here."
        _ = try await Drive.call("login")
        defer { signInURL = nil }
        var opened = false
        for _ in 0..<600 {
            if stopped { throw CancellationError() }
            let status = try await Drive.call("status")
            guard let login = status["login"] as? JSON else { throw Issue("No login status") }
            if login["status"] as? String == "complete" { connected = true; return }
            if let error = login["error"] as? String { throw Issue(error) }
            if !opened, let address = login["url"] as? String, let url = URL(string: address),
               ["localhost","127.0.0.1"].contains(url.host ?? ""), url.scheme == "http" {
                opened = true
                signInURL = url
            }
            try await Task.sleep(for: .milliseconds(500))
        }
        throw Issue("Sign-in timed out. Please try again.")
    }
    func compare(refresh: Bool = true) async throws {
        let access = await PHPhotoLibrary.requestAuthorization(for: .readWrite)
        guard access == .authorized || access == .limited else { throw Issue("Allow Photos access in Settings.") }
        finished = false
        selected.removeAll()
        photos.removeAll()
        if refresh {
            progress = "Checking OneDrive…"
            _ = try await Drive.call("scan", ["mode":"all"])
        }
        let assets = await Drive.assets()
        var skipped = 0
        for (i, asset) in assets.enumerated() {
            if stopped { throw CancellationError() }
            progress = "Checking \(i+1) of \(assets.count)"
            do {
                let original = try await Drive.original(asset, operation: "hash")
                guard let hash = original["hash"] as? String, let size = original["size"] as? Int,
                      let name = original["name"] as? String else { throw Issue("Missing metadata") }
                let match = try await Drive.call("match", ["hash":hash,"size":size])
                let state = match["status"] as? String ?? "unknown"
                photos.append(Photo(asset:asset,name:name,hash:hash,state:state,size:size))
            } catch { skipped += 1 }
        }
        finished = true
        let missing = Set(photos.filter { $0.state == "missing" }.map(\.id))
        retry.formIntersection(missing)
        selected = retry
        if skipped > 0 || access == .limited {
            alert = (access == .limited ? "Only permitted photos were checked. " : "") +
                "\(skipped) unavailable or cloud-only originals skipped."
        }
    }
    func upload() async throws {
        let batch = photos.filter { selected.contains($0.id) && $0.state == "missing" }
        let folder = destination, copy = rename
        progress = "Rechecking OneDrive…"
        _ = try await Drive.call("scan", ["mode":"all"])
        retry = Set(batch.map(\.id))
        var failures = [String]()
        var uploaded = 0, skipped = 0
        for (i, photo) in batch.enumerated() {
            if stopped { break }
            progress = "Uploading \(i+1) of \(batch.count)"
            do {
                let result = try await Drive.original(photo.asset, operation:"upload",folder:folder,expected:photo.hash,rename:copy)
                switch result["status"] as? String {
                case "uploaded": uploaded += 1
                case "skipped": skipped += 1
                default: throw Issue("Check this upload in OneDrive.")
                }
                retry.remove(photo.id)
            } catch { failures.append(photo.name + " · " + error.localizedDescription) }
        }
        finished = false
        selected.removeAll()
        if !stopped { try await compare() }
        alert = "\(uploaded) uploaded · \(skipped) already backed up. " +
            (stopped ? "Stopped. Compare again." : "Failed items still missing are selected for retry.") +
            "\n" + failures.prefix(4).joined(separator:"\n") + (alert ?? "")
    }
    func scan(_ path: [Entry]) async throws {
        progress = "Looking for duplicates…"
        revision = ""
        groups.removeAll()
        recycle.removeAll()
        scope = path
        let response = try await Drive.call("scan", ["mode":path.isEmpty ? "all":"folder",
            "folderId":path.last?.id ?? "", "folderPath":path.map(\.name).joined(separator:"/")])
        guard let report = response["report"] as? JSON, let token = report["revision"] as? String else {
            throw Issue("Incomplete scan")
        }
        groups = try decode(report["groups"] ?? [], as:[Copies].self)
        revision = token
    }
    func removeCopies() async throws {
        progress = "Verifying copies…"
        let request: JSON = ["mode":scope.isEmpty ? "all":"folder","revision":revision,"ids":Array(recycle)]
        revision = ""
        finished = false
        photos.removeAll()
        selected.removeAll()
        do { _ = try await Drive.call("delete", request) }
        catch { alert = error.localizedDescription }
        try await scan(scope)
    }
}
