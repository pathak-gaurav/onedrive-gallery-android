#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
out="$PWD/build"
app="$out/Payload/Gallery.app"
mkdir -p "$app"
sdk=$(xcrun --sdk iphoneos --show-sdk-path)
export SDKROOT="$sdk"
(cd engine && GOOS=ios GOARCH=arm64 CGO_ENABLED=1 CC="$(xcrun -f clang)" CGO_CFLAGS="-isysroot $sdk -arch arm64 -miphoneos-version-min=17.0" CGO_LDFLAGS="-isysroot $sdk -arch arm64 -miphoneos-version-min=17.0" go build -trimpath -buildmode=c-archive -o "$out/libGallery.a" .)
cp ios/Info.plist "$app/"
cp app/src/main/assets/licenses.html "$app/"
plutil -lint "$app/Info.plist"
xcrun swiftc -parse-as-library -swift-version 5 -O -sdk "$sdk" -target arm64-apple-ios17.0 -import-objc-header "$out/libGallery.h" ios/*.swift "$out/libGallery.a" -framework Security -framework CoreFoundation -framework SystemConfiguration -lresolv -o "$app/Gallery"
cd "$out"
file Payload/Gallery.app/Gallery | grep arm64
zip -qr Gallery.ipa Payload
unzip -tq Gallery.ipa
