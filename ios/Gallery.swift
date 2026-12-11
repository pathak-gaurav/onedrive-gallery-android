import SwiftUI
import Photos
import SafariServices
import AVKit

@main struct GalleryApp: App {
    @StateObject private var model = Library()
    var body: some Scene { WindowGroup { GalleryView().environmentObject(model) } }
}

struct Browser: UIViewControllerRepresentable {
    let url: URL
    func makeUIViewController(context: Context) -> SFSafariViewController { SFSafariViewController(url:url) }
    func updateUIViewController(_ view: SFSafariViewController, context: Context) {}
}
struct GalleryView: View {
    @EnvironmentObject var model: Library
    @State private var started = false
    var body: some View {
        VStack(spacing:0) {
            if model.busy {
                HStack {
                    ProgressView()
                    Text(model.progress).font(.subheadline)
                    Spacer()
                    Button("Stop") { model.stop() }
                }.padding().background(.thinMaterial)
            }
            if model.connected {
                TabView {
                    PhotosView().tabItem { Label("Library", systemImage:"photo.on.rectangle") }
                    DuplicateView().tabItem { Label("Duplicates",systemImage:"square.on.square") }
                    NavigationStack {
                        List {
                            Section("OneDrive") {
                                Label("Connected on this device", systemImage:"checkmark.icloud")
                                Button("Reconnect Microsoft account") {
                                    model.run {
                                        model.connected = false
                                        model.photos = []; model.groups = []; model.scope = []; model.revision = ""
                                        model.destination = ""; model.selected = []; model.recycle = []; model.retry = []
                                        model.finished = false
                                        try await model.login()
                                    }
                                }.disabled(model.busy)
                            }
                            Section("Photos") {
                                Link("Manage access",destination:URL(string:UIApplication.openSettingsURLString)!)
                                Text("Original photos and videos only. Live Photos include the still original only. Edited versions and paired motion are excluded. Cloud-only originals are skipped.")
                            }
                            Section("About") {
                                Text("OneDrive Gallery · 0.1")
                                NavigationLink("Open source licenses") {
                                    ScrollView {
                                        Text(licenses).font(.caption).padding().textSelection(.enabled)
                                    }
                                }
                            }
                        }.navigationTitle("Settings")
                    }.tabItem { Label("Settings",systemImage:"gearshape") }
                }
            } else {
                ContentUnavailableView {
                    Label("OneDrive Gallery",systemImage:"photo.stack")
                } description: {
                    Text("Compare your library with OneDrive and find duplicate files.")
                } actions: {
                    Button("Sign in with Microsoft") { model.run { try await model.login() } }
                        .buttonStyle(.borderedProminent).disabled(model.busy)
                    Text("Microsoft sign-in uses Rclone.").font(.caption)
                }
            }
        }
        .task {
            guard !started else { return }
            started = true
            model.run {
                let status = try await Drive.call("status")
                model.connected = status["signedIn"] as? Bool == true
            }
        }
        .sheet(isPresented:Binding(get:{model.signInURL != nil},set:{if !$0 { model.signInURL = nil }})) {
            if let url = model.signInURL { Browser(url:url) }
        }
        .alert("OneDrive Gallery",isPresented:Binding(get:{model.alert != nil},set:{if !$0 {model.alert=nil}})) {
            Button("OK") { model.alert = nil }
        } message: { Text(model.alert ?? "") }
    }
    var licenses: String {
        guard let url = Bundle.main.url(forResource:"licenses",withExtension:"html"),
              let data = try? Data(contentsOf:url),
              let text = try? NSAttributedString(data:data,options:[.documentType:NSAttributedString.DocumentType.html],documentAttributes:nil).string else {return "Unavailable"}
        return text.components(separatedBy:"Open source notices").last ?? text
    }
}

struct FolderPicker: View {
    @Environment(\.dismiss) var dismiss
    @State private var path = [Entry]()
    @State private var folders = [Entry]()
    @State private var failure: String?
    @State private var loading = true
    let choose: ([Entry]) -> Void
    var body: some View {
        NavigationStack {
            List {
                if !path.isEmpty {
                    Button("Up one level",systemImage:"arrow.up") { path.removeLast() }
                    Text(path.map(\.name).joined(separator:" / ")).font(.footnote)
                }
                if loading { ProgressView() }
                else if let failure { Text(failure) }
                else if folders.isEmpty { Text("No subfolders") }
                else {
                    ForEach(folders) { folder in
                        Button(folder.name,systemImage:"folder") { path.append(folder) }
                    }
                }
            }.navigationTitle(path.last?.name ?? "OneDrive").navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement:.cancellationAction) { Button("Cancel"){ dismiss() } }
                ToolbarItem(placement:.confirmationAction) {
                    Button("Use folder"){ choose(path); dismiss() }.disabled(loading || failure != nil)
                }
            }
            .task(id:path.last?.id) {
                loading = true; failure = nil
                do {
                    let data = try await Drive.call("folders",["id":path.last?.id ?? ""])
                    guard !Task.isCancelled else { return }
                    folders = try decode(data["folders"] ?? [],as:[Entry].self)
                } catch { if Task.isCancelled {return}; failure = error.localizedDescription }
                loading = false
            }
        }
    }
}

struct Thumbnail: View {
    let photo: Photo
    @State private var image: UIImage?
    @State private var request: PHImageRequestID?
    var body: some View {
        Color.secondary.opacity(0.12).aspectRatio(1,contentMode:.fit)
            .overlay {
                if let image { Image(uiImage:image).resizable().scaledToFill() }
                else { Image(systemName:"photo") }
            }.clipped()
            .onAppear {
                request = PHImageManager.default().requestImage(for:photo.asset,targetSize:CGSize(width:440,height:440),contentMode:.aspectFill,options:nil) { img,_ in
                    if let img { image = img }
                }
            }.onDisappear {
                if let request { PHImageManager.default().cancelImageRequest(request) }
                image = nil
            }
    }
}

struct PhotoPreview: View {
    @Environment(\.dismiss) var dismiss
    let photo: Photo
    @State private var image: UIImage?
    @State private var player: AVPlayer?
    @State private var unavailable = false
    var body: some View {
        NavigationStack {
            VStack {
                if let image { Image(uiImage:image).resizable().scaledToFit() }
                else if let player { VideoPlayer(player:player) }
                else if unavailable { Text("Preview unavailable") }
                else { ProgressView() }
                Text(bytes(photo.size)).font(.caption)
            }.navigationTitle(photo.name).navigationBarTitleDisplayMode(.inline)
            .toolbar { Button("Done"){ dismiss() } }
        }.onAppear {
            if photo.asset.mediaType == .video {
                PHImageManager.default().requestPlayerItem(forVideo:photo.asset,options:nil) { item,_ in
                    if let item { player = AVPlayer(playerItem:item) } else { unavailable = true }
                }
            } else {
                PHImageManager.default().requestImage(for:photo.asset,targetSize:CGSize(width:2200,height:2200),contentMode:.aspectFit,options:nil) { img,_ in
                    image = img; unavailable = img == nil
                }
            }
        }.onDisappear { player?.pause() }
    }
}
