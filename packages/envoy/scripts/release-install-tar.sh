#!/usr/bin/env bash
# release-install-tar.sh <tree> <tar>
#
# Writes <tar>, the install of <tree> that build-dispatch-build.sh --node-modules extracts in place
# of `bun install`: every node_modules directory of <tree> at its path from <tree>, in name order,
# each member's time 0 and owner 0. dispatch_release_source (defs.bzl) runs it after the commit's
# `bun install`, so its output is the same for every install of one commit.
#
# It leaves out the .bin directory of each entry of Bun's store,
# node_modules/.bun/<entry>/node_modules/.bin. Bun links there the bins of the entry's package and
# of its dependencies, for that package's own lifecycle scripts, and no release build runs one: the
# install runs with --ignore-scripts, the build runs no install, and the `bun run` of the build in a
# workspace puts only that workspace's and the root's node_modules/.bin on PATH, which the tar keeps.
# Bun 1.4.4 links a dependency's bin there without waiting for the dependency when the two are on a
# dependency cycle (browserslist and update-browserslist-db are one; oven-sh/bun#30209), and skips a
# bin whose file is not written yet, so whether that link is there depends on which of Bun's threads
# ran first. --anchored and --no-wildcards-match-slash keep a .bin that a package ships inside its
# own directory, which comes from its tarball.
set -euo pipefail

[ "$#" -eq 2 ] || {
  echo "usage: release-install-tar.sh <tree> <tar>" >&2
  exit 2
}
tree=$1
tar=$2

list=$(mktemp "${TMPDIR:-/tmp}/release-install-tar.XXXXXX")
trap 'rm -f -- "$list"' EXIT
(cd -- "$tree" && find . -name node_modules -type d -prune -print | LC_ALL=C sort) >"$list"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner \
  --anchored --no-wildcards-match-slash --exclude='./node_modules/.bun/*/node_modules/.bin' \
  -cf "$tar" -C "$tree" -T "$list"
