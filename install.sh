#!/bin/sh
# Build and atomically install the standalone review-lens command.
set -eu

[ "$#" -le 1 ] || { printf '%s\n' 'Usage: ./install.sh' >&2; exit 2; }
case "${1-}" in
  -h|--help)
    printf '%s\n' 'Usage: ./install.sh' 'Builds and installs ~/.local/bin/review-lens as a standalone binary.'
    exit 0 ;;
  '') ;;
  *) printf '%s\n' 'Usage: ./install.sh' >&2; exit 2 ;;
esac

src=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
dest="$HOME/.local/bin"
target="$dest/review-lens"

resolve_link() {
  resolved=$1
  links=0
  while [ -L "$resolved" ]; do
    links=$((links + 1))
    [ "$links" -le 40 ] || return 1
    parent=$(CDPATH= cd -- "$(dirname -- "$resolved")" && pwd -P) || return 1
    link=$(readlink "$resolved") || return 1
    case "$link" in
      /*) resolved=$link ;;
      *) resolved="$parent/$link" ;;
    esac
  done
  parent=$(CDPATH= cd -- "$(dirname -- "$resolved")" && pwd -P) || return 1
  resolved="$parent/$(basename -- "$resolved")"
}

is_native() {
  [ -f "$1" ] && GOTOOLCHAIN=local go version -m "$1" 2>/dev/null |
    awk '$1=="path" && $2=="review-lens" {ok=1} END {exit !ok}'
}

check_destination() {
  if [ -L "$target" ]; then
    if resolve_link "$target"; then
      [ "$resolved" = "$src/bin/review-lens" ] && return
      is_native "$resolved" && return
    fi
  elif [ ! -e "$target" ]; then
    return
  elif is_native "$target"; then
    return
  fi
  printf 'Refusing to replace an unrelated file or symlink: %s\n' "$target" >&2
  exit 1
}

check_destination
"$src/build.sh"
mkdir -p "$dest"
install_tmp=$(mktemp "$dest/.review-lens.XXXXXX")
trap 'rm -f "$install_tmp"' 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
cp "$src/.build/review-lens" "$install_tmp"
chmod 755 "$install_tmp"
check_destination
mv -f "$install_tmp" "$target"
printf 'Installed %s\n' "$target"
case ":$PATH:" in
  *":$dest:"*) ;;
  *) printf '%s is not in your PATH. Add it there, or run the command by its full path.\n' "$dest" ;;
esac
