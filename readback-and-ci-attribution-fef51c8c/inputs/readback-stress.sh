set -uo pipefail
# Runs the throwaway probe zz_readback_stress_test.go (an input, never committed): does the upload of
# the quoted item opening with code read back otherwise, serially after other calls or beside them,
# at fef51c8c (this checkout), the base a5139bdd and GitHub's merge 83694905 of fef51c8c with cf44722f?
out=/work/out
mkdir -p "$out" /work/tmp
BASE=a5139bdd28f75c62994e062042cb4f6afaaa0dbd
MERGE=836949053c8bd0b367f4f14a012af4e9ff8b12e8
P=packages/envoy/internal/dispatch/pmdoc
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() { code=$?; (cd "$out" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS); exit "$code"; }
trap finish EXIT
say "ours=$(git rev-parse HEAD) nproc=$(nproc)"
git fetch -q --depth 1 origin "$BASE" "$MERGE" || exit 1
llvm=/work/tmp/legion-llvm
git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe || exit 1
git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > /work/tmp/fetch-llvm.sh
sed -i 's#/tmp/legion-llvm#/work/tmp/legion-llvm#g' /work/tmp/fetch-llvm.sh
bash /work/tmp/fetch-llvm.sh > "$out/llvm.log" 2>&1 || exit 1
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
tree() {
  local name=$1
  rm -rf node_modules
  bun install --frozen-lockfile --ignore-scripts > "$out/$name-install.log" 2>&1; say "$name install exit $?"
  bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/$name-engine.log" 2>&1; say "$name engine exit $?"
  cp "$RT_INPUTS/zz_readback_stress_test.go" "$P/"
  (cd packages/envoy && go test -v -count=1 -timeout 30m -run '^TestZZReadBackStress$' ./internal/dispatch/pmdoc/) > "$out/$name-probe.log" 2>&1
  say "$name probe exit $?"
  grep -o 'PROBE .*' "$out/$name-probe.log" | tee -a "$out/status.txt"
  rm -f "$P/zz_readback_stress_test.go"
  git checkout -q -- .
}
tree ours-fef51c8c
git checkout -q "$BASE"
tree base-a5139bdd
git checkout -q "$MERGE"
tree ci-merge-83694905
say done
