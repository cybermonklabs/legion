#!/usr/bin/env bash
# cb-word-index of INFRA-7302's Verification v63: present search on the restored expert-press seed,
# with no load, through the head's handler and the base's, in three phases on the same rows:
# search_items_search built as gin (search), as the head's gin (project_key, kind, search), and as
# gin (search) again; then negative control (a), the head's index made partial on kind 'issue'.
# Exit: the first failing step's status, else 0; the control's compare must fail for the Job to pass.
# With INFRA7302_WI_PROBE=gin3, which the launcher's --probe sets, it runs the probe of the drift
# between the phases' windows instead: gin (search) three times with the head's build alone, with
# probe.sql's readings around each phase and probe.py's table of them.
# With INFRA7302_WI_SPEED=1, which the launcher's --speed sets, it runs the check cb-search-seed
# instead, main's build beside the head's. On the head's own index form it fills, builds and warms the
# head's meaning vectors and holds each arm to a search that only the vector arms can answer. Then
# main and the head with its vector arms off answer a fixed list of searches and related checks,
# which speed_answers.py compares; and speed_rounds rounds follow, in which main, the head, the head
# with its second embedding call's delay drawn on its own, and the head with its vector arms off each
# send the same texts in four forms, which speed_compare.py judges by time. The embedding calls of the
# rounds wait as production's do (speed_delays.py). Each judge has a verdict and an exit of its own,
# and a control that must fail for the Job to pass, a smoke's too: the head's times 2 s longer, and
# the list's answers of the head with its vector arms on in place of those with them off.
# Before the head migrates the database, a speed mode gives it production's small projects
# (seed/small-projects.sql). The seed holds 10 projects and production 29, and the head's vector arms
# read each small project's vectors with a statement of their own. The step project-slices then
# prints how many projects such a read serves, and how many are larger.
# After the judges, --speed takes readings that no judge reads (speed_readings), each with its figures
# at the end of its step's log: the plans of the head's searches by keywords alone, the time of the
# count of such a search in no project against a limit it states first, and how many of a comment's
# windows a search by meaning reads. Such a step fails only where it could not take its reading.
# With INFRA7302_WI_SPEED=off, which the launcher's --speed-off sets, it takes an early reading of
# main and the head with its vector arms off alone, the head that production serves first, which
# decides nothing: with the arms off it sends main's statement, so the Job fills, builds and warms
# nothing of the head's meaning vectors, and the control of the answers, which needs them, cannot run.
# Equal answers prove main's statement only where it walked a graph, so each answer and each round's
# form names the scans of the three graphs of embeddings, and both judges read them.
set -uo pipefail
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")")
out=/work/out/cb-word-index
# shellcheck source=../seed/common.sh
source "$here/../seed/common.sh"
: "${BASE_REF:?the launcher names the base, the merge base of the search head with main}"
probe=${INFRA7302_WI_PROBE:-}
case $probe in
"" | gin3) ;;
*) printf 'INFRA7302_WI_PROBE is %q; only the launcher sets it, to gin3\n' "$probe" >&2; exit 64 ;;
esac
speed=${INFRA7302_WI_SPEED:-}
case $speed in
"") ;;
1 | off) [[ -z $probe ]] || { echo 'INFRA7302_WI_SPEED and INFRA7302_WI_PROBE name two measurements' >&2; exit 64; } ;;
*) printf 'INFRA7302_WI_SPEED is %q; only the launcher sets it, to 1 or off\n' "$speed" >&2; exit 64 ;;
esac

gin_definition="using gin (search) with (fastupdate = off)"
composite_definition="using gin (project_key, kind, search) with (fastupdate = off)"
partial_definition="using gin (project_key, kind, search) with (fastupdate = off) where kind = 'issue'"

fetch_base() {
	mkdir -p /work/tmp/base && cd /work/tmp/base && git init -q && git remote add origin "$(git -C "$head_root" remote get-url origin)" &&
		git fetch -q --depth 1 origin "$BASE_REF" && git -c advice.detachedHead=false checkout -q --detach FETCH_HEAD &&
		[[ $(git rev-parse HEAD) == "$BASE_REF" ]] && git log -1 --format='%H %s'
}

# swap_to builds $1 as search_items_search in place of the index under that name, as the head's
# builder swaps (store/search_indexes.go): under a temporary name, then both renames in one
# transaction, then the old index dropped concurrently. It prints the build's progress
# (with_seed_progress).
swap_to() {
	with_seed_progress swap_index "$1"
}

swap_index() {
	local bench
	bench=$(admin_url "$seed_database")
	psql "$bench" -X -v ON_ERROR_STOP=1 -c '\timing on' \
		-c 'set statement_timeout = 0' -c "set maintenance_work_mem = '1GB'" -c 'set max_parallel_maintenance_workers = 0' \
		-c 'drop index concurrently if exists search_items_search_next' \
		-c "create index concurrently search_items_search_next on search_items $1" &&
		psql "$bench" -X -v ON_ERROR_STOP=1 -1 -c 'alter index search_items_search rename to search_items_search_old' \
			-c 'alter index search_items_search_next rename to search_items_search' &&
		psql "$bench" -X -v ON_ERROR_STOP=1 -c 'set statement_timeout = 0' -c 'drop index concurrently search_items_search_old' -c 'analyze search_items' \
			-c "select c.relname, pg_get_indexdef(c.oid), pg_size_pretty(pg_relation_size(c.oid)) from pg_class c join pg_index i on i.indexrelid = c.oid where i.indrelid = 'search_items'::regclass order by 1"
}

# present runs the present search measurement with build $1's test binary in phase $2, whose index
# definition holds $3.
present() {
	local tree=$head_root
	[[ $1 == base ]] && tree=/work/tmp/base
	(cd "$tree/packages/envoy/internal/dispatch/api" &&
		DISPATCH_PRESENT_BUILD=$1 DISPATCH_PRESENT_PHASE=$2 DISPATCH_PRESENT_DEFINITION=$3 \
			"/work/tmp/bin/api-$1.test" -test.run '^TestSearchPresentIndexOnTheSeededDatabase$' -test.v -test.count=1 -test.timeout=4h)
}

compare() {
	python3 "$here/compare.py" --gin gin1 gin2 --new "$1" "${@:2}" --table "$out/table-$1.tsv" --verdict "$out/verdict-$1.json" "$out"/present-*.log
}

# control_caught passes where compare fails on the partial index with a plan that no longer reads
# search_items_search, which is how the check words control (a); it exits 1 where the control is
# not caught and 2 where compare could not judge.
control_caught() {
	compare control-partial-issue --build head
	local rc=$?
	((rc <= 1)) || return 2
	((rc == 1)) && grep -q 'reads .* in control-partial-issue' "$out/verdict-control-partial-issue.json" &&
		{ echo 'control (a) caught: the partial index fails the plan bar'; return 0; }
	printf 'control (a) not caught: compare exited %d\n' "$rc"
	return 1
}

# verdict runs a judgement whose exit 1 is the measurement's verdict. A smoke prints that verdict and
# goes on: on its small database a statement's plan and time differ from the seed's, so only a fault
# of the harness, any other exit, fails it.
verdict() {
	"$@"
	local rc=$?
	if ((rc == 1)) && [[ -n $smoke ]]; then
		echo 'smoke, not judged at this size: the verdict above'
		return 0
	fi
	return "$rc"
}

# check_step runs a step that the check takes and the probe does not.
check_step() {
	[[ -n $probe ]] || step "$@"
}

# probe_identity appends what the probe ran on to probe.jsonl: the runner's SHA-256, which the
# launcher passes; the run, class, runtime, test image and GOMAXPROCS the runner names; the pod;
# and the CPUs this container's processes may run on, to which the runner can pin the command.
probe_identity() {
	python3 - >>"$out/probe.jsonl" <<'PY' && tail -n 1 "$out/probe.jsonl"
import json, os
names = ["INFRA7302_RUNNER_SHA256", "RT_RUN", "RT_CLASS", "RT_RUNTIME", "RT_IMAGE", "RT_GOMAXPROCS", "PROOF_POD_NAME"]
allowed = [line.split(":", 1)[1].strip() for line in open("/proc/self/status") if line.startswith("Cpus_allowed_list:")]
print(json.dumps({"kind": "identity", **{name: os.environ.get(name) for name in names},
                  "job_cpus_allowed": allowed[0] if allowed else None, "job_cpus": len(os.sched_getaffinity(0))}))
PY
}

# probe_reading appends phase $1's reading $2, before or after (probe.sql), to probe.jsonl, with
# this container's calibration outside it, so that the reading's counts hold the phase alone.
probe_reading() {
	if [[ $2 == before ]]; then
		probe_job_calibration "$1" "$2" || return 1
	fi
	psql "$(admin_url "$seed_database")" -X -q -At -v phase="$1" -v reading="$2" -f "$here/probe.sql" >>"$out/probe.jsonl" || return 1
	if [[ $2 == after ]]; then
		probe_job_calibration "$1" "$2" || return 1
	fi
	printf 'appended reading %s of %s to probe.jsonl\n' "$2" "$1"
}

# probe_job_calibration times a CPU-only loop five times in this container, so that a window in
# which the sidecar's calibration is slow shows whether the Job's container slowed with it.
probe_job_calibration() {
	python3 - "$1" "$2" >>"$out/probe.jsonl" <<'PY'
import json, sys, time
runs = []
for _ in range(5):
    wall, cpu = time.perf_counter(), time.process_time()
    sum(range(10_000_000))
    runs.append({"ms": (time.perf_counter() - wall) * 1000, "cpu_ms": (time.process_time() - cpu) * 1000})
print(json.dumps({"kind": "job_calibration", "phase": sys.argv[1], "at": sys.argv[2],
                  "statement": "python3 sum(range(10_000_000))", "runs": runs}))
PY
}

# probe_present runs the head's present measurement in phase $1, whose index definition holds $2,
# and while it runs appends a sample to probe.jsonl every 5 s over one session of probe.sql
# (pg_temp.wi_sample): the autovacuum workers, the active backends and the CPU files. It answers the
# measurement's status.
probe_present() {
	local finished=/work/tmp/probe-$1-finished tick=0 sampler rc
	{
		cat "$here/probe.sql"
		while [[ ! -e $finished ]]; do
			sleep 1
			((++tick % 5 == 0)) && echo "select pg_temp.wi_sample(:'phase');"
		done
	} | psql "$DISPATCH_TEST_DATABASE_URL" -X -q -At -v phase="$1" >>"$out/probe.jsonl" &
	sampler=$!
	present head "$1" "$2"
	rc=$?
	touch "$finished"
	wait "$sampler"
	return "$rc"
}

# speed_rounds is even, so each arm runs as often early in a round as late. With speed-texts.sql's
# 240 texts, four rounds give each arm 960 timed requests of each form, and a smoke's two 480.
speed_rounds=4
[[ -z $smoke ]] || speed_rounds=2
# speed_list_arms answer the fixed list. speed_control_misses is how many times the control of the
# times must miss the limit in ms and the one against main.
speed_arms=(main head head-two-draws head-arms-off) speed_list_arms=(main head-arms-off head) speed_judge=() speed_control_misses="4 4"
[[ $speed != off ]] || speed_arms=(main head-arms-off) speed_list_arms=(main head-arms-off) speed_judge=(--off) speed_control_misses="0 0"
[[ -z $smoke ]] || speed_judge+=(--any-walk)
# speed_untimed is how many texts a form sends before its timed requests, every one where empty.
speed_untimed=""

# speed_slices counts the projects whose vectors a search reads exactly. An early reading fills no
# meaning vectors, so there it counts the vectors that a fill would copy.
speed_slices() {
	local source=meaning_vectors
	[[ $speed != off ]] || source=embeddings
	speed_psql -v source="$source" -f "$seed_dir/project-slices.sql"
}

speed_delays() {
	if [[ -n $smoke ]]; then
		cp "$here/speed-smoke-delays.txt" "$DISPATCH_SPEED_DELAYS" && python3 -B "$here/speed_delays.py" show "$DISPATCH_SPEED_DELAYS"
	else
		python3 -B "$here/speed_delays.py" unpack "$DISPATCH_SPEED_DELAYS"
	fi
}

speed_psql() {
	psql "$DISPATCH_BENCH_DATABASE_URL" -X -v ON_ERROR_STOP=1 "$@"
}

speed_subjects() {
	speed_psql -q -At -v texts_file="$DISPATCH_SPEED_TEXTS" -v list_file="$DISPATCH_SPEED_LIST" \
		-f "$here/subjects.sql" -f "$here/speed-texts.sql" -f "$here/speed-list.sql" >"$DISPATCH_PRESENT_SUBJECTS" &&
		cat "$DISPATCH_PRESENT_SUBJECTS" "$DISPATCH_SPEED_TEXTS" "$DISPATCH_SPEED_LIST"
}

speed_proof_items() {
	speed_psql -q -At -f "$here/speed-proof.sql" >"$DISPATCH_SPEED_PROOF" && cat "$DISPATCH_SPEED_PROOF"
}

# speed_fill_undone leaves the meaning vector fill's record as its migration leaves a database that
# holds vectors, not done and paused, which is how production stands when the head first serves. The
# seed's record reads done, since its database held no vector when that migration ran.
speed_fill_undone() {
	speed_psql -c "select done as \"the seed's record reads done\", paused from public.meaning_vectors_fill" \
		-c "update public.meaning_vectors_fill set kind = '', id = '', done = false, paused = true, requires_backup = true, backup_ref = null where singleton" &&
		speed_fill_is_undone
}

speed_fill_is_undone() {
	speed_psql -c 'select done, paused from public.meaning_vectors_fill' -c "do \$\$ begin
		if (select done from public.meaning_vectors_fill) is distinct from false then
			raise exception 'the meaning vector fill''s record reads done, or is gone: this is not the head that production serves first';
		end if;
	end \$\$"
}

# speed_test runs the speed measurement's test $2 with the build of arm $1, in round $3. After its
# tests the API test binary lists every route that no request reached; those lines are dropped, or
# they would be the whole of the end of the log that step prints.
speed_test() {
	local build=head tree=$head_root
	[[ $1 != main ]] || build=base tree=/work/tmp/base
	(cd "$tree/packages/envoy/internal/dispatch/api" &&
		DISPATCH_SPEED_ARM=$1 DISPATCH_SPEED_ROUND=${3:-} DISPATCH_SPEED_ARMS=${speed_arms[*]} DISPATCH_SPEED_ROUNDS=$speed_rounds \
			DISPATCH_SPEED_UNTIMED=$speed_untimed \
			"/work/tmp/bin/api-$build.test" -test.run "^$2\$" -test.v -test.count=1 -test.timeout=6h) |
		sed -u -E '/^\t(DELETE|PATCH|POST|PUT) \//d'
	return "${PIPESTATUS[0]}"
}

# speed_compare judges the rounds' times, or with $1 -control their control.
speed_compare() {
	python3 -B "$here/speed_compare.py" "${speed_judge[@]}" "${@:2}" --table "$out/speed-table$1.tsv" \
		--verdict "$out/speed-verdict$1.json" "$out"/speed-round-*.log
}

# speed_control_caught passes where the judge fails every set on every form it is held to with the
# head's times 2 s longer; it exits 1 where a form still passes one and 2 where it could not judge.
speed_control_caught() {
	speed_compare -control --add-ms 2000
	local rc=$? misses third
	((rc <= 1)) || return 2
	third=$(python3 -B -c 'import json, sys; print(len(json.load(open(sys.argv[1]))["third_set_judged_over"]))' "$out/speed-verdict-control.json") &&
		((third > 0)) || { echo 'the 2 s control judged no form of the third set'; return 1; }
	misses="$(grep -c ': the limit in ms: ' "$out/speed-verdict-control.json") $(grep -c ': the limit against main: ' "$out/speed-verdict-control.json")"
	((rc == 1)) && [[ $misses == "${speed_control_misses% *} $((${speed_control_misses#* } + third))" ]] && { echo 'the 2 s control is caught: every form fails each limit of each set'; return 0; }
	printf 'the 2 s control is not caught: the judge exited %d with %s misses in ms and against main, not %s with %s forms of the third set beside them\n' "$rc" "$misses" "$speed_control_misses" "$third"
	return 1
}

# speed_answers judges the fixed list's answers of the arm $1, writing the verdict $2.
speed_answers() {
	python3 -B "$here/speed_answers.py" --arm "$1" --verdict "$out/$2.json" "$out/speed-answers-list-main.jsonl" "$out/speed-answers-list-$1.jsonl"
}

# speed_answers_judged judges the head with its vector arms off. A smoke's database is too small for
# the planner to walk a graph, so there an exit for that alone (4) is no failure, nor a difference (1).
speed_answers_judged() {
	speed_answers head-arms-off answers-verdict
	local rc=$?
	[[ -z $smoke ]] || ((rc != 1 && rc != 4)) || { echo 'smoke, not judged at this size: the verdict above'; return 0; }
	return "$rc"
}

# speed_answers_control_caught passes where the judge of the answers fails the head with its vector
# arms on, for a full search that both answered and that differs; it exits 1 where it finds none and
# 2 where it could not judge, or the list is void.
speed_answers_control_caught() {
	speed_answers head answers-verdict-control
	local rc=$?
	((rc <= 1)) || return 2
	((rc == 1)) && grep -q '"full_searches_that_differ": [1-9]' "$out/answers-verdict-control.json" &&
		{ echo 'the control of the answers is caught: with the vector arms on, full searches differ from main'; return 0; }
	printf 'the control of the answers is not caught: the judge exited %d and no full search differs with the vector arms on\n' "$rc"
	return 1
}

speed_round_answers() {
	python3 -B "$here/speed_answers.py" --rounds --verdict "$out/round-answers.json" "$out"/speed-answers-round-*.jsonl
}

# speed_verdicts prints the whole of each judgement, since step shows the end of a log alone, and
# then each verdict, each control and each exit.
speed_verdicts() {
	local name
	for name in speed-answers round-answers speed-compare indexes-after; do
		printf '\nthe whole of %s:\n' "$name" && cat "$out/$name.log"
	done
	printf '\nthe verdicts, each apart from the others:\n'
	grep -h '^VERDICT' "$out/speed-compare.log" "$out/speed-answers.log"
	tail -q -n 1 "$out/speed-control.log"
	if [[ $speed == off ]]; then
		echo 'the control of the answers has not run here: it needs the head with its vector arms on, and so the filled vectors of a --speed run'
		echo 'this reading is early and decides nothing'
	else
		tail -q -n 1 "$out/speed-answers-control.log"
	fi
	grep -E '^(speed-(answers|compare|control|answers-control)|indexes(-after)?)[[:space:]]exit' "$out/steps.tsv"
}

# speed_readings runs after every judged step, since its steps give readers access to projects and
# the last two add a comment.
speed_readings() {
	local arm
	step search-plans speed_test head TestSearchSpeedReadsTheKeywordPlans
	step count-in-no-project speed_test head TestSearchSpeedTimesTheCountInNoProject
	for arm in head-arms-off head; do
		step "comment-windows-$arm" speed_test "$arm" TestSearchSpeedCountsTheCommentWindows
	done
}

speed_measure() {
	local round arm order
	step plan speed_test head TestSearchSpeedStatesItsPlan || exit "$first"
	step search-fills with_seed_progress speed_test head TestSearchSpeedRunsTheFillsBothSearchesRead || exit "$first"
	if [[ $speed == off ]]; then
		step fill-record speed_fill_undone || exit "$first"
	else
		step fill with_seed_progress speed_test head TestSearchSpeedFillsTheMeaningVectors || exit "$first"
		step graphs with_seed_progress speed_test head TestSearchSpeedBuildsTheMeaningGraphs || exit "$first"
	fi
	step project-slices speed_slices || exit "$first"
	# The arms choose between an exact read and a walk by the partitions' statistics.
	step vacuum with_seed_progress speed_psql -c 'set statement_timeout = 0' -c 'vacuum (analyze)' || exit "$first"
	if [[ $speed != off ]]; then
		step warm with_seed_progress speed_test head TestSearchSpeedWarmsTheMeaningGraphs || exit "$first"
		step proof-items with_seed_progress speed_proof_items || exit "$first"
		for arm in "${speed_arms[@]}"; do
			step "proof-$arm" speed_test "$arm" TestSearchSpeedArmsFindByMeaningAlone || exit "$first"
		done
	fi
	for arm in "${speed_list_arms[@]}"; do
		step "answers-$arm" speed_test "$arm" TestSearchSpeedAnswersTheList
	done
	step speed-answers speed_answers_judged || {
		# The early reading stops here, before its long rounds, where the list is void or proves nothing
		# for a kind: a person decides what to change.
		local rc=$?
		((rc != 3 && rc != 4)) || [[ $speed != off ]] || { cat "$out/speed-answers.log"; collect_default_logs; exit "$first"; }
	}
	[[ $speed == off ]] || step speed-answers-control speed_answers_control_caught
	for ((round = 1; round <= speed_rounds; round++)); do
		order=()
		for arm in "${speed_arms[@]}"; do
			if ((round % 2)); then order+=("$arm"); else order=("$arm" "${order[@]}"); fi
		done
		# A smoke judges no time, so it needs no read pages. With --speed-off both arms walk the same
		# graphs for the same texts, so after the first round the pages are read, and what a new process
		# still has to do is open its connections.
		if [[ -n $smoke ]] || [[ $speed == off && round -gt 1 ]]; then speed_untimed=10; fi
		for arm in "${order[@]}"; do
			step "speed-round-$round-$arm" speed_test "$arm" TestSearchSpeedOnTheSeededDatabase "round-$round"
		done
	done
	[[ $speed != off ]] || step fill-record-after speed_fill_is_undone
	step round-answers speed_round_answers
	step indexes-after speed_psql -f "$here/speed-indexes.sql"
	step speed-compare verdict speed_compare ""
	step speed-control speed_control_caught
	[[ $speed == off ]] || speed_readings
}

cd "$head_root" || exit 2
step identity identity || exit "$first"
if [[ -n $speed ]]; then
	export DISPATCH_SPEED_DELAYS=$out/embed-query-delays.txt
	step delays speed_delays || exit "$first"
fi
check_step base-fetch fetch_base || exit "$first"
step place-head place_measurement "$head_root" || exit "$first"
check_step place-base place_measurement /work/tmp/base || exit "$first"
step build-head build_test "$head_root" api /work/tmp/bin/api-head.test "${speed:+speed,speedhead}" || exit "$first"
check_step build-base build_test /work/tmp/base api /work/tmp/bin/api-base.test "${speed:+speed}" || exit "$first"
step restore restore_seed || exit "$first"
[[ -z $speed ]] || step small-projects small_projects || exit "$first"

DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
export DISPATCH_BENCH_DATABASE_URL DISPATCH_BENCH_TIMING=1 DISPATCH_PRESENT_OUT=$out DISPATCH_PRESENT_SUBJECTS=$out/subjects.json
[[ -z $speed ]] || step indexes speed_psql -f "$here/speed-indexes.sql" || exit "$first"
step ready bash -c 'cd "$1/packages/envoy/internal/dispatch/api" && /work/tmp/bin/api-head.test -test.run "^TestSearchPresentIndexReadiesTheSeededDatabase\$" -test.v -test.count=1 -test.timeout=3h' bash "$head_root" || exit "$first"
if [[ -n $speed ]]; then
	DISPATCH_SPEED_BACKUP_REF="a restored copy of rt-store $seed_key/$seed_object (sha256 $seed_sha256), discarded with this Job"
	[[ -z $smoke ]] || DISPATCH_SPEED_BACKUP_REF="a database cmd/dispatch-seed built in this Job at scale $smoke_scale, discarded with it"
	export DISPATCH_SPEED_BACKUP_REF DISPATCH_SPEED_TEXTS=$out/speed-texts.json DISPATCH_SPEED_LIST=$out/speed-list.json DISPATCH_SPEED_PROOF=$out/speed-proof.json
	step subjects with_seed_progress speed_subjects || exit "$first"
	speed_measure
	collect_default_logs
	grep -h 'PRESENT_RESULT' "$out"/speed-round-*.log | sed 's/^.*PRESENT_RESULT //' >"$out/present-results.jsonl"
	printf 'results: %s lines\n' "$(wc -l <"$out/present-results.jsonl")"
	speed_verdicts
	exit "$first"
fi
step subjects bash -c 'psql "$DISPATCH_BENCH_DATABASE_URL" -X -q -At -f "$1" >"$2" && cat "$2"' bash "$here/subjects.sql" "$out/subjects.json" || exit "$first"

if [[ -n $probe ]]; then
	step probe-identity probe_identity || exit "$first"
	for phase in gin1 gin2 gin3; do
		step "swap-$phase" swap_to "$gin_definition" || exit "$first"
		step "probe-before-$phase" probe_reading "$phase" before || exit "$first"
		step "present-head-$phase" probe_present "$phase" "USING gin (search) WITH (fastupdate=off)"
		step "probe-after-$phase" probe_reading "$phase" after || exit "$first"
	done
	step probe-summary python3 "$here/probe.py" "$out/probe.jsonl" "$out"/present-head-gin{1,2,3}.log
else
	for phase in gin1 composite gin2; do
		case $phase in
		composite) definition=$composite_definition want="USING gin (project_key, kind, search) WITH (fastupdate=off)" ;;
		*) definition=$gin_definition want="USING gin (search) WITH (fastupdate=off)" ;;
		esac
		step "swap-$phase" swap_to "$definition" || exit "$first"
		step "present-head-$phase" present head "$phase" "$want"
		step "present-base-$phase" present base "$phase" "$want"
	done
	step compare verdict compare composite
	step swap-control swap_to "$partial_definition" || exit "$first"
	step present-head-control-partial-issue present head control-partial-issue "WHERE (kind = 'issue'::text)"
	step control verdict control_caught
fi
collect_default_logs
grep -h 'PRESENT_RESULT' "$out"/present-*.log | sed 's/^.*PRESENT_RESULT //' >"$out/present-results.jsonl"
printf 'results: %s lines\n' "$(wc -l <"$out/present-results.jsonl")"
exit "$first"
