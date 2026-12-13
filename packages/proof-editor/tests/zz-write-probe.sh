# LINUX-3830's write probe at the engine switch, run from the repository root of this branch:
# the Go probe (Parse, Render, read-back, ParseForWrite through the V8 engine) and the Bun probe
# (headless and live writers), first with this branch's micromark patch (the switch's patch with
# micromark's pull request 273 added), then with the switch's own patch as the control.
set -uo pipefail
out=${PROBE_DIR:-/work/out}; mkdir -p "$out"
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
root=$(pwd)
say "head=$(git rev-parse HEAD)"
llvm=${TMPDIR:-/tmp}/legion-llvm
if [ ! -x "$llvm/bin/clang" ]; then
  sed "s#/tmp/legion-llvm#$llvm#g" packages/proof-editor/tests/zz-fetch-llvm.sh > "$out/fetch-llvm.sh"
  bash "$out/fetch-llvm.sh" > "$out/llvm.log" 2>&1; say "llvm exit $?"
fi
if [ ! -f /usr/include/stdio.h ]; then
  (apt-get update -qq && apt-get install -y -qq libc6-dev) > "$out/libc.log" 2>&1; say "libc6-dev exit $?"
fi
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
probe() {
  local label=$1
  bun install --frozen-lockfile --ignore-scripts > "$out/install-$label.log" 2>&1; say "$label install exit $?"
  for f in node_modules/.bun/micromark@4.0.2/node_modules/micromark/lib/initialize/document.js node_modules/.bun/micromark@4.0.2/node_modules/micromark/dev/lib/initialize/document.js; do
    say "$label $(grep -c 'currentConstruct !== codeIndented' "$f") codeIndented line(s) in ${f#node_modules/.bun/micromark@4.0.2/node_modules/}; sha256 $(sha256sum "$f" | cut -c1-16)"
  done
  bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/engine-$label.log" 2>&1; say "$label engine bundle exit $? sha256 $(sha256sum packages/envoy/internal/dispatch/mdengine/engine.js | cut -c1-16)"
  (cd packages/envoy && PROBE_OUT="$out/go-$label.jsonl" go test -count=1 -run '^TestZZWriteProbe$' ./internal/dispatch/pmdoc/ > "$out/go-$label.log" 2>&1); say "$label go probe exit $?"
  (cd packages/proof-editor && PROBE_OUT="$out/bun-$label.jsonl" bun test tests/zz-write-probe.test.ts > "$out/bun-$label.log" 2>&1); say "$label bun probe exit $?"
}
probe corrected
cp packages/proof-editor/tests/zz-control-micromark@4.0.2.patch patches/micromark@4.0.2.patch
probe control
git checkout -- patches
(cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
