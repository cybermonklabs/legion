set -uo pipefail
# Runs, on one machine, the two pmdoc tests that failed only in #9463's CI at fef51c8c (leg 5, on
# GitHub's merge 83694905 of fef51c8c with the base cf44722f) at three trees: the base a5139bdd that
# fef51c8c merged, fef51c8c itself (this checkout) and GitHub's merge 83694905. Each tree runs the
# nesting test alone 20 times, the plain-list heavy-body row alone twice, and then the whole of
# leg 5's group 1 once, as CI ran it, to see the nesting test under the group's load.
out=/work/out
mkdir -p "$out" /work/tmp
BASE=a5139bdd28f75c62994e062042cb4f6afaaa0dbd
MERGE=836949053c8bd0b367f4f14a012af4e9ff8b12e8
OURS=$(git rev-parse HEAD)
P=packages/envoy/internal/dispatch/pmdoc
NEST='^TestParseRefusesMarkdownNestedPastTheBound$'
HEAVY='^TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength$/^a_plain_list_of_8,000_items$/^whole_write$'
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() { code=$?; (cd "$out" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS); exit "$code"; }
trap finish EXIT
say "ours=$OURS nproc=$(nproc)"
git fetch -q --depth 1 origin "$BASE" || exit 1
if git fetch -q --depth 1 origin "$MERGE"; then have_merge=1; else have_merge=0; say "merge $MERGE not fetchable"; fi
llvm=/work/tmp/legion-llvm
git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe || exit 1
git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > /work/tmp/fetch-llvm.sh
sed -i 's#/tmp/legion-llvm#/work/tmp/legion-llvm#g' /work/tmp/fetch-llvm.sh
bash /work/tmp/fetch-llvm.sh > "$out/llvm.log" 2>&1 || exit 1
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
summary() {
  python3 - "$1" <<'PY'
import collections, json, sys
acts = collections.Counter()
for line in open(sys.argv[1], errors="replace"):
    try:
        e = json.loads(line)
    except ValueError:
        continue
    if e.get("Test") and e.get("Action") in ("pass", "fail", "skip"):
        acts[(e["Test"], e["Action"])] += 1
for (test, action), n in sorted(acts.items()):
    if "/" not in test or test.count("/") <= 2:
        print(f"{n:4d} {action} {test}")
PY
}
tree() {
  local name=$1
  rm -rf node_modules
  bun install --frozen-lockfile --ignore-scripts > "$out/$name-install.log" 2>&1; say "$name install exit $?"
  bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/$name-engine.log" 2>&1; say "$name engine exit $?"
  (cd packages/envoy && go test -json -count=20 -timeout 30m -run "$NEST" ./internal/dispatch/pmdoc/) > "$out/$name-nest.jsonl" 2>&1
  say "$name nesting x20 exit $?"; summary "$out/$name-nest.jsonl" | grep -E 'TestParseRefusesMarkdownNestedPastTheBound(/callouts_inside_quotes)?$|callouts_inside_quotes/upload' | tee -a "$out/status.txt"
  (cd packages/envoy && go test -v -count=2 -timeout 30m -run "$HEAVY" ./internal/dispatch/pmdoc/) > "$out/$name-heavy.log" 2>&1
  say "$name heavy plain list x2 exit $?: $(grep -c -E -- '--- FAIL: TestHeavyBodiesAtTheBodyCap' "$out/$name-heavy.log") failed; $(grep -o -E 'grew [0-9.]+ times, from [^ ]+ at 512000 units to [^ ]+' "$out/$name-heavy.log" | tr '\n' ';')"
  local group
  group=$(python3 - <<'PY'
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
)
  (cd packages/envoy && go test -json -count=1 -timeout 40m -run "$group" ./internal/dispatch/pmdoc/) > "$out/$name-group1.jsonl" 2>&1
  say "$name group 1 exit $?"; summary "$out/$name-group1.jsonl" | grep -E ' fail ' | grep -v -E '/.*/' | tee "$out/$name-group1-fails.txt" | grep -E 'NestedPastTheBound|HeavyBodies' | tee -a "$out/status.txt"
  git checkout -q -- .
}
tree ours-fef51c8c
git checkout -q "$BASE"
tree base-a5139bdd
if [ "$have_merge" = 1 ]; then git checkout -q "$MERGE"; tree ci-merge-83694905; fi
say done
