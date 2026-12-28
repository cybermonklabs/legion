#!/usr/bin/env bash
set -euo pipefail
out=/work/results
in=${RT_INPUTS:-/work/in}
mkdir -p "$out"
set -x
printf 'base\t%s\ntree\t%s\n' "${W4_BASE:?}" "${W4_TREE:?}" > "$out/source.tsv"
test "$(git rev-parse HEAD)" = "$W4_BASE"
printf '%s  %s\n' "${W4_SOURCE_SHA:?}" "$in/source.patch" | sha256sum -c
git apply --cached --whitespace=nowarn "$in/source.patch"
git apply --whitespace=nowarn "$in/source.patch"
git write-tree | tee "$out/tree.txt"
test "$(cat "$out/tree.txt")" = "$W4_TREE"
git diff --exit-code
sha256sum "$in/source.patch" "$in/warning.e2e.ts" "$in/project.stub.e2e.ts" "$in/count-surfaces.e2e.ts" > "$out/input-sha256.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test

cp "$in/warning.e2e.ts" e2e/w4-account-warning.e2e.ts
cp "$in/count-surfaces.e2e.ts" e2e/w4-count-surfaces.e2e.ts
run() {
  local stage=$1
  shift
  local launcher_status=0
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$stage.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output "$out/$stage" "$@" > "$out/$stage.log" 2>&1 || launcher_status=$?
  printf '%s\t%s\n' "$stage" "$launcher_status" | tee -a "$out/stages.tsv"
  cat "$out/$stage.log"
  return "$launcher_status"
}
expected() {
  local stage=$1 count=$2
  jq -e --argjson n "$count" '.stats | .expected == $n and .unexpected == 0 and .flaky == 0 and .skipped == 0' "$out/$stage.json"
}
pass() {
  local stage=$1 count=$2
  shift 2
  run "$stage" "$@" && expected "$stage" "$count"
}
status=0
if W4_STALE_COMPACT_COUNT=1 run count-control --project=chromium e2e/w4-count-surfaces.e2e.ts; then
  printf 'The stale compact count escaped the control\n' | tee "$out/count-control-verdict.txt"
  status=1
elif jq -e '.stats.unexpected == 1 and .stats.expected == 0 and .stats.skipped == 0 and ([.. | objects | .message? // empty | select(contains("open navigation drawer after the reply"))] | length > 0) and ([.. | objects | .name? // empty | select(. == "desktop rail rose before inspecting the compact tab")] | length > 0)' "$out/count-control.json"; then
  printf 'The desktop rail rose and the compact drawer assertion refused the stale count\n' | tee "$out/count-control-verdict.txt"
else
  printf 'UNKNOWN: control did not reach the intended compact count assertion after the desktop rail rose\n' | tee "$out/count-control-verdict.txt"
  status=1
fi
pass count-surfaces 1 --project=chromium e2e/w4-count-surfaces.e2e.ts || status=1
pass one-read 4 --project=chromium e2e/inbox-one-read.e2e.ts e2e/inbox-number-live.e2e.ts -g 'a cold load of the Inbox|the drawer opened on an issue page|opening an ask draws its whole thread|comment raises the number in both tabs' || status=1
pass rank 2 --project=chromium --project=iphone e2e/inbox-priority-rank.e2e.ts -g 'Priority rank follows live project priorities' || status=1
pass tooltip 1 --project=chromium e2e/list-parts.e2e.ts -g 'the Inbox priority tooltip' || status=1
pass layout 2 --project=chromium --project=iphone e2e/inbox-layout-widths.e2e.ts -g 'Inbox rows are 56 px tall' || status=1
pass focus 1 --project=chromium e2e/inbox-layout-widths.e2e.ts -g 'Inbox row focus and the open item survive keyboard steps and resizing' || status=1
pass account-warning 2 --project=chromium e2e/w4-account-warning.e2e.ts || status=1

python3 - <<'PY'
from pathlib import Path

path = Path('e2e/issue-header-layout.stub.e2e.ts')
source = path.read_text()
anchor = '  await expect(header.locator(\'[data-layout-group="labels"] > *\').first()).toBeVisible();\n'
assert source.count(anchor) == 1
assert 'name: "Artifacts 5"' not in source
path.write_text(source.replace(anchor, anchor + '''  const issueTabs = page.getByRole("tablist", { name: "Issue detail" });
  await expect(issueTabs.getByRole("tab", { exact: true, name: "Artifacts 5" })).toBeVisible();
  await expect(issueTabs.getByRole("tab", { exact: true, name: "Plan" })).toBeVisible();
  await expect(issueTabs.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
'''))
PY
git diff -- e2e/issue-header-layout.stub.e2e.ts > "$out/plan-test.patch"
cp "$in/project.stub.e2e.ts" e2e/project.stub.e2e.ts
git diff -- e2e/project.stub.e2e.ts > "$out/artifacts-test.patch"
journeys=(--project=stub e2e/issue-header-layout.stub.e2e.ts e2e/project.stub.e2e.ts -g 'every issue tab|Artifacts tab lists')
run original-recordings "${journeys[@]}" || true
recordings="$out/live-recordings"
mkdir -p "$recordings"
if DISPATCH_E2E_STUB_RECORD=1 DISPATCH_E2E_STUB_RECORDINGS="$recordings" pass live-journeys 2 "${journeys[@]}"; then
  DISPATCH_E2E_STUB_RECORDINGS="$recordings" pass replay-journeys 2 "${journeys[@]}" || status=1
  python3 - "$recordings" "$out/capture-routes.tsv" <<'PY' || status=1
import json
import sys
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

recordings, receipt = map(Path, sys.argv[1:])
projections = {
    'issue-header-layout': 'every-issue-tab-lies',
    'project': 'an-issue-s-artifacts-tab-lists',
}
with receipt.open('w') as output:
    for suite, stem in projections.items():
        matches = [file for file in recordings.rglob(f'{stem}*.har') if file.parent.name == suite]
        if len(matches) != 1:
            raise SystemExit(f'UNKNOWN: {suite} has {len(matches)} matching HARs')
        found = set()
        for entry in json.loads(matches[0].read_text())['log']['entries']:
            request = entry['request']
            response = entry['response']
            url = urlsplit(request['url'])
            if request['method'] != 'GET' or response['status'] != 200:
                continue
            if url.path == '/api/v1/issues/CORE-1' and parse_qs(url.query) == {
                'artifacts': ['documents'], 'versions': ['latest'], 'referenced_by_count': ['none'],
            }:
                found.add('projection')
            elif url.path == '/api/v1/issues/CORE-1/asks' and parse_qs(url.query) == {'state': ['open']}:
                found.add('asks')
            else:
                continue
            print(suite, request['method'], url.path, url.query, 200, sep='\t', file=output)
        if found != {'projection', 'asks'}:
            raise SystemExit(f'UNKNOWN: {suite} did not witness both real GET responses: {sorted(found)}')
PY
else
  status=1
fi

cd ../envoy
provider=(TestAMemberWhoLostAPrivateProjectReadsNoneOfItsAnswersOrMarks
  TestAPersonTokenThatDoesNotListAPrivateProjectReadsNoneOfItsAnswersOrMarks
  TestAMemberWhoKeepsAPrivateProjectStillReadsItsAnswersAndMarks
  TestTheAnswersReadsCountAndPageOnlyTheRowsTheReaderSees)
re=$(IFS='|'; printf '^(%s)$' "${provider[*]}")
package=github.com/sjawhar/envoy/internal/dispatch/api
names=$(printf '%s\n' "${provider[@]}" | LC_ALL=C sort)
ended() {
  jq -r --arg p "$package" --arg a "$1" 'select(.Package == $p and .Action == $a and .Test != null) | .Test' "$2" | LC_ALL=C sort
}
provider_status=0
if DISPATCH_TEST_DATABASE_URL='' go test -json -count=1 ./internal/dispatch/api -run "$re" > "$out/provider-without-db.json" &&
   test "$(ended skip "$out/provider-without-db.json")" = "$names" &&
   ! scripts/database-skips.sh --report "$out/provider-without-db.json" --package "$package" "-run=$re" > "$out/provider-control.log" 2>&1 &&
   grep -Fx 'database_skips=UNKNOWN' "$out/provider-control.log"; then
  DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go test -json -count=1 ./internal/dispatch/api -run "$re" > "$out/provider.json" || provider_status=1
  scripts/database-skips.sh --report "$out/provider.json" --package "$package" "-run=$re" | tee "$out/provider.log" || provider_status=1
  ended pass "$out/provider.json" | tee "$out/provider-passed.txt"
  test "$(cat "$out/provider-passed.txt")" = "$names" || provider_status=1
else
  printf 'UNKNOWN: the provider negative control did not show all four absent\n' >&2
  provider_status=1
fi
printf 'provider\t%s\n' "$provider_status" | tee -a "$out/stages.tsv"
((provider_status == 0)) || status=1
exit "$status"
