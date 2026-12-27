#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: %s --commit <sha> --out <dir> [--archive <tar>] [--node-modules <tar>]\n' "$0" >&2
  exit 2
}

fail() {
  printf 'build-comment-host: %s\n' "$*" >&2
  exit 1
}

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)
readonly root
readonly entry=packages/claude-envoy/scripts/comment-host.ts

commit=
out=
archive=
node_modules=
while (($# > 0)); do
  (($# >= 2)) || usage
  case "$1" in
    --commit) commit=$2 ;;
    --out) out=$2 ;;
    --archive) archive=$2 ;;
    --node-modules) node_modules=$2 ;;
    *) usage ;;
  esac
  shift 2
done
[[ -n "$out" && "$commit" =~ ^[0-9a-f]{40}$ ]] || usage
[[ ! -e "$out" ]] || fail "$out exists already; name a directory that does not."

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
tree=$work/tree
mkdir -p -- "$tree"
if [[ -n "$archive" ]]; then
  tar -xf "$archive" -C "$tree" || fail "could not read the archive $archive."
else
  git -C "$root" archive "$commit" | tar -x -C "$tree" ||
    fail "could not read commit $commit in $root; fetch it first."
fi
[[ ! -e "$tree/$entry" ]] || cmp -s -- "$root/$entry" "$tree/$entry" ||
  fail "commit $commit has its own $entry, which differs from this checkout's."
mkdir -p -- "$(dirname -- "$tree/$entry")"
cp -- "$root/$entry" "$tree/$entry"

if [[ -n "$node_modules" ]]; then
  tar -xf "$node_modules" -C "$tree" || fail "could not read the installed packages in $node_modules."
else
  (cd -- "$tree" && bun install --frozen-lockfile --ignore-scripts >&2) || fail "bun install of $commit failed."
fi
(cd -- "$tree/packages/claude-envoy" && bun -e '
  import { daemonContract } from "@legion/contracts/daemon-contract"
  const manifest = await Bun.file("package.json").json()
  manifest.legion = { ...manifest.legion, daemonApiVersion: daemonContract(manifest, process.cwd()) }
  await Bun.write("package.json", JSON.stringify(manifest))
') || fail "could not write the daemon contract of $commit into the manifest that the host reads."
mkdir -p -- "$out"
(cd -- "$tree/packages/claude-envoy" && bun build scripts/comment-host.ts --target bun --outfile "$work/comment-host.js" >&2) ||
  fail "bun build of the host at $commit failed."
cp -- "$work/comment-host.js" "$out/comment-host.js"
printf '%s\n' "$commit" >"$out/COMMIT"
(cd -- "$out" && sha256sum -- comment-host.js) >&2
