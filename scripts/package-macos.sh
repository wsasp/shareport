#!/bin/bash
set -euo pipefail

if [[ $(uname -s) != Darwin || $(uname -m) != arm64 ]]; then
    echo 'Run this script on Apple Silicon macOS.' >&2
    exit 1
fi
app_root=$(cd -- "$(dirname -- "$0")/.." && pwd)
version=$(bash "$app_root/scripts/read-version.sh" "${1:-}")
: "${SHAREPORT_MAC_SIGN_IDENTITY:?Set the Developer ID Application signing identity.}"
: "${SHAREPORT_MAC_NOTARY_PROFILE:?Set the existing notarytool Keychain profile name.}"
if [[ $SHAREPORT_MAC_SIGN_IDENTITY != "Developer ID Application: "* ]]; then
    echo 'Use a Developer ID Application signing identity.' >&2
    exit 1
fi

output="$app_root/out/macos-$version"
if [[ -e $output || -L $output ]]; then
    echo "Release output already exists: $output" >&2
    exit 1
fi
mkdir -p "$app_root/out"
stage=$(mktemp -d "$app_root/out/.shareport-release.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
files="$stage/release"
image="$stage/image"
mkdir -p "$files" "$image"
bash "$app_root/scripts/build-macos.sh" "$version" "$files"
bundle="$files/云桥lite.app"
name="shareport-lite-$version-macos-arm64.dmg"
signing=(--sign "$SHAREPORT_MAC_SIGN_IDENTITY")
notary=(--keychain-profile "$SHAREPORT_MAC_NOTARY_PROFILE")
if [[ -n ${SHAREPORT_MAC_KEYCHAIN:-} ]]; then
    signing+=(--keychain "$SHAREPORT_MAC_KEYCHAIN")
    notary+=(--keychain "$SHAREPORT_MAC_KEYCHAIN")
fi

codesign --force --options runtime --timestamp "${signing[@]}" "$bundle"
codesign --verify --strict --deep "$bundle"
ditto -c -k --keepParent "$bundle" "$stage/application.zip"
xcrun notarytool submit "$stage/application.zip" "${notary[@]}" --wait
xcrun stapler staple "$bundle"
xcrun stapler validate "$bundle"
spctl --assess --type execute "$bundle"

ditto "$bundle" "$image/云桥lite.app"
ln -s /Applications "$image/Applications"
hdiutil create -volname '云桥lite' -srcfolder "$image" -format UDZO "$files/$name"
codesign --timestamp "${signing[@]}" "$files/$name"
xcrun notarytool submit "$files/$name" "${notary[@]}" --wait
xcrun stapler staple "$files/$name"
xcrun stapler validate "$files/$name"
spctl --assess --type open --context context:primary-signature "$files/$name"
(cd -- "$files" && shasum -a 256 "$name" > "$name.sha256")
mv -- "$files" "$output"
echo "$output/$name"
