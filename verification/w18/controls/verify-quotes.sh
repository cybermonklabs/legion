#!/usr/bin/env bash
set -euo pipefail

input=${1:?}
mode=${2:?}
[[ $mode == control || $mode == candidate ]]
out=/work/w18-quote-check
work=$(mktemp -d "$TMPDIR/w18-quote.XXXXXXXX")
mkdir -p "$out" "$work/bin"
sha256sum "$input"/* > "$out/inputs.sha256"
cat "$out/inputs.sha256"
expected_base=$(cat "$input/base.txt")
expected_tree=$(cat "$input/tree.txt")
[[ $(git rev-parse HEAD) == "$expected_base" ]]
git diff --exit-code HEAD
git apply --index --check "$input/source.patch"
git apply --index "$input/source.patch"
tree=$(git write-tree)
printf 'base=%s tree=%s mode=%s\n' "$expected_base" "$tree" "$mode" | tee "$out/source.txt"
[[ $tree == "$expected_tree" ]]

printf 'mode=%s\n' "$mode" > "$out/status.txt"
if [[ $mode == candidate ]]; then
  unit=0
  go -C packages/envoy test -tags testhooks -count=1 -v -run '^Test(BlockQuoteRange|VerifyQuoteParagraphs)' ./internal/dispatch/pmdoc > "$out/go-unit.log" 2>&1 || unit=$?
  cat "$out/go-unit.log"
  for name in TestBlockQuoteRangeUsesTheBlockAndUTF16Offsets TestBlockQuoteRangeKeepsInlineObjectsAndSpaces TestVerifyQuoteParagraphsChecksFormattingAndIgnoresCommentMarks; do
    grep -q "^--- PASS: $name " "$out/go-unit.log" || unit=1
  done
  printf 'unit_exit=%d\n' "$unit" | tee -a "$out/status.txt"
  gofmt -l packages/envoy/internal/dispatch/docs/marks.go \
    packages/envoy/internal/dispatch/pmdoc/{find,find_test,multiblock,multiblock_test}.go | tee "$out/go-format.txt"
  format=0
  [[ ! -s $out/go-format.txt ]] || format=1
  printf 'format_exit=%d\n' "$format" | tee -a "$out/status.txt"
fi

/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts)
if [[ $mode == candidate ]]; then
  routes=0
  (cd packages/dispatch && env DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest --outDir "$work/budget-web" && env TEST_SRCDIR="$work" BUN_RUNNER_RUNFILE_ONLY_WEB_DIST=budget-web bun web/scripts/check-route-chunks.ts) > "$out/routes.log" 2>&1 || routes=$?
  for route in issue project-document entry; do
    grep -q "^route=$route bytes=" "$out/routes.log" || routes=1
  done
  cat "$out/routes.log"
  printf 'routes_exit=%d\n' "$routes" | tee -a "$out/status.txt"
  fields=0
  (cd packages/pi-legion && bun test --timeout=60000 scripts/skill-scenarios/controller-p0-api-fields.test.ts) > "$out/api-fields.log" 2>&1 || fields=$?
  cat "$out/api-fields.log"
  [[ $(grep -c '^[(]pass[)] controller-p0 T40:' "$out/api-fields.log") == 2 ]] || fields=1
  printf 'fields_exit=%d\n' "$fields" | tee -a "$out/status.txt"
  types=0
  (cd packages/dispatch && env NODE_OPTIONS=--max-old-space-size=6144 bun run typecheck) > "$out/typecheck.log" 2>&1 || types=$?
  cat "$out/typecheck.log"
  printf 'types_exit=%d\n' "$types" | tee -a "$out/status.txt"
  identity=0
  (cd packages/dispatch && bun run test:web --timeout 410000 web/src/app-sign-out.test.tsx -t 'a waiting quote cannot reach') > "$out/identity.log" 2>&1 || identity=$?
  cat "$out/identity.log"
  [[ $(grep -c '^[(]pass[)]' "$out/identity.log") == 2 ]] || identity=1
  printf 'identity_exit=%d\n' "$identity" | tee -a "$out/status.txt"
  storage=0
  (cd packages/dispatch && bun run test:web web/src/features/conversation/held-sends.test.ts -t 'on reload (a refused|an unsent)') > "$out/storage.log" 2>&1 || storage=$?
  cat "$out/storage.log"
  [[ $(grep -c '^[(]pass[)]' "$out/storage.log") == 4 ]] || storage=1
  printf 'storage_exit=%d\n' "$storage" | tee -a "$out/status.txt"
  document_runtime=0
  (cd packages/dispatch && bun run test:web web/src/features/doc/ProofDocument.admission.test.tsx web/src/features/threads/selection-markdown.test.ts) > "$out/document-runtime.log" 2>&1 || document_runtime=$?
  cat "$out/document-runtime.log"
  printf 'document_runtime_exit=%d\n' "$document_runtime" | tee -a "$out/status.txt"
fi
(cd packages/dispatch && bun run build:web:test --outDir "$work/web")
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C packages/envoy build -tags testhooks -o "$work/bin/${target#*:}" "./${target%%:*}"
done
sha256sum "$work/bin/dispatch" "$work/web/index.html" >> "$out/inputs.sha256"
cp "$input/witness.e2e.ts" packages/dispatch/e2e/quote-composition-witness.e2e.ts
git apply --check "$input/QuoteAcceptance-witness.patch"
git apply "$input/QuoteAcceptance-witness.patch"

for browser in chromium iphone; do
  pattern=$(python3 - "$input/manifest.json" "$mode" "$browser" <<'PY'
import json, re, sys
from pathlib import Path
manifest, mode, browser = sys.argv[1:]
required = {'document Quote reply opens the composer from Spec @phone'}
if browser == 'chromium':
    required.update({'a comment drawn under its block in a document quotes into its thread\'s reply box', 'the shortcut help lists q on the ask card and on the page'})
if mode == 'control':
    print('W18 acceptance: (send a pending quote after an edit|adjacent inline pictures)')
    sys.exit()
else:
    source = json.loads(Path(manifest).read_text())
    old = [name.partition('] ')[2] for name in source['cases'] if name.startswith('[' + browser + '] ')]
    assert len(old) == len(set(old)) == {'chromium': 40, 'iphone': 19}[browser]
    required.update(old)
print('|'.join(['W18 acceptance:'] + [re.escape(name) + '$' for name in sorted(required)]))
PY
  )
  result=0
  (
    cd packages/dispatch
    env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
      DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
      DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
      DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$out" DISPATCH_E2E_PROCESSES=1 \
      PLAYWRIGHT_JUNIT_OUTPUT_FILE="$out/$browser.xml" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 \
      node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --project="$browser" --workers=1 --retries=0 --trace=retain-on-failure --reporter=line,junit --output="$out/$browser-traces" --grep "$pattern" e2e/quote-composition-witness.e2e.ts
  ) > "$out/$browser.log" 2>&1 || result=$?
  printf '%s_exit=%d\n' "$browser" "$result" | tee -a "$out/status.txt"
  grep -E '^\s*[0-9]+ (failed|passed|skipped)|W18 acceptance:|Received:|Expected:' "$out/$browser.log" || :
done
if [[ $mode == candidate ]]; then
  stock=0
  (
    cd packages/dispatch
    env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
      DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
      DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
      DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$out" DISPATCH_E2E_PROCESSES=1 \
      PLAYWRIGHT_JUNIT_OUTPUT_FILE="$out/stock.xml" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 \
      node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --project=chromium --project=iphone --workers=1 --retries=0 --trace=retain-on-failure --reporter=line,junit --output="$out/stock-traces" --grep 'a live project quote keeps selected words across paragraphs and links to the first block @phone$' e2e/ask-card-quote.e2e.ts
  ) > "$out/stock.log" 2>&1 || stock=$?
  printf 'stock_exit=%d\n' "$stock" | tee -a "$out/status.txt"
fi
python3 - "$out" "$mode" <<'PY'
import sys, xml.etree.ElementTree as et
from pathlib import Path
out, mode = Path(sys.argv[1]), sys.argv[2]
for browser in ('chromium', 'iphone'):
    rows = list(et.parse(out / f'{browser}.xml').iter('testcase'))
    new = [row for row in rows if 'W18 acceptance:' in row.attrib['name']]
    assert len(new) == (3 if mode == 'control' else 5), (browser, [row.attrib['name'] for row in new])
    for row in rows:
        errors = [child for child in row if child.tag in ('failure', 'error', 'skipped')]
        if errors or row in new:
            print(browser, row.attrib['name'], [child.attrib.get('message') for child in errors] or 'passed')
    if mode == 'candidate':
        assert len(rows) == {'chromium': 48, 'iphone': 25}[browser], (browser, len(rows))
        assert not any(child.tag in ('failure', 'error', 'skipped') for row in rows for child in row)
if mode == 'candidate':
    rows = list(et.parse(out / 'stock.xml').iter('testcase'))
    assert len(rows) == 2 and {row.attrib['name'].partition(']')[0] for row in rows} == {'[chromium', '[iphone'}
    assert not any(child.tag in ('failure', 'error', 'skipped') for row in rows for child in row)
PY
if [[ $mode == candidate ]]; then
  [[ $unit == 0 && $format == 0 && $routes == 0 && $fields == 0 && $types == 0 && $identity == 0 && $storage == 0 && $document_runtime == 0 && $stock == 0 ]]
fi
