#!/usr/bin/env bash
# packages/envoy/scripts/release-install-tar.test.sh
#
# Proves what release-install-tar.sh writes, the node_modules.tar of dispatch_release_source
# (defs.bzl), over fixture installs laid out as Bun's isolated linker lays one out, with the pinned
# Bun ($BUN) and bazel/bun/finalize-cyclic-bins.mjs ($CYCLIC_BIN_FINALIZER), and no network. Each
# install has the root and a workspace, each with a node_modules/.bin, and a store of three
# entries: browserslist and update-browserslist-db, each a dependency of the other, and vite. It
# checks:
#   - two installs that differ only in update-browserslist-db's link to the bin of browserslist in
#     its store entry's .bin, which Bun 1.4.4 skips in some installs of one commit
#     (oven-sh/bun#30209), give one tar, and that tar holds the link;
#   - two installs that differ in the workspace's node_modules/.bin/vite give two tars.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly script=$here/release-install-tar.sh
readonly bun=${TEST_SRCDIR:?run it with bazel test}/${BUN:?}
readonly finalizer=$TEST_SRCDIR/${CYCLIC_BIN_FINALIZER:?}
work="$(mktemp -d)"
readonly work
trap 'rm -rf "$work"' EXIT
failures=0

fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# install <dir> <cyclic bin: yes|no> <workspace vite bin: yes|no>
install() {
  local dir=$1 cyclic_bin=$2 vite_bin=$3
  local store=$dir/node_modules/.bun
  local browserslist=$store/browserslist@4.28.2/node_modules
  local update=$store/update-browserslist-db@1.2.3+d57303656020464d/node_modules
  local vite=$store/vite@7.1.0/node_modules

  mkdir -p "$browserslist/browserslist" "$browserslist/.bin"
  printf '{"name":"browserslist","bin":{"browserslist":"cli.js"},"dependencies":{"update-browserslist-db":"^1.2.3"}}\n' \
    >"$browserslist/browserslist/package.json"
  printf '#!/usr/bin/env node\n' >"$browserslist/browserslist/cli.js"
  chmod 0755 "$browserslist/browserslist/cli.js"
  ln -s ../../update-browserslist-db@1.2.3+d57303656020464d/node_modules/update-browserslist-db "$browserslist/update-browserslist-db"
  ln -s ../browserslist/cli.js "$browserslist/.bin/browserslist"
  ln -s ../update-browserslist-db/cli.js "$browserslist/.bin/update-browserslist-db"

  mkdir -p "$update/update-browserslist-db" "$update/.bin"
  printf '{"name":"update-browserslist-db","bin":"cli.js","peerDependencies":{"browserslist":">= 4.21.0"}}\n' \
    >"$update/update-browserslist-db/package.json"
  printf '#!/usr/bin/env node\n' >"$update/update-browserslist-db/cli.js"
  chmod 0755 "$update/update-browserslist-db/cli.js"
  ln -s ../../browserslist@4.28.2/node_modules/browserslist "$update/browserslist"
  ln -s ../update-browserslist-db/cli.js "$update/.bin/update-browserslist-db"
  if [ "$cyclic_bin" = yes ]; then
    ln -s ../browserslist/cli.js "$update/.bin/browserslist"
  fi

  mkdir -p "$vite/vite/bin" "$vite/.bin"
  printf '{"name":"vite","bin":{"vite":"bin/vite.js"}}\n' >"$vite/vite/package.json"
  printf '#!/usr/bin/env node\n' >"$vite/vite/bin/vite.js"
  chmod 0755 "$vite/vite/bin/vite.js"
  ln -s ../vite/bin/vite.js "$vite/.bin/vite"

  mkdir -p "$dir/node_modules/.bin"
  ln -s .bun/vite@7.1.0/node_modules/vite "$dir/node_modules/vite"
  ln -s ../vite/bin/vite.js "$dir/node_modules/.bin/vite"

  mkdir -p "$dir/packages/dispatch/node_modules/.bin"
  printf '{"name":"@legion/dispatch"}\n' >"$dir/packages/dispatch/package.json"
  ln -s ../../../node_modules/.bun/vite@7.1.0/node_modules/vite "$dir/packages/dispatch/node_modules/vite"
  if [ "$vite_bin" = yes ]; then
    ln -s ../vite/bin/vite.js "$dir/packages/dispatch/node_modules/.bin/vite"
  fi
}

install "$work/linked" yes yes
install "$work/skipped" no yes
install "$work/no-vite" yes no

for name in linked skipped no-vite; do
  bash "$script" "$bun" "$finalizer" "$work/$name" "$work/$name.tar"
done

cmp -s "$work/linked.tar" "$work/skipped.tar" ||
  fail "two installs that differ only in a cyclic bin link Bun skipped gave two tars"
grep -qxF ./node_modules/.bun/update-browserslist-db@1.2.3+d57303656020464d/node_modules/.bin/browserslist \
  <(tar -tf "$work/skipped.tar") ||
  fail "the tar of the install whose cyclic bin link Bun skipped holds no such link"
if cmp -s "$work/linked.tar" "$work/no-vite.tar"; then
  fail "two installs that differ in the workspace's node_modules/.bin/vite gave one tar"
fi

if [ "$failures" -ne 0 ]; then
  echo "release-install-tar.test.sh: $failures failure(s)" >&2
  exit 1
fi
echo "release-install-tar.test.sh: ok"
