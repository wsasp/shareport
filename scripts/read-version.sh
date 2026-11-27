#!/bin/bash
set -euo pipefail

version_file=$(dirname -- "$0")/../VERSION
version=$(<"$version_file")
version=${version#$'\xef\xbb\xbf'}
if [[ ! $version =~ ^[[:space:]]*([0-9]+\.[0-9]+\.[0-9]+)[[:space:]]*$ ]]; then
    echo 'VERSION must contain a version in X.Y.Z format.' >&2
    exit 1
fi
version=${BASH_REMATCH[1]}
if [[ -n ${1:-} && $1 != "$version" ]]; then
    echo "Requested version $1 does not match VERSION ($version)." >&2
    exit 1
fi
printf '%s\n' "$version"
