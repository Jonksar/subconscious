#!/bin/sh
# Install the latest subconscious release on macOS or Linux.
#   curl -fsSL https://github.com/Jonksar/subconscious/releases/latest/download/install.sh | sh
# SUBCONSCIOUS_INSTALL_DIR overrides ~/.local/bin; SUBCONSCIOUS_UPDATE_URL overrides the release URL.
set -eu

base="${SUBCONSCIOUS_UPDATE_URL:-https://github.com/Jonksar/subconscious/releases/latest/download}"
base="${base%/}"
dir="${SUBCONSCIOUS_INSTALL_DIR:-$HOME/.local/bin}"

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

cat <<EOF

Add these hooks to ~/.claude/settings.json:

{
  "hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "$dir/subconscious hook prompt", "timeout": 5}]}],
    "PostToolUse": [{"hooks": [{"type": "command", "command": "$dir/subconscious hook tool", "timeout": 5}]}]
  }
}

subconscious updates itself once a day. Set SUBCONSCIOUS_AUTO_UPDATE=off to stop that.
EOF
