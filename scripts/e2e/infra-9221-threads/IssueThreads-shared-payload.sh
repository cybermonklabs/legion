set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 0fa3b18050b1199c3abb74728908f4188643a37a
expected=$(<"$RT_INPUTS/reconciliation.tree")
[[ $expected =~ ^[a-f0-9]{40}$ ]]
git update-index --refresh
git apply --index "$RT_INPUTS/reconciliation.patch"
actual=$(git write-tree)
printf 'shared-refresh\t%s\n' "$actual" | tee "$out/trees.tsv"
test "$actual" = "$expected"
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.log" 2>&1 || { cat "$out/install.log"; exit 1; }
(cd packages/contracts && bun run build:dispatch) > "$out/contracts.log" 2>&1 || { cat "$out/contracts.log"; exit 1; }
cp "$RT_INPUTS/refresh.e2e.ts" packages/dispatch/e2e/issue-threads-refresh-retry.d57.e2e.ts
cp "$RT_INPUTS/probe.e2e.ts" packages/dispatch/e2e/issue-threads-unloaded-reply.d57.e2e.ts
play() {
  local group=$1
  shift
  (cd packages/dispatch && env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$group.json" bunx playwright test --config=e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output "$out/$group-outputs" "$@") > "$out/$group.log" 2>&1
}
web() {
  (cd packages/dispatch && bun run build:web:test) > "$out/build-$1.log" 2>&1 || { cat "$out/build-$1.log"; return 1; }
}
run() {
  local name=$1 status=0
  shift
  "$@" || status=$?
  printf '%s\t%s\n' "$name" "$status" | tee -a "$out/results.tsv"
}
shortcut=packages/dispatch/web/src/features/issue/IssuePage.tsx
python3 - "$shortcut" <<'PY'
from pathlib import Path
import sys
file = Path(sys.argv[1]); text = file.read_text()
needle = 'keys: ["t p", "t e"], label: "Plan tab"'
assert text.count(needle) == 1
file.write_text(text.replace(needle, 'keys: ["t p"], label: "Plan tab"'))
PY
git diff -- "$shortcut" > "$out/shortcut-control.diff"
web shortcut-control
keyboard=(--project=chromium e2e/keyboard-issue.e2e.ts --grep 'the issue scope reaches the header controls')
run shortcut-control play shortcut-control "${keyboard[@]}"
git checkout-index -f -- "$shortcut"
git diff --exit-code -- "$shortcut"
test "$(git write-tree)" = "$expected"
web shared
run shortcut play shortcut "${keyboard[@]}"
run retention play retention --project=chromium e2e/issue-threads-refresh-retry.d57.e2e.ts e2e/issue-threads-unloaded-reply.d57.e2e.ts
run routes play routes --project=chromium --project=iphone e2e/conversation-refresh-retention.e2e.ts e2e/issue-page-threads.e2e.ts e2e/steps.e2e.ts --grep '(failed refresh of fully revealed Handoffs keeps every link and offers Retry|new handoff during phone review keeps all revealed versions and Back restores the opener \((58|70)\+1\)|and the address of a message only Threads draws open Threads, and Back and Escape return to the list|the default issue page opens Threads next to Conversation @phone|a saved Steps link opens a historical task instead of the newest run @phone)$'
run budget play budget --project=chromium e2e/issue-page-threads.e2e.ts e2e/refetch-budget.e2e.ts --grep 'opening Threads sends six reads|a cold load of /threads/<id>|first load: a page citing 50 issues'
units() {
  (cd packages/dispatch && bun run test:web web/src/features/issue-page/threads/ThreadsView.live.test.tsx web/src/features/issue-page/threads/ThreadsView.addresses.test.tsx web/src/features/issue-page/threads/ThreadsView.test.tsx web/src/features/conversation/draft-matrix.docked.test.tsx web/src/app-sign-out.test.tsx web/src/__tests__/event-feed.test.ts) > "$out/units.log" 2>&1
}
typecheck() {
  (cd packages/dispatch && bun run typecheck) > "$out/typecheck.log" 2>&1
}
run units units
run typecheck typecheck
python3 - "$out" <<'PY'
import json, re, sys
from pathlib import Path
out = Path(sys.argv[1])
status = dict(line.split('\t') for line in (out / 'results.tsv').read_text().splitlines())
for name, expected, unexpected in [('shortcut-control', 0, 1), ('shortcut', 1, 0), ('retention', 2, 0), ('routes', 8, 0), ('budget', 3, 0)]:
    stats = json.loads((out / f'{name}.json').read_text())['stats']
    print(name, stats)
    assert stats['unexpected'] == unexpected and stats['flaky'] == stats['skipped'] == 0
    assert stats['expected'] == expected
    assert status[name] == str(unexpected)
log = (out / 'shortcut-control.log').read_text()
assert 'toHaveURL' in log and '/plan' in log and '/conversation' in log
for name in ['units', 'typecheck']:
    assert status[name] == '0', f'{name} exited {status[name]}'
units = (out / 'units.log').read_text()
assert 'reloading a reply to a comment on page two' in units and 'switching accounts drops' in units
receipts = list((out / 'budget-outputs').rglob('first-load-gets.txt'))
assert len(receipts) == 1, receipts
reads = receipts[0].read_text().splitlines()
summaries = {path for path in reads if re.fullmatch(r'/api/v1/issues/CORE-\d+/summary', path)}
print('first load', len(reads), 'distinct summaries', len(summaries))
assert len(reads) == 70 and len(summaries) == 50
assert [path for path in reads if path.startswith('/api/v1/me/replies?')] == ['/api/v1/me/replies?kind=reply%2Cagent&limit=1']
PY
