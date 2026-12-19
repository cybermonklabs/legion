#!/usr/bin/env bash
# Packs one of this checkout's two Oh My Pi plugins, @sjawhar/pi-envoy (packages/pi-envoy) or
# @sjawhar/pi-legion (packages/pi-legion), exactly as the release packs it, into a tarball holding
# what `npm pack` ships (package.json `files`: dist/ with the one bundle and the prepack's
# dist/skills, the Legion plugin's agents/, the packed manifest). Every script that installs a
# branch-built plugin packs through here (lib/install-plugin-profile.sh, which the stage proofs and
# the skill-scenario rig call), so the plugins they run are the ones the release publishes. The
# worker image packs on its own, as release.yaml does, with the same jq rewrite and `bun pm pack`;
# the prepack (scripts/pi-plugin-prepack.sh) refuses any other omp.extensions.
#
#   scripts/e2e/lib/pack-plugin.sh <pi-envoy|pi-legion> <out dir> [--daemon-contract <n>]
#
# The first argument is the package's directory under packages/, and nothing else is taken: the
# other workspace packages are not plugins. Stdout is one line, the tarball's path; every step's own
# output goes to stderr. <out dir> is created if missing and must hold no tarball already.
#
# --daemon-contract <n>, after the two arguments, makes pi-legion's packed manifest declare n, a
# positive integer, in place of the tree's contract, so the bundle, which inlines that manifest,
# registers n: relaunch-plugin-contract.sh packs the pi-legion of a contract before the tree's this
# way, the plugin an older worker image carries. It is refused, with exit 2 and a line that says
# why, for pi-envoy, which speaks no contract, and for a value that is not a positive integer.
# Without it the pack is the release's; every other caller passes the two arguments alone.
#
# The pack runs in a staged copy of the checkout under this run's temp directory, never in the
# checkout itself: a test of this checkout that reads the committed manifest while a pack runs
# beside it (`bun test --parallel`, where a skill-scenario rig row builds a profile from this
# checkout) would otherwise read the rewrite. The stage holds a copy of the package's own files,
# without dist/ (the prepack builds it) and with node_modules linked; every other top-level entry
# of the checkout, and every other package, is a symlink to the checkout's. So the prepack's
# `../../scripts`, its skills/ and the bundle's imports, @legion/* among them, resolve as they do in
# the checkout, and the bundle's code is the one a pack in the checkout builds. The imports resolve
# through the package's node_modules, whose links point at the workspace packages and into the
# root's node_modules/.bun store; `bun install --frozen-lockfile` at the root writes both
# node_modules first. Only the source-path comments bun writes above each inlined module differ:
# bun writes them from the stage to the module's real path, so they name the checkout by its
# absolute path where a pack in place writes `../../node_modules/…`. Nothing reads those comments.
# A checkout without either node_modules, the root's or the package's own, is refused before
# anything is staged.
#   1. stage the package                       this script's own need: the checkout is read, never written
#   2. omp.extensions -> the packed bundle     release.yaml pi_envoy_build/pi_legion_build "Point extensions at the packed bundle"; worker.Dockerfile's `jq '.omp.extensions = …'`
#      pi-legion: legion.daemonApiVersion ->   pi_legion_build's "Set release version"; worker.Dockerfile's same jq
#      the tree's contract (scripts/daemon-contract.sh), or --daemon-contract's n
#   3. bun pm pack; its prepack builds dist/   release.yaml "Pack extension"; the prepack's `bun build`
# Each source is cited by what it runs, never by line number: the lines move with every edit
# above them. Of release.yaml's "Set release version", only pi-legion's contract is written here:
# the tarball carries the checkout's own version. No committed manifest names the contract; the
# packed one declares the tree's, the number the daemon built from this tree requires of the
# installed manifest, unless --daemon-contract names another. The bundle is the committed
# manifest's one extension entry, extensions/<entry>.ts, as dist/<entry>.js: the list the prepack
# requires. The bundle inlines package.json, so it is built while the staged manifest names the
# packed bundle and the contract, as the release builds it.
set -euo pipefail

me=pack-plugin
usage="usage: $0 <pi-envoy|pi-legion> <out dir> [--daemon-contract <n>]"
refuse() {
  echo "$me: $*" >&2
  echo "$usage" >&2
  exit 2
}

[ $# -eq 2 ] || [ $# -eq 4 ] || refuse "expected two arguments, the package to pack (pi-envoy or pi-legion) and the directory the tarball is written to, and optionally --daemon-contract <n> after them"
package=$1
case "$package" in
pi-envoy | pi-legion) ;;
*) refuse "'$package' is not a plugin this checkout packs; the first argument is pi-envoy or pi-legion" ;;
esac
# The contract the packed pi-legion declares in place of the tree's, when the caller names one.
declared=
if [ $# -eq 4 ]; then
  [ "$3" = --daemon-contract ] || refuse "'$3' is no option of this script; the one it takes, after the two arguments, is --daemon-contract <n>"
  [ "$package" = pi-legion ] || refuse "--daemon-contract is for pi-legion alone: $package speaks no daemon API contract"
  [[ $4 =~ ^[1-9][0-9]*$ ]] || refuse "--daemon-contract takes a positive integer, and '$4' is not one"
  declared=$4
fi
out=$(realpath -m -- "$2")
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
case "$out/" in
"$root"/*) refuse "<out dir> $out is inside the checkout $root, where jj would snapshot the tarball" ;;
esac
mkdir -p "$out"
if compgen -G "$out/*.tgz" >/dev/null; then
  refuse "<out dir> $out already holds a tarball, so the one this run packs could not be told apart"
fi

src=$root/packages/$package
manifest=$src/package.json
# The pack installs nothing. The bundle's imports, @legion/* among them, resolve through the
# package's own node_modules, which the stage links, and its links point at the workspace packages
# and into the root's node_modules/.bun store; `bun install --frozen-lockfile` at the checkout's
# root writes both. A checkout missing either (a new worktree, say) is refused here, naming the one
# missing, before anything is staged: the prepack's build would otherwise fail on each import it
# cannot resolve.
for modules in "$root/node_modules" "$src/node_modules"; do
  [ -d "$modules" ] || refuse "$modules is missing: run \`bun install --frozen-lockfile\` at the checkout's root $root, then pack again"
done
# The prepack's `bun build` runs in the stage, and Bun reads a `\` in a path as a separator and
# loads no module from a path holding a `?`. So the stage goes under the closest directory at or
# above TMPDIR's real path that holds neither, never the filesystem root, else /tmp, as
# bunModuleRoot (packages/test-fixtures/src/bun-module-root.ts) picks a root for Bun's modules.
base=$(realpath -m -- "${TMPDIR:-/tmp}")
while [[ $base == *[?\\]* ]]; do base=$(dirname -- "$base"); done
[ "$base" != / ] || base=/tmp
work=$(mktemp -d "$base/$me.XXXXXXXX")
# cleanup is the EXIT trap. It keeps the run's status: a stage it cannot remove (a copied
# directory without owner write, say) must not turn a pack that succeeded into a failure, which
# every caller would read as a failed pack.
cleanup() {
  local st=$?
  rm -rf "$work" || true
  exit "$st"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
# bash's `Terminated` notice for an interrupted pack, written to a stderr whose reader has gone,
# would otherwise kill the script of SIGPIPE before the EXIT trap removes the stage.
trap '' PIPE

# The stage: every top-level entry of the checkout but packages/, and every package but this one,
# as a symlink; this package's own files copied with their modes (the prepack takes group and other
# write from what it ships, so a copy that kept less would hide what it normalizes), its
# node_modules linked, its dist/ left out.
stage=$work/stage
staged=$stage/packages/$package
# A staging step that fails (the mkdir, an ln or a cp below) still ends the run, with its own status,
# through set -e and the EXIT trap; this ERR trap, armed for the staging alone, first lists what the
# stage holds to stderr. An ls that fails prints its own error in place of its listing.
list_stage() {
  echo "$me: a staging step failed with status $?; the stage holds:" >&2
  ls -la "$stage" >&2 || true
  ls -la "$stage/packages" >&2 || true
}
trap list_stage ERR
mkdir -p "$staged"
shopt -s nullglob dotglob
# Explicit destinations avoid the trailing-slash directory form that sandbox filesystems can reject.
for path in "$root"/*; do
  [ "${path##*/}" = packages ] || ln -s "$path" "$stage/${path##*/}"
done
for path in "$root"/packages/*; do
  [ "${path##*/}" = "$package" ] || ln -s "$path" "$stage/packages/${path##*/}"
done
for path in "$src"/*; do
  case "${path##*/}" in
  dist) ;;
  node_modules) ln -s "$path" "$staged/node_modules" ;;
  *) cp -a "$path" "$staged/" ;;
  esac
done
shopt -u nullglob dotglob
trap - ERR

# The committed manifest names one source entry, extensions/<entry>.ts; the packed one names that
# entry's bundle alone, ["dist/<entry>.js"], the only list the prepack packs.
entry=$(jq -r 'if (.omp.extensions | length) == 1 then .omp.extensions[0] else empty end' "$manifest")
case "$entry" in
extensions/*.ts) entry=${entry#extensions/} && entry=${entry%.ts} ;;
*) refuse "$manifest names omp.extensions $(jq -c '.omp.extensions' "$manifest"); the committed list is one source entry, extensions/<entry>.ts" ;;
esac
# pi-legion's packed manifest declares the tree's daemon API contract, or the one --daemon-contract
# names, which its bundle inlines and the daemon's boot gate reads off the installed manifest;
# pi-envoy speaks no contract.
filter='.omp.extensions = [$bundle]'
contract=null
if [ "$package" = pi-legion ]; then
  if [ -n "$declared" ]; then
    contract=$declared
  else
    contract=$(bash "$root/scripts/daemon-contract.sh")
  fi
  filter="$filter | .legion.daemonApiVersion = \$contract"
fi
# Written through the copy's own file, so it keeps the mode the copy took from the checkout's.
jq --arg bundle "dist/$entry.js" --argjson contract "$contract" "$filter" "$manifest" >"$staged/package.json"

# `bun pm pack` reads a `\` in its --destination as a separator too, so it packs into the run's
# directory, and the tarball moves to <out dir> from there.
packed=$work/packed
mkdir "$packed"
(cd "$staged" && bun pm pack --destination "$packed") >&2
tarballs=("$packed"/*.tgz)
if [ "${#tarballs[@]}" != 1 ] || [ ! -f "${tarballs[0]}" ]; then
  echo "$me: bun pm pack left ${#tarballs[@]} entries matching $packed/*.tgz; expected one tarball" >&2
  exit 1
fi
mv -- "${tarballs[0]}" "$out/"
printf '%s\n' "$out/${tarballs[0]##*/}"
