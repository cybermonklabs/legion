set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 7e3d551c2762eddc58fb9c02969a77d41f10ca1e
git update-index --refresh
stage() {
  git apply --index "$RT_INPUTS/$1.patch"
  actual=$(git write-tree)
  printf '%s\t%s\n' "$1" "$actual" | tee -a "$out/trees.tsv"
  test "$actual" = "$2"
}
stage threads-alone cc55e66da0412773e830f224b8b42d29e6fe21e1
stage add-plan 466f054d04c1117dc7f660db5564806ba2fd8e97
stage join 065892c180d670f6bef777f7ef76eb15e73bd700
stage fix 7f781710d3b965b7e1c44101b184faf044d7cc30
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.log" 2>&1 || { cat "$out/install.log"; exit 1; }
(cd packages/contracts && bun run build:dispatch) > "$out/contracts.log" 2>&1 || { cat "$out/contracts.log"; exit 1; }
play() {
  case_set=$1
  shift
  env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$case_set.json" bunx playwright test --config=e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output "$out/$case_set-outputs" "$@" 2>&1 | tee "$out/$case_set.log"
}
build() {
  (cd packages/dispatch && bun run build:web:test) > "$out/build-$1.log" 2>&1 || { cat "$out/build-$1.log"; return 1; }
}
shortcut=packages/dispatch/web/src/features/issue/IssuePage.tsx
python3 - "$shortcut" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
text = path.read_text()
needle = 'keys: ["t p", "t e"], label: "Plan tab"'
assert text.count(needle) == 1
path.write_text(text.replace(needle, 'keys: ["t p"], label: "Plan tab"'))
PY
git diff -- "$shortcut" | tee "$out/shortcut-control.diff"
build shortcut-control
control=0
(cd packages/dispatch && play shortcut-control --project=chromium e2e/keyboard-issue.e2e.ts --grep '^the issue scope reaches') || control=$?
printf '%s\n' "$control" > "$out/shortcut-control.exit"
git checkout-index -f -- "$shortcut"
git diff --exit-code -- "$shortcut"
test "$(git write-tree)" = 7f781710d3b965b7e1c44101b184faf044d7cc30
build combined
cd packages/dispatch
: > "$out/results.tsv"
record() {
  name=$1
  shift
  status=0
  play "$name" "$@" || status=$?
  printf '%s\t%d\n' "$name" "$status" | tee -a "$out/results.tsv"
}
record journeys --project=chromium --project=iphone e2e/issue-page-threads.e2e.ts e2e/steps.e2e.ts e2e/keyboard-issue.e2e.ts --grep 'Threads is the control|All merges the three pages|Mine, Waiting on me and Agents|each row draws its kind|a reply with a quote begins|an opened thread draws each reply|an open ask opened in Threads|New thread sends a message|@ in a box that writes a comment|and the address of a message only Threads draws|a write that lands while Threads is open|the default issue page opens Threads next to Conversation|opens after Tab|a thread is one record|the issue scope reaches the header controls|Back to Plan keeps the title|a saved Steps link opens a historical|Retry'
record paging --project=chromium --project=iphone e2e/conversation-paged-page-boundary.e2e.ts e2e/conversation-paged-refresh-retention.e2e.ts e2e/conversation-refresh-retention.e2e.ts --grep 'a root created during the first comments read|an open thread keeps its reply|older ask and handoff controls|a thread omitted by a complete non-atomic refetch|failed refresh of fully revealed Handoffs|new handoff during phone review|late handoff response'
record budgets --project=chromium e2e/issue-page-threads.e2e.ts e2e/refetch-budget.e2e.ts --grep 'opening Threads sends six reads|a cold load of /threads/<id>|first load: a page citing 50 issues'
python3 - "$out" <<'PY'
import json,sys
from pathlib import Path
out=Path(sys.argv[1]); good=True
for name in ('shortcut-control','journeys','paging','budgets'):
    file=out/f'{name}.json'
    if not file.exists(): print(f'{name} UNKNOWN: no Playwright report'); good=False; continue
    report=json.loads(file.read_text())
    stats=report['stats']; print(name, stats)
    if name=='shortcut-control':
        log=(out/'shortcut-control.log').read_text()
        ok=(out/'shortcut-control.exit').read_text().strip()=='1' and stats['unexpected']==1 and 'toHaveURL' in log and '/plan' in log and '/conversation' in log
    else:
        ok=stats['expected']>0 and stats['unexpected']==0 and stats['skipped']==0 and stats['flaky']==0
    good=good and ok
reads=list((out/'budgets-outputs').rglob('first-load-gets.txt'))
if len(reads)==1:
    import re
    lines=reads[0].read_text().splitlines()
    summaries={line for line in lines if re.fullmatch(r'/api/v1/issues/CORE-\d+/summary',line)}
    reply_reads=[line for line in lines if line.startswith('/api/v1/me/replies?')]
    print(f'first load: {len(lines)} reads, {len(summaries)} distinct summaries, {reply_reads}')
    good=good and len(lines)==70 and len(summaries)==50 and reply_reads==['/api/v1/me/replies?kind=reply%2Cagent&limit=1']
else:
    print(f'first load UNKNOWN: expected one request receipt, got {len(reads)}'); good=False
raise SystemExit(0 if good else 1)
PY
