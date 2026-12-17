#!/bin/sh
# Package the Chrome extension; the local companion is installed separately.
set -eu

src=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
command -v zip >/dev/null 2>&1 || { printf '%s\n' 'zip is required.' >&2; exit 1; }
mkdir -p "$src/.build"
temp_dir=$(mktemp -d "$src/.build/.extension.XXXXXX")
trap 'rm -rf "$temp_dir"' 0
(cd "$src/extension" && zip -q -X -r "$temp_dir/review-lens-extension.zip" . -x '*.DS_Store')
mv -f "$temp_dir/review-lens-extension.zip" "$src/.build/review-lens-extension.zip"
printf 'Packaged %s\n' "$src/.build/review-lens-extension.zip"
