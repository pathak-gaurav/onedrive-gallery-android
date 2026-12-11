import SwiftUI
import Photos

struct PhotosView: View {
    @EnvironmentObject var model: Library
    @State private var filter = "all"
    @State private var kind = "all"
    @State private var search = ""
    @State private var pick = false
    @State private var review = false
    @State private var preview: Photo?
    @State private var newest = true
    @State private var since = Date()
    @State private var dateFilter = false
    var filtered: [Photo] {
        let start = Calendar.current.startOfDay(for:since)
        let items = model.photos.filter {
            (filter == "all" || $0.state == filter) &&
            (search.isEmpty || $0.name.localizedCaseInsensitiveContains(search)) &&
            (kind == "all" || $0.asset.mediaType == (kind == "video" ? .video : .image)) &&
            (!dateFilter || ($0.asset.creationDate ?? .distantPast) >= start)
        }
        return newest ? items : Array(items.reversed())
    }
    var body: some View {
        let items = filtered
        NavigationStack {
            ScrollView {
                VStack(alignment:.leading,spacing:14) {
                    Button { pick = true } label: {
                        Label("Upload to " + (model.destination.isEmpty ? "OneDrive root" : model.destination),systemImage:"folder")
                    }.disabled(model.busy)
                    Picker("Backup status",selection:$filter) {
                        Text("All").tag("all")
                        Text("Missing").tag("missing")
                        Text("Backed up").tag("uploaded")
                        Text("Review").tag("unknown")
                    }.pickerStyle(.segmented)
                    HStack {
                        Text("\(items.count) items").foregroundStyle(.secondary)
                        Spacer()
                        Menu("Filters",systemImage:"line.3.horizontal.decrease.circle") {
                            Picker("Type",selection:$kind) {
                                Text("All media").tag("all")
                                Text("Videos").tag("video")
                                Text("Photos").tag("image")
                            }
                            Toggle("Newest first",isOn:$newest)
                            Toggle("Filter by date",isOn:$dateFilter)
                        }
                        Button("Select missing") {
                            model.selected.formUnion(items.filter{$0.state == "missing"}.map(\.id))
                        }.disabled(!model.finished || model.busy)
                    }.font(.subheadline)
                    if dateFilter { DatePicker("From",selection:$since,displayedComponents:.date) }
                    if items.isEmpty && !model.busy {
                        ContentUnavailableView(model.finished ? "No results":"Check your backups",systemImage:"photo.stack",description:Text(model.finished ? "Try another filter.":"Compare original photos and videos on this device. Live Photos include only the still image. Keep the app open while it works."))
                    }
                    LazyVGrid(columns:[GridItem(.adaptive(minimum:105),spacing:5)],spacing:12) {
                        ForEach(items) { photo in
                            VStack(alignment:.leading,spacing:4) {
                                Button { preview = photo } label: {
                                    Thumbnail(photo:photo).overlay(alignment:.bottomTrailing) {
                                        if photo.asset.mediaType == .video {
                                            Image(systemName:"play.fill").padding(6).background(.ultraThinMaterial,in:Circle()).padding(4)
                                        }
                                    }
                                }.buttonStyle(.plain).accessibilityLabel(photo.name)
                                .overlay(alignment:.topLeading) {
                                    if photo.state == "missing" && model.finished {
                                        Button {
                                            if !model.selected.insert(photo.id).inserted { model.selected.remove(photo.id) }
                                        } label: {
                                            Image(systemName:model.selected.contains(photo.id) ? "checkmark.circle.fill":"circle")
                                                .font(.title2).padding(6).background(.regularMaterial,in:Circle()).frame(width:44,height:44)
                                        }.disabled(model.busy).accessibilityLabel("Select " + photo.name)
                                    }
                                }
                                Text(photo.state == "uploaded" ? "Backed up" : photo.state == "missing" ? "Missing":"Review")
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }.padding(.horizontal)
            }.navigationTitle("Library").searchable(text:$search,prompt:"Find a filename")
            .toolbar {
                Button("Compare") { model.run { try await model.compare() } }.disabled(model.busy)
            }
            .safeAreaInset(edge:.bottom) {
                if !model.selected.isEmpty && model.finished && !model.busy {
                    HStack {
                        Button("Clear") { model.selected.removeAll() }
                        Spacer()
                        Button("Upload \(model.selected.count)") { review = true }.buttonStyle(.borderedProminent)
                    }.padding().background(.regularMaterial)
                }
            }
            .sheet(item:$preview) { PhotoPreview(photo:$0) }
            .sheet(isPresented:$pick) { FolderPicker { model.destination = $0.map(\.name).joined(separator:"/") } }
            .sheet(isPresented:$review) {
                NavigationStack {
                    List {
                        Section("Destination") {
                            Text(model.destination.isEmpty ? "OneDrive root":model.destination)
                            Toggle("Rename conflicting files",isOn:$model.rename)
                            Text("Files go directly into this folder. Identical originals are skipped. Live Photos upload the still original only.").font(.footnote)
                        }
                        ForEach(model.photos.filter{model.selected.contains($0.id)}) { item in
                            Text(item.name)
                        }
                    }.navigationTitle("Review upload")
                    .toolbar {
                        ToolbarItem(placement:.cancellationAction) { Button("Cancel"){review = false} }
                        ToolbarItem(placement:.confirmationAction) {
                            Button("Upload"){ review = false; model.run { try await model.upload() } }
                        }
                    }
                }
            }
        }
    }
}

struct CloudTile: View {
    @EnvironmentObject var model: Library
    let file: Entry
    let group: Copies
    @State private var thumbnail: UIImage?
    var body: some View {
        VStack(alignment:.leading,spacing:8) {
            if let thumbnail { Image(uiImage:thumbnail).resizable().scaledToFit().frame(height:126) }
            else { Image(systemName:"doc").frame(height:126) }
            Text(file.path ?? file.name).font(.footnote).textSelection(.enabled)
            Text(bytes(file.size ?? 0)).font(.caption)
            if let address = file.webUrl, let url = URL(string:address),url.scheme == "https" {
                Link("Open OneDrive",destination:url)
            }
            Button(model.recycle.contains(file.id) ? "Unmark":"Mark for removal") {
                if model.recycle.contains(file.id) { model.recycle.remove(file.id) }
                else if group.files.contains(where:{$0.id != file.id && !model.recycle.contains($0.id)}) {
                    model.recycle.insert(file.id)
                } else { model.alert = "Keep one copy in each group." }
            }.buttonStyle(.bordered).disabled(model.busy)
        }.frame(width:155,alignment:.leading)
        .task(id:file.id) {
            guard let result = try? await Drive.call("thumbnail",["id":file.id]),
                  let text = result["data"] as? String,let data = Data(base64Encoded:text) else {return}
            thumbnail = UIImage(data:data)
        }
    }
}

struct DuplicateView: View {
    @EnvironmentObject var model: Library
    @State private var pick = false
    @State private var review = false
    @State private var search = ""
    var body: some View {
        NavigationStack {
            List {
                Section {
                    Button("Scan OneDrive",systemImage:"icloud") { model.run { try await model.scan([]) } }
                    Button("Scan a folder",systemImage:"folder") { pick = true }
                }.disabled(model.busy)
                if !model.revision.isEmpty {
                    Section(model.scope.isEmpty ? "OneDrive":model.scope.map(\.name).joined(separator:"/")) {
                        Text("\(model.groups.count) groups · \(bytes(model.groups.reduce(0){$0 + $1.savings})) extra")
                        Button("Rescan") { model.run { try await model.scan(model.scope) } }.disabled(model.busy)
                    }
                }
                ForEach(model.groups.filter { group in
                    search.isEmpty || group.files.contains { ($0.path ?? $0.name).localizedCaseInsensitiveContains(search) }
                }) { group in
                    ScrollView(.horizontal) {
                        HStack(alignment:.top,spacing:14) {
                            ForEach(group.files) { file in CloudTile(file:file,group:group) }
                        }
                    }
                }
            }.navigationTitle("Duplicates").searchable(text:$search)
            .sheet(isPresented:$pick) { FolderPicker { path in model.run { try await model.scan(path) } } }
            .safeAreaInset(edge:.bottom) {
                if !model.recycle.isEmpty && !model.busy && !model.revision.isEmpty {
                    HStack {
                        Button("Clear"){ model.recycle.removeAll() }
                        Spacer()
                        Button("Review \(model.recycle.count) copies"){ review = true }.buttonStyle(.borderedProminent)
                    }.padding().background(.regularMaterial)
                }
            }
            .sheet(isPresented:$review) {
                NavigationStack {
                    List {
                        Text("Selected copies move to the OneDrive Recycle Bin and disappear from synced devices.")
                        ForEach(model.groups.filter{$0.files.contains{model.recycle.contains($0.id)}}) { group in
                            Section {
                                ForEach(group.files) { item in
                                    VStack(alignment:.leading) {
                                        Text(model.recycle.contains(item.id) ? "Recycle":"Keep").bold()
                                        Text(item.path ?? item.name)
                                    }
                                }
                            }
                        }
                        Button("Move selected copies to Recycle Bin",role:.destructive) {
                            review = false
                            model.run { try await model.removeCopies() }
                        }
                    }.navigationTitle("Review copies").toolbar { Button("Cancel"){ review = false } }
                }
            }
        }
    }
}
