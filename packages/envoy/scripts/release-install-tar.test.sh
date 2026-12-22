#!/usr/bin/env bash
# packages/envoy/scripts/release-install-tar.test.sh
#
# Proves what release-install-tar.sh writes, the node_modules.tar of dispatch_release_source
# (defs.bzl), over fixture installs laid out as Bun's isolated linker lays one out, with no Bun and
# no network. Each install has the root and a workspace, each with a node_modules/.bin, and a store
# of three entries: browserslist and update-browserslist-db, each a dependency of the other, and
# vite, which ships a .bin inside its own directory. It checks:
#   - two installs that differ only in update-browserslist-db's link to the bin of browserslist in
#     its store entry's .bin, as two `bun install` runs of one commit can, give the same tar;
#   - an install whose files and links have other times gives the same tar;
#   - the tar holds the root's and the workspace's node_modules/.bin, which `bun run` reads, each
#     store package's files and dependency links, and the .bin vite ships, and it holds no store
#     entry's .bin and no file outside a node_modules directory;
#   - two installs that differ in a link of the workspace's node_modules/.bin give two tars.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly script=$here/release-install-tar.sh
work="$(mktemp -d)"
readonly work
trap 'rm -rf "$work"' EXIT
failures=0

fail() {
  echo "FAIL: $*" >&2
  failures=$((failures + 1))
}

# install <dir> <peer bin: yes|no> <workspace vite bin: yes|no>
install() {
  local dir=$1 peer_bin=$2 vite_bin=$3
  local store=$dir/node_modules/.bun
  local browserslist=$store/browserslist@4.28.2/node_modules
  local update=$store/update-browserslist-db@1.2.3+d57303656020464d/node_modules
  local vite=$store/vite@7.1.0/node_modules

  mkdir -p "$browserslist/browserslist" "$browserslist/.bin"
  printf '{"name":"browserslist","bin":{"browserslist":"cli.js"}}\n' >"$browserslist/browserslist/package.json"
  printf '#!/usr/bin/env node\n' >"$browserslist/browserslist/cli.js"
  chmod 0755 "$browserslist/browserslist/cli.js"
  ln -s ../../update-browserslist-db@1.2.3+d57303656020464d/node_modules/update-browserslist-db "$browserslist/update-browserslist-db"
  ln -s ../browserslist/cli.js "$browserslist/.bin/browserslist"
  ln -s ../update-browserslist-db/cli.js "$browserslist/.bin/update-browserslist-db"

  mkdir -p "$update/update-browserslist-db" "$update/.bin"
  printf '{"name":"update-browserslist-db","bin":"cli.js"}\n' >"$update/update-browserslist-db/package.json"
  printf '#!/usr/bin/env node\n' >"$update/update-browserslist-db/cli.js"
  chmod 0755 "$update/update-browserslist-db/cli.js"
  ln -s ../../browserslist@4.28.2/node_modules/browserslist "$update/browserslist"
  ln -s ../update-browserslist-db/cli.js "$update/.bin/update-browserslist-db"
  if [ "$peer_bin" = yes ]; then
    ln -s ../browserslist/cli.js "$update/.bin/browserslist"
  fi

  mkdir -p "$vite/vite/bin" "$vite/vite/node_modules/.bin" "$vite/.bin"
  printf '{"name":"vite","bin":{"vite":"bin/vite.js"}}\n' >"$vite/vite/package.json"
  printf '#!/usr/bin/env node\n' >"$vite/vite/bin/vite.js"
  chmod 0755 "$vite/vite/bin/vite.js"
  printf 'bundled\n' >"$vite/vite/node_modules/.bin/bundled"
  ln -s ../vite/bin/vite.js "$vite/.bin/vite"

  mkdir -p "$store/node_modules"
  ln -s ../browserslist@4.28.2/node_modules/browserslist "$store/node_modules/browserslist"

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
install "$work/unlinked" no yes
install "$work/retimed" yes yes
find "$work/retimed" -exec touch -h -d '2001-02-03 04:05:06' {} +
install "$work/no-vite" yes no

for name in linked unlinked retimed no-vite; do
  bash "$script" "$work/$name" "$work/$name.tar"
done

cmp -s "$work/linked.tar" "$work/unlinked.tar" ||
  fail "two installs that differ only in a store entry's dependency bin link gave two tars"
cmp -s "$work/linked.tar" "$work/retimed.tar" ||
  fail "an install with other times gave another tar"
if cmp -s "$work/linked.tar" "$work/no-vite.tar"; then
  fail "two installs that differ in a workspace's node_modules/.bin link gave one tar"
fi

members=$(tar -tf "$work/linked.tar")
for want in \
  ./node_modules/.bin/vite \
  ./node_modules/vite \
  ./packages/dispatch/node_modules/.bin/vite \
  ./packages/dispatch/node_modules/vite \
  ./node_modules/.bun/browserslist@4.28.2/node_modules/browserslist/cli.js \
  ./node_modules/.bun/browserslist@4.28.2/node_modules/update-browserslist-db \
  ./node_modules/.bun/update-browserslist-db@1.2.3+d57303656020464d/node_modules/browserslist \
  ./node_modules/.bun/vite@7.1.0/node_modules/vite/node_modules/.bin/bundled \
  ./node_modules/.bun/node_modules/browserslist; do
  grep -qxF -- "$want" <<<"$members" || fail "the tar holds no $want"
done
if grep -E '^\./node_modules/\.bun/[^/]+/node_modules/\.bin(/|$)' <<<"$members"; then
  fail "the tar holds the store entries' .bin above"
fi
if grep -F './packages/dispatch/package.json' <<<"$members"; then
  fail "the tar holds a file outside a node_modules directory"
fi

if [ "$failures" -ne 0 ]; then
  echo "release-install-tar.test.sh: $failures failure(s)" >&2
  exit 1
fi
echo "release-install-tar.test.sh: ok"
