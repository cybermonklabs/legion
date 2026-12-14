set -uo pipefail
# Runs leg 5's pmdoc group 1 twice at fef51c8c (this checkout) and twice at GitHub's merge 83694905,
# with diag-readback.patch (an input, never committed), which logs, when an upload in
# TestIndentedCodeKeepsTheWhitespaceLinesTheEngineKeeps or TestParseRefusesMarkdownNestedPastTheBound
# fails, the same upload again, what Render writes for Parse's tree and what that writing reads as.
out=/work/out
mkdir -p "$out" /work/tmp
MERGE=836949053c8bd0b367f4f14a012af4e9ff8b12e8
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() { code=$?; (cd "$out" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS); exit "$code"; }
trap finish EXIT
say "ours=$(git rev-parse HEAD) nproc=$(nproc)"
git fetch -q --depth 1 origin "$MERGE" || exit 1
llvm=/work/tmp/legion-llvm
git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe || exit 1
git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > /work/tmp/fetch-llvm.sh
sed -i 's#/tmp/legion-llvm#/work/tmp/legion-llvm#g' /work/tmp/fetch-llvm.sh
bash /work/tmp/fetch-llvm.sh > "$out/llvm.log" 2>&1 || exit 1
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
group() {
  python3 - <<'PY'
import re
names, current = [], None
for line in open(".github/go-legs/packages/envoy/internal/dispatch/pmdoc.yaml"):
    head = re.match(r"^(\d+):", line)
    if head:
        current = head.group(1)
        continue
    item = re.match(r"^\s+- (\w+)", line)
    if item and current == "1":
        names.append(item.group(1))
print("^(" + "|".join(names) + ")$")
PY
}
tree() {
  local name=$1
  rm -rf node_modules
  bun install --frozen-lockfile --ignore-scripts > "$out/$name-install.log" 2>&1; say "$name install exit $?"
  bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/$name-engine.log" 2>&1; say "$name engine exit $?"
  git apply "$RT_INPUTS/diag-readback.patch"; say "$name diag patch exit $?"
  local pattern
  pattern=$(group)
  for run in 1 2; do
    (cd packages/envoy && go test -json -count=1 -timeout 40m -run "$pattern" ./internal/dispatch/pmdoc/) > "$out/$name-group1-$run.jsonl" 2>&1
    say "$name group 1 run $run exit $?"
    python3 - "$out/$name-group1-$run.jsonl" <<'PY' | tee -a "$out/status.txt"
import json, sys
for line in open(sys.argv[1], errors="replace"):
    try:
        e = json.loads(line)
    except ValueError:
        continue
    test = e.get("Test", "")
    if e.get("Action") == "fail" and ("IndentedCodeKeepsTheWhitespace" in test or "NestedPastTheBound" in test):
        print("FAIL", test)
    if e.get("Action") == "output" and "DIAG" in e.get("Output", ""):
        print(e["Output"].strip()[:4000])
PY
  done
  git checkout -q -- .
}
tree ours-fef51c8c
git checkout -q "$MERGE"
tree ci-merge-83694905
say done
