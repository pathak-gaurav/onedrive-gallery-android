import Foundation
import Photos
import UIKit

typealias JSON = [String: Any]
struct Issue: LocalizedError {
    let errorDescription: String?
    init(_ text: String) { errorDescription = text }
}

enum Drive {
    static func initialize() throws {
        var dir = URL.applicationSupportDirectory.appending(path: "PrivateDrive", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true,
            attributes: [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication])
        var values = URLResourceValues()
        values.isExcludedFromBackup = true
        try dir.setResourceValues(values)
        var path = dir.path.utf8CString
        var cert = "".utf8CString
        let result = path.withUnsafeMutableBufferPointer { p in
            cert.withUnsafeMutableBufferPointer { c in GalleryInitialize(p.baseAddress, c.baseAddress) }
        }
        guard let result else { throw Issue("Cannot start OneDrive.") }
        defer { GalleryFree(result) }
        if result.pointee != 0 { throw Issue(String(cString: result)) }
    }

    static func call(_ operation: String, _ body: JSON = [:]) async throws -> JSON {
        let data = try JSONSerialization.data(withJSONObject: body)
        return try await Task.detached(priority: .userInitiated) { () throws -> JSON in
            var op = operation.utf8CString
            var json = String(decoding: data, as: UTF8.self).utf8CString
            let result = op.withUnsafeMutableBufferPointer { p in
                json.withUnsafeMutableBufferPointer { j in GalleryCall(p.baseAddress, j.baseAddress) }
            }
            guard let result else { throw Issue("OneDrive returned no result.") }
            defer { GalleryFree(result) }
            let response = Data(bytes: result, count: strlen(result))
            guard let object = try JSONSerialization.jsonObject(with: response) as? JSON else {
                throw Issue("Unexpected response from OneDrive.")
            }
            if let error = object["error"] as? String { throw Issue(error) }
            return object
        }.value
    }

    static func original(_ asset: PHAsset, operation: String, folder: String = "", expected: String = "", rename: Bool = false) async throws -> JSON {
        let kind: PHAssetResourceType = asset.mediaType == .video ? .video : .photo
        guard let resource = PHAssetResource.assetResources(for: asset).first(where: { $0.type == kind }) else {
            throw Issue("Original unavailable")
        }
        let temp = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: temp) }
        let options = PHAssetResourceRequestOptions()
        options.isNetworkAccessAllowed = false
        try await PHAssetResourceManager.default().writeData(for: resource, toFile: temp, options: options)
        let size = try temp.resourceValues(forKeys: [.fileSizeKey]).fileSize ?? 0
        guard size > 0 else { throw Issue("Empty file") }
        let fd = open(temp.path, O_RDONLY)
        guard fd >= 0 else { throw Issue("Cannot read original") }
        // The Go hash and upload operations take ownership of this file descriptor.
        var result = try await call(operation, ["fd": fd, "size": size, "hash": expected,
            "destination": folder, "name": resource.originalFilename, "conflictBehavior": rename ? "rename" : "fail"])
        result["name"] = resource.originalFilename
        result["size"] = size
        return result
    }

    static func assets() async -> [PHAsset] {
        await Task.detached {
            let options = PHFetchOptions()
            options.sortDescriptors = [NSSortDescriptor(key: "creationDate", ascending: false)]
            let collection = PHAsset.fetchAssets(with: options)
            var assets = [PHAsset]()
            collection.enumerateObjects { asset, _, _ in
                if asset.mediaType == .image || asset.mediaType == .video { assets.append(asset) }
            }
            return assets
        }.value
    }
}
