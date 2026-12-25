#!/usr/bin/env bash
# cb-word-index of INFRA-7302's Verification v63: present search on the restored expert-press seed,
# with no load, through the head's handler and the base's, in three phases on the same rows:
# search_items_search built as gin (search), as the head's gin (project_key, kind, search), and as
# gin (search) again; then negative control (a), the head's index made partial on kind 'issue'.
# Exit: the first failing step's status, else 0; the control's compare must fail for the Job to pass.
# With INFRA7302_WI_PROBE=gin3, which the launcher's --probe sets, it runs the probe of the drift
# between the phases' windows instead: gin (search) three times with the head's build alone, with
# probe.sql's readings around each phase and probe.py's table of them.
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

cd "$head_root" || exit 2
step identity identity || exit "$first"
check_step base-fetch fetch_base || exit "$first"
step place-head place_measurement "$head_root" || exit "$first"
check_step place-base place_measurement /work/tmp/base || exit "$first"
step build-head build_test "$head_root" api /work/tmp/bin/api-head.test || exit "$first"
check_step build-base build_test /work/tmp/base api /work/tmp/bin/api-base.test || exit "$first"
step restore restore_seed || exit "$first"

DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
export DISPATCH_BENCH_DATABASE_URL DISPATCH_BENCH_TIMING=1 DISPATCH_PRESENT_OUT=$out DISPATCH_PRESENT_SUBJECTS=$out/subjects.json
step ready bash -c 'cd "$1/packages/envoy/internal/dispatch/api" && /work/tmp/bin/api-head.test -test.run "^TestSearchPresentIndexReadiesTheSeededDatabase\$" -test.v -test.count=1 -test.timeout=3h' bash "$head_root" || exit "$first"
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
