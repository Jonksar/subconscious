#!/bin/sh
# Install the latest subconscious release on macOS or Linux.
#   curl -fsSL https://github.com/Jonksar/subconscious/releases/latest/download/install.sh | sh
# SUBCONSCIOUS_INSTALL_DIR overrides ~/.local/bin; SUBCONSCIOUS_UPDATE_URL overrides the release URL.
set -eu

base="${SUBCONSCIOUS_UPDATE_URL:-https://github.com/Jonksar/subconscious/releases/latest/download}"
base="${base%/}"
dir="${SUBCONSCIOUS_INSTALL_DIR:-$HOME/.local/bin}"
case "$dir" in
  /*) ;;
  *)
    install_cwd="$(pwd -P; printf .)"
    dir="${install_cwd%??}/$dir"
    ;;
esac

fail() { echo "subconscious install: $*" >&2; exit 1; }

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) fail "unsupported OS $(uname -s); on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "unsupported architecture $(uname -m)" ;;
esac
asset="subconscious-$os-$arch"

if command -v curl >/dev/null 2>&1; then
  get() { curl -fsSL -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  get() { wget -q -O "$2" "$1"; }
else
  fail "need curl or wget"
fi
if command -v sha256sum >/dev/null 2>&1; then
  sha() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  fail "need sha256sum or shasum"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
get "$base/$asset" "$tmp/$asset" || fail "download $base/$asset failed"
get "$base/checksums.txt" "$tmp/checksums.txt" || fail "download $base/checksums.txt failed"
want="$(awk -v name="$asset" '$2 == name || $2 == "*" name { print $1 }' "$tmp/checksums.txt")"
[ -n "$want" ] || fail "checksums.txt has no entry for $asset"
got="$(sha "$tmp/$asset")"
[ "$got" = "$want" ] || fail "checksum mismatch for $asset: got $got, want $want"

mkdir -p "$dir"
# Copy next to the target, then rename, so a running copy is replaced atomically.
cp "$tmp/$asset" "$dir/.subconscious.new"
chmod 755 "$dir/.subconscious.new"
mv -f "$dir/.subconscious.new" "$dir/subconscious"
echo "Installed subconscious $("$dir/subconscious" version) to $dir/subconscious"
case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "Add $dir to PATH to run subconscious from a shell." ;;
esac

json_string() {
  LC_ALL=C awk '
    BEGIN {
      printf "\""
      for (i = 1; i < 32; i++) escapes[sprintf("%c", i)] = sprintf("\\u%04x", i)
    }
    {
      if (NR > 1) printf "\\n"
      for (i = 1; i <= length($0); i++) {
        c = substr($0, i, 1)
        if (c == "\"" || c == "\\") printf "\\%s", c
        else if (c in escapes) printf "%s", escapes[c]
        else printf "%s", c
      }
    }
    END { printf "\"" }
  '
}
command="'$(printf '%s' "$dir/subconscious" | sed "s/'/'\\\\''/g")'"
prompt_command="$(printf '%s hook prompt' "$command" | json_string)"
tool_command="$(printf '%s hook tool' "$command" | json_string)"
session_command="$(printf '%s hook session' "$command" | json_string)"

cat <<EOF

Add these hooks to ~/.claude/settings.json:

{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": $prompt_command, "timeout": 5}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": $tool_command, "timeout": 5}]}],
    "SessionStart": [{"hooks": [{"type": "command", "command": $session_command, "timeout": 5}]}]
  }
}

Upgrading: keep your UserPromptSubmit and PostToolUse entries and add only SessionStart if it is missing.

subconscious checks for updates when hooks run, at most once every 24 hours. Set SUBCONSCIOUS_AUTO_UPDATE=off to stop that.
EOF
