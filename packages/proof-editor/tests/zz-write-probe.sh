# LINUX-3830's write probe at the engine switch (not for merge), run from the repository root:
#   M      the switch as it stands (its own micromark patch, no Go change);
#   A      M with zz-accept.patch, an acceptance-only Go change (PMDOC_ZZ_ACCEPT=keep and =agree);
#          the engine bundle, and so every writer, is M's;
#   A1     A with micromark's pull request 273 added to the micromark patch (the corrected reader,
#          M's writer), and the same with no Go tolerance (mode "") for reference.
# The Go probe runs for each; the Bun probe (headless and live writers) for M and A1.
set -uo pipefail
out=${PROBE_DIR:-/work/out}; mkdir -p "$out"
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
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
engine() {
  local label=$1
  bun install --frozen-lockfile --ignore-scripts > "$out/install-$label.log" 2>&1; say "$label install exit $?"
  for f in node_modules/.bun/micromark@4.0.2/node_modules/micromark/lib/initialize/document.js node_modules/.bun/micromark@4.0.2/node_modules/micromark/dev/lib/initialize/document.js; do
    say "$label $(grep -c 'currentConstruct !== codeIndented' "$f") codeIndented line(s) in ${f#node_modules/.bun/micromark@4.0.2/node_modules/}; sha256 $(sha256sum "$f" | cut -c1-16)"
  done
  bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/engine-$label.log" 2>&1; say "$label engine bundle exit $? sha256 $(sha256sum packages/envoy/internal/dispatch/mdengine/engine.js | cut -c1-16)"
}
goprobe() {
  local label=$1 mode=$2
  (cd packages/envoy && PMDOC_ZZ_ACCEPT="$mode" PROBE_OUT="$out/go-$label.jsonl" go test -count=1 -run '^TestZZWriteProbe$' ./internal/dispatch/pmdoc/ > "$out/go-$label.log" 2>&1); say "$label go probe (mode '$mode') exit $?"
}
bunprobe() {
  local label=$1
  (cd packages/proof-editor && PROBE_OUT="$out/bun-$label.jsonl" bun test tests/zz-write-probe.test.ts > "$out/bun-$label.log" 2>&1); say "$label bun probe exit $?"
}
cp patches/micromark@4.0.2.patch "$out/hunk-micromark.patch"
cp packages/proof-editor/tests/zz-control-micromark@4.0.2.patch patches/micromark@4.0.2.patch
engine M
goprobe M ""
bunprobe M
client() { PROBE_DIR="$out" PROBE_LABEL="$1" PROBE_TEXTS=packages/proof-editor/tests/zz-write-probe-texts.json PMDOC_ZZ_ACCEPT="$2" bash packages/proof-editor/tests/zz-client-probe.sh; }
client M ""
git apply packages/proof-editor/tests/zz-accept.patch; say "A patch apply exit $?: $(git diff --shortstat -- packages/envoy)"
goprobe A-keep keep
goprobe A-agree agree
client A-keep keep
cp "$out/hunk-micromark.patch" patches/micromark@4.0.2.patch
engine A1
goprobe M-hunk ""
goprobe A1-keep keep
goprobe A1-agree agree
client A1-keep keep
bunprobe A1
git checkout -- patches packages/envoy
rm -f "$out/hunk-micromark.patch"
(cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
