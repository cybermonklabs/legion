set -uo pipefail
# Runs, on one machine, the timing tests that failed only in #9463's CI at ede38108 (GitHub's merge
# ffa9e805 of ede38108 with the base 70c91540): leg 4's TestCodeRangesReadUnclosedInlineHTMLInLinearTime
# (a 3 s wall bound on a 1 MiB body read through the engine) and leg 5's
# TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText (a 2.5x CPU growth bound). Trees: the
# base a5139bdd, fef51c8c (this checkout; ede38108 differs only in CI leg groups), the base 70c91540
# and GitHub's merge ffa9e805.
out=/work/out
mkdir -p "$out" /work/tmp
TREES="a5139bdd28f75c62994e062042cb4f6afaaa0dbd 70c915409e6b6536bade077e9ec086a5caddefc7 ffa9e805931c4af9a4d941fe38dccd4dbe8dd682"
CODE='^TestCodeRangesReadUnclosedInlineHTMLInLinearTime$'
DELIM='^TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText$'
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() { code=$?; (cd "$out" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS); exit "$code"; }
trap finish EXIT
say "ours=$(git rev-parse HEAD) nproc=$(nproc)"
fetched=""
for c in $TREES; do
  if git fetch -q --depth 1 origin "$c"; then fetched="$fetched $c"; else say "$c not fetchable"; fi
done
llvm=/work/tmp/legion-llvm
git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe || exit 1
git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > /work/tmp/fetch-llvm.sh
sed -i 's#/tmp/legion-llvm#/work/tmp/legion-llvm#g' /work/tmp/fetch-llvm.sh
bash /work/tmp/fetch-llvm.sh > "$out/llvm.log" 2>&1 || exit 1
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
leaves() {
  python3 - "$1" <<'PY'
import collections, json, sys
rows = collections.defaultdict(list)
for line in open(sys.argv[1], errors="replace"):
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if e.get("Test") and e.get("Action") in ("pass", "fail"):
        rows[e["Test"]].append(f'{e["Action"]} {e.get("Elapsed")}')
for test, results in sorted(rows.items()):
    if test.count("/") >= 1:
        print(f"{test}: {', '.join(results)}")
PY
}
tree() {
  local name=$1
  rm -rf node_modules
  bun install --frozen-lockfile --ignore-scripts > "$out/$name-install.log" 2>&1; say "$name install exit $?"
  bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/$name-engine.log" 2>&1; say "$name engine exit $?"
  (cd packages/envoy && go test -json -count=5 -timeout 30m -run "$CODE" ./internal/dispatch/text/) > "$out/$name-code.jsonl" 2>&1
  say "$name CodeRanges x5 exit $?"; leaves "$out/$name-code.jsonl" | tee -a "$out/status.txt"
  (cd packages/envoy && go test -json -count=2 -timeout 30m -run "$DELIM" ./internal/dispatch/pmdoc/) > "$out/$name-delim.jsonl" 2>&1
  say "$name delimiter rows x2 exit $?"; leaves "$out/$name-delim.jsonl" | tee -a "$out/status.txt"
  grep -h -o 'the CPU time grew [^"]*' "$out/$name-delim.jsonl" | sort | uniq -c | tee -a "$out/status.txt"
  git checkout -q -- .
}
tree ours-fef51c8c
for c in $fetched; do git checkout -q "$c" && tree "tree-${c:0:8}"; done
say done
