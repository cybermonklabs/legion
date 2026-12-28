#!/usr/bin/env bash
set -euo pipefail

input=${1:?}
out=/work/w18-quote-phone
work=$(mktemp -d "$TMPDIR/w18-quote-phone.XXXXXXXX")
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
cp "$input/witness.e2e.ts" packages/dispatch/e2e/quote-composition-witness.e2e.ts
git apply --check "$input/QuoteAcceptance-witness.patch"
git apply "$input/QuoteAcceptance-witness.patch"
cp packages/dispatch/e2e/quote-composition-witness.e2e.ts "$work/old-witness.ts"
cp packages/dispatch/e2e/ask-card-quote.e2e.ts "$work/old-stock.ts"

run_browser() {
  local mode=$1
  local result=0
  (
    cd packages/dispatch
    env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
      DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
      DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
      DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$out" DISPATCH_E2E_PROCESSES=1 \
      PLAYWRIGHT_JUNIT_OUTPUT_FILE="$out/$mode.xml" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 \
      node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --project=iphone --workers=1 --retries=0 --trace=retain-on-failure --reporter=line,junit --output="$out/$mode-traces" --grep '(a live project quote keeps selected words across paragraphs and links to the first block|W18 acceptance: send a pending quote after an edit outside the selection) @phone$' e2e/ask-card-quote.e2e.ts e2e/quote-composition-witness.e2e.ts
  ) > "$out/$mode.log" 2>&1 || result=$?
  printf '%s_exit=%d\n' "$mode" "$result" | tee -a "$out/status.txt"
}

python3 "$input/phone-scope.py" control packages/dispatch/e2e/ask-card-quote.e2e.ts packages/dispatch/e2e/quote-composition-witness.e2e.ts
run_browser broad
cp "$work/old-witness.ts" packages/dispatch/e2e/quote-composition-witness.e2e.ts
cp "$work/old-stock.ts" packages/dispatch/e2e/ask-card-quote.e2e.ts
git apply --check "$input/stock-scope.patch"
git apply "$input/stock-scope.patch"
python3 "$input/phone-scope.py" scoped packages/dispatch/e2e/ask-card-quote.e2e.ts packages/dispatch/e2e/quote-composition-witness.e2e.ts
run_browser scoped
python3 - "$out" <<'PY'
from pathlib import Path
import sys
import xml.etree.ElementTree as ET

out = Path(sys.argv[1])
expected = {
    '[iphone] a live project quote keeps selected words across paragraphs and links to the first block @phone',
    '[iphone] W18 acceptance: send a pending quote after an edit outside the selection @phone',
}
for mode in ('broad', 'scoped'):
    rows = list(ET.parse(out / f'{mode}.xml').iter('testcase'))
    assert len(rows) == 2 and {item.attrib['name'] for item in rows} == expected
    for row in rows:
        faults = [part for part in row if part.tag in {'failure', 'error', 'skipped'}]
        if mode == 'broad':
            assert len(faults) == 1 and 'strict mode violation' in (faults[0].text or ''), (row.attrib['name'], faults)
            assert 'resolved to 3 elements' in faults[0].text, row.attrib['name']
            print(mode, row.attrib['name'], 'reproduced three-link ambiguity')
        else:
            assert not faults, (row.attrib['name'], [part.text for part in faults])
            print(mode, row.attrib['name'], 'passed')
PY
