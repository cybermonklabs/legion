#!/usr/bin/env bash
# What job-build.sh and job-browser.sh share. drive.sh puts this file in front of each of them in
# its Job's one `bash -c` argument, so neither sources it, and both run in a pod with no copy of
# this repository until they fetch one.
#
# Each Job's manifest gives BUCKET (the Cloud Storage bucket every object is read from and written
# to), OUTPUT_PREFIX (the prefix this pod writes under, ending in a slash) and POD_NAME. A pod
# reads the bucket with its own Google identity, from the metadata server.
set -euo pipefail
: "${BUCKET:?BUCKET names the bucket the Job reads and writes}"
: "${OUTPUT_PREFIX:?OUTPUT_PREFIX names the prefix this pod writes under}"
: "${POD_NAME:?POD_NAME is the pod name the manifest gives from metadata.name}"
W=/work
mkdir -p "$W/logs" "$W/out" "$W/bin" "$HOME" "$TMPDIR"
export PATH="$W/bin:$PATH"

enc() { printf '%s' "$1" | sed 's,/,%2F,g'; }

token() {
  curl -fsS -H 'Metadata-Flavor: Google' \
    "http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" |
    node -e 'let s="";process.stdin.on("data",(d)=>{s+=d}).on("end",()=>process.stdout.write(JSON.parse(s).access_token))'
}

# get <object> <generation> <file>: one generation of an object, so a later write under the same
# name cannot change what the Job reads.
get() {
  local t
  t=$(token)
  curl -fsS -H @/dev/fd/3 -o "$3" \
    "https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$(enc "$1")?alt=media&generation=$2" \
    3< <(printf 'Authorization: Bearer %s\n' "$t")
}

# put <file>: writes the file as $OUTPUT_PREFIX$POD_NAME/<its name>.
put() {
  local t
  t=$(token)
  curl -fsS -H @/dev/fd/3 -H 'Content-Type: application/octet-stream' -X POST --data-binary "@$1" -o /dev/null \
    "https://storage.googleapis.com/upload/storage/v1/b/$BUCKET/o?uploadType=media&name=$(enc "$OUTPUT_PREFIX$POD_NAME/$(basename "$1")")" \
    3< <(printf 'Authorization: Bearer %s\n' "$t")
}

# fetch <object> <generation> <sha256> <file>: get, then refuse bytes whose digest differs.
fetch() {
  get "$1" "$2" "$4"
  printf '%s  %s\n' "$3" "$4" | sha256sum -c --quiet
}

# install_bun <checkout>: installs the Bun the checkout locks (.bun-version) as $W/bin/bun, from
# the npm package upstream publishes it in, and refuses a binary whose digest is not the one the
# checkout's .github/ci-tools.yaml holds for bun-linux-x64 at that version, as CI's own install
# does (.github/actions/setup-bun). A second call for the same version keeps the binary.
install_bun() {
  local version digest row tgz
  version=$(tr -d '[:space:]' < "$1/.bun-version")
  row=$(awk '/^  - name: bun-linux-x64$/ {on = 1; next} on && /^  - name:/ {exit} on && /^    (version|digest):/ {print $2}' "$1/.github/ci-tools.yaml")
  [ "$(printf '%s\n' "$row" | sed -n 1p)" = "$version" ] || { echo "install_bun: .github/ci-tools.yaml's bun-linux-x64 row is not at .bun-version $version" >&2; return 1; }
  digest=$(printf '%s\n' "$row" | sed -n 2p)
  if [ -x "$W/bin/bun" ] && [ "$("$W/bin/bun" --version)" = "$version" ]; then return 0; fi
  tgz=$(mktemp -p "$TMPDIR")
  curl -fsSL -o "$tgz" "https://registry.npmjs.org/@oven/bun-linux-x64/-/bun-linux-x64-$version.tgz"
  tar -xzf "$tgz" -C "$W/bin" --strip-components=2 package/bin/bun
  rm -f "$tgz"
  printf '%s  %s\n' "$digest" "$W/bin/bun" | sha256sum -c --quiet
  chmod +x "$W/bin/bun"
  ln -sf bun "$W/bin/bunx"
}
