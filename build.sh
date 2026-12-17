#!/bin/sh
# Build the review-lens command with its embedded assets.
set -eu

case "${1-}" in
  -h|--help)
    printf '%s\n' 'Usage: ./build.sh' 'Builds .build/review-lens with embedded assets; requires installed Go 1.25+.'
    exit 0 ;;
  '') ;;
  *) printf '%s\n' 'Usage: ./build.sh' >&2; exit 2 ;;
esac
[ "$#" -le 1 ] || { printf '%s\n' 'Usage: ./build.sh' >&2; exit 2; }

src=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
command -v go >/dev/null 2>&1 || { printf '%s\n' 'Go 1.25+ is required; no toolchain will be downloaded.' >&2; exit 1; }
GOTOOLCHAIN=local go version | awk '
  { v=$3; sub(/^go/, "", v); split(v, n, "."); if (n[1]>1 || (n[1]==1 && n[2]>=25)) ok=1 }
  END { exit !ok }
' || { printf '%s\n' 'Go 1.25+ is required; no toolchain will be downloaded.' >&2; exit 1; }

out="$src/.build/review-lens"
check_output() {
  if [ -e "$out" ] || [ -L "$out" ]; then
    if [ -L "$out" ] || [ ! -f "$out" ] || ! GOTOOLCHAIN=local go version -m "$out" 2>/dev/null | awk '$1=="path" && $2=="review-lens" {ok=1} END {exit !ok}'; then
      printf 'Refusing to replace an unrelated file or symlink: %s\n' "$out" >&2
      exit 1
    fi
  fi
}
check_output
mkdir -p "$src/.build"
build_tmp=$(mktemp "$src/.build/.review-lens.XXXXXX")
trap 'rm -f "$build_tmp"' 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$src"
CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go build -trimpath -ldflags='-s -w' -o "$build_tmp" .
chmod 755 "$build_tmp"
check_output
mv -f "$build_tmp" "$out"
printf 'Built %s\n' "$out"
