#!/usr/bin/env bash
# cb-create-steps' seed parts of INFRA-7302's Verification v63, on the restored expert-press seed at
# the head. Its one argument is the Job's part:
#   walk-timing  cb-keyword-upkeep's index swap: the head's builder replaces gin (search) under the
#                name search_items_search while writes at ten times today's rate run
#                (TestSearchIndexSwapUnderWritesOnTheSeededDatabase); then
#                the counts' fill under writes at ten times today's rate, its writes' lag read from
#                the head's commit stamps (TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase);
#                then the stamps' cost at a write's commit, the trigger on and off in alternating
#                blocks (TestSearchWriteStampsCostOnTheSeededDatabase); then the picker's timing
#                (TestRelatedTermsPickTimingOnTheSeededDatabase)
#   backlog      the same fill, which takes every project off the counts' list, then the backlog,
#                the caches' memory and both sides of R5's limit
#                (TestRelatedTermsPickBacklogOnTheSeededDatabase)
# Both read the commit stamps of migration 20261224201702, so a head without it is refused before
# anything is built or restored. Exit: the first failing step's status, else 0.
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
stamp_migration=20261224201702

# stamps_at_head refuses a head whose store holds no migration $stamp_migration.
stamps_at_head() {
	local found
	found=$(find "$head_root/packages/envoy/internal/dispatch/store/migrations" -name "${stamp_migration}_*.up.sql" -print -quit)
	[[ -n $found ]] || { printf 'the head holds no migration %s, whose commit stamps this Job reads\n' "$stamp_migration"; return 64; }
	printf 'commit stamps: %s\n' "${found#"$head_root"/}"
}

# run_test runs test $1 with the head's API test binary, for at most $2.
run_test() {
	(cd "$head_root/packages/envoy/internal/dispatch/api" &&
		/work/tmp/bin/api-head.test -test.run "^$1\$" -test.v -test.count=1 -test.timeout="$2")
}

cd "$head_root" || exit 2
step stamps stamps_at_head || exit "$first"
step identity identity || exit "$first"
step place-head place_measurement "$head_root" || exit "$first"
step build-head build_test "$head_root" api /work/tmp/bin/api-head.test || exit "$first"
step restore restore_seed || exit "$first"
DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
export DISPATCH_BENCH_DATABASE_URL DISPATCH_BENCH_TIMING=1
# The swap goes first: the walk's own first step builds the head's indexes with no write beside them.
[[ $part != walk-timing ]] || step index-swap run_test TestSearchIndexSwapUnderWritesOnTheSeededDatabase 3h
step walk run_test TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase 3h || { collect_default_logs; exit "$first"; }
case $part in
walk-timing)
	step stamp-cost run_test TestSearchWriteStampsCostOnTheSeededDatabase 2h
	step pick-timing run_test TestRelatedTermsPickTimingOnTheSeededDatabase 4h
	;;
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
