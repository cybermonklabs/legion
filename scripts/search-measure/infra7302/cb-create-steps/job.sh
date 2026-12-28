#!/usr/bin/env bash
# cb-create-steps' seed parts of INFRA-7302's Verification v63, on the restored expert-press seed at
# the head. Its one argument is the Job's part:
#   index-swap   walk-timing's first step alone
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
#                (TestRelatedTermsPickBacklogOnTheSeededDatabase); then its two controls, each a head
#                mutation built beside the head's binary and run on one side of that limit alone: a
#                gate that leaves out the issues the worker has not taken, and a create held 300 ms
#                after its gate's step
#   creates      the picker's timing alone: the counts' fill with no load beside it
#                (TestSearchWordCountsFillOnTheSeededDatabase), which that timing needs, then the timing.
#                The head is built with controls/unpaced-walk.patch, which lets a batch of the walk hold
#                the search items lock for an hour and not 150 ms, so the walk soon reads its most rows
#                a batch; no other code reads that target
#   pick-trial   creates' fill, then the picker's timing in turns over three builds of the head on the one
#                database, a line for each create and no plans: the head, then controls/pick-counts.patch
#                (own rows first, the text and its counts read once) and controls/pick-reachable.patch
#                (with it, only the matches that can be answered are fetched), or the forms that
#                INFRA7302_TRIAL_FORMS and INFRA7302_TRIAL_TURNS name
# All read the commit stamps of migration 20261224201702, so a head without it is refused before
# anything is built or restored. Both embed after production's query embedding times, which the Job's
# command carries as INFRA7302_SPEED_DELAYS and INFRA7302_SPEED_DELAYS_SHA256
# (../cb-word-index/speed_delays.py); without them only a smoke runs. Both judge commit and lag times,
# so both stop after the restore unless the server flushes each commit to its disk. Exit: the first failing step's status, else 0.
set -uo pipefail
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")")
part=${1:?index-swap, walk-timing, backlog or creates}
case $part in
index-swap | walk-timing | backlog | creates | pick-trial) ;;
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

# query_delays writes the times that the command carries beside the measurement, not into its output.
query_delays() {
	if [[ -n ${INFRA7302_SPEED_DELAYS:-} ]]; then
		python3 -B "$here/../cb-word-index/speed_delays.py" unpack "$DISPATCH_BENCH_QUERY_DELAYS"
	else
		echo "the command carries no query embedding times, which the check's embedder answers after"
		return 64
	fi
}

# flushes_commits prints the three settings that make a commit wait for the disk, as a session of the
# measurements meets them, and fails unless each is on, as in production. The runner starts its server
# with CI's settings, which turn all three off, and the Job's own --postgres-setting after them.
flushes_commits() {
	local off names="('fsync', 'synchronous_commit', 'full_page_writes')"
	psql "$DISPATCH_BENCH_DATABASE_URL" -X -At -v ON_ERROR_STOP=1 \
		-c "select name || ' ' || setting || ', set by: ' || source from pg_settings where name in $names order by name" || return 1
	off=$(psql "$DISPATCH_BENCH_DATABASE_URL" -X -At -v ON_ERROR_STOP=1 \
		-c "select string_agg(name, ', ' order by name) from pg_settings where name in $names and setting <> 'on'") || return 1
	[[ -z $off ]] || { echo "a commit does not wait for the disk as production's does; not on: $off"; return 1; }
}

# run_test runs test $1 with the head's API test binary, for at most $2.
run_test() {
	(cd "$head_root/packages/envoy/internal/dispatch/api" &&
		/work/tmp/bin/api-head.test -test.run "^$1\$" -test.v -test.count=1 -test.timeout="$2")
}

# run_form runs test $2 with form $1's API test binary, for at most $3.
run_form() {
	(cd "$head_root/packages/envoy/internal/dispatch/api" && "/work/tmp/bin/api-$1.test" -test.run "^$2\$" -test.v -test.count=1 -test.timeout="$3")
}

# control applies patch $2 to the head's tree for one build, runs the backlog measurement's side $3
# with that binary, and passes where the run fails on the assertion $4.
control() {
	local name=$1 patch=$2 side=$3 expect=$4 binary=/work/tmp/bin/api-$1.test rc
	git -C "$head_root" apply "$patch" || return 2
	build_test "$head_root" api "$binary"
	rc=$?
	git -C "$head_root" apply -R "$patch" && ((rc == 0)) || return 2
	(cd "$head_root/packages/envoy/internal/dispatch/api" && DISPATCH_BENCH_BACKLOG_CONTROL=$side \
		"$binary" -test.run '^TestRelatedTermsPickBacklogOnTheSeededDatabase$' -test.v -test.count=1 -test.timeout=2h) | tee "$out/$name-test.log"
	rc=${PIPESTATUS[0]}
	if ((rc != 0)) && grep -E -m 5 -- "$expect" "$out/$name-test.log"; then
		printf '%s: caught (test exit %d) on the lines above\n' "$name" "$rc"
		return 0
	fi
	printf '%s: NOT caught (test exit %d; no line matches /%s/)\n' "$name" "$rc" "$expect"
	return 3
}

cd "$head_root" || exit 2
step stamps stamps_at_head || exit "$first"
step identity identity || exit "$first"
if [[ -n ${INFRA7302_SPEED_DELAYS:-} || -z ${SEED_SMOKE:-} ]]; then
	export DISPATCH_BENCH_QUERY_DELAYS=/work/tmp/query-delays.txt
	step delays query_delays || exit "$first"
fi
step place-head place_measurement "$head_root" || exit "$first"
[[ $part != creates && $part != pick-trial ]] || step unpaced-walk git -C "$head_root" apply -v "$here/controls/unpaced-walk.patch" || exit "$first"
step build-head build_test "$head_root" api /work/tmp/bin/api-head.test || exit "$first"
if [[ $part == pick-trial ]]; then
	for form in ${INFRA7302_TRIAL_FORMS:-counts reachable}; do
		step "patch-$form" git -C "$head_root" apply -v "$here/controls/pick-$form.patch" || exit "$first"
		step "build-$form" build_test "$head_root" api "/work/tmp/bin/api-$form.test" || exit "$first"
		git -C "$head_root" apply -R "$here/controls/pick-$form.patch" || exit 2
	done
fi
step restore restore_seed || exit "$first"
DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
export DISPATCH_BENCH_DATABASE_URL DISPATCH_BENCH_TIMING=1
step settings flushes_commits || exit "$first"
# The swap goes first: the walk's own first step builds the head's indexes with no write beside them.
[[ $part != walk-timing && $part != index-swap ]] || step index-swap run_test TestSearchIndexSwapUnderWritesOnTheSeededDatabase 3h
[[ $part != index-swap ]] || { collect_default_logs; exit "$first"; }
if [[ $part == creates || $part == pick-trial ]]; then
	step fill run_test TestSearchWordCountsFillOnTheSeededDatabase 3h || { collect_default_logs; exit "$first"; }
else
	step walk run_test TestSearchWordCountsWalkUnderWritesOnTheSeededDatabase 6h || { collect_default_logs; exit "$first"; }
fi
case $part in
creates)
	step pick-timing run_test TestRelatedTermsPickTimingOnTheSeededDatabase 4h
	;;
pick-trial)
	export DISPATCH_BENCH_NO_PLANS=1
	turn=0
	for form in ${INFRA7302_TRIAL_TURNS:-head counts reachable reachable counts head}; do
		turn=$((turn + 1))
		step "turn$turn-$form" run_form "$form" TestRelatedTermsPickTimingOnTheSeededDatabase 1h
	done
	;;
walk-timing)
	step stamp-cost run_test TestSearchWriteStampsCostOnTheSeededDatabase 2h
	step pick-timing run_test TestRelatedTermsPickTimingOnTheSeededDatabase 4h
	;;
backlog)
	step backlog run_test TestRelatedTermsPickBacklogOnTheSeededDatabase 10h
	step control-gate-reads-only-search-items control control-gate-reads-only-search-items "$here/../cb-create/near-copy-reads-only-search-items.patch" \
		below 'the near copy sent as .* answered 201 .*, not 409 POSSIBLE_DUPLICATE naming'
	step control-create-held-after-gate control control-create-held-after-gate "$here/controls/create-held-after-gate.patch" \
		past 'the median of [0-9]+ creates. commits after their gate step ended is .*, not within 250ms'
	;;
esac
collect_default_logs
echo 'the readings that the checks ask to post:'
sed 's/^/settings.log: /' "$out/settings.log"
grep -aHE "measure_test.go:[0-9]+: (a boot's builds|the replacement of|the worker's lag|the final pg_get_indexdef|the walk counted|each batch's hold|[0-9]+ of the walk's [0-9]+ batches|slow batch [0-9]+|what the walk's holds follow|the measurement's server|the lag from|a create's gate and check|control: with|the gate's whole read|[0-9]+ creates of the listed|.*: commits after the gate)|timing_test.go:[0-9]+: (a create's gate and check|control: with|the embedder|the delays the embedder drew|production's query embedding times)" "$out"/*.log | sed "s|^$out/||" | cut -c1-1500
for log in "$out"/*.log; do
	if grep -q -- '--- SKIP' "$log"; then
		printf '%s: a skip measures nothing\n' "$(basename "$log")"
		((first == 0)) && first=1
	fi
done
exit "$first"
