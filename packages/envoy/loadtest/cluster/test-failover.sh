# shellcheck shell=bash
# shellcheck disable=SC2154

failover_setup() {
  shape_setup
  reset_fake
  rm -rf -- "$fake/stepdir/failover" "$fake/runner/work/steps/failover"
  export LOADTEST_CLUSTER_ROOT=$tmp/root-$1 FAKE_FAST_SLEEP="$FAKE_FAST_SLEEP 2"
  jq --arg image example.io/x@sha256:00 '.items |= (map(select(.metadata.labels["dispatch-loadtest/role"] != "dispatch")) + [
      ("a1", "a2", "a3") as $n | {name: "dispatch-\($n)", d: "dispatch", api: "true", ip: "10.0.0.\($n[1:])"}
    ] + [("w1", "w2") as $n | {name: "dispatch-worker-\($n)", d: "dispatch-worker", api: "false", ip: "10.0.1.\($n[1:])"}] | map(if .d then
      {metadata: {name: .name, uid: ("uid-" + .name), labels: {"dispatch-loadtest/role": "dispatch", "dispatch-loadtest/deployment": .d, "dispatch-loadtest/api": .api}},
       spec: {nodeName: "node-1", containers: [{name: "envoy-dispatch", image: $image, resources: {}}, {name: "pprof", image: $image, resources: {}}]},
       status: {phase: "Running", podIP: .ip, containerStatuses: [{name: "envoy-dispatch", restartCount: 0, lastState: {}}, {name: "pprof", restartCount: 0, lastState: {}}]}}
      else . end))' "$fake/pods.json" >"$fake/pods.failover.json"
  mv -- "$fake/pods.failover.json" "$fake/pods.json"
  jq '.items |= map(select(.metadata.labels["dispatch-loadtest/role"] == "dispatch"))' "$fake/pods.json" >"$fake/pods.role.dispatch.json"
  run_inst=${cloudsql_prefix}kept-a1b2c3 part=before-m1
  inst=$(scratch_full "$part")
  scratch_env "$run_inst"
  failover_args=(failover "${up_args[@]}" --dispatch-commit "$commit_ok" --instance "$run_inst" --earlier-part "$part" --delete-after "$da" --reuse-copy "$reuse" --private-projects none --public-projects "$public_projects"
    --prod-address "$cloudsql_prod_addr" "${tool_args[@]}" --mix "$replay_mix_file" --rate-multiple 11.7 --session-multiple 1 --mix-hour peak --duration 25m --warmup 1m
    "${embed_args[@]}" --layout split --api-replicas 3 --worker-replicas 2 --harness-commit "$commit_ok" --intake-merge none --intake-requirement "R1 of EXAMPLE-1" "${sql_proxy_args[@]}")
}

failover_with() {
  local i
  args=("${failover_args[@]}")
  while (($# > 1)); do
    for ((i = 0; i < ${#args[@]}; i++)); do [ "${args[i]}" != "$1" ] || break; done
    args[i]=$1 args[i + 1]=$2
    shift 2
  done
}

part_scrub_identity_failover() {

local run_inst
local -a failover_args
failover_setup scrub-identity-failover
export FAKE_SCRATCH_AVAILABILITY=REGIONAL
failover_args+=(--drop-neighbours)
public_projects_refused "failover" "$reuse" "${failover_args[@]}"
[ ! -s "$fake/scratch-sql-calls" ] || fail "failover ran the tool before its list of the public projects held"
file_search_opts_refused "failover" "$reuse" "${failover_args[@]}"
identity_controls "failover" "$run_inst" "${failover_args[@]}"
run_cluster_override 'shape_drop_neighbours() { note "the copy is up"; exit 0; }' "${failover_args[@]/#$reuse/$reuse.all}" --dispatch-env DISPATCH_FILE_SEARCH=all
{ ((RC == 0)) && grep -qF 'the copy is up' "$tmp/out"; } || fail "failover with every project of the copy public exited $RC or started no copy: $(tail -n 4 "$tmp/out")"
pass "failover is refused before the tool runs by a list of the public projects that does not hold or lacks a project of the copy's record, and before it scales a server by the copy's own projects or other rules, and before the tool runs by a record with file_search all where its servers would not have DISPATCH_FILE_SEARCH=all, and starts the copy with that setting once every project of it is public"
}

part_failover_refusals() {

local bad flags got run_inst doubled=$tmp/schedule-mean-2.json
local -a failover_args args
failover_setup failover-refusals
jq '.factors |= map(. * 2)' "$replay_schedule_file" >"$doubled"
for bad in "--instance main-db|'main-db' is not a scratch instance's name" "--harness-commit abc|--harness-commit 'abc' is not a full 40-hex commit sha" \
  "--intake-merge yes|--intake-merge 'yes' is neither none nor" "--duration 10m|--duration 10m is under --failover-lead, --failover-wait and --failover-tail together (1200 s)" \
  "--api-replicas 4 --duration 10m|--duration 10m is under --failover-lead" \
  "--github-fake /fake|failover: a run with --github-fake that stands for production's load" \
  "--github-fake /fake --webhook-no-record WHY --duration 10m|--duration 10m is under --failover-lead" \
  "--webhook-no-record WHY|failover: --webhook-no-record is for the deliveries naming the open heads" \
  "--kill-at 1m --kill all|takes no --kill-at: the failover is the run's one disturbance" "--probe both|takes no --probe: the access probe's writes are not in the journal" \
  "--failover-wait soon|--failover-wait 'soon' is not a whole number" "--api-replicas 10|--layout split --api-replicas 1 to 9 --worker-replicas 2 is required" \
  "--worker-replicas 1|--layout split --api-replicas 1 to 9 --worker-replicas 2 is required" "--layout all|--layout split --api-replicas 1 to 9 --worker-replicas 2 is required" \
  "--schedule $doubled|the factors of --schedule '$doubled' have the mean 2 and not 1" \
  "--schedule $replay_schedule_file --duration 50m|--schedule takes a --duration of 60m, the whole hour of its factors, and not 50m" \
  "--delete-after 2020-01-01T00:00:00Z|DELETE_AFTER '2020-01-01T00:00:00Z' is not a UTC time" "--reuse-copy /nowhere|--reuse-copy '/nowhere' is not a file"; do
  read -r -a flags <<<"${bad%%|*}"
  failover_with "${flags[@]}"
  run_cluster "${args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "failover took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster "${failover_args[@]:0:${#failover_args[@]}-${#sql_proxy_args[@]}}"
{ ((RC != 0)) && grep -qF -- '--sql-proxy-image, --sql-proxy-service-account and --sql-proxy-admin-address are required' "$tmp/out"; } ||
  fail "failover ran with no Auth Proxy: $(cat "$tmp/out")"
no_create || fail "a refused failover created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused failover ran the tool: $(cat "$fake/scratch-sql-calls")"

for bad in "3|failover: 3 web server pods have an address, and --api-replicas asks for 4" \
  "4| -web dispatch-a1=http://10.0.0.1:8766 -web dispatch-a2=http://10.0.0.2:8766 -web dispatch-a3=http://10.0.0.3:8766 -web dispatch-a4=http://10.0.0.4:8766 -failover-command "; do
  got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    RUN=lt-webs FAILOVER_SECRETS=/work/secrets/failover.1 FAILOVER_INSTANCE=$run_inst FAILOVER_EARLIER=$inst FAILOVER_EARLIER_ADDRESS=10.9.8.11 SCRATCH_PREFIX=$cloudsql_prefix SQL_PROXY_ADDRESS=127.0.0.1:5432
    OPT=([api-replicas]=4 [prod-address]=$cloudsql_prod_addr [sql-proxy-image]=proxy [failover-lead]=3m [failover-tail]=2m [failover-wait]=15m
      [harness-commit]=$commit_ok [intake-merge]=none [intake-requirement]=R1)
    runner_exec() { :; }
    kube() {
      case $* in
        *"$API_LABEL=true"*) jq -n --argjson n "${bad%%|*}" '{items: [range(1; $n + 1) | {metadata: {name: "dispatch-a\(.)"}, status: {phase: "Running", podIP: "10.0.0.\(.)"}}]}' ;;
        *) echo '{"items": [{"status": {"phase": "Running"}}, {"status": {"phase": "Running"}}]}' ;;
      esac
    }
    failover_loadgen failover 2>&1
    printf '%s ' "${REPLAY_LOADGEN[@]}"
  ) || true
  [[ $got == *"${bad#*|}"* ]] || fail "with ${bad%%|*} web servers of the four that --api-replicas asks for loadgen failover is given '$got'"
  [[ $bad == 4* || $got != *"/work/loadgen"* ]] || fail "failover drives a load on ${bad%%|*} web servers where it is to measure four: $got"
done

run_cluster "${failover_args[@]}"
{ ((RC != 0)) && grep -qF "the tool answers that $run_inst is ZONAL, so it has no standby to fail over to; give --make-regional" "$tmp/out"; } ||
  fail "failover took a zonal instance: $(cat "$tmp/out")"
[ "$(scratch_verbs)" = "start $run_inst" ] || fail "failover of a zonal instance did more than start it: $(scratch_verbs)"

failover_setup failover-flags
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_WAL_COMPRESSION=off run_cluster "${failover_args[@]}" --production-flags "$prod_flags"
((RC == 1)) && grep -qE "$run_inst.*wal_compression[^;]*lz4[^;]*off" "$tmp/out" && ! grep -q '^replay-mix-failover ' "$fake/runner-starts" ||
  fail "failover drove an instance that lacks one of production's flags, or did not name both: exit $RC: $(tail -n 40 "$tmp/out")"

failover_setup failover-log
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_LOG_FLAG_GONE=start:log_statement run_cluster "${failover_args[@]}"
((RC == 1)) && grep -qE "nothing connects to $run_inst, .*: log_statement not set, not none" "$tmp/out" && [ "$(scratch_verbs)" = "start $run_inst" ] ||
  fail "failover went on with an instance whose log can hold statements, or did not name the flag: exit $RC, $(scratch_verbs): $(tail -n 20 "$tmp/out")"

failover_setup failover-log-clone
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_LOG_FLAG_GONE=clone:log_statement run_cluster "${failover_args[@]}"
((RC == 1)) && grep -qF 'log_statement not set, not none' "$tmp/out" && [ ! -s "$fake/applied.yaml" ] ||
  fail "failover went on with a clone whose log can hold statements, or did not name the flag: exit $RC: $(tail -n 20 "$tmp/out")"

failover_setup failover-insights
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_INSIGHTS='{"recordClientAddress": true}' run_cluster "${failover_args[@]}"
((RC == 1)) && grep -qF "nothing connects to $run_inst: its Query Insights has to be on" "$tmp/out" && [ "$(scratch_verbs | paste -sd'|')" = "start $run_inst|set $run_inst --insights" ] ||
  fail "failover went on with an instance whose Query Insights keeps client addresses, or did not name it: exit $RC, $(scratch_verbs): $(tail -n 20 "$tmp/out")"

failover_setup failover-insights-clone
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_INSIGHTS='{"queryInsightsEnabled": true}' run_cluster "${failover_args[@]}"
((RC == 1)) && grep -qF "nothing connects to $inst: its Query Insights has to be off" "$tmp/out" && [ ! -s "$fake/applied.yaml" ] ||
  fail "failover went on with a clone whose Query Insights is on, or did not name it: exit $RC: $(tail -n 20 "$tmp/out")"
pass "failover refuses an instance or a clone whose log can hold statements, or whose Query Insights is not as its part of the run needs it, before up; it refuses, before the tool runs, an instance off the scratch prefix, no Auth Proxy, a window too short for its lead, wait and tail, another disturbance, a schedule of another mean than 1 or for a part of its hour and commits that are none, before it makes a clone, an instance that is not regional, and, before any load, one that does not run with production's flags"
}

part_failover_run() {

local run_inst started dir want
local -a failover_args
failover_setup failover-run
run_cluster "${failover_args[@]}" --make-regional
((RC == 0)) || fail "failover exited $RC: $(tail -n 40 "$tmp/out")"
jq -e '.version_pass | .flag == "--production-env" and .value == "off"' "$fake/runner/work/steps/failover/layout.json" >/dev/null ||
  fail "failover's replay does not record the version pass with its value and the flag that gave it: $(jq -c .version_pass "$fake/runner/work/steps/failover/layout.json")"
{ grep -qE '^scrape-failover .* -out /work/steps/failover/envoy-processes\.jsonl$' "$fake/runner-starts" && grep -qF -- 'judge-input -step /work/steps/failover ' "$fake/judge-input-runs"; } ||
  fail "failover's measured step does not record its servers' metrics: $(grep '^scrape-' "$fake/runner-starts"); $(cat "$fake/judge-input-runs")"
[ "$(scratch_verbs | paste -sd'|')" = "set $run_inst --regional --insights|clone $run_inst $part $da|failover $run_inst|delete $inst" ] ||
  fail "failover did not make its instance regional, clone it before the load, fail it over and delete the clone alone: $(scratch_verbs)"
grep -qF 'for at most 3600 s' "$tmp/out" || fail "failover states no bound of the change to regional: $(cat "$tmp/out")"
started=$(grep '^replay-mix-failover ' "$fake/runner-starts")
for want in "/work/loadgen failover -out /work/steps/failover/failover -instance $run_inst -dsn-file /work/secrets/failover." "-earlier-instance $inst " \
  "-instance-prefix $cloudsql_prefix " "-prod-address $cloudsql_prod_addr " "-proxy-address 127.0.0.1:5432 " "-instance-file /work/steps/failover/instance.json " \
  "-web dispatch-a1=http://10.0.0.1:8766 -web dispatch-a2=http://10.0.0.2:8766 -web dispatch-a3=http://10.0.0.3:8766 -failover-command" \
  " -workers 2 -proxy-image ${sql_proxy_args[1]} -lead 3m -tail 2m -wait 15m -harness-commit $commit_ok -intake-merge none -intake-requirement R1 of EXAMPLE-1 -- -source mix " "-rate-multiple 11.7 "; do
  [[ $started == *"$want"* ]] || fail "loadgen failover is not started with '$want': $started"
done
[[ $started != *" -schedule"* ]] || fail "a failover without --schedule gives its load one: $started"
grep -qE '^replay-mix-failover pg-url 600 700 postgres://[^@]+@127\.0\.0\.1:5432/dispatch\?sslmode=disable$' "$fake/runner-credentials" ||
  fail "the load does not go through the proxy: $(grep '^replay-mix-failover pg-url' "$fake/runner-credentials" | sed 's|//[^@]*@|//LOGIN@|')"
[ "$(sed 's|//[^@]*@|//LOGIN@|' "$fake/failover-logins" | paste -sd' ')" = "direct postgres://LOGIN@$scratch_addr:5432/dispatch?sslmode=require earlier postgres://LOGIN@10.9.8.11:5432/dispatch?sslmode=require" ] ||
  fail "the two databases' logins are not the instance's and the clone's own: $(sed 's|//[^@]*@|//LOGIN@|' "$fake/failover-logins")"
[ "$(cat "$fake/runner/work/steps/failover/failover.answer")" = 0 ] || fail "loadgen was not told that the failover ended: $(cat "$fake/runner/work/steps/failover/failover.answer")"
[ "$(cat "$fake/runner/work/steps/failover/failover.answer.operation")" = "operation {\"clock\": \"sqladmin.googleapis.com\", \"endTime\": \"2026-12-29T08:17:23.123456789Z\", \"instance\": \"$run_inst\", \"operation\": \"op-0\", \"operationType\": \"FAILOVER\"}" ] ||
  fail "loadgen was not given the tool's own line of the operation: $(cat "$fake/runner/work/steps/failover/failover.answer.operation")"
[ -z "$(find "$fake/runner/work/secrets" -maxdepth 1 -name 'failover.*')" ] || fail "the databases' logins stay in the runner"
dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(jq -r .verdict "$dir/steps/failover/failover/failover.json")" = PASSED ] && grep -qF '**Failover: PASSED**' "$tmp/out" ||
  fail "failover does not keep and print its result: $(tail -n 5 "$tmp/out")"
grep -qE '^failover/failover [^ ]+ failover.json failover.md failover.log operation.txt acknowledged.jsonl.gz unacknowledged.jsonl.gz people.jsonl.gz failover-run.log.gz$' "$fake/job-files-runs" ||
  fail "the run's evidence does not go to the Job's log: $(cat "$fake/job-files-runs")"
for want in acknowledged.jsonl unacknowledged.jsonl people.jsonl failover-run.log; do
  gzip -dc -- "$dir/steps/failover/failover/$want.gz" | cmp -s - "$dir/steps/failover/failover/$want" || fail "the packed $want is not the file whole"
done
grep -qF 'the load ran' "$dir/steps/failover/failover/failover-run.log" || fail "the run's own log is not with its files"
[ ! -f "$fake/lock.json" ] || fail "failover left its run up"
pass "failover makes the instance regional when asked, clones it before the load, drives the load through the Auth Proxy with each web server's own address, runs the tool's failover when loadgen asks and gives it the tool's line of the operation, puts the result, both journals and the logs in the Job's log, prints the result, and deletes the clone alone"
}

part_failover_control() {

local run_inst control=${cloudsql_prefix}kept-m1-c4d5e6 bad i
local -a failover_args args flags
failover_setup failover-control
for ((i = 0; i < ${#failover_args[@]}; i++)); do [ "${failover_args[i]}" != --earlier-part ] || break; done
args=("${failover_args[@]:0:i}" "${failover_args[@]:i+4}")
for bad in "|--earlier-part PART or --earlier-instance NAME is required" "--earlier-instance $control --earlier-part $part|takes no --earlier-part beside --earlier-instance" \
  "--earlier-instance $control --delete-after $da|takes no --delete-after beside --earlier-instance" "--earlier-instance $control --keep-earlier|takes no --keep-earlier beside --earlier-instance" \
  "--earlier-instance $run_inst|--earlier-instance $run_inst is the instance that fails over" "--earlier-instance main-db|'main-db' is not a scratch instance's name"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster "${args[@]}" ${flags[@]+"${flags[@]}"}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "failover took '${bad%%|*}' for its control: $(cat "$tmp/out")"
done
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused failover ran the tool: $(cat "$fake/scratch-sql-calls")"

FAKE_SCRATCH_AVAILABILITY=REGIONAL run_cluster "${args[@]}" --earlier-instance "$control"
((RC == 0)) || fail "failover with a standing control exited $RC: $(tail -n 40 "$tmp/out")"
[ "$(scratch_verbs | paste -sd'|')" = "start $run_inst|set $run_inst --insights|start $control|failover $run_inst" ] ||
  fail "failover cloned its instance beside the standing control, or did more to the control than start it: $(scratch_verbs)"
[[ $(grep '^replay-mix-failover ' "$fake/runner-starts") == *" -earlier-instance $control "* ]] || fail "loadgen failover is not given the standing control: $(grep '^replay-mix-failover ' "$fake/runner-starts")"
[ "$(sed 's|//[^@]*@|//LOGIN@|' "$fake/failover-logins" | paste -sd' ')" = "direct postgres://LOGIN@$scratch_addr:5432/dispatch?sslmode=require earlier postgres://LOGIN@10.9.8.11:5432/dispatch?sslmode=require" ] ||
  fail "the control's login does not name the standing instance's address: $(sed 's|//[^@]*@|//LOGIN@|' "$fake/failover-logins")"
pass "failover takes a standing instance as its control in place of a clone, starts it and never deletes it; it refuses the clone's flags beside it, its own instance and a name off the scratch prefix"
}

part_failover_named_flags() {

local run_inst bad why=parallel
local -a failover_args flags named=(--flag max_locks_per_transaction=256 --flag max_worker_processes=32 --flag max_parallel_workers=16)
local -a differs=(--flag-differs "max_locks_per_transaction=$why" --flag-differs "max_worker_processes=$why" --flag-differs "max_parallel_workers=$why" --production-flags "$prod_flags")
failover_setup failover-named-flags
for bad in "${named[*]}|failover: --flag needs --production-flags FILE" "--tier db-custom-32-212992|failover: takes no --tier" "--zonal|failover: takes no --zonal" \
  "--flag shared_buffers=1 --production-flags $prod_flags|failover: --flag shared_buffers=1: "; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster "${failover_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "failover took '${bad%%|*}': $(tail -n 20 "$tmp/out")"
done
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused failover ran the tool: $(cat "$fake/scratch-sql-calls")"

FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_SCRATCH_FLAGS='{"max_worker_processes": "32"}' run_cluster "${failover_args[@]}" "${named[@]}" "${differs[@]}"
((RC == 0)) || fail "failover with named flags exited $RC: $(tail -n 40 "$tmp/out")"
[ "$(scratch_verbs | paste -sd'|')" = "start $run_inst|set $run_inst ${named[*]} --insights|clone $run_inst $part $da|failover $run_inst|delete $inst" ] ||
  fail "failover did not set the flags that it names in its one set, before the clone: $(scratch_verbs)"
[ -n "$(kline '-max-worker-processes 32')" ] || fail "failover did not hold its server to the max_worker_processes that it names: $(tail -n 20 "$tmp/out")"

failover_setup failover-named-workers
FAKE_WORKERS_STUCK=32 run_cluster "${failover_args[@]}" --make-regional "${named[@]}" "${differs[@]}"
((RC == 1)) && grep -qF "the target guard of $run_inst with max_worker_processes 32 refused it" "$tmp/out" && ! grep -q '^replay-mix-failover ' "$fake/runner-starts" ||
  fail "failover drove a server without the max_worker_processes that it names, or did not name it: exit $RC: $(tail -n 20 "$tmp/out")"
[ "$(scratch_verbs | head -n1)" = "set $run_inst --regional ${named[*]} --insights" ] || fail "failover did not set the flags with the second zone: $(scratch_verbs)"

failover_setup failover-named-value
FAKE_SCRATCH_AVAILABILITY=REGIONAL run_cluster "${failover_args[@]}" --flag max_wal_size=4096 --flag-differs "max_wal_size=$why" --production-flags "$prod_flags"
((RC == 1)) && grep -qF "the database of $run_inst does not run with the flags that the tool answers for it: max_wal_size (the flag 4096, the database 16384)" "$tmp/out" &&
  ! grep -q '^replay-mix-failover ' "$fake/runner-starts" || fail "failover drove a server that runs with another value than the one named: exit $RC: $(tail -n 20 "$tmp/out")"

failover_setup failover-named-log
FAKE_SCRATCH_AVAILABILITY=REGIONAL run_cluster "${failover_args[@]}" --flag log_statement=all --flag-differs "log_statement=$why" --production-flags "$prod_flags"
((RC == 1)) && grep -qF "nothing connects to $run_inst" "$tmp/out" && grep -qF 'log_statement all, not none' "$tmp/out" && [ "$(scratch_verbs | tail -n1)" = "set $run_inst --flag log_statement=all --insights" ] ||
  fail "failover went on with a named flag that lets the log hold statements: exit $RC, $(scratch_verbs): $(tail -n 20 "$tmp/out")"
pass "failover sets the database flags that --flag names with the set that it makes anyway, before the clone and the servers, and drives no load on a server that runs with another value; it takes --flag only with --production-flags, and no other change of the instance"
}

part_failover_schedule() {

local run_inst started own load path=/work/steps/failover/schedule/${replay_schedule_file##*/}
local -a failover_args args
failover_setup failover-schedule
failover_with --duration 1h --schedule "$replay_schedule_file" --schedule-start-minute 0 --failover-lead 30m
FAKE_SCRATCH_AVAILABILITY=REGIONAL run_cluster "${args[@]}"
((RC == 0)) || fail "failover with a schedule exited $RC: $(tail -n 40 "$tmp/out")"
started=$(grep '^replay-mix-failover ' "$fake/runner-starts")
own=${started%% -- *} load=${started#* -- }
[[ $own == *" -lead 30m -tail 2m -wait 15m "* && $own != *" -schedule "* ]] || fail "loadgen failover does not wait 30 minutes, or takes the schedule itself: $own"
[[ $load == *" -duration 1h "* && $load == *" -schedule $path -schedule-start-minute 0 "* ]] || fail "the load does not run the schedule over its hour: $load"
cmp -s "$replay_schedule_file" "$fake/runner$path" || fail "the runner's schedule is not the file that was given"
[ "$(jq -r .verdict "$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)/steps/failover/failover/failover.json")" = PASSED ] ||
  fail "failover with a schedule keeps no result: $(tail -n 5 "$tmp/out")"
pass "failover gives the load under it the schedule and its start minute, over a whole hour with the failover 30 minutes in"
}

part_failover_failed() {

local run_inst
local -a failover_args
failover_setup failover-failed
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_FAILOVER_VERDICT=FAILED run_cluster "${failover_args[@]}" --keep-earlier --drop-neighbours
((RC == 3)) || fail "a run that failed exited $RC: $(tail -n 20 "$tmp/out")"
[ "$(scratch_verbs | paste -sd'|')" = "start $run_inst|set $run_inst --insights|clone $run_inst $part $da|failover $run_inst" ] || fail "--keep-earlier did not keep the clone: $(scratch_verbs)"
grep -qF -- '(--drop-neighbours' "$tmp/out" || fail "--drop-neighbours looked for no neighbour database: $(tail -n 20 "$tmp/out")"
pass "failover starts a regional instance as it is, exits 3 for a result that FAILED, and drops the neighbour databases and keeps the clone where it is told to"
}

part_failover_not_judged() {

local run_inst dir
local -a failover_args
failover_setup failover-not-judged
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_FAILOVER_VERDICT="NOT JUDGED" FAKE_STEP_TAR_FAIL=1 run_cluster "${failover_args[@]}"
{ ((RC == 4)) && grep -qF "copying the step's files back from the runner failed" "$tmp/out" && grep -qF '**Failover: NOT JUDGED**' "$tmp/out"; } ||
  fail "a run not judged, whose replay did not copy the step back, exited $RC or lost its result: $(tail -n 20 "$tmp/out")"
grep -q '^failover/failover .*failover.json .*unacknowledged.jsonl.gz' "$fake/job-files-runs" || fail "a run that is not judged keeps no evidence in the Job's log: $(cat "$fake/job-files-runs")"
dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ -s "$dir/steps/failover/failover/acknowledged.jsonl" ] || fail "a run that is not judged has no journal beside its result"
pass "failover exits 4 for a result that is NOT JUDGED, and keeps the journal, the logs and the result in the Job's log and here where the replay did not copy the step back"
}

part_failover_unshipped() {

local run_inst
local -a failover_args
failover_setup failover-unshipped
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_FAILOVER_SHIP_FAIL=1 run_cluster "${failover_args[@]}"
{ ((RC == 1)) && grep -qF "to the Job's log failed" "$tmp/out" && grep -qF "the run passed and not every file that supports it reached the Job's log" "$tmp/out" && grep -qF '**Failover: PASSED**' "$tmp/out"; } ||
  fail "a run whose evidence did not reach the Job's log exited $RC: $(tail -n 20 "$tmp/out")"
[ ! -f "$fake/lock.json" ] && [ "$(scratch_verbs | tail -n1)" = "delete $inst" ] || fail "a run whose evidence did not ship left its run or its clone: $(scratch_verbs)"
pass "failover exits 1, and not 0, for a run that passed and whose files did not reach the Job's log"
}

part_failover_no_verdict() {

local run_inst
local -a failover_args
failover_setup failover-no-verdict
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_FAILOVER_VERDICT=none FAKE_RC_FAIL_JOB=replay-mix-failover run_cluster "${failover_args[@]}"
{ ((RC == 1)) && grep -qF 'loadgen failover left no verdict' "$tmp/out" && grep -qF 'the runner holds no failover.json failover.md failover.log, so' "$tmp/out"; } ||
  fail "a run that ended with no verdict exited $RC, or does not name what it lacks: $(tail -n 20 "$tmp/out")"
grep -qE '^failover/failover [^ ]+ operation.txt acknowledged.jsonl.gz unacknowledged.jsonl.gz people.jsonl.gz failover-run.log.gz$' "$fake/job-files-runs" ||
  fail "a run with no verdict does not put the files that it has in the Job's log: $(cat "$fake/job-files-runs")"
[ "$(scratch_verbs | tail -n1)" = "delete $inst" ] || fail "a run with no verdict left its clone: $(scratch_verbs)"
pass "failover exits 1 for a run that ended with no verdict, and still puts the operation, both journals and the run's log in the Job's log"
}

part_failover_unasked() {

local run_inst
local -a failover_args
failover_setup failover-unasked
FAKE_SCRATCH_AVAILABILITY=REGIONAL FAKE_FAILOVER_UNASKED=1 FAKE_RC_FAIL_JOB=replay-mix-failover run_cluster "${failover_args[@]}"
{ ((RC == 1)) && grep -qF 'loadgen failover left no verdict' "$tmp/out" && [ "$(scratch_verbs | paste -sd'|')" = "start $run_inst|set $run_inst --insights|clone $run_inst $part $da|delete $inst" ]; } ||
  fail "a loadgen that refused before the load exited $RC, or the instance failed over all the same: $(scratch_verbs); $(tail -n 5 "$tmp/out")"
pass "failover starts no failover for a loadgen that ended before it asked, exits 1 and deletes the clone"
}
