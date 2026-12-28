#!/usr/bin/env bash
set -euo pipefail

out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = fef4b2d41155ab8e90fc4c3564760300a3237f17
for patch in source.patch navigation.patch; do
  git apply --cached --whitespace=nowarn "$inputs/$patch"
  git apply --whitespace=nowarn "$inputs/$patch"
  git write-tree | tee -a "$out/trees.txt"
done
test "$(git write-tree)" = 69f18c3114267217aa2f18e621f6b4a6926381c1
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test

run() {
  local name=$1
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log"
}

journeys=(--project=stub e2e/issue-header-layout.stub.e2e.ts e2e/project.stub.e2e.ts -g 'every issue tab|Artifacts tab lists')
status=0
old_status=0
run old-recordings "${journeys[@]}" || old_status=$?
printf 'old-recordings\t%s\n' "$old_status" | tee "$out/stages.tsv"
capture_status=0
DISPATCH_E2E_STUB_RECORD=1 run capture "${journeys[@]}" || capture_status=$?
printf 'capture\t%s\n' "$capture_status" | tee -a "$out/stages.tsv"
if ((capture_status == 0)); then
  git diff --binary --full-index -- e2e/__recordings__ > "$out/recordings.patch"
  test -s "$out/recordings.patch"
  git diff --name-only -- e2e/__recordings__ | tee "$out/recordings.paths"
  replay_status=0
  run replay "${journeys[@]}" || replay_status=$?
  printf 'replay\t%s\n' "$replay_status" | tee -a "$out/stages.tsv"
  ((replay_status == 0)) || status=$replay_status
else
  status=$capture_status
fi

priority_status=0
run priority --project=chromium --project=iphone e2e/inbox-priority-rank.e2e.ts e2e/list-parts.e2e.ts \
  -g 'Priority rank follows|the Inbox priority tooltip' || priority_status=$?
printf 'priority\t%s\n' "$priority_status" | tee -a "$out/stages.tsv"
((priority_status == 0)) || status=$priority_status

reader_status=0
run reader --project=chromium e2e/inbox-remembered-view.e2e.ts e2e/keyed-writes.e2e.ts \
  -g 'stays with its login|a write pending for alice' || reader_status=$?
printf 'reader\t%s\n' "$reader_status" | tee -a "$out/stages.tsv"
((reader_status == 0)) || status=$reader_status

if ((capture_status == 0)); then
  git status --short -- e2e/__recordings__ | tee "$out/recordings.status"
  python3 - "$out" <<'PY'
import json, pathlib, sys
from urllib.parse import parse_qs, urlsplit

out = pathlib.Path(sys.argv[1])
paths = [pathlib.Path(p.removeprefix('packages/dispatch/')) for p in (out / 'recordings.paths').read_text().splitlines()]
hars = [p for p in paths if p.suffix == '.har']
if len(hars) != 2:
    raise SystemExit(f'Expected two recorded journeys, found {hars}')
rows = []
for path in hars:
    entries = json.loads(path.read_text())['log']['entries']
    if not entries:
        raise SystemExit(f'The server recording is empty: {path}')
    for entry in entries:
        request, response = entry['request'], entry['response']
        url = urlsplit(request['url'])
        params = parse_qs(url.query)
        if request['method'] != 'GET' or not url.path.startswith('/api/v1/issues/'):
            continue
        if params.get('referenced_by_count') == ['none'] or (url.path.endswith('/asks') and params.get('state') == ['open']):
            rows.append((str(path), url.path, url.query, response['status']))
with (out / 'capture-routes.tsv').open('w') as file:
    for row in rows:
        print(*row, sep='\t', file=file)
for path in hars:
    if not any(p == str(path) and 'referenced_by_count=none' in q and status == 200 for p, _, q, status in rows):
        raise SystemExit(f'No HTTP 200 reference-count read in {path}')
if not any(p.rsplit('/', 2)[-2] == 'project' and route.endswith('/asks') and q == 'state=open' and status == 200 for p, route, q, status in rows):
    raise SystemExit('No HTTP 200 open-ask read in the Artifacts journey')
PY
fi
exit "$status"
