#!/usr/bin/env bash
set -uo pipefail

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$scripts/../../.." && pwd -P)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-source-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
cd -- "$work" || exit 1

export HOME="$work" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL="$work/gitconfig"
export GIT_AUTHOR_NAME=Release GIT_AUTHOR_EMAIL=release@example.invalid
export GIT_COMMITTER_NAME=Release GIT_COMMITTER_EMAIL=release@example.invalid
git init -q -b main origin
git -C origin config uploadpack.allowFilter true
commit() {
  echo "$1" >origin/go.sum
  git -C origin add go.sum && git -C origin commit -q -m "$1" && git -C origin rev-parse HEAD
}
old=$(commit old)
floor=$(commit floor)
release=$(commit release)
git -C origin checkout -q -b side
side=$(commit side)
git -C origin checkout -q main

mkdir bin tools
printf '#!/bin/sh\nexec %q "$@"\n' "$(command -v git)" >tools/git
# Between tries the script sleeps; this test does not wait for it.
printf '#!/bin/sh\necho "$1" >>"%s/sleeps"\n' "$work" >bin/sleep
cat >tools/bun <<'SH'
#!/usr/bin/env bash
[[ $1 == install ]] || exit 0
printf '%s\n' "$*" >>"$CALLS/install"
[[ ! -e node_modules ]] || { echo 'a failed try left its node_modules' >&2; exit 9; }
mkdir -p node_modules/package && echo code >node_modules/package/index.js
if (($(wc -l <"$CALLS/install") <= ${INSTALL_STUCK:-0})); then
  # timeout leads this process group, and its alarm is what ends the try.
  read -r _ _ _ _ group _ </proc/$$/stat
  kill -ALRM "$group"
  exec /bin/sleep 300
fi
(($(wc -l <"$CALLS/install") > ${INSTALL_FAILS:-0}))
SH
cat >tools/module-proxy.sh <<'SH'
#!/usr/bin/env bash
echo "$5 $6 $(cat "$3/go.sum")" >>"$CALLS/modules"
echo 'a sum that go wrote' >>"$3/go.sum"
mkdir -p "$4" && echo module >"$4/module.zip"
(($(wc -l <"$CALLS/modules") > ${MODULES_FAILS:-0}))
SH
touch tools/go tools/pinned.sh tools/finalizer.mjs
cp "$root/bazel/bun/check-optional-packages.mjs" "$scripts/release-install-tar.sh" "$scripts/release-source.sh" tools/
chmod +x bin/* tools/*
export PATH="$work/bin:$PATH"

run() {
  local limit=$1 sha=$2
  export CALLS="$work/calls"
  rm -rf calls out sleeps && mkdir calls out
  status=0
  bash tools/release-source.sh "$limit" 300 "${BUN:-tools/bun}" tools/go tools/git tools/pinned.sh tools/module-proxy.sh \
    tools/release-install-tar.sh tools/finalizer.mjs tools/check-optional-packages.mjs "file://$work/origin" "$sha" "$floor" "${3:-False}" out >log 2>&1 || status=$?
  log=$(<log)
}

says() { grep -qE "$1" log && echo true || echo false; }

INSTALL_FAILS=2 MODULES_FAILS=2 run 1200 "$release"
check "two failed tries of a download, then a good one, pass" "$(is "$status" 0)"
check "source.tar is the commit's" "$(is "$(git get-tar-commit-id <out/source.tar)" "$release")"
check "node_modules.tar holds the install" "$(is "$(tar -xOf out/node_modules.tar ./node_modules/package/index.js)" code)"
check "goproxy holds the modules" "$(is "$(<out/goproxy/module.zip)" module)"
check "each module try reads the commit's own sums" "$(is "$(sort -u calls/modules)" "dispatch_release_source released release")"
check "pi-shared is left out unless asked for" "$(contains "$(<calls/install)" '!./packages/pi-shared')"
check "the work directory is gone" "$([ ! -e out.work ] && echo true || echo false)"

run 1200 "$release" True
check "a release with pi-shared installs it" "$(is "$status $(grep -c pi-shared calls/install)" "0 0")"

DISPATCH_SHARED_PROXY=1 MODULES_FAILS=9 run 1200 "$release"
check "a shared proxy leaves no local proxy or module download, and keeps both archives" \
  "$([ "$status" = 0 ] && [ ! -e calls/modules ] && [ ! -e out/goproxy ] && [ -s out/source.tar ] && [ -s out/node_modules.tar ] && echo true || echo false)"

MODULES_FAILS=9 run 1200 "$release"
check "a download that keeps failing fails the fetch" "$(is "$status" 1)"
check "it is tried three times" "$(is "$(wc -l <calls/modules)" 3)"
check "the failure names the commit and the step" "$(says "$release: try 3 of 3 ended after [0-9]+ s \(exit 1\): download the Go modules")"

INSTALL_STUCK=1 run 1200 "$release"
check "a download that stands still is tried again" "$(is "$status $(wc -l <calls/install)" "0 2")"
check "its end names the commit, the time and the step" "$(says "$release: try 1 of 3 ended after [0-9]+ s \(its limit is 300 s\): install the locked Bun packages")"

run 0 "$release"
check "the limit of the whole fetch ends it" "$(is "$status $(contains "$log" "$release: the limit of 0 s passed before try 1 of: fetch the commit")" "1 true")"
check "its end leaves no work directory" "$([ ! -e out.work ] && echo true || echo false)"

run 1200 "$side"
check "a commit outside main is refused" "$(is "$status $(contains "$log" 'is no commit of main')" "1 true")"
run 1200 "$old"
check "a commit older than the floor is refused" "$(is "$status $(contains "$log" 'is older than the floor')" "1 true")"
check "a refused commit installs nothing" "$([ ! -e calls/install ] && echo true || echo false)"

mkdir -p registry/{parent,optional}/package
bun -e '
const { platform, arch } = process;
const write = (name, more) => Bun.write(`registry/${name}/package/package.json`, JSON.stringify({ name, version: "1.0.0", ...more }));
await write("parent", { optionalDependencies: { optional: "1.0.0" } });
await write("optional", { os: [platform], cpu: [arch] });'
for name in parent optional; do tar -czf "registry/$name.tgz" -C "registry/$name" package; done
cat >registry/serve.mjs <<'JS'
import { existsSync, readFileSync } from "node:fs";
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch(request) {
    const name = new URL(request.url).pathname.slice(1);
    if (name === "optional.tgz" && existsSync("down")) return new Response("", { status: 503 });
    if (name.endsWith(".tgz")) return new Response(Bun.file(name));
    const manifest = JSON.parse(readFileSync(`${name}/package/package.json`, "utf8"));
    const dist = { tarball: `${server.url}${name}.tgz` };
    return Response.json({ name, "dist-tags": { latest: "1.0.0" }, versions: { "1.0.0": { ...manifest, dist } } });
  },
});
await Bun.write("url", String(server.url));
JS
(cd registry && exec bun serve.mjs) &
server=$!
trap 'kill "$server"; rm -rf -- "$work"' EXIT
until [ -s registry/url ]; do kill -0 "$server" || exit 1; /bin/sleep 0.1; done
echo '{ "name": "release", "workspaces": [], "dependencies": { "parent": "1.0.0" } }' >origin/package.json
printf '[install]\nregistry = "%s"\nlinker = "isolated"\n' "$(<registry/url)" >origin/bunfig.toml
(cd origin && bun install --lockfile-only >/dev/null 2>&1)
git -C origin add package.json bunfig.toml bun.lock
installed=$(commit installed)

BUN=$(type -P bun) run 1200 "$installed"
check "an install with its optional package passes" "$(is "$status $(tar -tf out/node_modules.tar | grep -c '/optional/package.json$')" "0 1")"
touch registry/down
BUN=$(type -P bun) run 1200 "$installed"
check "an optional package that the registry answers with 503 fails the fetch" "$(is "$status $(says "$installed: try 3 of 3 ended after [0-9]+ s \(exit 1\): install the locked Bun packages")" "1 true")"
check "the failure names the package" "$(says 'lacks optional, which bun.lock gives for this machine')"
check "it stores no install" "$([ ! -e out/node_modules.tar ] && echo true || echo false)"

summary "release-source.sh"
