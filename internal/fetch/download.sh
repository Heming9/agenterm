# Shared by the installer and P2P. Callers provide stage and fetch_error.
download_asset() {
  timeout=$1
  shift
  curl --connect-timeout 10 --max-time "$timeout" --retry 2 --retry-delay 1 \
    --retry-max-time "$timeout" "$@"
}
checksum() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
  else shasum -a 256 "$1" | awk '{print $1}'
  fi
}
# Use the same extraction flags for the probe and the real archive.
supports_gzip() {
  command -v tar >/dev/null 2>&1 &&
    printf '\037\213\010\000\000\000\000\000\002\377\053\111\055\056\141\240\061\060\000\002\063\023\023\060\015\004\350\064\020\030\042\261\101\342\146\146\306\146\014\012\006\014\164\000\245\305\045\211\105\100\053\031\106\046\250\140\030\005\243\140\024\214\202\121\060\022\001\000\355\366\324\354\000\010\000\000' | tar -xzOf - test >/dev/null 2>&1
}
download_payload() {
  if [ -t 2 ]; then
    download_asset 180 -fLS --progress-bar "$1" -o "$2"
  else
    download_asset 180 -fLsS "$1" -o "$2"
  fi
}
fetch_binary() (
  url=$1 dir=$2 member=$3 pin=$4
  stage download
  if supports_gzip; then
    archive="$dir/download.tar.gz"
    download_payload "$url.tar.gz" "$archive"
    download_asset 30 -fLsS "$url.tar.gz.sha256" -o "$dir/archive.sha256"
    stage verify_archive
    digest=$(awk 'NR == 1 && $1 ~ /^[[:xdigit:]]+$/ && length($1) == 64 { print tolower($1) }' "$dir/archive.sha256")
    [ -n "$digest" ] && [ "$(checksum "$archive")" = "$digest" ] || { fetch_error archive; exit 1; }
    stage extract
    tar -xzOf "$archive" "$member" >"$dir/$member" || { fetch_error extract; exit 1; }
  else
    download_payload "$url" "$dir/$member"
  fi
  stage verify_binary
  [ "$(checksum "$dir/$member")" = "$pin" ] || { fetch_error binary; exit 1; }
  chmod 700 "$dir/$member"
)
