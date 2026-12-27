#!/usr/bin/env bash
# Times the creation of a document, this tree against main, on the Job's PostgreSQL.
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
for side in main ours; do
  tree=$root; source=$pack/write_costs_test.go; [ "$side" = ours ] && source=$pack/slow/write_costs_test.go || tree=$main
  variants=as-built; [ "$side" = main ] || variants=as-built,without-row-security
  WRITE_COSTS_VARIANTS=$variants WRITE_COSTS_TEST=$source bash "$pack/run.sh" "$tree/packages/envoy" "$work/create-$side.jsonl" \
    create-23-blocks,create-169-blocks create-1000-blocks || echo "CREATE $side ended with $?"
  grep -o '"case":"[^"]*"\|"variant":"[^"]*"\|"median_ms":[0-9.]*\|"statements":[0-9]*\|"statements_ms":[0-9.]*' "$work/create-$side.jsonl" | paste -sd' ' | sed "s/^/CREATE $side /"
done
grep -h SLOW "$work"/create-ours.jsonl.*.log | cut -c1-420 | sort | uniq -c | sort -rn | head -50
if grep -q median_ms "$work/create-ours.jsonl" && grep -q median_ms "$work/create-main.jsonl"; then echo create >>"$LEGION_E2E_CASE_RECEIPTS"; else status=1; fi
git -C "$root" worktree remove --force "$main"
exit "$status"
