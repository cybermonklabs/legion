#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C
R=$PWD
J=$R/zz-scratch
OUT=/work/out/web
mkdir -p "$OUT"
W=$(mktemp -d)
export PATH="/usr/lib/postgresql/18/bin:$PATH"
PGPORT=5433
SPEC=packages/dispatch/e2e/backlink-count-first-drawing.e2e.ts
failed=0
fail() { echo "WEB-SETUP-FAILED $*"; exit 3; }

/work/bin/rt-npm-cache bun install --frozen-lockfile > "$OUT/install.log" 2>&1 || fail "$(tail -20 "$OUT/install.log")"
(cd "$R/packages/dispatch" && bun run build:contracts) > "$OUT/contracts.log" 2>&1 || fail "$(tail -20 "$OUT/contracts.log")"

run() { # <name> <wanted exit> <dir> <cmd...>
  local name=$1 want=$2 dir=$3 status=0
  shift 3
  (cd "$R/$dir" && "$@") > "$OUT/$name.log" 2>&1 || status=$?
  printf 'WEB-CHECK %s exit=%s want=%s\n' "$name" "$status" "$want"
  grep -hE '^\(fail\)|^ *[0-9]+ (pass|fail|skip)$|^Ran |error TS|^Found |^Checked ' "$OUT/$name.log" | cut -c1-240 | tail -20
  [ "$status" = "$want" ] || { failed=1; tail -50 "$OUT/$name.log" | cut -c1-260; }
}

run components 0 packages/dispatch bun run test:web \
  web/src/features/refs/ReferencedByCountControl.test.tsx \
  web/src/features/issue-page/IssueMargin.test.tsx \
  web/src/__tests__/issue-page-cache.test.ts \
  ../design/src/ui/Button.test.tsx
run cold 0 packages/dispatch bun run test:web:cold web/src/__tests__/issue-page-cache.test.ts
run late 0 packages/dispatch bun run test:web:late-reads web/src/__tests__/issue-page-cache.test.ts
run biome 0 . bunx biome check --max-diagnostics=none \
  packages/dispatch/web/src/__tests__/issue-page-cache.test.ts \
  packages/dispatch/e2e/backlink-count-first-drawing.e2e.ts
run types 0 packages/dispatch bun run typecheck

for name in dashboard waiting activity; do
  patch=$J/web-$name-bare-query.patch
  git apply "$patch" || { echo "WEB-CONTROL $name apply failed"; failed=1; continue; }
  status=0
  (cd "$R/packages/dispatch" && bun run test:web web/src/__tests__/issue-page-cache.test.ts --test-name-pattern 'both pages keep their read form') > "$OUT/control-$name.log" 2>&1 || status=$?
  git apply -R "$patch" || fail "reverse $patch failed"
  matched=0
  grep -Eq 'read its issue in another form than' "$OUT/control-$name.log" && matched=1
  printf 'WEB-CONTROL %s exit=%s matched=%s\n' "$name" "$status" "$matched"
  grep -E '^\(fail\)|read its issue in another form|^\+ +"/api/v1/issues/' "$OUT/control-$name.log" | cut -c1-220 | head -12
  if [ "$status" = 0 ] || [ "$matched" != 1 ]; then
    failed=1
    tail -40 "$OUT/control-$name.log" | cut -c1-260
  fi
done

initdb -D "$W/pg" -U postgres --auth=trust -E UTF8 --locale-provider=icu --icu-locale=en-US --locale=C.UTF-8 --no-sync > "$OUT/initdb.log" 2>&1 || fail "initdb $(tail -5 "$OUT/initdb.log")"
pg_ctl -D "$W/pg" -l "$OUT/postgres.log" -w -t 120 -o "-p $PGPORT -k $W -c listen_addresses=127.0.0.1 -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1071 -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off -c shared_preload_libraries=pg_textsearch,pg_stat_statements -c dynamic_shared_memory_type=mmap" start > /dev/null || fail "postgres $(tail -20 "$OUT/postgres.log")"
trap 'pg_ctl -D "$W/pg" -m immediate stop >/dev/null 2>&1 || true' EXIT
(cd "$R/packages/envoy" && go build -o "$W/dispatch-head" ./cmd/dispatch) > "$OUT/go.log" 2>&1 || fail "go build $(tail -20 "$OUT/go.log")"

browser_row() { # <label> <wanted exit>
  local label=$1 want=$2 status=0 db=row_${1//-/_} logs=$OUT/row-$1
  mkdir -p "$logs"
  (cd "$R/packages/dispatch" && bun run build:web:test) > "$OUT/web-$label.log" 2>&1 || fail "web build $label $(tail -20 "$OUT/web-$label.log")"
  psql -X -q -h 127.0.0.1 -p $PGPORT -U postgres -d postgres -c "create database $db" || fail "create $db"
  psql -X -q -h 127.0.0.1 -p $PGPORT -U postgres -d "$db" -c "create extension if not exists vector" || fail "vector $db"
  (cd "$R/packages/dispatch" && env DATABASE_URL="postgres://postgres@127.0.0.1:$PGPORT/$db?sslmode=disable" \
    DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_LOG_DIR="$logs" DISPATCH_E2E_SERVER_BIN="$W/dispatch-head" CI=1 \
    PLAYWRIGHT_JSON_OUTPUT_NAME="$logs/report.json" \
    bunx playwright test --config e2e/playwright.config.ts "$R/$SPEC" --project=chromium \
    --workers=1 --retries=0 --reporter=list,json --output "$logs/results") > "$logs/playwright.log" 2>&1 || status=$?
  printf 'WEB-ROW %s exit=%s want=%s [%s]\n' "$label" "$status" "$want" "$(grep -E '^ +[0-9]+ (passed|failed|flaky|skipped)' "$logs/playwright.log" | tr -s ' ' | paste -sd,)"
  if [ "$want" = 1 ]; then
    matched=0
    grep -q "must keep the count control's place and size" "$logs/playwright.log" &&
      grep -Eq '(control|box) (x|y|width|height):' "$logs/playwright.log" && matched=1
    printf 'WEB-ROW-CONTROL %s matched=%s\n' "$label" "$matched"
    grep -E "must keep the count control's place and size|(control|box) (x|y|width|height):" "$logs/playwright.log" | cut -c1-220 | head -12
    [ "$status" = 1 ] && [ "$matched" = 1 ] || { failed=1; tail -60 "$logs/playwright.log" | cut -c1-260; }
  else
    (cd "$R/packages/dispatch" && bun e2e/tools/check-slow-rows.ts "$logs/report.json") 2>&1 | grep -iE 'first-drawing|rows? run|unmarked|stale' | cut -c1-220
    [ "$status" = 0 ] || { failed=1; tail -60 "$logs/playwright.log" | cut -c1-260; }
  fi
}

browser_row baseline 0
for name in pill-two-digits margin-three-characters; do
  patch=$J/web-$name.patch
  git apply "$patch" || { echo "WEB-CONTROL $name apply failed"; failed=1; continue; }
  browser_row "$name" 1
  git apply -R "$patch" || fail "reverse $patch failed"
done
browser_row restored 0

printf 'WEB-DONE failed=%s\n' "$failed"
exit "$failed"
