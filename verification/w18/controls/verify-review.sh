#!/usr/bin/env bash
set -euo pipefail

input=${1:?}
out=/work/w18-quote-review
work=$(mktemp -d "$TMPDIR/w18-quote-review.XXXXXXXX")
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
cp "$input/quote-bar-chrome-follow-up.e2e.ts" packages/dispatch/e2e/quote-bar-chrome-follow-up.e2e.ts
browser=0
(
  cd packages/dispatch
  env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
    DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
    DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
    DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$out" DISPATCH_E2E_PROCESSES=1 \
    PLAYWRIGHT_JUNIT_OUTPUT_FILE="$out/review.xml" PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1 \
    node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --project=chromium --project=iphone --workers=1 --retries=0 --trace=retain-on-failure --reporter=line,junit --output="$out/traces" e2e/quote-bar-chrome-follow-up.e2e.ts
) > "$out/browser.log" 2>&1 || browser=$?
printf 'browser_exit=%d\n' "$browser" | tee "$out/status.txt"
cat "$out/browser.log"
python3 - "$out/review.xml" <<'PY'
from collections import Counter
import sys
import xml.etree.ElementTree as ET

rows = list(ET.parse(sys.argv[1]).iter('testcase'))
assert Counter(row.attrib['name'].partition(']')[0] for row in rows) == {'[chromium': 3, '[iphone': 3}
for row in rows:
    print(row.attrib['name'], [child.attrib.get('message') for child in row if child.tag in {'error', 'failure', 'skipped'}] or 'passed')
PY
