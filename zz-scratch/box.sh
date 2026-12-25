#!/usr/bin/env bash
# The count box's CI row and the two web tests' changes: each check green, then each break red.
# Runs at the repository root in a build Job. Exit 0 only when each result is the wanted one.
set -uo pipefail
export LC_ALL=C
R=$PWD
J=$R/zz-scratch
OUT=/work/out
mkdir -p "$OUT"
W=$(mktemp -d)
export PATH="/usr/lib/postgresql/18/bin:$PATH"
PGPORT=5433
WEB=packages/dispatch/web/src
SPEC=packages/dispatch/e2e/backlink-count-first-drawing.e2e.ts
FILES=(
  "$SPEC"
  packages/dispatch/e2e/issue-page-m.e2e.ts
  "$WEB/__tests__/issue-page-cache.test.ts"
  "$WEB/features/refs/ReferencedByCountControl.tsx"
  "$WEB/features/refs/ReferencedByCountControl.test.tsx"
  "$WEB/features/issue-page/IssueMargin.test.tsx"
  packages/design/src/ui/Button.tsx
  packages/design/src/ui/Button.test.tsx
)
failed=0
fail() { echo "SETUP-FAILED $*"; exit 3; }
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$OUT/install.log" 2>&1 || fail "$(tail -20 "$OUT/install.log")"
(cd packages/dispatch && bun run build:contracts) >"$OUT/contracts.log" 2>&1 || fail "$(tail -20 "$OUT/contracts.log")"

run() { # <name> <wanted exit> <dir> <command...>
  local name=$1 want=$2 dir=$3 status=0
  shift 3
  (cd "$R/$dir" && "$@") >"$OUT/$name.log" 2>&1 || status=$?
  echo "== $name exit=$status want=$want ($dir) $*"
  grep -hE "^\(fail\)|^ *[0-9]+ (pass|fail|skip)$|^Ran |error TS|^Found |^Checked |check-biome-design:|^Version" "$OUT/$name.log" | cut -c1-240 | sort -u | tail -30
  [ "$status" = "$want" ] || { failed=1; tail -60 "$OUT/$name.log" | cut -c1-300; }
}
unit() { run "$1" "$2" packages/dispatch bun run test:web "${@:3}"; }

run biome 0 . bunx biome check --max-diagnostics=none "${FILES[@]}"
bunx biome check --write "${FILES[@]}" >/dev/null 2>&1
git diff -- "${FILES[@]}" | sed 's/^/FORMAT /'
run design-check 0 . bash "$J/lint-mine.sh" "$R" "$WEB/features/refs/ReferencedByCountControl.tsx"
run types 0 packages/dispatch bun run typecheck
unit cache 0 web/src/__tests__/issue-page-cache.test.ts
unit control 0 web/src/features/refs/ReferencedByCountControl.test.tsx
unit margin 0 web/src/features/issue-page/IssueMargin.test.tsx

mutant() { # <name> <file> <perl expression>
  local name=$1 file=$WEB/$2
  cp "$file" "$W/kept"
  perl -0pi -e "$3" "$file"
  cmp -s "$file" "$W/kept" && { echo "MUTANT $name changed nothing"; failed=1; return; }
  diff "$W/kept" "$file" | sed "s/^/MUTANT $name /"
  unit "mutant-$name" 1 web/src/__tests__/issue-page-cache.test.ts
  grep -hE "^\+ |Received|Expected|another form|parameter" "$OUT/mutant-$name.log" | sort -u | cut -c1-200 | head -12
  cp "$W/kept" "$file"
}
IMPORT='s/^/import { issuePageQuery } from "..\/..\/api\/queries";\n/;'
mutant a-inbox-comment features/inbox/ThreadBody.tsx "$IMPORT"' s/\.\.\.issueQuery\(issueKey\)/...issuePageQuery(issueKey, "stored")/'
mutant a-inbox-message features/inbox/ThreadBody.tsx "$IMPORT"' s/useQuery\(issueQuery\(issueKey\)\)/useQuery(issuePageQuery(issueKey, "stored"))/'
mutant b-hook-outside-pages features/issue/issue-page-read.ts 's/: issueQuery\(key\)/: issuePageQuery(key, "stored")/'
mutant b-margin-own-form features/margin/useMarginSheet.ts "$IMPORT"' s/useIssueRead\(issueKey, \{/useQuery({ ...issuePageQuery(issueKey, "stored"),/'
mutant c-new-page features/issue-page/IssueOutlinePage.tsx 's/form="stored"/form="stored_or_live"/'
mutant c-new-page-shell api/issue-cache.ts 's/newPage \? "stored" : /newPage ? "stored_or_live" : /'
[ "${BROWSER:-1}" = 1 ] || { echo "DONE failed=$failed (no browser run)"; exit "$failed"; }

initdb -D "$W/pg" -U postgres --auth=trust -E UTF8 --locale-provider=icu --icu-locale=en-US --locale=C.UTF-8 --no-sync >"$OUT/initdb.log" 2>&1 || fail "initdb $(tail -5 "$OUT/initdb.log")"
pg_ctl -D "$W/pg" -l "$OUT/postgres.log" -w -t 120 -o "-p $PGPORT -k $W -c listen_addresses=127.0.0.1 -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1071 -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off -c shared_preload_libraries=pg_textsearch,pg_stat_statements -c dynamic_shared_memory_type=mmap" start >/dev/null || fail "postgres $(tail -20 "$OUT/postgres.log")"
(cd packages/envoy && go build -o "$W/dispatch-head" ./cmd/dispatch) >"$OUT/go.log" 2>&1 || fail "go build $(tail -20 "$OUT/go.log")"

row() { # <label> <wanted exit>
  local label=$1 want=$2 status=0 db=row_${1//-/_} logs=$OUT/row-$1
  mkdir -p "$logs"
  (cd packages/dispatch && bun run build:web:test) >"$OUT/web-$label.log" 2>&1 || fail "web build $(tail -20 "$OUT/web-$label.log")"
  psql -X -q -h 127.0.0.1 -p $PGPORT -U postgres -d postgres -c "create database $db" || fail "create $db"
  psql -X -q -h 127.0.0.1 -p $PGPORT -U postgres -d "$db" -c "create extension if not exists vector" || fail "vector $db"
  (cd packages/dispatch && env DATABASE_URL="postgres://postgres@127.0.0.1:$PGPORT/$db?sslmode=disable" \
    DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_LOG_DIR="$logs" DISPATCH_E2E_SERVER_BIN="$W/dispatch-head" CI=1 \
    PLAYWRIGHT_JSON_OUTPUT_NAME="$logs/report.json" \
    bunx playwright test --config e2e/playwright.config.ts "$R/$SPEC" --project=chromium \
    --workers=1 --retries=0 --reporter=list,json --output "$logs/results") >"$logs/playwright.log" 2>&1 || status=$?
  echo "ROW $label exit=$status want=$want [$(grep -E '^ +[0-9]+ (passed|failed|flaky|skipped|did not run)' "$logs/playwright.log" | tr -s ' ' | paste -sd,)]"
  grep -E '^ +(ok|✓|✘|x|-) ' "$logs/playwright.log" | cut -c1-260
  if [ "$want" = 1 ]; then
    grep -E 'Error: |^ +\+ +"|to have text|must keep' "$logs/playwright.log" | cut -c1-240 | sort | uniq -c
  else
    (cd packages/dispatch && bun e2e/tools/check-slow-rows.ts "$logs/report.json") 2>&1 | grep -iE 'first-drawing|rows? run|unmarked|stale' | cut -c1-240
  fi
  [ "$status" = "$want" ] || { failed=1; tail -80 "$logs/playwright.log" | cut -c1-300; }
}
row green 0
CONTROL=$WEB/features/refs/ReferencedByCountControl.tsx
cp "$CONTROL" "$W/control"
for break in "$J"/break-*.patch; do
  name=$(basename "$break" .patch)
  git apply "$break" || { echo "BREAK $name does not apply"; failed=1; continue; }
  row "$name" 1
  cp "$W/control" "$CONTROL"
done
# The frozen control 6's break in this tree's words: the row must still fail first on its own
# first-drawing line, and be the file's only failed test.
QUERIES=$WEB/api/queries.ts
cp "$QUERIES" "$W/queries"
perl -0pi -e 's/\{ referenced_by_count: form, \.\.\.narrowed \}/form === "stored" ? {} : { referenced_by_count: form, ...narrowed }/' "$QUERIES"
cmp -s "$QUERIES" "$W/queries" && { echo "BREAK ctl6 changed nothing"; failed=1; }
row break-ctl6 1
cp "$W/queries" "$QUERIES"
echo "DONE failed=$failed"
exit "$failed"
