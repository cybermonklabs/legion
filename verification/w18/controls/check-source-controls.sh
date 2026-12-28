#!/usr/bin/env bash
set -euo pipefail

input=${1:?}
out=/work/w18-quote-source-controls
work=$(mktemp -d "$TMPDIR/w18-source-controls.XXXXXXXX")
mkdir -p "$out" "$work/bin"
sha256sum "$input"/* | tee "$out/input.sha256"
base=$(cat "$input/base.txt")
expected=$(cat "$input/tree.txt")
[[ $(git rev-parse HEAD) == "$base" ]]
git diff --exit-code HEAD
git apply --index --check "$input/source.patch"
git apply --index "$input/source.patch"
tree=$(git write-tree)
[[ $tree == "$expected" ]]
printf 'base=%s tree=%s\n' "$base" "$tree" | tee "$out/source.txt"

/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts && bun run build:web:test --outDir "$work/web")
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C packages/envoy build -tags testhooks -o "$work/bin/${target#*:}" "./${target%%:*}"
done
sha256sum "$work/bin/dispatch" "$work/web/index.html" | tee "$out/fixture.sha256"
cp "$input/quote-source-shapes.e2e.ts" "$input/quote-table-observation.e2e.ts" "$input/quote-saved-source-witness.e2e.ts" packages/dispatch/e2e/

run_cases() {
  local name=$1
  shift
  local result=0
  (
    cd packages/dispatch
    env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
      DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
      DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
      DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$out" DISPATCH_E2E_PROCESSES=1 \
      PLAYWRIGHT_JUNIT_OUTPUT_FILE="$out/$name.xml" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 \
      node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --workers=1 --retries=0 --trace=retain-on-failure --reporter=line,junit --output="$out/$name-traces" "$@"
  ) > "$out/$name.log" 2>&1 || result=$?
  printf '%s_exit=%d\n' "$name" "$result" | tee -a "$out/status.txt"
}

run_cases shape --project=chromium --project=iphone e2e/quote-source-shapes.e2e.ts e2e/quote-saved-source-witness.e2e.ts
run_cases table --project=chromium e2e/quote-table-observation.e2e.ts
python3 - "$out" <<'PY'
from collections import Counter
from pathlib import Path
import sys
import xml.etree.ElementTree as ET

out = Path(sys.argv[1])
for run, expected in [('shape', {'[chromium': 8, '[iphone': 8}), ('table', {'[chromium': 1})]:
    rows = list(ET.parse(out / f'{run}.xml').iter('testcase'))
    assert Counter(row.attrib['name'].partition(']')[0] for row in rows) == expected
    for row in rows:
        faults = [child for child in row if child.tag in {'failure', 'error', 'skipped'}]
        print(row.attrib['name'], [fault.attrib.get('message', fault.tag) for fault in faults] or 'passed')
        for output in row.findall('system-out'):
            for line in (output.text or '').splitlines():
                if '{"probe":"table-selection"' in line:
                    print(line)
PY
