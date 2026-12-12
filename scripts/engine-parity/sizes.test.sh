#!/usr/bin/env bash
# sizes.test.sh - the sizes read's properties, against a scratch database migrated and seeded for
# it (README.md, "The sizes read").
#
#   ENGINE_PARITY_DATABASE_URL=<url> bash sizes.test.sh
#
# Each row prints `ok <row>` or `FAIL <row>: <what>`; the script exits 1 where any row failed. It
# needs bun, psql, jq and flock. The expected sizes come from one statement per class over the
# whole database, written from production.ts's population statements, so a row also holds the
# sizes read's keyset statements to the production read's rows. With --plans it prints each
# statement's plan on the scratch database (sizes.ts --explain) after the rows.
set -uo pipefail

plans=0
[ "${1:-}" = --plans ] && plans=1
: "${ENGINE_PARITY_DATABASE_URL:?}"
tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(mktemp -d "${TMPDIR:-/tmp}/sizes-test.XXXXXX")
failed=0
ok() { echo "ok $1"; }
fail() { echo "FAIL $1: $2"; failed=1; }

export ENGINE_PARITY_CPU_COMMAND="echo 10"
# The scratch database holds no production text, so a failed statement's message may be kept.
export ENGINE_PARITY_STEP_LOGS=$root/logs
mkdir -p "$ENGINE_PARITY_STEP_LOGS"

# One invocation: run.sh --sizes with the given environment, into <name>.out and <name>.err.
invoke() { # <name> <scratch> [VAR=value]... -- [run.sh options]
  local name=$1 scratch=$2 settings=()
  shift 2
  while [ $# -gt 0 ] && [ "$1" != -- ]; do settings+=("$1"); shift; done
  shift
  env "${settings[@]}" bash "$tool/run.sh" --sizes --scratch "$scratch" "$@" \
    > "$root/$name.out" 2> "$root/$name.err"
}

# No line of a run's output names a text, a key or a hash.
clean() { # <name>
  ! grep -qiE '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-|[0-9a-f]{32}|zebracornquux|plinthwobble|marmalogic|x\.y|span' \
    "$root/$1.out" "$root/$1.err"
}

# The table's rows, without its heading.
rows() { tail -n +3 "$root/$1.out"; }

# The expected table: each class's texts, bytes, distinct texts and distinct bytes, then the two
# totals, from one statement over the whole database.
texts="WITH t AS (
  SELECT 1 AS n, pg_catalog.md5(v.markdown) AS m, pg_catalog.octet_length(v.markdown) AS b
    FROM public.artifacts a
    CROSS JOIN LATERAL (SELECT number, markdown FROM public.artifact_versions
      WHERE artifact_id = a.id ORDER BY number DESC LIMIT 1) v
    WHERE a.kind = 'doc' AND v.markdown IS NOT NULL
  UNION ALL
  SELECT 2, pg_catalog.md5(v.markdown), pg_catalog.octet_length(v.markdown)
    FROM (SELECT DISTINCT artifact_id, version FROM public.artifact_reviews WHERE state = 'approved') r
    JOIN public.artifact_versions v ON v.artifact_id = r.artifact_id AND v.number = r.version
    WHERE v.markdown IS NOT NULL
  UNION ALL
  SELECT 3, pg_catalog.md5(body), pg_catalog.octet_length(body) FROM public.comments
    WHERE reply_to IS NULL AND ask_id IS NULL AND answers IS NULL AND body IS NOT NULL
  UNION ALL
  SELECT 4, pg_catalog.md5(body), pg_catalog.octet_length(body) FROM public.comments
    WHERE (reply_to IS NOT NULL OR ask_id IS NOT NULL OR answers IS NOT NULL) AND body IS NOT NULL
  UNION ALL
  SELECT 5, pg_catalog.md5(body), pg_catalog.octet_length(body) FROM public.messages WHERE body IS NOT NULL
  UNION ALL
  SELECT 6, pg_catalog.md5(question), pg_catalog.octet_length(question) FROM public.asks
    WHERE question IS NOT NULL
  UNION ALL
  SELECT 7, pg_catalog.md5(attributes->>'description'), pg_catalog.octet_length(attributes->>'description')
    FROM public.priority_nodes WHERE kind = 'priority' AND COALESCE(attributes->>'description', '') <> ''
)"
psql -X -q -A -t -F "$(printf '\t')" "$ENGINE_PARITY_DATABASE_URL" > "$root/expected.classes" <<SQL
$texts, c(n, name) AS (VALUES (1, 'document-latest'), (2, 'document-approved'), (3, 'comment'),
  (4, 'reply'), (5, 'message'), (6, 'ask'), (7, 'priority-description'))
SELECT c.name, count(t.m), COALESCE(sum(t.b), 0), count(DISTINCT t.m),
    COALESCE((SELECT sum(d.b) FROM (SELECT DISTINCT t2.m, t2.b FROM t t2 WHERE t2.n = c.n) d), 0)
  FROM c LEFT JOIN t ON t.n = c.n GROUP BY c.n, c.name ORDER BY c.n;
SQL
psql -X -q -A -t -F "$(printf '\t')" "$ENGINE_PARITY_DATABASE_URL" > "$root/expected.union" <<SQL
$texts
SELECT count(DISTINCT m), COALESCE((SELECT sum(d.b) FROM (SELECT DISTINCT m, b FROM t) d), 0) FROM t;
SQL
{
  cat "$root/expected.classes"
  awk -F'\t' '{ t += $2; b += $3; d += $4; db += $5 } END { printf "all classes, distinct within each class\t%d\t%d\t%d\t%d\n", t, b, d, db }' "$root/expected.classes"
  awk -F'\t' -v union="$(cut -f1 "$root/expected.union")" -v bytes="$(cut -f2 "$root/expected.union")" \
    '{ t += $2; b += $3 } END { printf "all classes, distinct across classes\t%d\t%d\t%d\t%d\n", t, b, union, bytes }' "$root/expected.classes"
} > "$root/expected"

# 1. The whole read: the expected table, and nothing of it stays.
whole=$root/whole.scratch
invoke whole "$whole" -- --budget 3000
status=$?
rows whole > "$root/whole.rows"
if [ "$status" = 0 ] && cmp -s "$root/expected" "$root/whole.rows" && [ ! -e "$whole" ]; then
  ok "the whole read prints each class's sizes and distinct sizes, and removes its scratch directory"
else
  fail "whole read" "exit $status"
  diff "$root/expected" "$root/whole.rows" | head -n 20
  tail -n 5 "$root/whole.err"
fi
clean whole && ok "the read prints no text, key or hash" || fail "whole output" "a line names a text, key or hash"

# 2. Small pages through a psql that counts its concurrent runs: the same table, so distinct
# texts are counted across pages; every page within its bounds; one connection at a time.
shim=$root/shim
mkdir -p "$shim"
real_psql=$(command -v psql)
printf '0\n' > "$root/psql.running"
printf '0\n' > "$root/psql.max"
cat > "$shim/psql" <<SHIM
#!/usr/bin/env bash
flock "$root/psql.lock" bash -c 'n=\$((\$(cat "$root/psql.running") + 1)); echo \$n > "$root/psql.running"; [ \$n -gt \$(cat "$root/psql.max") ] && echo \$n > "$root/psql.max"; true'
"$real_psql" "\$@"
status=\$?
flock "$root/psql.lock" bash -c 'echo \$((\$(cat "$root/psql.running") - 1)) > "$root/psql.running"'
exit \$status
SHIM
chmod +x "$shim/psql"
invoke paged "$root/paged.scratch" PATH="$shim:$PATH" ENGINE_PARITY_SIZES_ROWS=3 ENGINE_PARITY_SIZES_BYTES=2000 \
  ENGINE_PARITY_SIZES_BLOCKS=1 ENGINE_PARITY_SIZES_PAGE_LOG="$root/pages.tsv" -- --budget 3000
status=$?
rows paged > "$root/paged.rows"
pages=$(wc -l < "$root/pages.tsv")
if [ "$status" = 0 ] && cmp -s "$root/expected" "$root/paged.rows" && [ "$pages" -gt 14 ]; then
  ok "$pages pages of one block, 3 rows and 2000 bytes give the whole read's table"
else
  fail "paged read" "exit $status, $pages pages"
fi
if awk -F'\t' '$2 > 3 || ($2 > 1 && $3 - $4 >= 2000) { bad = 1 } END { exit bad }' "$root/pages.tsv" \
  && awk -F'\t' '$2 == 1 && $3 > 2000 { over = 1 } END { exit !over }' "$root/pages.tsv"; then
  ok "each page holds at most 3 rows and ends within 2000 bytes and one text; a larger text is a page alone"
else
  fail "page bounds" "a page passed its bounds, or no text passed 2000 bytes"
fi
if [ "$(cat "$root/psql.max")" = 1 ]; then
  ok "the read holds one database connection at a time"
else
  fail "connections" "$(cat "$root/psql.max") statements ran at once"
fi

# 3. Many invocations of a few statements each: the same table, and the state holds positions
# (blocks and offsets), never a row's id.
loop=$root/loop.scratch
invocations=0 status=3 ids=no
while [ "$status" = 3 ] && [ "$invocations" -lt 300 ]; do
  invocations=$((invocations + 1))
  invoke loop "$loop" ENGINE_PARITY_SIZES_ROWS=10 ENGINE_PARITY_SIZES_BLOCKS=2 ENGINE_PARITY_STOP_AFTER_PAGES=4 \
    -- --budget 3000
  status=$?
  if [ -e "$loop/state/state.json" ] && grep -qE '[0-9a-f]{8}-[0-9a-f]{4}-' "$loop/state/state.json"; then ids=yes; fi
done
rows loop > "$root/loop.rows"
if [ "$status" = 0 ] && [ "$invocations" -gt 2 ] && cmp -s "$root/expected" "$root/loop.rows" && [ "$ids" = no ]; then
  ok "$invocations invocations of 4 statements give the whole read's table, and no state held an id"
else
  fail "resumed read" "exit $status after $invocations invocations, an id in the state: $ids"
fi

# 4. The database's CPU: no statement at or above 85%, a pause at 80% that goes on below it.
invoke cpu-high "$root/cpu.scratch" ENGINE_PARITY_CPU_COMMAND="echo 90" -- --budget 3000
status=$?
if [ "$status" = 3 ] && grep -q 'stopped: the database reads 90% CPU' "$root/cpu-high.err" \
  && ! grep -q 'texts' "$root/cpu-high.err"; then
  ok "the read reads nothing while the database is at or above 85% CPU"
else
  fail "CPU stop" "exit $status"
fi
printf '0\n' > "$root/cpu.calls"
invoke cpu-pause "$root/cpu.scratch" \
  ENGINE_PARITY_CPU_COMMAND="n=\$((\$(cat $root/cpu.calls) + 1)); echo \$n > $root/cpu.calls; [ \$n = 1 ] && echo 82 || echo 10" \
  -- --budget 3000
status=$?
rows cpu-pause > "$root/cpu-pause.rows"
if [ "$status" = 0 ] && grep -q 'paused: the database reads 82% CPU' "$root/cpu-pause.err" \
  && cmp -s "$root/expected" "$root/cpu-pause.rows"; then
  ok "the read pauses at 80% CPU and goes on below it"
else
  fail "CPU pause" "exit $status"
fi

# 5. The login's statement timeout stays in force: a statement past it stops the read, resumable,
# and the next invocation finishes with the same table.
# A 1 ms timeout, with JIT compilation forced so that no statement can finish within it.
invoke timeout1 "$root/timeout.scratch" \
  PGOPTIONS="-c statement_timeout=1 -c jit=on -c jit_above_cost=0 -c jit_inline_above_cost=0 -c jit_optimize_above_cost=0" \
  -- --budget 3000
first=$?
invoke timeout2 "$root/timeout.scratch" -- --budget 3000
second=$?
rows timeout2 > "$root/timeout2.rows"
if [ "$first" = 3 ] && grep -q 'stopped: a statement timed out' "$root/timeout1.err" && [ "$second" = 0 ] \
  && cmp -s "$root/expected" "$root/timeout2.rows"; then
  ok "a statement past the statement timeout stops the read, and a resume finishes it"
else
  fail "statement timeout" "exits $first and $second"
fi

# 6. A resume refuses another script's state.
other=$root/other.scratch
invoke other1 "$other" ENGINE_PARITY_SIZES_ROWS=3 ENGINE_PARITY_STOP_AFTER_PAGES=2 -- --budget 3000
jq '.identity = "other"' "$other/state/state.json" > "$other/state/edited" && mv "$other/state/edited" "$other/state/state.json"
invoke other2 "$other" -- --budget 3000
status=$?
if [ "$status" = 2 ] && grep -q 'refuses to resume' "$root/other2.err"; then
  ok "a resume refuses another script's state"
else
  fail "refuse state" "exit $status"
fi

# 7. The plans of one-block windows: one for each class's statement, nothing read, and the
# comments, which fill more than one block here, scanned by block range alone.
invoke explain "$root/explain.scratch" ENGINE_PARITY_SIZES_BLOCKS=1 -- --explain
status=$?
comment_plans=$(awk '/^== (comment|reply)$/ { on = 1; next } /^== / { on = 0 } on' "$root/explain.out")
if [ "$status" = 0 ] && [ "$(grep -c '^== ' "$root/explain.out")" = 7 ] \
  && [ "$(grep -c 'Tid Range Scan on comments' <<< "$comment_plans")" = 2 ] \
  && ! grep -q 'Seq Scan on comments' <<< "$comment_plans"; then
  ok "--explain prints each class's plan, and a window of the comments is a TID range scan"
else
  fail "explain" "exit $status"
fi

for name in paged loop cpu-pause timeout2; do
  clean "$name" || fail "output of $name" "a line names a text, key or hash"
done
if [ "$plans" = 1 ]; then
  echo "=====PLANS"
  cat "$root/explain.out"
  echo "=====PLANS-END"
fi
rm -rf "$root"
exit "$failed"
