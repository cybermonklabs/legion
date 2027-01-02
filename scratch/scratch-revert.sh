#!/usr/bin/env bash
# The trial of a revert: build each program from its patch on this tree, then run the scratch tests against them.
set -euo pipefail
root=$PWD; w=${RUNNER_TEMP:-/work}/revert; mkdir -p "$w/builds"
export DISPATCH_TEST_DATABASE_URL=${DISPATCH_TEST_DATABASE_URL:-${DATABASE_URL:-postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable}}
echo "database variable: ${DISPATCH_TEST_DATABASE_URL:+set}"; go version
for patch in scratch/*.patch; do
  n=$(basename "$patch" .patch); sha=$(cat "scratch/$n.sha"); out=$w/builds/$n; src=$w/src; rm -rf "$src"; mkdir -p "$src" "$out/web/assets" "$out/pmdoc/testdata" "$out/pmdoc/schema" "$out/text"
  tar -C "$root" --exclude=.git --exclude=node_modules --exclude=./scratch -cf - . | tar -C "$src" -xf -
  (cd "$src" && git init -q . && git apply --whitespace=nowarn "$root/$patch")
  (cd "$src/packages/envoy" && go build -tags testhooks -ldflags "-X main.buildCommit=$sha" -o "$out/envoy-dispatch" ./cmd/dispatch)
  d=$src/packages/envoy/internal/dispatch
  cp -R "$d/pmdoc/testdata/corpus" "$out/pmdoc/testdata/corpus"; cp "$d/pmdoc/schema/blocks.json" "$out/pmdoc/schema/"; cp -R "$d/text/testdata" "$out/text/testdata"
  echo '// no app' > "$out/web/assets/index-scratch.js"; echo '// no command' > "$out/dispatch.js"; echo "$sha" > "$out/COMMIT"
  echo '<!doctype html><script type="module" crossorigin src="/assets/index-scratch.js"></script>' > "$out/web/index.html"
  echo "built $n $sha $(date +%T)"
done
export DISPATCH_CURRENT_COMMIT=$(cat scratch/current.sha) DISPATCH_PREVIOUS_BUILD=$w/builds/F SCRATCH_REVERT_BUILD=$w/builds/R
[[ -d $w/builds/R ]] || export SCRATCH_REVERT_BUILD=$w/builds/F
[[ ! -d $w/builds/P ]] || export SCRATCH_FIRST_BUILD=$w/builds/P
[[ ! -d $w/builds/R1 ]] || export SCRATCH_REVERT_KEEPS_FIRST_BUILD=$w/builds/R1
cd packages/envoy && go test -tags 'twobuild testhooks' -count=1 -v -timeout 40m -run "$(cat "$root/scratch/run")" ./cmd/dispatch/
