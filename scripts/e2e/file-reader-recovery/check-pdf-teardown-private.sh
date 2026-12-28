#!/usr/bin/env bash
set -euo pipefail

pinned=$1
expected_tree=$2
base=$3
base_tree=$4
red_selector=$5
bundle=$RT_INPUTS/viewer.bundle
patch=$RT_INPUTS/pdf-tests.patch
git bundle verify "$bundle"
git fetch --no-tags "$bundle" refs/heads/test/infra-3895-current-53
test "$(git rev-parse FETCH_HEAD)" = "$pinned"
root=$(pwd)
mkdir -p /work/out

checkout() {
  git switch --detach "$1"
  test "$(git rev-parse 'HEAD^{tree}')" = "$2"
  printf 'PDF_LIFETIME_COMPOSITION=%s TREE=%s\n' "$1" "$2"
}

result=0
check() {
  local name=$1 expected=$2 actual=0
  shift 2
  env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE="/work/out/$name.json" \
    bunx --no-install playwright test --config e2e/playwright.config.ts --workers=1 \
    --retries=0 --reporter=list,json --output="/work/out/$name" "$@" || actual=$?
  printf 'PDF_LIFETIME_CHECK %s actual=%d expected=%d\n' "$name" "$actual" "$expected"
  if [[ "$actual" != "$expected" ]]; then result=1; fi
}

checkout "$base" "$base_tree"
sha256sum "$patch"
git apply "$patch"
git diff --name-status
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
bun run build:web:test
check pdf-teardown-red 1 --project=chromium e2e/file-views-pdf.e2e.ts --grep "$red_selector"
pdf_source=web/src/features/artifacts/PdfView.tsx
python3 -c 'from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text()
mounted = "const [documentBytes] = useState(blob);"
if source.count(mounted) != 1:
    raise SystemExit("expected one mounted version byte state")
path.write_text(source.replace(mounted, "const documentBytes = blob;"))
' "$pdf_source"
git diff -- "$pdf_source"
bun run build:web:test
check pdf-reread-red 1 --project=chromium e2e/file-views-pdf.e2e.ts --grep 'a successful PDF reread keeps the mounted reader'
git restore --source="$base" -- "$pdf_source"

cd "$root"
git apply --reverse "$patch"
checkout "$pinned" "$expected_tree"
git diff --quiet "$base" "$pinned" -- bun.lock packages/dispatch/package.json packages/contracts
cd packages/dispatch
check_type_status=0
NODE_OPTIONS=--max-old-space-size=8192 bun run typecheck || check_type_status=$?
printf 'PDF_LIFETIME_CHECK typecheck actual=%d expected=0\n' "$check_type_status"
if [[ "$check_type_status" != 0 ]]; then result=1; fi
bun run build:web:test
check table-limits 0 --project=chromium e2e/file-views-table.e2e.ts --grep '^table size and dimensions keep their stated limits$'
check pdf-lifetime 0 --project=chromium --project=firefox --project=webkit e2e/file-views-pdf.e2e.ts
check pdf-enforced-policy 0 --project=chromium e2e/csp.e2e.ts --grep 'enforced page policy: issue-file-pdf'
exit "$result"
