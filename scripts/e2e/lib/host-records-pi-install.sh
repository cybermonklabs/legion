#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
fail() { printf 'host-records-pi-install: %s\n' "$*" >&2; exit 1; }
[ "$#" = 1 ] || [ "$#" = 2 ] || { printf 'usage: host-records-pi-install.sh <work> [installed base tree]\n' >&2; exit 2; }
[ "$(uname -sm)" = 'Linux x86_64' ] || fail 'only the Linux x64 Oh My Pi release is pinned'
mkdir -p "$1/logs" "$1/omp" "$1/omp-home" "$1/natives"
work=$(cd "$1" && pwd -P)
base_tree=${2:-}

pin=$(<"$root/.omp-pin")
[[ $pin =~ ^github:([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)@([A-Za-z0-9._-]+)$ ]] || fail ".omp-pin is no github:<owner>/<repo>@<version> pin: $pin"
repository=${pin#github:}
repository=${repository%@*} version=${pin##*@}
digest=$(sed -n 's/^ARG OMP_SHA256=\([0-9a-f]\{64\}\)$/\1/p' "$root/packages/daemon/docker/worker.Dockerfile")
[ -n "$digest" ] || fail 'worker.Dockerfile pins no OMP_SHA256'
archive=${HOST_RECORDS_PI_OMP_ARCHIVE:-$work/omp.tar.gz}
if [ -z "${HOST_RECORDS_PI_OMP_ARCHIVE:-}" ]; then
  curl --retry 1 --retry-all-errors -fsSL --max-time 300 -o "$archive" "https://github.com/$repository/releases/download/v$version/omp-v$version-linux-x64.tar.gz" ||
    fail "the released Oh My Pi v$version did not download"
fi
printf '%s  %s\n' "$digest" "$archive" | sha256sum --check --strict --status || fail "the archive $archive is not the pinned release v$version"
tar -xzf "$archive" -C "$work/omp" --strip-components=1 --no-same-owner
omp=$work/omp/bin/omp
env -i PATH="$PATH" HOME="$work/omp-home" PI_NATIVES_DIR="$work/natives" "$omp" --version >"$work/omp-version.txt" 2>"$work/logs/omp-version.log" ||
  fail "the released Oh My Pi did not run; see $work/logs/omp-version.log"

pack() {
  local tree=$1 dest=$2 tarball
  mkdir -p "$dest/plugin"
  tarball=$(bash "$tree/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$dest/packed" 2>"$dest/pack.log") || fail "pi-envoy did not pack from $tree; see $dest/pack.log"
  tar -xzf "$tarball" -C "$dest/plugin" --strip-components=1
  [ -r "$dest/plugin/dist/envoy.js" ] || fail "the pi-envoy packed from $tree holds no dist/envoy.js"
  sha256sum "$tarball" >"$dest/plugin.sha256"
}
pack "$root" "$work/head"
base_plugin=
if [ -n "$base_tree" ]; then
  [ -d "$base_tree/node_modules" ] || fail "the base tree $base_tree is not installed"
  pack "$base_tree" "$work/base"
  base_plugin=$work/base/plugin/dist/envoy.js
fi
jq -n --arg omp "$omp" --arg natives "$work/natives" --arg pin "$version" --arg digest "$digest" \
  --arg plugin "$work/head/plugin/dist/envoy.js" --arg basePlugin "$base_plugin" \
  '{omp:$omp,natives:$natives,ompPin:$pin,ompArchiveSHA256:$digest,plugin:$plugin,basePlugin:$basePlugin}' >"$work/pi-rig.json.tmp"
mv "$work/pi-rig.json.tmp" "$work/pi-rig.json"
