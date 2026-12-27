#!/usr/bin/env bash
# Times the edit of a document and four writes of a pull request, this tree against main in turns, on the Job's PostgreSQL.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
base=a7b1a0d5671cfc939e708a9d97e0335302d90c2e
work=$(mktemp -d "$TMPDIR/measure-writes.XXXXXX")
main=$work/main
version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$LEGION_E2E_CASE_RECEIPTS" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
git -C "$root" fetch -q --depth 1 origin "$base" || exit 1
git -C "$root" worktree add -q --detach "$main" "$base" || exit 1
echo "OURS $(git -C "$root" rev-parse HEAD) MAIN $(git -C "$main" rev-parse HEAD) CPUS $(nproc)"
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL GOMAXPROCS=6 GOFLAGS=-p=8 GOMEMLIMIT=12GiB
status=0
pack=$root/.measure/edit/edit-costs-pack
for round in 1 2; do
  for side in main ours; do
    tree=$root; [ "$side" = ours ] || tree=$main
    source=$pack/write_costs_test.go; [ "$round" = 1 ] || source=$pack/slow/write_costs_test.go
    WRITE_COSTS_VARIANTS=as-built WRITE_COSTS_TEST=$source bash "$pack/run.sh" "$tree/packages/envoy" "$work/edit-$side-$round.jsonl" \
      edit-75-blocks-58kb edit-1000-blocks-809kb || echo "EDIT $side $round ended with $?"
    grep -o '"case":"[^"]*"\|"median_ms":[0-9.]*\|"statements":[0-9]*\|"statements_ms":[0-9.]*' "$work/edit-$side-$round.jsonl" | paste -sd' ' | sed "s/^/EDIT $side $round /"
  done
done
grep -h '^ *SLOW\|SLOW' "$work"/edit-ours-2.jsonl.*.log | cut -c1-400 | sort | uniq -c | sort -rn | head -40
if grep -q median_ms "$work/edit-ours-1.jsonl" && grep -q median_ms "$work/edit-main-1.jsonl"; then echo edit >>"$LEGION_E2E_CASE_RECEIPTS"; else status=1; fi
MEASURE_OUT=$work/settle bash "$root/.measure/settle/measure.sh" "$root" "$main" "$root/.measure/settle/settle_cost_measure_test.go" 24 && echo settle >>"$LEGION_E2E_CASE_RECEIPTS" || status=1
git -C "$root" worktree remove --force "$main"
exit "$status"
