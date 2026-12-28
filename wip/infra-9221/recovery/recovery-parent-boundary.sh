#!/usr/bin/env bash
set -euo pipefail
out=/work/inbox-proof
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 5aaa5d2a097b703a9d2bd629f2c1d30ae5fdbf66 ]]
[[ $(git write-tree) == 90bba4d79dd282a421b9f3751d38600ee4093d11 ]]
git write-tree | tee "$out/app-tree.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
status=0
run() {
  local name=$1 code=0
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
    --reporter=line,json --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf '%d\n' "$code" > "$out/$name.exit"
  if (( code != 0 )); then status=$code; fi
}
run close e2e/focus-after-close.e2e.ts -g '(Dismiss|Move to Inbox) in the reading view at 1024 px with (next row|previous row|empty list) hands off focus'
run late-landing e2e/focus-after-landing.e2e.ts -g 'below 1280 px (Cancel of Change answer|Save answer of Change answer|the reader.s own question back|the reader.s own Priority pick)'
exit "$status"
