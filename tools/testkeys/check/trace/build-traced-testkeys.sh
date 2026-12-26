#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: ${BASH_SOURCE[0]##*/} <scratch-dir>" >&2
  exit 2
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
patch_file=$script_dir/goroot-trace.patch
tools=$(cd "$script_dir/../../.." && pwd)

source_goroot=$(realpath "$(cd "$tools" && go env GOROOT)")
go_version=$(cd "$tools" && go env GOVERSION)
patch_id=$(sha256sum "$patch_file" | cut -d ' ' -f 1)

scratch=$(realpath -m "$1")
goroot=$scratch/goroot
binary=$scratch/testkeys-traced

if [[ $scratch/ == "$source_goroot"/* || $source_goroot/ == "$goroot"/* ]]; then
  echo "refusing to use $scratch: the Go toolchain in use is at $source_goroot" >&2
  exit 1
fi
mkdir -p "$scratch"

# patched <root>: fails unless the copy at <root> still holds every line the patch adds, which a
# reverse run of the patch answers, so a copy edited by hand is never built against.
patched() {
  if ! patch --quiet --dry-run --reverse --force --fuzz=0 -p1 -d "$1" < "$patch_file" > /dev/null 2>&1; then
    echo "the toolchain copy at $1 no longer holds $patch_file whole: remove it and run this script again" >&2
    exit 1
  fi
}

stamp="$go_version $source_goroot $patch_id"
if [ ! -e "$goroot/testkeys-trace-stamp" ] || [ "$(< "$goroot/testkeys-trace-stamp")" != "$stamp" ]; then
  echo "copying $source_goroot to $goroot" >&2
  rm -rf "$goroot" "$goroot.partial"
  cp -a "$source_goroot" "$goroot.partial"
  chmod -R u+w "$goroot.partial"
  if ! patch --quiet -p1 --fuzz=0 -d "$goroot.partial" < "$patch_file"; then
    echo "applying $patch_file to the copy at $goroot.partial failed" >&2
    exit 1
  fi
  echo "$stamp" > "$goroot.partial/testkeys-trace-stamp"
  mv "$goroot.partial" "$goroot"
fi
patched "$goroot"

echo "building $binary" >&2
(cd "$tools" && GOROOT=$goroot GOTOOLCHAIN=local "$goroot/bin/go" build -o "$binary" ./testkeys)

cat > "$scratch/traced-build-note.txt" <<NOTE
go version: $go_version
toolchain copied from: $source_goroot
patch: $patch_file
patch sha256: $patch_id
built: $(date -u '+%Y-%m-%dT%H:%M:%SZ')
NOTE

echo "$binary"
