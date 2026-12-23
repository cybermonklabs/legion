#!/usr/bin/env bash
# release-install-tar.sh <bun> <finalizer> <tree> <tar>
#
# Writes <tar>, the install of <tree> that build-dispatch-build.sh --node-modules extracts in place
# of `bun install`: every node_modules directory of <tree> at its path from <tree>, in name order,
# each member's time 0 and owner 0. dispatch_release_source (defs.bzl) runs it after the commit's
# `bun install`, with the pinned Bun as <bun> and bazel/bun/finalize-cyclic-bins.mjs as
# <finalizer>, so its output is the same for every install of one commit.
#
# It first runs the finalizer over <tree>, as bun_install (bazel/bun/repositories.bzl) does over
# @bun_deps. Bun 1.4.4 links a dependency's bin into a store entry's node_modules/.bin without
# waiting for the dependency when the two are on a dependency cycle (browserslist and
# update-browserslist-db are one; oven-sh/bun#30209), and skips a bin whose file is not written
# yet, so whether that link is there depends on which of Bun's threads ran first. The finalizer
# adds each link Bun skipped, from the resolved package links and their bin metadata.
set -euo pipefail

[ "$#" -eq 4 ] || {
  echo "usage: release-install-tar.sh <bun> <finalizer> <tree> <tar>" >&2
  exit 2
}
bun=$1
finalizer=$2
tree=$3
tar=$4

"$bun" "$finalizer" "$tree" >&2
list=$(mktemp "${TMPDIR:-/tmp}/release-install-tar.XXXXXX")
trap 'rm -f -- "$list"' EXIT
(cd -- "$tree" && find . -name node_modules -type d -prune -print | LC_ALL=C sort) >"$list"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$tar" -C "$tree" -T "$list"
