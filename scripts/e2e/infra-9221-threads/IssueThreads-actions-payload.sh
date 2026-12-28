set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 0fa3b18050b1199c3abb74728908f4188643a37a
git update-index --refresh
stage() {
  git apply --index "$RT_INPUTS/$1.patch"
  actual=$(git write-tree)
  printf '%s\t%s\n' "$1" "$actual" | tee -a "$out/trees.tsv"
  test "$actual" = "$2"
}
stage reconciliation a62030e332eba0914cac3896c6ca2e528634143a
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.log" 2>&1 || { cat "$out/install.log"; exit 1; }
(cd packages/contracts && bun run build:dispatch) > "$out/contracts.log" 2>&1 || { cat "$out/contracts.log"; exit 1; }
fixture=e2e/issue-threads-actions.d57.e2e.ts
cp "$RT_INPUTS/actions.e2e.ts" "packages/dispatch/$fixture"
web() {
  (cd packages/dispatch && bun run build:web:test) > "$out/build-$1.log" 2>&1 || { cat "$out/build-$1.log"; return 1; }
}
play() {
  local group=$1
  shift
  (cd packages/dispatch && env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$group.json" bunx playwright test --config=e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output "$out/$group-outputs" "$@") > "$out/$group.log" 2>&1
}
record() {
  local name=$1 status=0
  shift
  "$@" || status=$?
  printf '%s\t%s\n' "$name" "$status" | tee -a "$out/results.tsv"
}
web omitted-actions
record omitted-actions play omitted-actions --project=chromium "$fixture" --grep 'a Threads comment resolves and reopens on the same record'
stage actions 86efbfaa65eaeb1d55aca23ed438a804bf62c858
web actions
record actions play actions --project=chromium --project=iphone "$fixture"
record routes play routes --project=chromium --project=iphone e2e/issue-page-threads.e2e.ts --grep '(an opened thread draws each reply under the entry it answers, with one box at its foot, and marks the thread read @phone|the default issue page opens Threads next to Conversation @phone|a reply with a quote begins its own record, and a thread on a deleted node keeps its row with a mark|and the address of a message only Threads draws open Threads, and Back and Escape return to the list)$'
record budget play budget --project=chromium e2e/issue-page-threads.e2e.ts e2e/refetch-budget.e2e.ts --grep 'opening Threads sends six reads|a cold load of /threads/<id>|first load: a page citing 50 issues'
units() {
  (cd packages/dispatch && bun run test:web web/src/features/issue-page/threads/ThreadRecord.test.tsx) > "$out/units.log" 2>&1
}
typecheck() {
  (cd packages/dispatch && bun run typecheck) > "$out/typecheck.log" 2>&1
}
record units units
record typecheck typecheck
python3 - "$out" <<'PY'
import json, re, sys
from pathlib import Path
out = Path(sys.argv[1])
status = dict(line.split('\t') for line in (out / 'results.tsv').read_text().splitlines())
for name, expected, unexpected in [('omitted-actions', 0, 1), ('actions', 3, 0), ('routes', 6, 0), ('budget', 3, 0)]:
    stats = json.loads((out / f'{name}.json').read_text())['stats']
    print(name, stats)
    assert stats['expected'] == expected and stats['unexpected'] == unexpected
    assert stats['flaky'] == stats['skipped'] == 0
    assert status[name] == str(unexpected)
assert 'the selected Threads comment offers Resolve' in (out / 'omitted-actions.log').read_text()
for name in ['units', 'typecheck']:
    assert status[name] == '0', f'{name} exited {status[name]}'
assert re.search(r'^\(pass\) ', (out / 'units.log').read_text(), re.M)
receipts = list((out / 'budget-outputs').rglob('first-load-gets.txt'))
assert len(receipts) == 1, receipts
reads = receipts[0].read_text().splitlines()
summaries = {path for path in reads if re.fullmatch(r'/api/v1/issues/CORE-\d+/summary', path)}
print('first load', len(reads), 'distinct summaries', len(summaries))
assert len(reads) == 70 and len(summaries) == 50
assert [path for path in reads if path.startswith('/api/v1/me/replies?')] == ['/api/v1/me/replies?kind=reply%2Cagent&limit=1']
PY
