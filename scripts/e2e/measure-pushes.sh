#!/usr/bin/env bash
# Times the writes of the largest and of a middle pull request on the counts of production and the Job's PostgreSQL: the
# reads of its words, a push, a label, its move to an issue of another project, the key fill of its row, a new pull request,
# and the first write of a stored one, which makes its item with every former commit. It runs the test small first, and in
# full only if that passes.
# MEASURE_PARTS names the parts, MEASURE_ROUNDS the rounds, MEASURE_BATCHES the merge batches
# that list the pull request, and MEASURE_LINKS the external links to other repositories (10902 unless set).
# Production stores no delivery row: only the part delivered gives the pull requests one.
# MEASURE_PATCHES=1 also times a new pull request and a move with each patch of .measure/push/patches, on trees of their own,
# and the key fill in place of the move where the patch's name holds "fill". MEASURE_ONLY_SMALL=1 ends after the small run.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
pack=${MEASURE_PACK:-$root/.measure/push}
work=$(mktemp -d "$TMPDIR/measure-pushes.XXXXXX")
trees=()
finish() { for tree in "${trees[@]}"; do git -C "$root" worktree remove --force "$tree"; done; rm -rf "$work"; }
trap finish EXIT
version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$LEGION_E2E_CASE_RECEIPTS" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
echo "TREE $(git -C "$root" rev-parse HEAD) CPUS $(nproc) MIGRATIONS $(cat "$root"/packages/envoy/internal/dispatch/store/migrations/*.up.sql | sha256sum | cut -c1-16)"
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB}
said='MACHINE|FILL|COMMITS|SEEDED|KEYED|KEYS|STAMPS|CALLS|PARTS|LIST|MEASURED'
build() { # <name> <tree>
  local package=$2/packages/envoy/internal/dispatch/delivery
  printf '{"Replace":{"%s":"%s"}}' "$package/push_cost_measure_test.go" "$pack/push_cost_measure_test.go" >"$work/$1.json"
  go -C "$2/packages/envoy" test -c -vet=off -overlay "$work/$1.json" -o "$work/$1.test" ./internal/dispatch/delivery/
}
measure() { # <name of the binary> <tree> <title> <percent of production> <rounds> <parts>
  local log=$work/$1-$4.log
  echo "== $3"
  (cd "$2/packages/envoy/internal/dispatch/delivery" && MEASURE_PERCENT=$4 MEASURE_ROUNDS=$5 MEASURE_PARTS=$6 \
    "$work/$1.test" -test.run '^TestMeasureWhatThePullRequestsWritesCost$' -test.v -test.count=1 -test.timeout=90m) >"$log" 2>&1
  local ended=$?
  sed -nE "s/^ *[a-z_]+_test\.go:[0-9]+: (($said) )/\1/p" "$log"
  [ "$ended" = 0 ] || grep -vE "level=INFO|($said) " "$log" | tail -60 | cut -c1-1200
  return "$ended"
}
parts=${MEASURE_PARTS:-} rounds=${MEASURE_ROUNDS:-9}
build tree "$root" || exit 1
measure tree "$root" "small, to check the measurement itself" 5 1 "$parts" || { echo "the small run failed, so the full one does not start"; exit 1; }
echo small >>"$LEGION_E2E_CASE_RECEIPTS"
[ -z "${MEASURE_ONLY_SMALL:-}" ] || exit 0
measure tree "$root" "production's counts" 100 "$rounds" "$parts" || exit 1
echo measured >>"$LEGION_E2E_CASE_RECEIPTS"
status=0
if [ -n "${MEASURE_PATCHES:-}" ]; then
  for patch in "$pack"/patches/*.patch; do
    name=$(basename "$patch" .patch); tree=$work/$name some=new,move
    [[ $name != *fill* ]] || some=new,fill
    git -C "$root" worktree add -q --detach "$tree" HEAD && trees+=("$tree") && git -C "$tree" apply --exclude='*_test.go' "$patch" && build "$name" "$tree" &&
      measure "$name" "$tree" "production's counts, with $name" 100 "$rounds" "$some" || status=1
  done
fi
exit "$status"
