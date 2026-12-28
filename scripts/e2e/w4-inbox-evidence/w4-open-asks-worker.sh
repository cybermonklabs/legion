#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = bcba0cb075ff26b6df2b0906d8777c59999e84fa
git apply --cached --whitespace=nowarn "$inputs/navigation.patch"
git apply --whitespace=nowarn "$inputs/navigation.patch"
git write-tree | tee "$out/tree.txt"
test "$(git write-tree)" = 677af33705b561c138ab1381cba294485c309a25
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
cp "$inputs/project.stub.e2e.ts" e2e/project.stub.e2e.ts
git diff -- e2e/project.stub.e2e.ts | tee "$out/artifacts-test.patch"

run() {
  local name=$1
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output "$out/$name" --project=stub \
    e2e/issue-header-layout.stub.e2e.ts e2e/project.stub.e2e.ts \
    -g 'every issue tab|Artifacts tab lists' 2>&1 | tee "$out/$name.log"
}
status=0
run old-recordings || status=$?
printf 'old-recordings\t%s\n' "$status" | tee "$out/stages.tsv"
status=0
DISPATCH_E2E_STUB_RECORD=1 run capture || status=$?
printf 'capture\t%s\n' "$status" | tee -a "$out/stages.tsv"
((status == 0)) || exit "$status"
git diff --binary --full-index -- e2e/__recordings__ > "$out/recordings.patch"
git diff --name-only -- e2e/__recordings__ > "$out/recordings.paths"
status=0
run replay || status=$?
printf 'replay\t%s\n' "$status" | tee -a "$out/stages.tsv"
((status == 0)) || exit "$status"
python3 - "$out" <<'PY'
import json, pathlib, sys
from urllib.parse import parse_qs, urlsplit

out = pathlib.Path(sys.argv[1])
root = pathlib.Path('e2e/__recordings__/stub')
required = {'issue-header-layout': {'issue'}, 'project': {'issue', 'asks'}}
with (out / 'capture-routes.tsv').open('w') as receipt:
    for suite, expected in required.items():
        stem = 'every-issue-tab-lies' if suite == 'issue-header-layout' else 'an-issue-s-artifacts-tab-lists'
        files = list((root / suite).glob(f'{stem}*.har'))
        if len(files) != 1:
            raise SystemExit(f'UNKNOWN: {suite} contains {len(files)} matching HARs')
        har = files[0]
        found = set()
        for entry in json.loads(har.read_text())['log']['entries']:
            request, response = entry['request'], entry['response']
            url = urlsplit(request['url'])
            if request['method'] != 'GET' or response['status'] != 200:
                continue
            params = parse_qs(url.query)
            if url.path == '/api/v1/issues/CORE-1' and params == {
                'artifacts': ['documents'], 'versions': ['latest'], 'referenced_by_count': ['none'],
            }:
                found.add('issue')
            elif url.path == '/api/v1/issues/CORE-1/asks' and params == {'state': ['open']}:
                found.add('asks')
            else:
                continue
            print(har, request['method'], url.path, url.query, response['status'], sep='\t', file=receipt)
        if missing := expected - found:
            raise SystemExit(f'UNKNOWN: {har} did not record HTTP 200 for {sorted(missing)}')
PY
