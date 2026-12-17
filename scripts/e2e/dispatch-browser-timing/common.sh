#!/usr/bin/env bash
# What job-build.sh and job-browser.sh share. drive.sh puts gcs.sh, then this file, in front of each
# of them in its Job's one `bash -c` argument, so neither sources it, and both run in a pod with no
# copy of this repository until they fetch one.
#
# Each Job's manifest gives BUCKET (the Cloud Storage bucket every object is read from and written
# to), OUTPUT_PREFIX (the prefix this pod writes under, ending in a slash), POD_NAME and TOOLS (this
# directory, as an entry). An entry is "<object>:<generation>:<sha256>": one generation of an
# object, so a later write under the same name cannot change what the Job reads, and the digest its
# bytes must have.
set -euo pipefail
: "${BUCKET:?BUCKET names the bucket the Job reads and writes}"
: "${OUTPUT_PREFIX:?OUTPUT_PREFIX names the prefix this pod writes under}"
: "${POD_NAME:?POD_NAME is the pod name the manifest gives from metadata.name}"
: "${TOOLS:?TOOLS is the entry of this directory}"
W=/work
mkdir -p "$W/logs" "$W/out" "$W/bin" "$HOME" "$TMPDIR"
export PATH="$W/bin:$PATH"

# put <file>: writes the file as $OUTPUT_PREFIX$POD_NAME/<its name>.
put() { gcs_put "$1" "$OUTPUT_PREFIX$POD_NAME/$(basename "$1")" > /dev/null; }

# fetch <entry> <file>: reads the entry's generation of its object, and refuses bytes whose digest
# is not the entry's.
fetch() {
  local object generation sha
  IFS=: read -r object generation sha <<< "$1"
  gcs_get "$object" "$2" "$generation"
  printf '%s  %s\n' "$sha" "$2" | sha256sum -c --quiet
}

# unpack <entry> <directory>: fetches the entry's archive and unpacks it into the directory.
unpack() {
  local archive
  archive=$(mktemp -p "$TMPDIR")
  fetch "$1" "$archive"
  mkdir -p "$2"
  tar -C "$2" -xzf "$archive"
  rm -f "$archive"
}

# install_bun <checkout>: the Bun the checkout locks (.bun-version), as $W/bin/bun, fetched by the
# checkout's own .github/scripts/ci-tools.sh as CI's setup-bun fetches it when its first source
# serves nothing, which refuses a binary whose digest is not its bun-linux-x64 row's. A second call
# for the same version keeps the binary.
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
