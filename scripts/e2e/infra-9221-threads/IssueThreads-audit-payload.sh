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
record() {
  local label=$1 exit_code=0
  shift
  "$@" || exit_code=$?
  printf '%s\t%d\n' "$label" "$exit_code" | tee -a "$out/exit.tsv"
}
unit() {
  local label=$1
  shift
  (cd packages/dispatch && bun run test:web "$@") > "$out/$label.log" 2>&1
}
build() {
  (cd packages/dispatch && bun run build:web:test) > "$out/build-$1.log" 2>&1 || {
    cat "$out/build-$1.log"
    return 1
  }
}
play() {
  local label=$1
  shift
  (cd packages/dispatch && env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL \
    DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$label.json" \
    bunx playwright test --config=e2e/playwright.config.ts --workers=1 --retries=0 \
      --reporter=line,json --output "$out/$label-outputs" "$@") > "$out/$label.log" 2>&1
}
threads=web/src/features/issue-page/threads
select='the focused next-page button retries the same cursor|an unavailable read-mark refresh leaves|the issue stage focuses Retry|a refused handoff hides its fields'
stage qualified 5b6c3c03e18c761f6c4e76db5d6b3f9765ba820b
stage tests 83be1567740b4d058cf26a95d67a3a41b706bfc3
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.log" 2>&1 || { cat "$out/install.log"; exit 1; }
(cd packages/contracts && bun run build:dispatch) > "$out/contracts.log" 2>&1 || { cat "$out/contracts.log"; exit 1; }
record unit-control unit unit-control --test-name-pattern "$select" "$threads/ThreadsView.live.test.tsx" "$threads/ThreadsView.addresses.test.tsx"
build control
record browser-control play browser-control --project=chromium e2e/issue-threads-actions.e2e.ts
stage repairs cfdf144fb2ec0d0c15740b76f1a38d931b42d2dc
cp "$RT_INPUTS/proposals.e2e.ts" packages/dispatch/e2e/issue-threads-proposal.d57.e2e.ts
record units unit units "$threads/ThreadsView.live.test.tsx" "$threads/ThreadsView.addresses.test.tsx" "$threads/ThreadsView.test.tsx" "$threads/ThreadRecord.test.tsx" web/src/features/conversation/draft-matrix.docked.test.tsx web/src/app-sign-out.test.tsx web/src/__tests__/event-feed.test.ts
build repairs
record actions play actions --project=chromium --project=iphone e2e/issue-threads-actions.e2e.ts
record behavior play behavior --project=chromium e2e/conversation-refresh-retention.e2e.ts e2e/issue-page-threads.e2e.ts e2e/refetch-budget.e2e.ts e2e/keyboard-issue.e2e.ts --grep 'failed refresh of fully revealed Handoffs|older ask and handoff controls|a late handoff response cannot replace|opening Threads sends six reads|a cold load of /threads/<id>|first load: a page citing 50 issues|the issue scope reaches the header controls and the tab chords'
record proposals play proposals --project=chromium e2e/issue-threads-proposal.d57.e2e.ts --grep 'an issue proposal keeps its action on the Conversation turn'
python3 - "$out" <<'PY'
import json, re, sys
from pathlib import Path
out = Path(sys.argv[1]); status = dict(line.split('\t') for line in (out / 'exit.tsv').read_text().splitlines())
for name in ('unit-control', 'units'):
    log = (out / f'{name}.log').read_text()
    print(name, *[line for line in log.splitlines() if re.match(r'^\(fail\)|^ \d+ (?:pass|fail)', line)], sep='\n')
for name, passes, failures in [('browser-control', 0, 2), ('actions', 4, 0), ('behavior', 8, 0), ('proposals', 1, 0)]:
    report = json.loads((out / f'{name}.json').read_text())
    stats = report['stats']
    print(name, stats)
    assert stats['expected'] == passes and stats['unexpected'] == failures and not stats['skipped'] and not stats['flaky']
    assert int(status[name]) == int(failures != 0)
assert status['unit-control'] != '0' and status['units'] == '0'
control = (out / 'unit-control.log').read_text()
corrected = (out / 'units.log').read_text()
for name in ('the focused next-page button retries the same cursor', 'an unavailable read-mark refresh leaves', 'the issue stage focuses Retry', 'a refused handoff hides its fields'):
    assert any(line.startswith('(fail)') and name in line for line in control.splitlines()), name
    assert any(line.startswith('(pass)') and name in line for line in corrected.splitlines()), name
browser = (out / 'browser-control.log').read_text()
assert 'Threads offers a write on the quoted reply' in browser
assert 'Resolve says it is busy while its write runs' in browser
loads = list((out / 'behavior-outputs').rglob('first-load-gets.txt'))
assert len(loads) == 1, loads
reads = loads[0].read_text().splitlines()
assert len(reads) == 70
assert len({path for path in reads if re.fullmatch(r'/api/v1/issues/CORE-\d+/summary', path)}) == 50
assert [path for path in reads if path.startswith('/api/v1/me/replies?')] == ['/api/v1/me/replies?kind=reply%2Cagent&limit=1']
PY
