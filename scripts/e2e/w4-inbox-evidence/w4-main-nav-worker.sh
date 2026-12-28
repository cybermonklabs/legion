#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = bcba0cb075ff26b6df2b0906d8777c59999e84fa
printf 'base\t%s\n' "$(git rev-parse HEAD)" > "$out/source.tsv"
git apply --cached --whitespace=nowarn "$inputs/navigation.patch"
git apply --whitespace=nowarn "$inputs/navigation.patch"
git write-tree | tee "$out/tree.txt"
test "$(git write-tree)" = 677af33705b561c138ab1381cba294485c309a25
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

status=0
journeys=(--project=stub e2e/issue-header-layout.stub.e2e.ts e2e/project.stub.e2e.ts -g 'every issue tab|Artifacts tab lists')
old_status=0
run old-recordings "${journeys[@]}" || old_status=$?
printf 'old-recordings\t%s\n' "$old_status" | tee "$out/stages.tsv"
capture_status=0
DISPATCH_E2E_STUB_RECORD=1 run capture "${journeys[@]}" || capture_status=$?
printf 'capture\t%s\n' "$capture_status" | tee -a "$out/stages.tsv"
if ((capture_status == 0)); then
  git diff --binary --full-index -- e2e/__recordings__ > "$out/recordings.patch"
  git diff --name-only -- e2e/__recordings__ | tee "$out/recordings.paths"
  replay_status=0
  run replay "${journeys[@]}" || replay_status=$?
  printf 'replay\t%s\n' "$replay_status" | tee -a "$out/stages.tsv"
  ((replay_status == 0)) || status=$replay_status
  python3 - "$out" <<'PY'
import json, pathlib, sys
from urllib.parse import parse_qs, urlsplit

out = pathlib.Path(sys.argv[1])
paths = [pathlib.Path(p.removeprefix('packages/dispatch/')) for p in (out / 'recordings.paths').read_text().splitlines()]
hars = [p for p in paths if p.suffix == '.har']
if len(hars) != 2:
    raise SystemExit(f'Expected two recorded journeys, found {hars}')
with (out / 'capture-routes.tsv').open('w') as file:
    for path in hars:
        entries = json.loads(path.read_text())['log']['entries']
        if not entries:
            raise SystemExit(f'The server recording is empty: {path}')
        for entry in entries:
            req, res = entry['request'], entry['response']
            url = urlsplit(req['url'])
            params = parse_qs(url.query)
            if req['method'] == 'GET' and url.path.startswith('/api/v1/issues/') and (
                params.get('referenced_by_count') == ['none']
                or (url.path.endswith('/asks') and params.get('state') == ['open'])
            ):
                print(str(path), url.path, url.query, res['status'], sep='\t', file=file)
PY
else
  status=$capture_status
fi

cp "$inputs/warning.e2e.ts" e2e/w4-account-warning.e2e.ts
warning_status=0
run warning --project=chromium e2e/w4-account-warning.e2e.ts || warning_status=$?
printf 'warning\t%s\n' "$warning_status" | tee -a "$out/stages.tsv"
((warning_status == 0)) || status=$warning_status
exit "$status"
