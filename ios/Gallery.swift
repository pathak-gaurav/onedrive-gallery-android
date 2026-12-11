import SwiftUI

@main struct GalleryApp: App {
    var body: some Scene { WindowGroup { GalleryView() } }
}

struct GalleryView: View {
    @State private var status = "Opening OneDrive…"
    var body: some View {
        Text(status).task {
            do {
                try Drive.initialize()
                let result = try await Drive.call("status")
                status = result["signedIn"] as? Bool == true ? "Connected" : "Sign in required"
            } catch { status = error.localizedDescription }
        }
    }
}
