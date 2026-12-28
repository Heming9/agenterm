#!/bin/sh
set -eu
umask 077
stage() { printf 'AGENTERM_P2P_STAGE=%s\n' "$1" >&2; }
stage detect_platform
case "$(uname -s)" in Darwin) platform=darwin ;; Linux) platform=linux ;; *) echo 'Unsupported p2p-cli platform' >&2; exit 1 ;; esac
case "$(uname -m)" in arm64|aarch64) arch=arm64 ;; x86_64|amd64) arch=amd64 ;; *) echo 'Unsupported p2p-cli architecture' >&2; exit 1 ;; esac
case "$platform/$arch" in
@ASSET_CASES@
  *) echo 'No p2p-cli artifact for this platform' >&2; exit 1 ;;
esac
stage prepare_cache
cache="${XDG_CACHE_HOME:-$HOME/.cache}/agenterm/p2p-cli/@VERSION@-$expected"
bin="$cache/p2p-cli"
if [ '@MODE@' = stop ]; then
  if [ -x "$bin" ]; then "$bin" stop --session '@SESSION@'; fi
  exit 0
fi
mkdir -p "$cache"
chmod 700 "$cache"
@DOWNLOAD_SH@
fetch_error() { printf 'p2p-cli download failed (%s)\n' "$1" >&2; }
stage verify_binary
if [ ! -x "$bin" ] || [ "$(checksum "$bin")" != "$expected" ]; then
  tmp=$(mktemp -d "$cache/download.XXXXXXXX")
  trap 'rm -rf "$tmp"' EXIT HUP INT TERM
  fetch_binary "$url" "$tmp" p2p-cli "$expected"
  mv "$tmp/p2p-cli" "$bin"
  rm -rf "$tmp"
  trap - EXIT HUP INT TERM
fi
stage remote_launch
config=${AGENTERM_P2P_CONFIG_B64:-@CONFIG_B64@}
[ -n "$config" ] || { echo 'Missing P2P negotiation parameters' >&2; exit 1; }
stage remote_registration
if [ '@MODE@' = foreground ]; then
  printf '%s' "$config" | base64 -d | "$bin" start --config - --foreground
else
  printf '%s' "$config" | base64 -d | "$bin" start --config -
fi
