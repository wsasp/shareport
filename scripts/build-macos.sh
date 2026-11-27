#!/bin/bash
set -euo pipefail

if [[ $(uname -s) != Darwin || $(uname -m) != arm64 ]]; then
    echo 'Run this script on Apple Silicon macOS.' >&2
    exit 1
fi

app_root=$(cd -- "$(dirname -- "$0")/.." && pwd)
mode=${1:-development}
default_output="$app_root/out/macos-release"
case $mode in
    development)
        version=development
        default_output="$app_root/out/macos-dev"
        ;;
    release) version=$(bash "$app_root/scripts/read-version.sh") ;;
    *) version=$(bash "$app_root/scripts/read-version.sh" "$mode") ;;
esac
output=${2:-"$default_output"}
if [[ -e "$output/云桥lite.app" || -L "$output/云桥lite.app" ]]; then
    echo "Choose a build directory without an existing 云桥lite.app: $output" >&2
    exit 1
fi
mkdir -p -- "$output"
output=$(cd -- "$output" && pwd)
build=$(mktemp -d "$output/.shareport-build.XXXXXXXX")
trap 'rm -rf -- "$build"' EXIT
bundle="$build/云桥lite.app"
contents="$bundle/Contents"
mkdir -p "$contents/MacOS" "$contents/Library/LaunchAgents"
cp "$app_root/installer/Info.macos.plist" "$contents/Info.plist"
cp "$app_root/installer/com.shareportlite.app.login.plist" "$contents/Library/LaunchAgents/"
if [[ $version == development ]]; then
    /usr/libexec/PlistBuddy -c 'Set :CFBundleIdentifier com.shareportlite.app.development' "$contents/Info.plist"
else
    /usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $version" -c "Set :CFBundleVersion $version" "$contents/Info.plist"
fi
plutil -lint "$contents/Info.plist" "$contents/Library/LaunchAgents/com.shareportlite.app.login.plist"

cd -- "$app_root"
export GOTOOLCHAIN=go1.27.4 GOOS=darwin GOARCH=arm64 CGO_ENABLED=1 MACOSX_DEPLOYMENT_TARGET=15.0
export CC="$(xcrun --sdk macosx --find clang)"
npm --prefix web ci --no-audit --no-fund
npm --prefix web run check
npm --prefix web run build
go test -mod=readonly ./...
go build -mod=readonly -trimpath -ldflags "-X shareportlite/internal/workbench.ReleaseVersion=$version" \
    -o "$contents/MacOS/shareport-lite" ./cmd/shareport-lite
codesign --force --sign - "$bundle"
codesign --verify --strict "$bundle"
mv -- "$bundle" "$output/云桥lite.app"
echo "$output/云桥lite.app"
