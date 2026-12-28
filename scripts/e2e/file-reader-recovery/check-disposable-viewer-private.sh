#!/usr/bin/env bash
set -euo pipefail
pinned=$1
tree=$2
html_selector=$3
pdf_count=$4
bundle=$RT_INPUTS/viewer.bundle

git bundle verify "$bundle"
git fetch --no-tags "$bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$pinned"
git switch --detach "$pinned"
test "$(git rev-parse 'HEAD^{tree}')" = "$tree"
printf 'DISPOSABLE_VIEWER_COMMIT=%s TREE=%s\n' "$pinned" "$tree"
mkdir -p /work/out
tsv_driver=$RT_INPUTS/tsv-timing.e2e.ts
if [[ -f "$tsv_driver" ]]; then
  sha256sum "$tsv_driver"
  cp "$tsv_driver" packages/dispatch/e2e/measure-verified-tsv.e2e.ts
fi
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
status=0
check() {
  local name=$1 expected=$2 actual=0
  shift 2
  "$@" || actual=$?
  printf 'DISPOSABLE_VIEWER_CHECK %s actual=%d expected=%d\n' "$name" "$actual" "$expected"
  if [[ "$actual" != "$expected" ]]; then status=1; fi
}
check typecheck 0 env NODE_OPTIONS=--max-old-space-size=8192 bun run typecheck

browser() {
  local name=$1 expected=$2 cases=$3 list
  shift 3
  local -a pw=(
    env -u DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_STACKS
    -u DISPATCH_E2E_REUSE_SERVERS -u DISPATCH_E2E_SERVER_URL -u DISPATCH_E2E_SIGNIN
    -u DISPATCH_FORMER_ORIGINS -u DISPATCH_E2E_FILE_STORE_ENDPOINT
    -u DISPATCH_E2E_FILE_STORE_BUCKET -u DISPATCH_FILE_STORE_BUCKET
    DISPATCH_E2E_IDENTITY=cookie DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin
    bunx --no-install playwright test --config e2e/playwright.config.ts --workers=1 --retries=0
  )
  list=$("${pw[@]}" "$@" --list --reporter=list)
  printf '%s\n' "$list"
  if [[ "$list" != *"Total: $cases test"* ]]; then
    printf 'Expected %s selected cases for %s\n' "$cases" "$name" >&2
    status=1
    return 0
  fi
  check "$name" "$expected" env PLAYWRIGHT_JSON_OUTPUT_FILE="/work/out/$name.json" \
    "${pw[@]}" --reporter=list,json --output="/work/out/$name" "$@"
}

if ((pdf_count > 0)); then
pdf_source=web/src/features/artifacts/PdfView.tsx
python3 -c 'from pathlib import Path
import sys
path = Path(sys.argv[1])
text = path.read_text()
changes = [
    ("if (bytes.isError) return", "if (bytes.isError && blob === undefined) return"),
    ("        port.addEventListener(\"error\", workerFailed);\n", ""),
    ("      active = false;\n      release();\n", "      active = false;\n"),
]
for old, new in changes:
    if text.count(old) != 1:
        raise SystemExit("PDF control input no longer matches exactly")
    text = text.replace(old, new)
path.write_text(text)
' "$pdf_source"
git diff -- "$pdf_source"
bun run build:web:test
browser pdf-lifetime-red 1 3 --project=chromium e2e/file-views-pdf.e2e.ts \
  --grep 'already drew a page|startup is pending|retrying a failed reread'
git restore --source="$pinned" -- "$pdf_source"
git diff --exit-code -- "$pdf_source"
fi
bun run build:web:test

browser html-authentication 0 3 --project=chromium --project=firefox --project=webkit \
  e2e/file-views-html.e2e.ts --grep "$html_selector"
if ((pdf_count > 0)); then
  browser pdf-lifetime 0 "$pdf_count" --project=chromium --project=firefox --project=webkit \
    e2e/file-views-pdf.e2e.ts
fi
if [[ -f "$tsv_driver" ]]; then
  browser tsv-timing 0 1 --project=chromium e2e/measure-verified-tsv.e2e.ts
fi
exit "$status"
