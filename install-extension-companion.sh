#!/bin/sh
# Install the local engine and start it at login on macOS.
set -eu

[ "$(uname -s)" = Darwin ] || { printf '%s\n' 'Automatic companion setup currently supports macOS.' >&2; exit 1; }
src=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd -P)
"$src/install.sh"

label=com.review-lens.extension-server
agents="$HOME/Library/LaunchAgents"
plist="$agents/$label.plist"
log_dir="$HOME/.cache/review-lens"
mkdir -p "$agents" "$log_dir"
if [ -e "$plist" ] && ! grep -q '<string>com.review-lens.extension-server</string>' "$plist"; then
  printf 'Refusing to replace an unrelated LaunchAgent: %s\n' "$plist" >&2
  exit 1
fi

xml_escape() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' -e 's/"/\&quot;/g'; }
binary_xml=$(xml_escape "$HOME/.local/bin/review-lens")
log_xml=$(xml_escape "$log_dir/extension-server.log")
path_xml=$(xml_escape "$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")

temp=$(mktemp "$agents/.review-lens-extension.XXXXXX")
trap 'rm -f "$temp"' 0
cat > "$temp" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>$label</string>
  <key>ProgramArguments</key><array>
    <string>$binary_xml</string>
    <string>extension-server</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>EnvironmentVariables</key><dict><key>PATH</key><string>$path_xml</string></dict>
  <key>StandardErrorPath</key><string>$log_xml</string>
</dict></plist>
EOF
plutil -lint "$temp" >/dev/null
# The server that runs now takes a moment to end, and until it has, launchd won't start the new one.
service="gui/$(id -u)/$label"
launchctl bootout "$service" 2>/dev/null || true
tries=0
while [ "$tries" -lt 100 ] && launchctl print "$service" >/dev/null 2>&1; do
  tries=$((tries + 1))
  sleep 0.2
done
mv -f "$temp" "$plist"
launchctl bootstrap "gui/$(id -u)" "$plist"
printf 'Started Review Lens companion; it will start at login.\n'
