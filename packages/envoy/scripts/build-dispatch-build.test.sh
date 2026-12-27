#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
work=$(cd "$work" && pwd -P)
trap 'chmod -R u+rwx "$work"; rm -rf "$work"' EXIT

clean_git() {
  env -i PATH="$PATH" HOME="$work/setup-home" GIT_CONFIG_NOSYSTEM=1 git -c user.name=test -c user.email=test@example.com \
    -c protocol.file.allow=always "$@"
}

origin=$work/origin
mkdir -p "$work/setup-home" "$work/home/.config/git" "$work/bin" "$work/capture" "$origin/packages/contracts" "$origin/packages/dispatch"
clean_git init -q -b main "$origin"
printf 'const A = 1\n' >"$origin/a.go"
printf 'const R = 1\n' >"$origin/r.go"
printf 'fetched on demand\n' >"$origin/l.txt"
printf 'contracts\n' >"$origin/packages/contracts/README"
printf 'dispatch\n' >"$origin/packages/dispatch/README"
clean_git -C "$origin" add -A
clean_git -C "$origin" commit -q -m 'the commit to build'
clean_git -C "$origin" config uploadpack.allowFilter true
clean_git -C "$origin" config uploadpack.allowAnySHA1InWant true
sha=$(clean_git -C "$origin" rev-parse HEAD)

checkout=$work/checkout
clean_git clone -q --filter=blob:none --no-checkout "file://$origin" "$checkout"
clean_git -C "$checkout" config filter.caller.smudge "sed s/A/B/"
printf 'a.go filter=caller\n' >"$checkout/.git/info/attributes"
other=$(printf 'const R = 2\n' | clean_git -C "$checkout" hash-object -w --stdin)
clean_git -C "$checkout" replace -f "$(clean_git -C "$checkout" rev-parse "$sha:r.go")" "$other"
mkdir -p "$work/template/info"
printf 'a.go text eol=crlf\n' >"$work/template/info/attributes"
printf '[core]\n\tautocrlf = true\n[init]\n\ttemplateDir = %s\n[tar]\n\tumask = 0777\n' "$work/template" >"$work/home/.gitconfig"
printf '*.txt text eol=crlf\n' >"$work/home/.config/git/attributes"

cat >"$work/bin/bun" <<STUB
#!/usr/bin/env bash
printf '%s\n' "\$*" >>"\$CAPTURE/bun.log"
if [[ "\$*" == *build:web* ]]; then
  cp -- ../../a.go ../../r.go ../../l.txt "\$CAPTURE/"
  printf '%s\n' "\$DISPATCH_BUILD" >"\$CAPTURE/web-stamp"
  if [[ -f ../../node_modules/frozen ]]; then
    cp -- ../../node_modules/frozen "\$CAPTURE/frozen"
  fi
  mkdir -p web/dist/assets
  printf '<script type="module" crossorigin src="/assets/entry.js"></script>\n' >web/dist/index.html
  printf 'entry\n' >web/dist/assets/entry.js
  printf 'lazy\n' >web/dist/assets/lazy.js
  printf '' >web/dist/assets/empty.js
  printf 'hidden\n' >web/dist/assets/.hidden.js
  printf 'map\n' >web/dist/assets/entry.js.map
  mkdir -p web/dist/assets/nested
  printf 'nested\n' >web/dist/assets/nested/chunk.js
fi
STUB
chmod +x "$work/bin/bun"

echo "the checkout is a partial clone that lacks l.txt"
lacks=true
env GIT_NO_LAZY_FETCH=1 git -C "$checkout" cat-file -e "$sha:l.txt" 2>/dev/null && lacks=false
check "the checkout holds no blob of l.txt" "$lacks"

build() {
  local case=$1 what=$2 status=0 out
  shift 2
  mkdir -p "$work/capture-$case"
  echo "the build's archive holds each file as the commit stores it ($what)"
  out=$(env -i PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work" CAPTURE="$work/capture-$case" "$@" \
    "$script_dir/build-dispatch-build.sh" --commit "$sha" --repo "$checkout" --web-only --out "$work/build-$case" \
    --receipt "$work/receipt-$case" 2>&1) || status=$?
  check "it builds" "$(is "$status" 0)"
  check "a.go is as committed, with no filter of the checkout or attribute of the caller's template" \
    "$(is "$(od -An -c "$work/capture-$case/a.go")" "$(printf 'const A = 1\n' | od -An -c)")"
  check "r.go is as committed, with no replace ref of the checkout" \
    "$(is "$(od -An -c "$work/capture-$case/r.go")" "$(printf 'const R = 1\n' | od -An -c)")"
  check "l.txt, which the partial clone lacked, is fetched and as committed, with no attribute or autocrlf of the caller" \
    "$(is "$(od -An -c "$work/capture-$case/l.txt")" "$(printf 'fetched on demand\n' | od -An -c)")"
  check "the build names its commit" "$(contains "$out" "built $sha ($sha) in ")"
  check "its receipt lists the web parts" \
    "$(is "$(cat "$work/receipt-$case")" "$(printf 'build-dispatch-build: built %s (%s) in %s\n' "$sha" "$sha" "$work/build-$case"
      cd "$work/build-$case" && sha256sum web/index.html web/assets/entry.js)")"
}

build own "the caller's HOME"
build git-dir "and GIT_DIR names the checkout" GIT_DIR="$checkout/.git"
build common-dir "and GIT_COMMON_DIR names the checkout" GIT_COMMON_DIR="$checkout/.git"
build tar-options "and TAR_OPTIONS excludes a.go" TAR_OPTIONS=--exclude=a.go

echo "each build fetched l.txt into its own archive repository, not the checkout"
lacks=true
env GIT_NO_LAZY_FETCH=1 git -C "$checkout" cat-file -e "$sha:l.txt" 2>/dev/null && lacks=false
check "the checkout still holds no blob of l.txt" "$lacks"

echo "the checkout's filter, attributes and replace refs and the caller's git configuration change a plain git archive"
plain=$(cd "$checkout" && env -i PATH="$PATH" HOME="$work/home" git archive "$sha" a.go r.go | tar -xO)
check "the plain archive applies the checkout's filter" "$(contains "$plain" "const B = 1")"
check "the plain archive follows the checkout's replace ref" "$(contains "$plain" "const R = 2")"

archive_src=$work/archive-src
mkdir -p "$archive_src"
clean_git -C "$origin" archive "$sha" | tar -x -C "$archive_src"
mkdir -p "$archive_src/packages/envoy-client/scripts" "$archive_src/packages/envoy/internal/dispatch/pmdoc/testdata/corpus" \
  "$archive_src/packages/envoy/internal/dispatch/pmdoc/schema" "$archive_src/packages/envoy/internal/dispatch/text/testdata"
printf 'corpus\n' >"$archive_src/packages/envoy/internal/dispatch/pmdoc/testdata/corpus/document"
printf '{}\n' >"$archive_src/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"
printf 'text\n' >"$archive_src/packages/envoy/internal/dispatch/text/testdata/reference"
cat >"$archive_src/packages/envoy-client/scripts/build-dispatch-cli.sh" <<'STUB'
#!/usr/bin/env bash
printf 'dispatch command\n' >"$1/dispatch.js"
STUB
tar -cf "$work/source.tar" -C "$archive_src" .
mkdir -p "$work/install/node_modules"
printf 'frozen\n' >"$work/install/node_modules/frozen"
tar -cf "$work/install.tar" -C "$work/install" node_modules

refuse() {
  local option=$1 value=$2 status=0
  shift 2
  mkdir -p "$work/capture-refused$option"
  env -i PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work" CAPTURE="$work/capture-refused$option" \
    "$script_dir/build-dispatch-build.sh" --commit "$sha" --web-only "$option" "$value" \
    --out "$work/refused$option" "$@" >/dev/null 2>&1 || status=$?
  check "$option is a usage error" "$(is "$status" 2)"
  check "$option creates no output" "$([[ ! -e "$work/refused$option" ]] && echo true || echo false)"
}

echo "the Git entry refuses the archive core's options"
refuse --archive "$work/source.tar"
refuse --node-modules "$work/install.tar" --repo "$checkout"

cat >"$work/bin/go" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >"$CAPTURE/go.log"
while (($# > 0)); do
  if [[ "$1" == -o ]]; then
    printf '#!/usr/bin/env bash\nexit 0\n' >"$2"
    chmod +x "$2"
    exit 0
  fi
  shift
done
exit 1
STUB
cat >"$work/bin/git" <<'STUB'
#!/usr/bin/env bash
printf 'unexpected Git invocation\n' >&2
exit 1
STUB
chmod +x "$work/bin/go" "$work/bin/git"

echo "the core builds the full layout and receipt"
case_dir=$work/archive-core
mkdir -p "$case_dir/capture"
status=0
out=$(env -i PATH="$work/bin:$PATH" CAPTURE="$case_dir/capture" TAR_OPTIONS=--exclude=a.go \
  "$script_dir/build-dispatch-archive.sh" --commit "$sha" --archive "$work/source.tar" --node-modules "$work/install.tar" \
  --out "$case_dir/build" --receipt "$case_dir/receipt" 2>&1) || status=$?
check "the core builds without Git" "$(is "$status" 0)"
check "the core records the exact commit" "$(is "$(cat "$case_dir/build/COMMIT")" "$sha")"
check "the core keeps the committed source under hostile TAR_OPTIONS" \
  "$(is "$(cat "$case_dir/capture/a.go")" 'const A = 1')"
check "the core extracts the frozen install" "$(is "$(cat "$case_dir/capture/frozen")" frozen)"
check "the core skips the registry install" "$(is "$(contains "$(cat "$case_dir/capture/bun.log")" 'install')" false)"
check "the core stamps the web build" "$(is "$(cat "$case_dir/capture/web-stamp")" "$sha")"
check "the core stamps the server" \
  "$(contains "$(cat "$case_dir/capture/go.log")" "build -tags testhooks -ldflags -X main.buildCommit=$sha -o ")"
check "the core copies the server, command and server test data" \
  "$([[ -x "$case_dir/build/envoy-dispatch" && -f "$case_dir/build/dispatch.js" &&
    -f "$case_dir/build/pmdoc/testdata/corpus/document" && -f "$case_dir/build/pmdoc/schema/blocks.json" &&
    -f "$case_dir/build/text/testdata/reference" && ! -e "$case_dir/build/src" ]] && echo true || echo false)"
{
  printf 'build-dispatch-build: built %s (%s) in %s\n' "$sha" "$sha" "$case_dir/build"
  (cd "$case_dir/build" && sha256sum envoy-dispatch dispatch.js web/index.html web/assets/entry.js)
} >"$case_dir/expected-receipt"
check "the core preserves receipt status, digest order and newlines" \
  "$(cmp -s "$case_dir/receipt" "$case_dir/expected-receipt" && echo true || echo false)"
check "the core prints the receipt" "$(contains "$out" "built $sha ($sha) in $case_dir/build")"
for name in entry.js lazy.js empty.js .hidden.js; do
  check "the core snapshots $name byte for byte" \
    "$(cmp -s "$case_dir/build/web/assets/$name" "$case_dir/receipt.scripts/$name" && echo true || echo false)"
done
check "the core excludes nested files and non-JavaScript assets" \
  "$([[ ! -e "$case_dir/receipt.scripts/nested" && ! -e "$case_dir/receipt.scripts/entry.js.map" ]] && echo true || echo false)"

echo "the core reuses complete output before reading missing archives or running a build tool"
rm -- "$case_dir/capture/bun.log" "$case_dir/capture/go.log"
status=0
out=$(env -i PATH="$work/bin:$PATH" CAPTURE="$case_dir/capture" "$script_dir/build-dispatch-archive.sh" \
  --commit "$sha" --archive "$work/missing-source.tar" --node-modules "$work/missing-install.tar" \
  --out "$case_dir/build" --receipt "$case_dir/reused" 2>&1) || status=$?
check "the complete full build is reused" "$(is "$status" 0)"
check "reuse runs no compiler or installer" \
  "$([[ ! -e "$case_dir/capture/bun.log" && ! -e "$case_dir/capture/go.log" ]] && echo true || echo false)"
check "reuse writes its receipt and snapshot" \
  "$(is "$(cat "$case_dir/reused")" "$(printf 'build-dispatch-build: %s already holds the build of %s. It stays as it is.\n' "$case_dir/build" "$sha"
    cd "$case_dir/build" && sha256sum envoy-dispatch dispatch.js web/index.html web/assets/entry.js)")"
check "reuse retains empty JavaScript in the snapshot" \
  "$([[ -f "$case_dir/reused.scripts/empty.js" && ! -s "$case_dir/reused.scripts/empty.js" ]] && echo true || echo false)"

status=0
out=$(env -i PATH="$work/bin:$PATH" "$script_dir/build-dispatch-archive.sh" \
  --commit "$sha" --archive "$work/missing-source.tar" --web-only --out "$case_dir/build" \
  --receipt "$case_dir/web-reused" 2>&1) || status=$?
check "web-only reuses a complete full build" "$(is "$status" 0)"
check "web-only receipts list only web parts" \
  "$(is "$(cat "$case_dir/web-reused")" "$(printf 'build-dispatch-build: %s already holds the build of %s. It stays as it is.\n' "$case_dir/build" "$sha"
    cd "$case_dir/build" && sha256sum web/index.html web/assets/entry.js)")"

echo "the core installs from the lockfile when no frozen install is supplied"
mkdir -p "$work/unfrozen/capture" "$work/unfrozen/build"
status=0
out=$(env -i PATH="$work/bin:$PATH" CAPTURE="$work/unfrozen/capture" "$script_dir/build-dispatch-archive.sh" \
  --commit "$sha" --archive "$work/source.tar" --web-only --out "$work/unfrozen/build" 2>&1) || status=$?
check "an existing empty output is built" "$(is "$status" 0)"
check "the install remains frozen and ignores lifecycle scripts" \
  "$(contains "$(cat "$work/unfrozen/capture/bun.log")" '^install --frozen-lockfile --ignore-scripts$')"
check "web-only writes no server or CLI" \
  "$([[ ! -e "$work/unfrozen/build/envoy-dispatch" && ! -e "$work/unfrozen/build/dispatch.js" ]] && echo true || echo false)"

status=0
out=$(env -i PATH="$work/bin:$PATH" "$script_dir/build-dispatch-archive.sh" \
  --commit "$sha" --archive "$work/missing-source.tar" --node-modules "$work/missing-install.tar" \
  --out "$work/unfrozen/build" 2>&1) || status=$?
check "a full request refuses web-only output before reading an archive" "$(is "$status" 1)"
check "incomplete output keeps the existing refusal" \
  "$(contains "$out" "is not empty and holds no complete build of $sha")"

status=0
out=$(env -i PATH="$work/bin:$PATH" "$script_dir/build-dispatch-archive.sh" \
  --commit invalid --archive "$work/source.tar" --out "$work/invalid" 2>&1) || status=$?
check "the core rejects a non-SHA commit" "$(is "$status" 1)"
check "an invalid commit creates no output" "$([[ ! -e "$work/invalid" ]] && echo true || echo false)"

summary "build-dispatch-build.sh archives the commit with no configuration, template, attribute or replace ref of the checkout or the caller, and no tar option of the caller"
