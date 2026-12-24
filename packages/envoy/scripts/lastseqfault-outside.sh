#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
mapfile -t trials <"$here/lastseqfault-outside.txt"

[ -n "${LASTSEQFAULT_REPORT:-}" ] || {
  echo "lastseqfault-outside.sh: name the report's file in LASTSEQFAULT_REPORT" >&2
  exit 2
}
LASTSEQFAULT_REPORT="$(realpath -m -- "$LASTSEQFAULT_REPORT")"
export LASTSEQFAULT_REPORT
export LASTSEQFAULT_REQUIRE=1
LASTSEQFAULT_HEAD="${LASTSEQFAULT_HEAD:-$(git -C "$here" rev-parse HEAD)}"
export LASTSEQFAULT_HEAD

# The packages of lastseqfault_tests whose trials the list may name.
packages=(./internal/lastseqfault/ ./internal/fanout/store/)

binaries="$(mktemp -d)"
trap 'rm -rf -- "$binaries"' EXIT
"$here/forced-order.sh" -norace -build-only "$binaries" "${packages[@]}"

# package_of prints the package whose test binary declares trial's test, from the manifest
# forced-order.sh -build-only writes (binary, import path, directory).
package_of() {
  local test="${1%%/*}" package dir binary listed
  for package in "${packages[@]}"; do
    dir="${package#./}"
    dir="${dir%/}"
    binary="$(awk -F '\t' -v dir="$dir" '$3 == dir { print $1 }' "$binaries/manifest")"
    listed="$(cd "$here/../$dir" && "$binaries/$binary" -test.list "^$test\$")" || return 1
    if grep -qx -- "$test" <<<"$listed"; then
      echo "$package"
      return 0
    fi
  done
  return 1
}

status=0
for trial in "${trials[@]}"; do
  if ! package="$(package_of "$trial")"; then
    echo "lastseqfault-outside.sh: no test binary of ${packages[*]} declares ${trial%%/*}" >&2
    status=1
    continue
  fi
  "$here/forced-order.sh" -binaries "$binaries" -tests "$trial" -timeout 5m "$package" || status=1
done
exit "$status"
