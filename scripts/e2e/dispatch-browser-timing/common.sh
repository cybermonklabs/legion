#!/usr/bin/env bash
set -euo pipefail
: "${BUCKET:?BUCKET names the bucket the Job reads and writes}"
: "${OUTPUT_PREFIX:?OUTPUT_PREFIX names the prefix this pod writes under}"
: "${POD_NAME:?POD_NAME is the pod name the manifest gives from metadata.name}"
: "${TOOLS:?TOOLS is the entry of this directory}"
W=/work
mkdir -p "$W/logs" "$W/out" "$W/bin" "$HOME" "$TMPDIR"
export PATH="$W/bin:$PATH"

put() { gcs_put "$1" "$OUTPUT_PREFIX$POD_NAME/$(basename "$1")" > /dev/null; }

fetch() {
  local object generation sha
  IFS=: read -r object generation sha <<< "$1"
  gcs_get "$object" "$2" "$generation"
  printf '%s  %s\n' "$sha" "$2" | sha256sum -c --quiet
}

unpack() {
  local archive
  archive=$(mktemp -p "$TMPDIR")
  fetch "$1" "$archive"
  mkdir -p "$2"
  tar -C "$2" -xzf "$archive"
  rm -f "$archive"
}

install_bun() {
  local version
  version=$(tr -d '[:space:]' < "$1/.bun-version")
  if [ -x "$W/bin/bun" ] && [ "$("$W/bin/bun" --version)" = "$version" ]; then return 0; fi
  (
    # shellcheck source=/dev/null # the measured checkout's own copy
    . "$1/.github/scripts/ci-tools.sh"
    ci_tools_fetch_fallback bun-linux-x64 "$W/bin/bun"
  )
  chmod +x "$W/bin/bun"
  ln -sf bun "$W/bin/bunx"
  [ "$("$W/bin/bun" --version)" = "$version" ] ||
    { echo "install_bun: the bun-linux-x64 row is not at .bun-version $version" >&2; return 1; }
}
