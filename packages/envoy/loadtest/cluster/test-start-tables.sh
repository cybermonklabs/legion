# shellcheck shell=bash disable=SC2154 # sourced by cluster.test.sh, whose helpers and variables it uses

part_start_tables() {
local api worker job=worker-start-tables before=before-worker-tables split=(--layout split --api-replicas 2)
export LOADTEST_CLUSTER_ROOT=$tmp/root-start-tables
reset_fake
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}"
((RC == 0)) || fail "up of a build that lists DISPATCH_SEARCH_KEYWORD_LIST exited $RC: $(cat "$tmp/out")"
worker=$(kline 'scale deployment dispatch-worker --replicas 1') api=$(kline 'scale deployment dispatch --replicas 2')
in_order "migrate=$(job_event poll migrate-dispatch 0 Complete)" "before=$(kline "sh $before sh -c")" "read=$(kline "cat /work/logs/$before.rc")" "worker=$worker" "worker-ready=$(kline 'rollout status deployment/dispatch-worker')" "wait=$(kline "sh $job sh -c")" \
  "waited=$(kline "cat /work/logs/$job.rc")" "servers=$api"
grep -A12 -- "^$before " "$fake/runner-starts" | grep -qE -- ' -before-worker -out /work/before-worker-tables\.json$' || fail "the table is not read before the worker's start: $(grep -A12 -- "^$before " "$fake/runner-starts")"
grep -A12 -- "^$job " "$fake/runner-starts" | grep -qE -- ' -limit 1800s -read-before-worker /work/before-worker-tables\.json -worker-started-at [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z -out /work/worker-start-tables\.json$' ||
  fail "the wait has no limit, no time of the worker's start or no record: $(grep -A12 -- "^$job " "$fake/runner-starts")"
for api in dispatch dispatch-worker; do
  grep -qE "set env deployment/$api .*DISPATCH_SEARCH_KEYWORD_LIST=one( |\$)" "$fake/kubectl.log" || fail "the Deployment $api was not given DISPATCH_SEARCH_KEYWORD_LIST=one: $(grep -F 'set env' "$fake/kubectl.log")"
done
run_cluster down --namespace "$ns"
pass "a build that lists DISPATCH_SEARCH_KEYWORD_LIST has it at one on every server, and its other servers start only after the search worker is ready and loadgen start-tables has ended well"
}

part_start_tables_held() {
local split=(--layout split --api-replicas 2)
export LOADTEST_CLUSTER_ROOT=$tmp/root-start-tables-held
reset_fake
FAKE_RC_FAIL_JOB=worker-start-tables FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}"
{ ((RC != 0)) && grep -qF 'search_items_unwritten did not come down to 500 rows' "$tmp/out"; } || fail "up went on past a table that its worker did not clear, or does not name it (exit $RC): $(cat "$tmp/out")"
[ -n "$(kline 'scale deployment dispatch-worker --replicas 1')" ] && [ -z "$(kline 'scale deployment dispatch --replicas 2')" ] ||
  fail "a server started beside a worker that had not cleared the table: $(grep 'scale deployment' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
pass "a table that the worker has not cleared within the limit ends the start with the table named, before any other server"
}

part_start_tables_refused() {
local split=(--layout split --api-replicas 2)
export LOADTEST_CLUSTER_ROOT=$tmp/root-start-tables-refused
reset_fake
FAKE_RC_FAIL_JOB=before-worker-tables FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}"
{ ((RC != 0)) && grep -qF "may not start on this database's search_items_unwritten" "$tmp/out"; } || fail "up went on past a table on which the worker may not start, or does not name it (exit $RC): $(cat "$tmp/out")"
[ -z "$(kline 'scale deployment dispatch-worker --replicas 1')$(kline 'scale deployment dispatch --replicas 2')" ] || fail "a server started on such a table: $(grep 'scale deployment' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
pass "a table on which the search worker may not start ends the start before any server"
}

part_start_tables_kinds() {
local job=worker-start-tables before=before-worker-tables split=(--layout split --api-replicas 2)
export LOADTEST_CLUSTER_ROOT=$tmp/root-start-tables-kinds
reset_fake
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}" --dispatch-env DISPATCH_SEARCH_KEYWORD_LIST=kinds
((RC == 0)) && grep -q 'set env deployment/dispatch .*DISPATCH_SEARCH_KEYWORD_LIST=kinds' "$fake/kubectl.log" && ! grep -q 'DISPATCH_SEARCH_KEYWORD_LIST=one' "$fake/kubectl.log" ||
  fail "up did not keep the DISPATCH_SEARCH_KEYWORD_LIST that --dispatch-env gives (exit $RC): $(grep -F 'set env' "$fake/kubectl.log")"
in_order "servers=$(kline 'scale deployment dispatch --replicas 2')" "worker=$(kline 'scale deployment dispatch-worker --replicas 1')"
! grep -qE "^($job|$before) " "$fake/runner-starts" || fail "up waited for a table that no search reads at kinds: $(cat "$fake/runner-starts")"
run_cluster down --namespace "$ns"
pass "a build whose --dispatch-env gives DISPATCH_SEARCH_KEYWORD_LIST another value than one starts in the order of its layout with no wait"
}

start_tables_replay() {
  local name=$1 profile=$tmp/start-tables-search-profile.json
  printf '{"version":3,"sample":1}\n' >"$profile"
  run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m --search-profile "$profile"
}

part_start_tables_replay() {
local args loads
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST replay_mix_setup "$tmp/root-start-tables-replay" --dispatch-env DISPATCH_SEARCH_INDEX_JOINS=writes --dispatch-env DISPATCH_SEARCH_ITEMS_WRITERS=4
jq -n '{items: [{metadata: {name: "listener"}, spec: {template: {spec: {containers: [{name: "envoy-listener", env: []}]}}}},
  {metadata: {name: "dispatch"}, spec: {template: {spec: {containers: [{name: "envoy-dispatch", env: [{name: "DISPATCH_SEARCH_INDEX_JOINS", value: "writes"}, {name: "DISPATCH_SEARCH_ITEMS_WRITERS", value: "4"}]}]}}}}]}' >"$fake/deployments.json"
FAKE_OBJECT_PASS=writes start_tables_replay ready
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
in_order "search-prepare=$(rline 'cat /work/logs/search-prepare-ready.rc')" "decisions-step=$(rline2 'server-log-read -dir /var/run/server-log -since-time=' ' -timestamps')" "object-pass=$(rline 'sh object-pass-ready sh -c')" "object-passed=$(rline 'cat /work/logs/object-pass-ready.rc')" "wait=$(rline 'sh start-tables-ready sh -c')" "waited=$(rline 'cat /work/logs/start-tables-ready.rc')" \
  "pg-statements=$(rline 'loadgen pg-statements')" "load=$(rline 'run -source mix')"
args=$(grep -A12 -- '^start-tables-ready ' "$fake/runner-starts")
grep -qE -- ' -limit 1800s -worker-start /work/worker-start-tables\.json -server-settings /work/steps/ready/server-settings\.json -scope-questions -decisions-step /work/steps/ready/decisions-step\.json -search-read /work/steps/ready/search-read\.json -out /work/steps/ready/start-tables\.json -object-pass /work/steps/ready/object-pass\.json -object-pass-lines \{"lines": 2, "object_nodes": 435, "orphans_gone": 4, "stale_lenses_gone": 0\}$' <<<"$args" ||
  fail "the wait before the load has no limit, does not carry the worker's start or reads no document_scope_questions: $args"
grep -qE -- '^replay-mix-ready .* -load-start-tables 60s( |$)' "$fake/runner-starts" || fail "the load does not read both tables once more at its start: $(grep '^replay-mix-ready ' "$fake/runner-starts")"
jq -e '. == {deployments: [{name: "dispatch", settings: {DISPATCH_MEANING_SLOTS: "not set", DISPATCH_POOL_SIZE_SHARED: "not set", DISPATCH_SEARCH_INDEX_JOINS: "writes", DISPATCH_SEARCH_ITEMS_WRITERS: "4", DISPATCH_SEARCH_PAGES_WARM_BYTES: "not set"}}]}' "$run_dir/steps/ready/server-settings.json" >/dev/null &&
  grep -qF 'holds before the load: dispatch DISPATCH_MEANING_SLOTS: not set, DISPATCH_POOL_SIZE_SHARED: not set, DISPATCH_SEARCH_INDEX_JOINS: writes, DISPATCH_SEARCH_ITEMS_WRITERS: 4, DISPATCH_SEARCH_PAGES_WARM_BYTES: not set' "$tmp/out" ||
  fail "the run's record does not name the settings that the cluster's Deployment holds: $(cat "$run_dir/steps/ready/server-settings.json")"
jq -e '.servers | length > 0 and all(.[]; .runs_step and .finished_at != null)' "$run_dir/steps/ready/decisions-step.json" >/dev/null ||
  fail "the run's record does not say when each server finished a tick of its decisions step: $(cat "$run_dir/steps/ready/decisions-step.json")"
pass "replay-mix starts its load only after each worker's decisions step and loadgen start-tables have ended well, once its search text is prepared"
loads=$(grep -c 'run -source mix' "$fake/kubectl.log")
jq '(.. | select(.name? == "DISPATCH_SEARCH_ITEMS_WRITERS")).value = "2"' "$fake/deployments.json" >"$tmp/deployments.json" && cp "$tmp/deployments.json" "$fake/deployments.json"
FAKE_OBJECT_PASS=writes start_tables_replay other
{ ((RC != 0)) && grep -qF 'replay-mix other: dispatch has DISPATCH_SEARCH_ITEMS_WRITERS 2, and the run was given 4; no load was started' "$tmp/out"; } ||
  fail "a server that holds another value than the run was given does not end the run with both named (exit $RC): $(cat "$tmp/out")"
[ "$(grep -c 'run -source mix' "$fake/kubectl.log")" = "$loads" ] || fail "a load started beside a server that holds another value than the run was given"
jq -e '.deployments[0].settings.DISPATCH_SEARCH_ITEMS_WRITERS == "2"' "$run_dir/steps/other/server-settings.json" >/dev/null || fail "the record of the run that ended does not name the value that the server holds"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  RUN=servers RUN_DIR=$tmp/server-settings STATE=$tmp/server-settings/state.json REPLAY_DISPATCH_DEPLOYMENTS=(dispatch dispatch-worker)
  mkdir -p "$RUN_DIR/steps/s"
  runner_put() { :; }
  held() { jq -n --arg j "$1" '{items: [("dispatch", "dispatch-worker") as $d | {metadata: {name: $d}, spec: {template: {spec: {containers: [{name: "envoy-dispatch", env: (if $j == "" then [] else [{name: "DISPATCH_SEARCH_INDEX_JOINS", value: $j}] end)}]}}}}]}'; }
  ends() {
    local want=$1 given=$2 step=$3 answer=$4 rc=0
    jq -n --arg j "$given" 'if $j == "" then {} else {dispatch_env: {DISPATCH_SEARCH_INDEX_JOINS: $j}} end' >"$STATE"
    PREWARM_SET=$step
    kube_read() { printf '%s' "$answer"; }
    (replay_server_settings s) >"$RUN_DIR/said" 2>&1 || rc=$?
    if [ "$want" = on ]; then ((rc == 0)); else ((rc != 0)) && grep -qF "dispatch-worker has DISPATCH_SEARCH_INDEX_JOINS $want; no load was started" "$RUN_DIR/said"; fi ||
      { echo "given '$given', step '$step', the cluster's answer '$answer': exit $rc: $(cat "$RUN_DIR/said")"; exit 1; }
  }
  ends on steps "" "$(held steps)"
  ends on "" "" "$(held "")"
  ends on "" "" ""
  ends on writes DISPATCH_SEARCH_INDEX_JOINS=steps "$(held steps)"
  ends "steps, and the run was given not set" "" "" "$(held steps)"
  ends "not set, and the run was given steps" steps "" "$(held "")"
  ends "not read, and the run was given steps" steps "" ""
  ends "writes, and the run was given steps" writes DISPATCH_SEARCH_INDEX_JOINS=steps "$(held writes)"
  pools() { jq -n --arg n "$1" '{items: [{metadata: {name: "dispatch"}, spec: {template: {spec: {containers: [{name: "envoy-dispatch", env: [{name: "DISPATCH_POOL_SIZE_SHARED", value: $n}]}]}}}},
    {metadata: {name: "dispatch-worker"}, spec: {template: {spec: {containers: [{name: "envoy-dispatch", env: []}]}}}}]}'; }
  jq -n '{deployments: [{name: "dispatch", pools: {DISPATCH_POOL_SIZE_SHARED: "40"}}, {name: "dispatch-worker", pools: {}}]}' >"$STATE"
  PREWARM_SET=""
  kube_read() { pools "$answer"; }
  answer=40
  (replay_server_settings s) >"$RUN_DIR/said" 2>&1 || { echo "the web servers' own pool ends the run: $(cat "$RUN_DIR/said")"; exit 1; }
  answer=48
  if (replay_server_settings s) >"$RUN_DIR/said" 2>&1 || ! grep -qF 'replay-mix s: dispatch has DISPATCH_POOL_SIZE_SHARED 48, and the run was given 40; no load was started' "$RUN_DIR/said"; then
    echo "web servers with another pool than the run was given do not end it: $(cat "$RUN_DIR/said")"
    exit 1
  fi
  slots() { jq -n --arg n "$1" '{items: [["dispatch", $n], ["dispatch-worker", "6"] | {metadata: {name: .[0]}, spec: {template: {spec: {containers: [{name: "envoy-dispatch", env: [{name: "DISPATCH_MEANING_SLOTS", value: .[1]}]}]}}}}]}'; }
  jq -n '{dispatch_env: {DISPATCH_MEANING_SLOTS: "6"}}' >"$STATE"
  kube_read() { slots "$answer"; }
  answer=6
  (replay_server_settings s) >"$RUN_DIR/said" 2>&1 || { echo "the run's own slots end the run: $(cat "$RUN_DIR/said")"; exit 1; }
  answer=4
  if (replay_server_settings s) >"$RUN_DIR/said" 2>&1 || ! grep -qF 'replay-mix s: dispatch has DISPATCH_MEANING_SLOTS 4, and the run was given 6; no load was started' "$RUN_DIR/said"; then
    echo "web servers with other slots than the run was given do not end it: $(cat "$RUN_DIR/said")"
    exit 1
  fi
  REPLAY_DISPATCH_DEPLOYMENTS=(dispatch)
  jq -n '{github_ci_copies: true, hub_claim_gi: 700, deployments: [{name: "dispatch", pools: {}}]}' >"$STATE"
  kube_read() { jq -n --arg c "$answer" '{items: [{metadata: {name: "dispatch"}, spec: {template: {spec: {containers: [{name: "envoy-dispatch", env: []}]}}}},
    {metadata: {name: "listener"}, spec: {template: {spec: {containers: [{name: "envoy-listener", env: (if $c == "" then [] else [{name: "ENVOY_GITHUB_CI_COPIES", value: $c}] end)}]}}}}]}'; }
  nats_box() { [ -z "$most" ] || printf '{"config": {"max_bytes": %s, "discard": "new"}}' "$most"; }
  answer=on most=322122547200
  { (replay_server_settings s) >"$RUN_DIR/said" 2>&1 &&
    jq -e '.listener == {name: "listener", settings: {ENVOY_GITHUB_CI_COPIES: "on", "ENVOY_CI_COPIES max_bytes": "322122547200", "ENVOY_CI_COPIES discard": "new"}}' "$RUN_DIR/steps/s/server-settings.json" >/dev/null; } ||
    { echo "the listener's CI copies end the run, or are not in its record: $(cat "$RUN_DIR/said" "$RUN_DIR/steps/s/server-settings.json")"; exit 1; }
  for refused in "|322122547200|listener has ENVOY_GITHUB_CI_COPIES not set, and the run was given on" "on|33285996544|ENVOY_CI_COPIES holds at most 33285996544 bytes, and the run gave it 322122547200" "on||answers for no stream ENVOY_CI_COPIES"; do
    IFS='|' read -r answer most said <<<"$refused"
    if (replay_server_settings s) >"$RUN_DIR/said" 2>&1 || ! grep -qF "$said" "$RUN_DIR/said"; then
      echo "a run whose listener has '$answer' and whose stream takes '$most' bytes is not ended with '$said': $(cat "$RUN_DIR/said")"
      exit 1
    fi
  done
) >"$tmp/out" 2>&1 || fail "the comparison of the servers' settings with the run's is wrong: $(cat "$tmp/out")"
pass "a server that holds another value of the word index's settings than the run was given, or can't be asked, ends the run before its load"
run_cluster down --namespace "$ns"
}

part_start_tables_replay_decisions() {
local profile=$tmp/start-tables-search-profile.json
FAKE_MIGRATE=carries replay_mix_setup "$tmp/root-start-tables-decisions"
printf '{"version":3,"sample":1}\n' >"$profile"
printf 'source "%s"\nDECISIONS_STEP_LIMIT_SECONDS=1 DECISIONS_STEP_POLL_SECONDS=1\nmain "$@"\n' "$cluster" >"$tmp/cluster-short-wait.sh"
set +e
FAKE_DECISIONS_STEP=failed bash "$tmp/cluster-short-wait.sh" replay-mix --namespace "$ns" walks --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m --search-profile "$profile" >"$tmp/out" 2>&1
RC=$?
set -e
{ ((RC != 0)) && grep -qE 'replay-mix walks: dispatch-[^ ]+ runs the decisions step and logged no finished tick of it with succeeded=true within [1-9][0-9]* s \([1-9][0-9]* failed\)' "$tmp/out"; } ||
  fail "replay-mix went on past a worker whose decisions step never ended well, or does not name it (exit $RC): $(cat "$tmp/out")"
[ -n "$(rline2 'server-log-read -dir /var/run/server-log -since-time=' ' -timestamps')" ] && [ -z "$(rline 'run -source mix')$(rline 'loadgen pg-statements')" ] || fail "replay-mix started a load after the failed wait"
run_cluster down --namespace "$ns"
pass "a worker that never logs a finished tick of its decisions step ends replay-mix with the worker named, before any load"
}

part_start_tables_replay_object_pass() {
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  RUN_DIR=$tmp/object-pass STATE=$tmp/object-pass/state.json
  mkdir -p "$RUN_DIR/steps/split"
  jq -n --arg c "$commit_ok" '{dispatch_commit: $c, deployments: [{name: "dispatch", roles: ["api", "rooms"]}, {name: "dispatch-worker", roles: ["worker"]}]}' >"$STATE"
  jq -n '{servers: [{pod: "dispatch-a1", deployment: "dispatch", started_at: "2026-12-22T08:00:00Z"}, {pod: "dispatch-worker-w2", deployment: "dispatch-worker", started_at: "2026-12-22T09:02:00Z"},
    {pod: "dispatch-worker-w1", deployment: "dispatch-worker", started_at: "2026-12-22T09:01:00Z"}]}' >"$RUN_DIR/steps/split/decisions-step.json"
  start_tables_run() { printf '%s\n' "$*" >"$RUN_DIR/asked"; }
  named='"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"'
  kube_read() {
    local nodes=3
    case $* in
      *" dispatch-a1 "*) return 1 ;;
      *"/healthz") printf '{"ok": false, "commit": %s}\n' "$named" && return ;;
    esac
    [[ $* != *" dispatch-worker-w1 "*" -since-time=2026-12-22T09:01:00Z "* ]] || nodes=400
    printf '2026-12-22T09:05:00Z time=2026-12-22T09:05:00Z level=INFO msg="dispatch: %s" object_nodes=%s orphans_gone=2 stale_lenses_gone=1\n' "object pass" "$nodes" "another pass" 7
  }
  replay_object_pass split
  printf '%s\n' "$OBJECT_PASS_LINES" >"$RUN_DIR/lines"
  start_tables_run() { fail "a wait began for the object pass of a worker that names no build"; }
  for named in null '""'; do
    if (replay_object_pass split); then fail "a load started beside a worker that names its build as $named"; fi
  done
) >"$tmp/out" 2>&1 || fail "the wait for the object pass of a split layout ended with $?: $(cat "$tmp/out")"
[ "$(grep -cF "replay-mix split: no worker's /healthz names the commit" "$tmp/out")" = 2 ] && ! grep -qF 'a wait began' "$tmp/out" || fail "a worker that names no build did not end the run at once with that said: $(cat "$tmp/out")"
grep -qF "names commit bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb, not the run's --dispatch-commit $commit_ok" "$tmp/out" || fail "the output does not say that the worker is of another build than the run's: $(cat "$tmp/out")"
[ "$(cat "$tmp/object-pass/asked")" = "object-pass-split $tmp/object-pass/steps/split -object-pass-since 2026-12-22T09:01:00Z -build-commit bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb -limit 1800s -out /work/steps/split/object-pass.json" ] ||
  fail "the wait does not count from the first worker's start, names another build or has no limit: $(cat "$tmp/object-pass/asked")"
jq -e '. == {lines: 2, object_nodes: 403, orphans_gone: 4, stale_lenses_gone: 2}' "$tmp/object-pass/lines" >/dev/null || fail "the sums are not those of both workers' object passes: $(cat "$tmp/object-pass/lines")"
FAKE_MIGRATE=carries replay_mix_setup "$tmp/root-start-tables-object-pass"
FAKE_RC_FAIL_JOB=object-pass-nodes start_tables_replay nodes
{ ((RC != 0)) && grep -qE "replay-mix nodes: after [0-9]+ s of waiting, block_index_event_cursors\.object_nodes_finished_at of build $commit_ok shows no end" "$tmp/out"; } ||
  fail "replay-mix went on past an object pass that has not ended, or does not name the column and the build (exit $RC): $(cat "$tmp/out")"
[ -n "$(rline 'cat /work/logs/object-pass-nodes.rc')" ] && [ -z "$(rline 'run -source mix')$(rline 'loadgen pg-statements')" ] || fail "replay-mix started a load after the failed wait"
run_cluster down --namespace "$ns"
pass "an object pass that has not ended within the limit ends replay-mix with the column and the build named, before any load"
}

readonly search_read_line="dispatch: read the pages of search_items into the memory of the database's machine"

search_read_replay() {
  local name=$1 profile=$tmp/start-tables-search-profile.json
  printf '{"version":3,"sample":1}\n' >"$profile"
  printf 'source "%s"\n%s\nmain "$@"\n' "$cluster" "$2" >"$tmp/cluster-short-wait.sh"
  set +e
  FAKE_SEARCH_READ_LINE=${3:-$search_read_line} bash "$tmp/cluster-short-wait.sh" replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m \
    --search-profile "$profile" --expect-search-read "$search_read_line" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

part_start_tables_replay_search_read() {
local read
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST replay_mix_setup "$tmp/root-start-tables-search-read"
FAKE_SEARCH_READ=2026-12-22T09:05:12.5Z FAKE_SEARCH_READ_FROM=3 search_read_replay warm SEARCH_READ_POLL_SECONDS=1
((RC == 0)) || fail "replay-mix --expect-search-read exited $RC: $(cat "$tmp/out")"
read=$(awk -v b="$base" 'NR > b && index($0, "-since-time=2026-12-22T09:00:00.25Z -timestamps") && ++n == 3 { print NR; exit }' "$fake/kubectl.log")
in_order "third-read=$read" "roll=$(rline 'rollout status deployment/dispatch ')" "statements=$(rline 'loadgen pg-statements')" "load=$(rline 'run -source mix')"
jq -e '.expected and .database_started_at == "2026-12-22T09:00:00.25Z" and .read_at == "2026-12-22T09:05:12.5Z" and .pod != null and .limit_s == 7200 and .waited_s >= 1 and .expected_bytes == 7340032
  and (.said | endswith(" relations=2 bytes=7340032 seconds=288.4 unread=search_items_bm25"))' "$run_dir/steps/warm/search-read.json" >/dev/null ||
  fail "the run's record does not hold when the pages were in memory and the server's whole line: $(cat "$run_dir/steps/warm/search-read.json")"
run_cluster down --namespace "$ns"
pass "with --expect-search-read the servers are rolled and the load starts only after one of them has logged that it read search_items into memory since the database's start"
}

part_start_tables_replay_search_read_stopped() {
local stop n=0
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST replay_mix_setup "$tmp/root-start-tables-search-read-stopped"
for stop in "dispatch: the pages of search_items cannot be read ahead: pg_prewarm is not installed and this login may not create it" \
  "dispatch: reading the pages of search_items failed too often for this start of the database; this process does not try again before the next one"; do
  n=$((n + 1))
  FAKE_SEARCH_READ=2026-12-22T09:00:40Z search_read_replay "never-$n" 'SEARCH_READ_LIMIT_SECONDS=10 SEARCH_READ_POLL_SECONDS=1' "$stop"
  { ((RC != 0)) && grep -qE "replay-mix never-$n: dispatch-[^ ]+ logged '$stop' since the database's start at 2026-12-22T09:00:00.25Z" "$tmp/out"; } ||
    fail "replay-mix waited on after a server said that it will not read, or does not name the line (exit $RC): $(cat "$tmp/out")"
  [ -z "$(rline 'run -source mix')$(rline 'loadgen pg-statements')" ] || fail "replay-mix started a load that no read will come before"
done
FAKE_SEARCH_READ_REFUSED="it read 7340032 bytes of 9437184" FAKE_SEARCH_READ=2026-12-22T09:00:40Z search_read_replay short SEARCH_READ_POLL_SECONDS=1
{ ((RC != 0)) && grep -qE "replay-mix short: dispatch-[^ ]+ logged '$search_read_line' .*but it read 7340032 bytes of 9437184" "$tmp/out"; } ||
  fail "replay-mix took a read that left out what the machine has room for, or does not name its bytes (exit $RC): $(cat "$tmp/out")"
[ -z "$(rline 'run -source mix')$(rline 'loadgen pg-statements')" ] || fail "replay-mix started a load after a read that does not count"
run_cluster down --namespace "$ns"
pass "a server's line that the read of search_items cannot come ends replay-mix at once with that line named, and so does a read of too few bytes, before any load"
}

part_start_tables_replay_search_read_old() {
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST replay_mix_setup "$tmp/root-start-tables-search-read-old"
FAKE_SEARCH_READ=2026-12-22T08:59:59Z search_read_replay cold 'SEARCH_READ_LIMIT_SECONDS=1 SEARCH_READ_POLL_SECONDS=1'
{ ((RC != 0)) && grep -qF "replay-mix cold: no Dispatch server of the run logged '$search_read_line' since the database's start at 2026-12-22T09:00:00.25Z" "$tmp/out"; } ||
  fail "replay-mix took a line from before the database's start, or does not name what was missing (exit $RC): $(cat "$tmp/out")"
[ -z "$(rline 'run -source mix')$(rline 'loadgen pg-statements')" ] || fail "replay-mix started a load after the failed wait"
run_cluster down --namespace "$ns"
pass "a line from before the database's start does not count: at the limit replay-mix ends with the line and the start named, before any load"
}

part_start_tables_search_read_kept() {
local gave_up="dispatch: reading the pages of search_items failed too often for this start of the database; this process does not try again before the next one"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  CMD=shape RUN_DIR=$tmp/search-read-kept RUNNER_POD=runner db_start=2026-12-22T09:00:00.25Z OPT[expect-search-read]=$search_read_line
  # shellcheck disable=SC2034
  PREWARM_REQUESTED_AT=2026-12-22T11:59:30Z PREWARM_ACCEPTING_AT=2026-12-22T12:00:05Z PREWARM_READY_AT=2026-12-22T12:00:06Z
  mkdir -p "$RUN_DIR/tmp" "$RUN_DIR"/steps/{shape,headroom-1.2,prewarm-stop,prewarm-restart,one-gave-up,both-gave-up}
  STATE=$RUN_DIR/state.json
  echo '{"deployments": [{"name": "dispatch", "roles": ["api", "rooms"]}, {"name": "dispatch-worker", "roles": ["worker"]}]}' >"$STATE"
  keyword_list_one() { [ -z "${no_list:-}" ]; }
  runner_exec() {
    case $* in
      *"# database-start"*) echo "$db_start" ;;
      *"# search-read-check"*) cat ;;
      *prewarm-report*) [[ $* == *"-search-read-before /work/steps/prewarm-stop/search-read.json"* ]] ;;
    esac
  }
  runner_put() { :; }
  step_job_files() { :; }
  servers='dispatch-1|dispatch|2026-12-22T09:01:00Z'
  dispatch_pods_started() { echo "$servers"; }
  kube_read() {
    case $* in
      *"cat /work/steps/prewarm-stop/prewarm-stop.json") jq -n --arg d "$db_start" '{search_read: ({expected: true, database_started_at: $d, read_at: "2026-12-22T12:04:00Z", pod: "dispatch-2"} + if env.short then {refused: "it read 1 byte of 2"} else {} end)}' ;;
      *" dispatch-a1 "*) ;;
      *" dispatch-worker-w1 "* | *" dispatch-worker-w2 "*)
        said="level=WARN msg=\"$gave_up\" tries=3"
        if [[ $* == *" dispatch-worker-w1 "* ]]; then
          echo read >>"$RUN_DIR/worker-reads"
        elif [ -z "${both:-}" ]; then
          (($(wc -l <"$RUN_DIR/worker-reads") > 1)) || return 0
          said="level=INFO msg=\"$search_read_line\" bytes=8192 complete=true left_out=\"\""
        fi
        printf '2026-12-22T13:05:00Z time=2026-12-22T13:05:00Z %s\n' "$said"
        ;;
      *) echo read >>"$RUN_DIR/log-reads" && printf '2026-12-22T09:05:00Z time=2026-12-22T09:05:00Z level=INFO msg="%s"\n' "$search_read_line" ;;
    esac
  }
  replay_search_read shape
  replay_search_read headroom-1.2
  db_start=2026-12-22T12:00:00.5Z
  shape_prewarm_report stop
  replay_search_read prewarm-restart
  if (export short=1 && shape_prewarm_report stop && replay_search_read prewarm-restart); then fail "a step started on a restart whose read of search_items does not count"; fi
  # shellcheck disable=SC2034
  SEARCH_READ_POLL_SECONDS=0 db_start=2026-12-22T13:00:00.5Z
  servers=$'dispatch-a1|dispatch|\ndispatch-worker-w1|dispatch-worker|\ndispatch-worker-w2|dispatch-worker|'
  replay_search_read one-gave-up
  db_start=2026-12-22T14:00:00.5Z
  if (both=1 && replay_search_read both-gave-up); then fail "a load started after each worker gave up the read of search_items"; fi
  if (no_list=1 && replay_search_read shape); then fail "a run whose servers read nothing ahead took --expect-search-read"; fi
) >"$tmp/out" 2>&1 || fail "the steps after the first one's wait ended the run: $(cat "$tmp/out")"
jq -e '.pod == "dispatch-worker-w2" and (.said | contains("complete=true"))' "$tmp/search-read-kept/steps/one-gave-up/search-read.json" >/dev/null ||
  fail "the load did not begin on the read of the worker that went on after the other gave up: $(cat "$tmp/search-read-kept/steps/one-gave-up/search-read.json")"
grep -qF "replay-mix both-gave-up: dispatch-worker-w1 dispatch-worker-w2 logged '$gave_up' since" "$tmp/out" || fail "the end of the wait does not name each worker that gave up: $(cat "$tmp/out")"
grep -qF "but it read 1 byte of 2" "$tmp/out" || fail "the step after a restart whose read does not count ended without that read named: $(cat "$tmp/out")"
grep -qF "servers do not have DISPATCH_SEARCH_KEYWORD_LIST at one" "$tmp/out" || fail "--expect-search-read was refused without the missing setting named: $(cat "$tmp/out")"
[ "$(wc -l <"$tmp/search-read-kept/log-reads")" = 1 ] || fail "a later step read the servers' logs again for a line that comes once after each start of the database: $(cat "$tmp/out")"
jq -es '[.[] | [.database_started_at, .read_at, .waited_s]] == [["2026-12-22T09:00:00.25Z", "2026-12-22T09:05:00Z", 0], ["2026-12-22T12:00:00.5Z", "2026-12-22T12:04:00Z", 0]]' \
  "$tmp/search-read-kept/steps/headroom-1.2/search-read.json" "$tmp/search-read-kept/steps/prewarm-restart/search-read.json" >/dev/null ||
  fail "a later step's record is not of the read since the database's last start: $(cat "$tmp"/search-read-kept/steps/*/search-read.json)"
mkdir "$tmp/starts"
cat >"$tmp/starts/loadgen" <<'FAKE'
#!/bin/sh
cd "${0%/*}" && echo >>calls
case $(wc -l <calls) in
  1 | 2) echo 2026-12-22T09:00:00.25Z ;;
  4 | 5) echo 2026-12-22T12:00:00.5Z ;;
  7) : >returned && exit 1 ;;
  8) echo 2026-12-22T12:00:28Z ;;
  *) exit 1 ;;
esac
FAKE
chmod +x "$tmp/starts/loadgen"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  COPY_DSN_ENV_PREFIX='f=dsn'
  script=$(prewarm_accepting_script) script=${script//sleep 1/:}
  sh -c "${script//\/work\/loadgen/$tmp/starts/loadgen}" sh "$tmp/starts/returned"
) >"$tmp/out" 2>&1 || fail "the poll of a restart's starts ended with $?: $(cat "$tmp/out")"
[ "$(awk 'NF == 2 && $1 ~ /^2.*Z$/ { print $2 }' "$tmp/out" | xargs)" = "2026-12-22T09:00:00.25Z 2026-12-22T12:00:00.5Z 2026-12-22T12:00:28Z" ] ||
  fail "the poll does not name each start of the database up to the last one before the tool's return: $(cat "$tmp/out")"
pass "the read of search_items is waited for once after each start of the database: a later step takes it from the step that saw it, and the step after a restart from the restart's report; one worker that gives up does not end the wait while another can still read"
}

part_start_tables_replay_held() {
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST replay_mix_setup "$tmp/root-start-tables-replay-held"
FAKE_RC_FAIL_JOB=start-tables-held start_tables_replay held
{ ((RC != 0)) && grep -qF 'replay-mix held: search_items_unwritten did not come down to 500 rows, or the one keyword list lacks its stored words or its index, so no load was started' "$tmp/out"; } ||
  fail "replay-mix went on past a table above 500 rows, or does not name it (exit $RC): $(cat "$tmp/out")"
[ -n "$(rline 'sh start-tables-held sh -c')" ] && [ -z "$(rline 'run -source mix')$(rline 'loadgen pg-statements')" ] || fail "replay-mix started a load after the failed wait"
run_cluster down --namespace "$ns"
pass "a table above 500 rows at the limit ends replay-mix with the table named, before any load"
}

part_start_tables_replay_other() {
local args
FAKE_MIGRATE=carries replay_mix_setup "$tmp/root-start-tables-other"
FAKE_DECISIONS_STEP=absent FAKE_RC_FAIL_JOB=start-tables-other start_tables_replay other
((RC == 0)) && [ -n "$(rline 'run -source mix')" ] || fail "a failed count held the load of a build that clears no such table (exit $RC): $(cat "$tmp/out")"
args=$(grep -A12 -- '^start-tables-other ' "$fake/runner-starts")
[[ $args == *" -no-wait the run's servers do not have DISPATCH_SEARCH_KEYWORD_LIST at one"*" -scope-questions -decisions-step /work/steps/other/decisions-step.json -search-read /work/steps/other/search-read.json -out /work/steps/other/start-tables.json"* && $args != *" -limit "* ]] ||
  fail "a build that does not list DISPATCH_SEARCH_KEYWORD_LIST waited, or its record does not say why it did not: $args"
grep -qE -- '^replay-mix-other .* -load-start-tables 0s( |$)' "$fake/runner-starts" || fail "the load waits for a table that no server of it clears: $(grep '^replay-mix-other ' "$fake/runner-starts")"
grep -qE "replay-mix other: none of the [1-9][0-9]* Dispatch servers names the decision step" "$tmp/out" || fail "replay-mix does not say that it waited for no decisions step: $(cat "$tmp/out")"
jq -e '. == {expected: false}' "$run_dir/steps/other/search-read.json" >/dev/null || fail "the record of a run with no --expect-search-read does not say that nothing was waited for: $(cat "$run_dir/steps/other/search-read.json")"
grep -qF "replay-mix other: loadgen start-tables failed, so the run's record lacks start-tables.json" "$tmp/out" || fail "replay-mix does not say that its record lacks the count: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
pass "a build that does not list DISPATCH_SEARCH_KEYWORD_LIST has the tables counted and its load held by neither"
}

part_prepare_scope_questions() {
local sql=$tmp/scope-questions.sql run_dir
prepare_stop_setup "$tmp/root-prepare-scope"
printf 'insert into document_scope_questions select 1;\n' >"$sql"
FAKE_SCOPE_COUNTS='9 7 7' run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scope-questions-sql "$sql" --expect-keyword-option
((RC == 0)) || fail "prepare --scope-questions-sql --expect-keyword-option exited $RC: $(cat "$tmp/out")"
in_order "migrate=$(job_event poll migrate-dispatch 0 Complete)" "multiply=$(kline 'copy-multiply')" "search-fill=$(kline 'cat /work/copy/copy-fills.json')" \
  "fill=$(kline '-f /work/scope-questions.sql')" "server=$(kline 'scale deployment dispatch --replicas 1')" "largest-graph=$(kline 'cat /work/copy/hnsw-m10.json')" "count=$(kline 'from public.document_scope_questions)')" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" "mark-ready=$(kline '/work/loadgen copy -mark-ready ')"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
jq -e --arg s "$(sha256sum <"$sql" | cut -d' ' -f1)" '(.scope_questions | .sha256 == $s and .results == {"left out: its scope is owed an indexing": 2, "written: no question": 5} and .rows == 9 and .documents == 7 and .with_row == 7 and .started_at <= .ended_at)
  and ([.steps[] | select(.step == "scope-questions")] | length) == 1' "$run_dir/prepare.json" >/dev/null ||
  fail "prepare.json does not record the fill's file, time and rows: $(jq -c '{scope_questions, steps}' "$run_dir/prepare.json")"
jq -e '.keyword_index_option | .expected and .indexes == 9 and .servers_with_job == 0 and .waited_s != null and .lacking == null' "$run_dir/prepare.json" >/dev/null ||
  fail "prepare.json does not say that the option was expected and is on all 9 keyword indexes: $(jq -c .keyword_index_option "$run_dir/prepare.json")"
! grep -qF 'NOT COMPLETE' "$tmp/out" || fail "prepare calls a whole fill incomplete"
! grep -rqF 'a question of the copy' "$tmp/out" "$run_dir/logs" "$run_dir/prepare.json" || fail "prepare kept a line of the fill's output that is none of its counts"
pass "prepare runs --scope-questions-sql once, after the multiply and its search fill and before the copy's first server, and records its hash, times, counts and rows"
}

part_prepare_scope_failed() {
local sql=$tmp/scope-questions.sql
printf 'insert into document_scope_questions select 1;\n' >"$sql"
prepare_stop_setup "$tmp/root-prepare-scope-failed"
FAKE_SCOPE_FILL_FAIL=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scope-questions-sql "$sql"
{ ((RC == 1)) && grep -qE 'so the copy is not ready: psql:[^ ]*/work/scope-questions\.sql:4: ERROR:  23503; log ' "$tmp/out"; } || fail "prepare went on after a failed fill, or does not say why it failed (exit $RC): $(cat "$tmp/out")"
! grep -qF 'a question of the copy' "$tmp/out" || fail "prepare printed the words of psql's error, which quote a row"
! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] ||
  fail "prepare froze the copy, marked it ready or did not run down after a failed fill"

reset_fake
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scope-questions-sql "$tmp/absent.sql"
{ ((RC != 0)) && grep -qF -- "--scope-questions-sql '$tmp/absent.sql' is not a file" "$tmp/out" && no_create; } || fail "prepare took a --scope-questions-sql that is no file, or made something first: $(cat "$tmp/out")"
pass "a fill that fails stops prepare before the freeze with psql's line and SQLSTATE alone, and a name of no file before the create"
}

part_prepare_unwritten_before() {
prepare_stop_setup "$tmp/root-prepare-unwritten-before"
FAKE_RC_FAIL_JOB=before-worker-tables FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF "may not start on this database's search_items_unwritten" "$tmp/out"; } || fail "prepare went on past a table on which the worker may not start (exit $RC): $(cat "$tmp/out")"
in_order "migrate=$(job_event poll migrate-dispatch 0 Complete)" "before=$(kline 'sh before-worker-tables sh -c')"
[ -z "$(kline 'dispatch-fill')$(kline 'copy-multiply')" ] && [ ! -f "$fake/lock.json" ] || fail "prepare started a server or the multiply on such a table, or did not run down"

prepare_stop_setup "$tmp/root-prepare-unwritten-kinds"
FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --dispatch-env DISPATCH_SEARCH_KEYWORD_LIST=kinds
{ ((RC == 1)) && grep -qF "must run with DISPATCH_SEARCH_KEYWORD_LIST at one" "$tmp/out" && [ -z "$(kline 'copy-multiply')" ]; } || fail "prepare took servers whose worker leaves rows, or did not stop before the multiply (exit $RC): $(cat "$tmp/out")"
pass "prepare starts no server and multiplies nothing on a table that the worker may not start on, or with servers whose worker leaves rows"
}

part_prepare_unwritten() {
prepare_stop_setup "$tmp/root-prepare-unwritten-held"
printf 'source "%s"\nPREPARE_UNWRITTEN_SECONDS=1\nmain "$@"\n' "$cluster" >"$tmp/cluster-short-wait.sh"
set +e
FAKE_READY_UNWRITTEN='pending:public.search_items_unwritten holds 3 rows' bash "$tmp/cluster-short-wait.sh" prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" >"$tmp/out" 2>&1
RC=$?
set -e
{ ((RC == 1)) && grep -qF 'unwritten-rows was not ready within 1 s: public.search_items_unwritten holds 3 rows' "$tmp/out"; } ||
  fail "prepare took a copy that holds rows in search_items_unwritten, or does not name them (exit $RC): $(cat "$tmp/out")"
! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] || fail "prepare froze such a copy, marked it ready or did not run down"
pass "a copy that holds a row in search_items_unwritten at the limit stops prepare before the freeze with the count"
}

part_prepare_stored_words() {
prepare_stop_setup "$tmp/root-prepare-stored-words"
FAKE_READY_STORED_WORDS='pending:4 rows of public.search_items have a long text and no stored words' run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'stored-words was not ready within 1 s: 4 rows of public.search_items have a long text and no stored words' "$tmp/out"; } ||
  fail "prepare took a copy whose long texts lack their stored words, or does not name them (exit $RC): $(cat "$tmp/out")"
! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] || fail "prepare froze such a copy, marked it ready or did not run down"
pass "a copy whose long texts lack stored words stops prepare before the freeze with their count"
}

part_prepare_keyword_option() {
local f joins
for joins in steps steps_apart; do
  prepare_stop_setup "$tmp/root-prepare-keyword-option-$joins"
  for f in pods.json pods.role.dispatch.json; do
    jq --arg j "$joins" '(.items[].spec.containers[] | select(.name == "envoy-dispatch")).env = [{name: "DISPATCH_SEARCH_INDEX_JOINS", value: $j}]' "$fake/$f" >"$fake/$f.new" && mv -- "$fake/$f.new" "$fake/$f"
  done
  printf 'source "%s"\nKEYWORD_OPTION_SECONDS=1\nmain "$@"\n' "$cluster" >"$tmp/cluster-short-wait.sh"
  set +e
  FAKE_SEARCH_WRITE_OUT=1 FAKE_READY_COMPACTION='pending:compaction is not manual on search_items_bm25' bash "$tmp/cluster-short-wait.sh" prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" >"$tmp/out" 2>&1
  RC=$?
  set -e
  { ((RC == 1)) && grep -qF 'keyword-option was not ready within 1 s: compaction is not manual on search_items_bm25' "$tmp/out"; } ||
    fail "$joins: prepare took a copy whose worker has not set compaction on a keyword index, or does not name the index (exit $RC): $(cat "$tmp/out")"
  ! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] || fail "$joins: prepare froze such a copy, marked it ready or did not run down"
done
pass "where the copy's server runs the job that sets compaction and joins in steps, or in steps_apart, a keyword index without it at the limit stops prepare before the freeze, with the index named"
}

part_prepare_keyword_option_none() {
local run_dir
prepare_stop_setup "$tmp/root-prepare-keyword-option-none"
FAKE_READY_COMPACTION='pending:compaction is not manual on search_items_bm25' run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare waited for an option that no server of the copy sets (exit $RC): $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
jq -e '.keyword_index_option | .expected == false and .indexes == 9 and .servers > 0 and .servers_with_job == 0 and .waited_s == null and .lacking == "compaction is not manual on search_items_bm25"' "$run_dir/prepare.json" >/dev/null ||
  fail "prepare.json does not say that no server sets the option and which index lacks it: $(jq -c .keyword_index_option "$run_dir/prepare.json")"
pass "where no server of the copy runs that job, prepare waits for nothing and records so, with the indexes that lack the option"
}

part_prepare_keyword_option_writes() {
local run_dir
prepare_stop_setup "$tmp/root-prepare-keyword-option-writes"
printf 'source "%s"\nKEYWORD_OPTION_SECONDS=1\nmain "$@"\n' "$cluster" >"$tmp/cluster-short-wait.sh"
set +e
FAKE_SEARCH_WRITE_OUT=1 FAKE_READY_COMPACTION='pending:compaction is not manual on search_items_bm25' bash "$tmp/cluster-short-wait.sh" prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" >"$tmp/out" 2>&1
RC=$?
set -e
((RC == 0)) || fail "prepare waited for an option that a server which joins in its writes never sets (exit $RC): $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
jq -e '.keyword_index_option | .expected == false and .servers > 0 and .servers_with_job == .servers and .servers_in_steps == 0 and .waited_s == null and .lacking == "compaction is not manual on search_items_bm25"' "$run_dir/prepare.json" >/dev/null ||
  fail "prepare.json does not say that the servers run the job and that none joins in steps: $(jq -c .keyword_index_option "$run_dir/prepare.json")"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  RUN=joins
  pod() { jq -n --argjson set "$1" '{items: [{metadata: {name: "dispatch-a1"}, spec: {containers: [{name: "pprof"}, {name: "envoy-dispatch", env: [{name: "OTHER", value: "steps"}, ($set | select(. != null) | {name: "DISPATCH_SEARCH_INDEX_JOINS"} + .)]}]}}]}'; }
  says() {
    local want=$1 answer=$2 got
    kube_read() { printf '%s' "$answer"; }
    got=$(dispatch_pod_joins dispatch-a1 2>/dev/null) || got=unknown
    [ "$got" = "$want" ] || { echo "the cluster's answer '$answer' gives '$got', want $want"; exit 1; }
  }
  says writes "$(pod null)"
  says writes "$(pod '{"value": "writes"}')"
  says steps "$(pod '{"value": "steps"}')"
  says unknown "$(pod '{"valueFrom": {"configMapKeyRef": {"name": "other", "key": "joins"}}}')"
  says unknown '{"items": []}'
  says unknown ""
) >"$tmp/out" 2>&1 || fail "the reading of where a server joins is wrong: $(cat "$tmp/out")"
pass "where the copy's server runs that job and joins in its writes, prepare waits for nothing and records so, and a server whose setting can't be read is not guessed at"
}

part_prepare_database_setting() {
prepare_stop_setup "$tmp/root-prepare-database-setting"
FAKE_DATABASE_SETTING=0 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC != 0)) && grep -qF 'database dispatch keeps no max_parallel_maintenance_workers = 0' "$tmp/out"; } ||
  fail "prepare took a copy whose database lacks the setting that a restore loses, or does not name it (exit $RC): $(tail -n 5 "$tmp/out")"
[ "$(grep -oE 'VACUUM|CHECKPOINT|alter database dispatch set max_parallel_maintenance_workers = 0|from pg_db_role_setting' "$fake/pod-calls" | tail -n 4 | paste -sd'|')" = "VACUUM|CHECKPOINT|alter database dispatch set max_parallel_maintenance_workers = 0|from pg_db_role_setting" ] ||
  fail "prepare did not set the database once the last build and the vacuum had their workers, and then read it back: $(tail -n 6 "$fake/pod-calls")"
[ ! -s "$fake/mark-ready-runs" ] || fail "prepare marked such a copy ready"
pass "prepare gives the copy's database max_parallel_maintenance_workers = 0 after its last build and vacuum, and refuses a copy that does not keep it"
}

part_prepare_keyword_option_expected() {
prepare_stop_setup "$tmp/root-prepare-keyword-option-expected"
printf 'source "%s"\nKEYWORD_OPTION_SECONDS=1\nmain "$@"\n' "$cluster" >"$tmp/cluster-short-wait.sh"
set +e
FAKE_READY_COMPACTION='pending:compaction is not manual on search_items_bm25' bash "$tmp/cluster-short-wait.sh" prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --expect-keyword-option >"$tmp/out" 2>&1
RC=$?
set -e
{ ((RC == 1)) && grep -qF 'keyword-option was not ready within 1 s: compaction is not manual on search_items_bm25' "$tmp/out"; } ||
  fail "prepare --expect-keyword-option took a copy with a keyword index that lacks the option, or does not name the index (exit $RC): $(cat "$tmp/out")"
! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] || fail "prepare froze such a copy, marked it ready or did not run down"
pass "with --expect-keyword-option a keyword index without the option stops prepare before the freeze, though no server of the copy names the job that sets it"
}
