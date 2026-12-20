#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

version=2.2.0
output="${1:-$PWD/release}"
archives="${LAN_SYNC_ARCHIVES:-$PWD/.build/archives}"
staging="$PWD/.build/staging"
go_bin="${LAN_SYNC_GO:-go}"
mkdir -p "$output" "$archives" "$staging"
export CGO_ENABLED=0

obtain() {
  local platform=$1 sha=$2
  local name="syncthing-${platform}-v${version}"
  local archive="$archives/$name.zip"
  if [[ ! -f "$archive" ]]; then
    curl -fL --retry 2 "https://release.syncthingcdn.net/v${version}/$name.zip" -o "$archive.partial"
    mv "$archive.partial" "$archive"
  fi
  printf '%s  %s\n' "$sha" "$archive" | shasum -a 256 -c
  unzip -oq "$archive" -d "$staging"
}

notices() {
  local platform=$1 directory=$2
  local src="$staging/syncthing-${platform}-v${version}"
  mkdir -p "$directory"
  cp "$src/LICENSE.txt" "$directory/Syncthing-LICENSE.txt"
  cp "$src/AUTHORS.txt" "$directory/Syncthing-AUTHORS.txt"
  cp "$("$go_bin" env GOROOT)/LICENSE" "$directory/Go-LICENSE.txt"
  cp assets/Go-dependencies-NOTICES.txt "$directory/Go-dependencies-NOTICES.txt"
  cat > "$directory/Syncthing-SOURCE.txt" <<SOURCE
Syncthing v${version}
Copyright the Syncthing Authors.
Licensed under the Mozilla Public License 2.0.
Source code: https://github.com/syncthing/syncthing/releases/tag/v${version}
Corresponding source archive: https://github.com/syncthing/syncthing/releases/download/v${version}/syncthing-source-v${version}.tar.gz
SOURCE
}

obtain macos-universal 1bba6d628e0a5598aa24422ab9ccd0045f2bbfdd136468995991848085e3ea08
obtain windows-amd64 b1d231de3656f3f0160f0cac88c6652da8e568827971a7b418b2c07de3184315
obtain windows-arm64 d33583e0184a0fbbd0756985f8c521fb488c0a3edacebc0b54ae1e9d0a3e7647

mac="$staging/macOS"
bundle="$mac/局域同步.app"
mkdir -p "$bundle/Contents/"{MacOS,Resources,Helpers}
cp assets/Info.plist "$bundle/Contents/Info.plist"
cp assets/AppIcon.icns "$bundle/Contents/Resources/AppIcon.icns"
cp "$staging/syncthing-macos-universal-v$version/syncthing" "$bundle/Contents/Helpers/syncthing"
chmod +x "$bundle/Contents/Helpers/syncthing"
notices macos-universal "$bundle/Contents/Resources/Notices"
cp README.md "$mac/使用说明.md"

sdk="$(xcrun --sdk macosx --show-sdk-path)"
mkdir -p "$PWD/.build/swift-cache"
for arch in arm64 amd64; do
  swift_arch="$arch"
  if [[ "$arch" == amd64 ]]; then swift_arch=x86_64; fi
  GOOS=darwin GOARCH="$arch" "$go_bin" build -trimpath -ldflags='-s -w' -o "$staging/service-$arch" .
  xcrun --sdk macosx swiftc -O -swift-version 5 -sdk "$sdk" -target "$swift_arch-apple-macos12.0" \
    -module-cache-path "$PWD/.build/swift-cache" -o "$staging/desktop-$arch" mac/*.swift
done
lipo -create "$staging/service-arm64" "$staging/service-amd64" -output "$bundle/Contents/Helpers/lansync-service"
lipo -create "$staging/desktop-arm64" "$staging/desktop-amd64" -output "$bundle/Contents/MacOS/LanSync"
codesign --force --sign - "$bundle/Contents/Helpers/syncthing"
codesign --force --sign - "$bundle/Contents/Helpers/lansync-service"
codesign --force --sign - "$bundle"
codesign --verify --deep --strict "$bundle"
ditto -c -k --norsrc "$mac" "$output/LanSync-Mac.zip"

for arch in amd64 arm64; do
  label="$arch"
  if [[ "$arch" == amd64 ]]; then label=x64; fi
  package="$staging/Windows-$label"
  mkdir -p "$package/engine"
  GOOS=windows GOARCH="$arch" "$go_bin" build -trimpath -ldflags='-H=windowsgui -s -w' -o "$package/LanSync.exe" .
  cp "$staging/syncthing-windows-$arch-v$version/syncthing.exe" "$package/engine/syncthing.exe"
  notices "windows-$arch" "$package/Notices"
  cp README.md "$package/使用说明.md"
  ditto -c -k --norsrc "$package" "$output/LanSync-Windows-$label.zip"
done
