set -euo pipefail
out=/work/out/w15
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 0fa3b18050b1199c3abb74728908f4188643a37a
git update-index --refresh
stage() {
  git apply --index "$RT_INPUTS/$1.patch"
  actual=$(git write-tree)
  printf '%s\t%s\n' "$1" "$actual" | tee -a "$out/trees.tsv"
  test "$actual" = "$2"
}
stage reconciliation a62030e332eba0914cac3896c6ca2e528634143a
test "$(<"$RT_INPUTS/reconciliation.tree")" = a62030e332eba0914cac3896c6ca2e528634143a
stage timing 0cc07cc6a52e0f9353967bce45823fa523554b2e
stage timed-control 2c41cccb8e37a2c306bab6e1e00352c6e2cfe58f
bench() {
  local arm=$1 db="w15_bound_$1" url
  createdb --maintenance-db="$DISPATCH_TEST_DATABASE_URL" "$db" || return 42
  url=$(node -e 'const url = new URL(process.env.DISPATCH_TEST_DATABASE_URL); url.pathname = "/" + process.argv[1]; process.stdout.write(url.href)' "$db") || return 43
  (cd packages/envoy && env DISPATCH_BENCH_DATABASE_URL="$url" W15_CONTROL="$arm" go test -count=1 -v -timeout 30m -run '^TestThreadPagesHoldTheirBoundOnTheLargestIssues$' ./internal/dispatch/api/) 2>&1 | tee "$out/$arm.log"
}
status=0
for arm in time members bytes; do
  rc=0
  bench "$arm" || rc=$?
  case $arm in
    time) expected='the 90th percentile of 30 reads is' ;;
    members) expected='want the rows and those two members and no more' ;;
    bytes) expected='want at most 630000' ;;
  esac
  printf '%s\t%s\n' "$arm" "$rc" | tee -a "$out/results.tsv"
  if [[ $rc != 1 ]] || ! grep -F "$expected" "$out/$arm.log"; then status=45; fi
done
git apply --index --reverse "$RT_INPUTS/timed-control.patch"
test "$(git write-tree)" = 0cc07cc6a52e0f9353967bce45823fa523554b2e
bench clean
count=$(grep -c 'p90 .* over 30 reads' "$out/clean.log")
test "$count" = 7
grep -E '^--- PASS: TestThreadPagesHoldTheirBoundOnTheLargestIssues|All.s three first pages are|p90 .* over 30 reads' "$out/clean.log"
exit "$status"
