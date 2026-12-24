#!/usr/bin/env bash
# cb-create-steps' seed parts of INFRA-7302's Verification v63, on the restored expert-press seed at
# the head. Its one argument is the Job's part:
#   walk-timing  the counts' fill under writes at ten times today's rate
#                (TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase), then the picker's timing
#                (TestRelatedTermsPickTimingOnTheSeededDatabase)
#   backlog      the same fill, which takes every project off the counts' list, then the backlog,
#                the caches' memory and both sides of R5's limit
#                (TestRelatedTermsPickBacklogOnTheSeededDatabase)
# Exit: the first failing step's status, else 0.
set -uo pipefail
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")")
part=${1:?walk-timing or backlog}
case $part in
walk-timing | backlog) ;;
*) printf 'unknown part %q\n' "$part" >&2; exit 64 ;;
esac
out=/work/out/cb-create-steps-$part
# shellcheck source=../seed/common.sh
source "$here/../seed/common.sh"

# run_test runs test $1 with the head's API test binary, for at most $2.
run_test() {
	(cd "$head_root/packages/envoy/internal/dispatch/api" &&
		/work/bin/api-head.test -test.run "^$1\$" -test.v -test.count=1 -test.timeout="$2")
}

cd "$head_root" || exit 2
step identity identity || exit "$first"
step place-head place_measurement "$head_root" || exit "$first"
step build-head build_test "$head_root" api /work/bin/api-head.test || exit "$first"
step restore restore_seed || exit "$first"
DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
export DISPATCH_BENCH_DATABASE_URL DISPATCH_BENCH_TIMING=1
step walk run_test TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase 3h || { collect_default_logs; exit "$first"; }
case $part in
walk-timing) step pick-timing run_test TestRelatedTermsPickTimingOnTheSeededDatabase 4h ;;
backlog) step backlog run_test TestRelatedTermsPickBacklogOnTheSeededDatabase 10h ;;
esac
collect_default_logs
for log in "$out"/*.log; do
	if grep -q -- '--- SKIP' "$log"; then
		printf '%s: a skip measures nothing\n' "$(basename "$log")"
		((first == 0)) && first=1
	fi
done
exit "$first"
