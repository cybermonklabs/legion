set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 0fa3b18050b1199c3abb74728908f4188643a37a
git update-index --refresh
git apply --index "$RT_INPUTS/fixed.patch"
tree=$(git write-tree)
printf 'fixed\t%s\n' "$tree" | tee "$out/trees.tsv"
test "$tree" = cfdf144fb2ec0d0c15740b76f1a38d931b42d2dc
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$out/install.log" 2>&1 || { cat "$out/install.log"; exit 1; }
(cd packages/contracts && bun run build:dispatch) > "$out/contracts.log" 2>&1 || { cat "$out/contracts.log"; exit 1; }
(cd packages/dispatch && bun run build:web:test) > "$out/build.log" 2>&1 || { cat "$out/build.log"; exit 1; }
desktop=(e2e/agent-name.stub.e2e.ts e2e/hover-preview.stub.e2e.ts e2e/issue-header-layout.stub.e2e.ts e2e/layout.stub.e2e.ts e2e/nav.stub.e2e.ts e2e/project.stub.e2e.ts e2e/shell.stub.e2e.ts e2e/status-marks.stub.e2e.ts e2e/text-typed-blocks.stub.e2e.ts e2e/unknown-directive.stub.e2e.ts)
phone=(e2e/search.stub.e2e.ts e2e/status-marks.stub.e2e.ts)
desktop_rows="long agent name with no space|card survives a held-button|hovering a dispatch:// reference in a comment|every issue tab lies|a comment deep link keeps|tablet keeps the Conversation|issue tabs are URL-driven|Artifacts tab lists its reference closure|a comment's ask block shows|Conversation draws an unknown|design audits at 1440 and 1024 px|a route with no margin reserves"
phone_rows='phone search rows are at least 44px|design audits with a finger at 390 px'
run() {
  local name=$1 mode=$2 code=0
  shift 2
  (
    cd packages/dispatch
    if [[ $mode == baseline ]]; then
      profile=(DISPATCH_E2E_STUB_ONLY=1)
    elif [[ $mode == recording ]]; then
      profile=(DISPATCH_E2E_STUB_RECORD=1 DISPATCH_E2E_STUB_RECORDINGS="$out/recordings")
    else
      profile=(DISPATCH_E2E_STUB_ONLY=1 DISPATCH_E2E_STUB_RECORDINGS="$out/recordings")
    fi
    env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_STUB_ONLY -u DISPATCH_E2E_STUB_RECORD -u DISPATCH_E2E_STUB_RECORDINGS \
      "${profile[@]}" DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
      PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" bunx playwright test \
        --config=e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json \
        --output "$out/$name-outputs" "$@"
  ) > "$out/$name.log" 2>&1 || code=$?
  printf '%s\t%d\n' "$name" "$code" | tee -a "$out/exit.tsv"
}
run desktop-before baseline --project=stub --grep "$desktop_rows" "${desktop[@]}"
run phone-before baseline --project=stub-phone --grep "$phone_rows" "${phone[@]}"
run desktop-record recording --project=stub --grep "$desktop_rows" "${desktop[@]}"
run phone-record recording --project=stub-phone --grep "$phone_rows" "${phone[@]}"
run desktop-after replay --project=stub --grep "$desktop_rows" "${desktop[@]}"
run phone-after replay --project=stub-phone --grep "$phone_rows" "${phone[@]}"
python3 - "$out" <<'PY'
import json
import sys
from pathlib import Path
out = Path(sys.argv[1]); failures = []
for device, count in [('desktop', 13), ('phone', 2)]:
    for phase in ('before', 'record', 'after'):
        report = out / f'{device}-{phase}.json'
        stats = json.loads(report.read_text())['stats']
        print(device, phase, stats)
        actual = sum(stats[k] for k in ('expected', 'unexpected', 'skipped', 'flaky'))
        if actual != count or stats['skipped'] != 0 or stats['flaky'] != 0:
            failures.append((device, phase, 'wrong census', actual, count))
        if phase == 'before':
            log = (out / f'{device}-before.log').read_text()
            if not stats['unexpected'] or 'answers none of these requests' not in log:
                failures.append((device, phase, 'original replay failure absent'))
        elif stats['expected'] != count:
            failures.append((device, phase, 'unexpected test result'))
root = out / 'recordings'
hars = {p.relative_to(root).with_suffix('') for p in root.rglob('*.har')}
scenes = {str(p.relative_to(root)).removesuffix('.scene.json') for p in root.rglob('*.scene.json')}
print('recorded', len(hars), 'HARs and', len(scenes), 'scenes')
assert len(hars) == 15 and {str(p) for p in hars} == scenes
assert not failures, failures
PY
