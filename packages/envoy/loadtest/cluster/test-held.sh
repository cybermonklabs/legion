# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets cluster, tmp, ns, fake, up_args, embed_args, cloudsql_args, cloudsql_instance, fake_args, reuse_file, replay_mix_file, restore_bucket, restore_prefix, restore_snapshot, public_projects, agents_mix_file, after_mix_file and commit_ok

held_loads() { grep -c "/work/loadgen restore -dump " "$fake/restore-runs" || true; }

part_restore_dump_claim() {

pod_up "$tmp/root-restore-dump-claim" --source-size-gib 10 --claim-multiple 7
run_cluster restore --namespace "$ns" --dump-claim small-dump --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
{ ((RC != 0)) && grep -qF -- '--dump-bucket and --dump-claim are two places of one dump' "$tmp/out"; } || fail "restore took a bucket and a claim: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-claim small-dump --dump-prefix "$restore_prefix" --dump-key-secret projects/example/secrets/dump-key/versions/3 --dump-manifest-sha256 "$(printf 'a%.0s' {1..64})"
{ ((RC != 0)) && grep -qF 'a sealed dump is read from --dump-bucket with its key, not from --dump-claim' "$tmp/out"; } ||
  fail "restore took a sealed dump from a claim: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-claim small-dump --dump-prefix "$restore_prefix" --accept-dump "$restore_snapshot"
{ ((RC != 0)) && grep -qF -- '--accept-dump needs --accept-dump-reason' "$tmp/out"; } || fail "restore took an old dump with no reason: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -s "$fake/restore-runs" ] || fail "a refused restore loaded a dump: $(cat "$fake/restore-runs")"
run_cluster restore --namespace "$ns" --dump-claim small-dump --dump-prefix "$restore_prefix" --accept-dump "$restore_snapshot" --accept-dump-reason "the first run's dump"
((RC == 0)) || fail "restore --dump-claim exited $RC: $(tail -n 5 "$tmp/out")"
{ grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" && grep -qF -- " -accept-dump $restore_snapshot -accept-dump-reason " "$fake/restore-runs" &&
  jq -e --arg s "$restore_snapshot" '.restore.accept == {snapshot: $s, reason: "the first run\u0027s dump"}' "$run_dir/state.json" >/dev/null; } ||
  fail "restore did not pass the accepted dump to loadgen, or state.json does not keep it: $(tail -n 1 "$fake/restore-runs") $(jq -c .restore "$run_dir/state.json")"
{ [ "$(grep -c 'persistentVolumeClaim: {claimName: small-dump, readOnly: true}' "$fake/created.yaml")" = 1 ] && ! grep -q 'gcsfuse.csi.storage.gke.io' "$fake/created.yaml" &&
  [ "$(jq -c '.restore | [.claim, .bucket]' "$run_dir/state.json")" = '["small-dump",null]' ]; } || fail "restore --dump-claim did not mount the claim in place of the bucket: $(grep -n -A2 'name: dump$' "$fake/created.yaml") $(jq -c .restore "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after restore --dump-claim exited $RC: $(cat "$tmp/out")"
pass "restore --dump-claim mounts a claim that holds the dump in place of the bucket, and is refused beside a bucket, with a sealed dump's key, or with an old dump accepted for no reason; loadgen gets the accepted dump and its reason, and state.json keeps them"
}

held_args() {
  local fimg
  fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
  HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
    --private-projects none --public-projects "$public_projects" --github-fake sample --github-fake-image "$fimg"
    --merge-window-no-record "the test's merge window worker has no record of the day"
    --webhook-no-record "the test's day holds no delivery"
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf "${embed_args[@]}")
}

held_start() {
  bash "${HELD_CLUSTER:-$cluster}" tenfold "${HELD_FLAGS[@]}" "$@" >"$tmp/held-out" 2>&1 &
  HELD_PID=$!
}

held_or_ended() { compgen -G "$LOADTEST_CLUSTER_ROOT/*/held" >/dev/null || ! kill -0 "$HELD_PID" 2>/dev/null; }

held_until() {
  wait_for "tenfold to hold its copy or end" held_or_ended
  compgen -G "$LOADTEST_CLUSTER_ROOT/*/held" >/dev/null || fail "tenfold ended without a hold: $(tail -n 8 "$tmp/held-out")"
  run=$(jq -r .data.run "$fake/${LOADTEST_RUN_NAME:+$LOADTEST_RUN_NAME-}lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
}

held_ended() {
  RC=0
  wait "$HELD_PID" || RC=$?
}

held_over() {
  ! kill -0 "$HELD_PID" 2>/dev/null ||
    awk '/HOLD: the command is: /{ command = NR } /HOLD: step [^ ]+ failed /{ failed = NR } END { exit !(failed > command) }' "$tmp/held-out"
}

held_repeated() {
  wait_for "the repeated step and the steps after it to end" held_over
  ! kill -0 "$HELD_PID" 2>/dev/null || fail "tenfold's repeated step failed, or one after it: $(tail -n 8 "$tmp/held-out")"
  held_ended
}

held_starts() { grep -c "^$1 " "$fake/runner-starts" || true; }
held_started() { grep -E "^($1) " "$fake/runner-starts" || true; }

search_header_in_argv() {
  jq -se --arg name "$2" --arg header "$search_header" '[.[] | select(index($name))]
    | length > 0 and all(index("-search-header") as $i | $i != null and .[$i + 1] == $header)' "$1" >/dev/null
}

part_tenfold_hold() {

local search_header='Dispatch-Test-Arms=all of them'
local HELD_FLAGS HELD_PID bad migrate_image mark load down back held_plan=$tmp/held-plan.json
echo '{"share": 1}' >"$held_plan"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-hold FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
held_args
HELD_FLAGS+=(--layout split --api-replicas 2 --worker-replicas 2)

FAKE_RESTORE=refuse run_cluster tenfold "${HELD_FLAGS[@]}"
{ ((RC != 0)) && [ ! -f "$fake/lock.json" ] && ! grep -q 'HOLD:' "$tmp/out"; } ||
  fail "a tenfold whose dump did not load held its copy, or left the lock: exit $RC: $(tail -n 5 "$tmp/out")"
pass "tenfold takes a run whose dump did not load down, with no hold"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-hold-copy
migrate_image=ghcr.io/example/envoy@sha256:$(printf 'e%.0s' {1..64})
FAKE_COPY_FULL_FAIL_ONCE=1 held_start --hold-before-window --migrate-image "$migrate_image"
held_until
grep -qF 'HOLD: step copy failed with status 1' "$tmp/held-out" || fail "the hold does not name the failed step: $(grep -F HOLD: "$tmp/held-out")"
[ "$(held_starts copy-multiply)" = 1 ] || fail "tenfold tried the failed multiply again without a command: $(cat "$fake/runner-starts")"
for bad in "collect|'collect' is no command of a held tenfold" "repeat now|repeat takes no arguments" "window|window needs a NAME"; do
  # shellcheck disable=SC2086 # the command's words
  run_cluster next --namespace "$ns" -- ${bad%%|*}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out" && [ ! -e "$run_dir/next.json" ]; } || fail "next took '${bad%%|*}': exit $RC: $(cat "$tmp/out")"
done
run_cluster next --namespace "$ns" -- repeat
((RC == 0)) || fail "next -- repeat exited $RC: $(cat "$tmp/out")"
wait_for "the repeated copy to end and the hold before the window" grep -qF 'HOLD: the copy is ready, and --hold-before-window' "$tmp/held-out"
[ "$(held_loads) $(held_starts copy-multiply) $(held_starts copy-rank-make)" = "1 2 1" ] ||
  fail "the repeat loaded the dump or ranked the source again, or did not run the multiply again: $(cat "$fake/runner-starts")"
! grep -q '^replay-mix-tf ' "$fake/runner-starts" || fail "--hold-before-window let the window start"
{ grep -qxF "          image: $(jq -r .images.dispatch "$run_dir/state.json")" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" && ! grep -qF "$migrate_image" "$fake/jobs.yaml" &&
  jq -e --arg i "$migrate_image" '.migrate_image == $i' "$run_dir/state.json" >/dev/null; } ||
  fail "tenfold --migrate-image did not keep that image for a migrate Job that meets its limit, or ran it with none that did: $(grep -E '^  name: migrate|image:' "$fake/jobs.yaml" | tr '\n' ' ')"
[ "$(jq -c '[.steps.copy.tries, .steps.load.tries, (.steps.window == null)]' "$run_dir/state.json")" = "[2,1,true]" ] ||
  fail "state.json does not record each step's tries: $(jq -c .steps "$run_dir/state.json")"
run_cluster next --namespace "$ns" -- window low --rate-multiple 1 --search-header "$search_header"
((RC == 0)) || fail "next -- window exited $RC: $(cat "$tmp/out")"
wait_for "the window low to end" grep -qF 'HOLD: window low ended with status' "$tmp/held-out"
grep -qF 'HOLD: window low ended with status 0' "$tmp/held-out" || fail "the window low failed: $(tail -n 5 "$tmp/held-out")"
{ grep '^replay-mix-low ' "$fake/runner-starts" | grep -qF -- '-rate-multiple 1 '; } || fail "the window low did not run at its own rate: $(grep '^replay-mix-low' "$fake/runner-starts")"
search_header_in_argv "$fake/plan-argv.jsonl" "$run_dir/tmp/replay-mix-low-copy.json" ||
  fail "the window low did not have loadgen replay-plan check its --search-header before the load: $(cat "$fake/plan-argv.jsonl")"
search_header_in_argv "$fake/runner-argv.jsonl" replay-mix-low || fail "the window low did not give its --search-header to loadgen run as one argument: $(held_started replay-mix-low)"
for bad in "--worker-replicas 100|--worker-replicas '100' is not a whole number from 1 to 99" "--api-replicas 0|--api-replicas '0' is not a whole number from 1 to 99" \
  "--worker-replicas 0 --kill-at 30s|--worker-replicas 0 goes with no --kill-at" "--worker-replicas 0 --background-multiple 2|--worker-replicas 0 goes with no --background-multiple" \
  "--search-header Dispatch-Test-Arms|--search-header is not NAME=VALUE" "--search-header A=1 --search-header B=2|--search-header is given twice" \
  "--db-reading a|takes no --db-reading"; do
  # shellcheck disable=SC2086 # the command's words
  run_cluster next --namespace "$ns" -- window bad ${bad%%|*}
  wait_for "the window with ${bad%%|*} to be refused" grep -qF -- "${bad#*|}" "$tmp/held-out"
done
run_cluster next --namespace "$ns" -- window one-pod --api-replicas 1 --worker-replicas 1 --report-note "one pod of each role" \
  --schedule "$replay_schedule_file" --plan "$held_plan" --mix-change "$mix_add_one" --mix-change "$mix_add_two"
wait_for "the window one-pod to end" grep -qF 'HOLD: window one-pod ended with status' "$tmp/held-out"
grep -qF 'HOLD: window one-pod ended with status 0' "$tmp/held-out" || fail "the window one-pod failed: $(tail -n 5 "$tmp/held-out")"
{ [ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/one-pod/layout.json")" = "[1,1]" ] && [ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/low/layout.json")" = "[2,2]" ]; } ||
  fail "the window one-pod did not run with one pod of each role after one with two: $(jq -c .deployments "$run_dir/steps/one-pod/layout.json")"
grep '^replay-mix-one-pod ' "$fake/runner-starts" | grep -qF -- " -plan /work/steps/one-pod/plan/${held_plan##*/} " ||
  fail "the window one-pod did not give its --plan to loadgen run: $(held_started replay-mix-one-pod)"
[[ $(held_started replay-mix-one-pod) != *" -search-header "* ]] || fail "the window one-pod kept the search header of the window low: $(held_started replay-mix-one-pod)"
jq -e '.report_notes | index("one pod of each role")' "$run_dir/state.json" >/dev/null || fail "the window one-pod's note is not kept: $(jq -c .report_notes "$run_dir/state.json")"
mix_changes_in_argv "$fake/plan-argv.jsonl" "$run_dir/tmp/replay-mix-one-pod-copy.json" ||
  fail "next window did not give replay-plan both mix additions as two ordered arguments"
mix_changes_in_argv "$fake/runner-argv.jsonl" replay-mix-one-pod ||
  fail "next window did not give loadgen run both mix additions as two ordered arguments"
workers_since() { awk -v from="$1" 'NR > from && match($0, /scale deployment dispatch-worker --replicas [0-9]+/) { print substr($0, RSTART + 44, RLENGTH - 44) }' "$fake/kubectl.log" | tr '\n' ' '; }
mark=$(wc -l <"$fake/kubectl.log")
run_cluster next --namespace "$ns" -- window no-worker --worker-replicas 0
wait_for "the window no-worker to end" grep -qF 'HOLD: window no-worker ended with status' "$tmp/held-out"
grep -qF 'HOLD: window no-worker ended with status 0' "$tmp/held-out" || fail "the window no-worker failed: $(tail -n 5 "$tmp/held-out")"
load=$(kline_after "$mark" 'run -source mix -allow-foreign -name no-worker ')
down=$(awk -v from="$mark" 'NR > from && index($0, "scale deployment dispatch-worker --replicas 0") { at = NR } NR == load { print at; exit }' load="${load:-0}" "$fake/kubectl.log")
back=$(awk -v from="${down:-0}" 'NR > from && /scale deployment dispatch-worker --replicas [1-9]/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$load" ] && [ -n "$down" ] && [ -z "$back" ] && [[ $(workers_since "$mark") == *"2 0 "* ]]; } ||
  fail "the worker did not start for the window's checks and go to 0 before the load, to stay there (load at ${load:-none}, worker at 0 at ${down:-none}, back at ${back:-none}): $(workers_since "$mark")"
{ held_started replay-mix-no-worker | grep -qE -- ' -step-parts [^ ]*,ci_lane[, ]' && ! held_started replay-mix-no-worker | grep -qE -- ' -step-parts [^ ]*,outbox' &&
  held_started replay-mix-one-pod | grep -qE -- ' -step-parts [^ ]*,outbox[, ]' && [ ! -e "$run_dir/steps/no-worker/outbox-watch.jsonl" ]; } ||
  fail "a window with no worker read an outbox that nobody sends, or promised its part: $(held_started replay-mix-no-worker)"
{ [ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/no-worker/layout.json")" = "[2,0]" ] && [ "$(jq -c '[.deployments[].replicas]' "$run_dir/state.json")" = "[2,2]" ] &&
  jq -e '.report_notes | any(startswith("no worker ran in this window (--worker-replicas 0)"))' "$run_dir/state.json" >/dev/null; } ||
  fail "the step does not say that no worker ran in its window: $(jq -c .deployments "$run_dir/steps/no-worker/layout.json") $(jq -c .report_notes "$run_dir/state.json")"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster next --namespace "$ns" -- window invalid-change --mix-change "$mix_add_one" --mix-change 'add malformed'
wait_for "the second mix change to be refused" grep -qF -- "--mix-change 'add malformed' is not" "$tmp/held-out"
! grep -q '^replay-mix-invalid-change ' "$fake/runner-starts" || fail "a held window started with a malformed second mix change"
run_cluster next --namespace "$ns" -- down
wait_for "the hold to refuse to lose its copy" grep -qF "HOLD: run $run stays: no snapshot holds the finished copy of run $run" "$tmp/held-out"
run_cluster down --namespace "$ns" --run "$run"
{ ((RC != 0)) && grep -qF "down: nothing was removed: no snapshot holds the finished copy of run $run" "$tmp/out" && [ -f "$fake/lock.json" ]; } ||
  fail "down removed a finished copy that no snapshot holds: exit $RC: $(tail -n 3 "$tmp/out")"
: >"$fake/pods-follow-scale"
run_cluster next --namespace "$ns" -- go-on
held_repeated
((RC == 0)) || fail "tenfold after its holds exited $RC: $(tail -n 8 "$tmp/held-out")"
[ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/tf/layout.json")" = "[2,2]" ] || fail "the run's own window did not run with the run's pods after the window one-pod and the one with no worker: $(jq -c .deployments "$run_dir/steps/tf/layout.json")"
load=$(kline_after "$mark" 'run -source mix -allow-foreign -name tf ')
at_load() {
  awk -v from="$mark" -v load="${load:-0}" -v d="$1" 'NR <= from || NR >= load + 0 { next }
    index($0, "scale deployment " d " --replicas ") { n = $NF; ready = "" }
    index($0, "rollout status deployment/" d " ") { ready = " ready" }
    END { print n ready }' "$fake/kubectl.log"
}
[ "$(at_load dispatch), $(at_load dispatch-worker)" = "2 ready, 2 ready" ] ||
  fail "the window after the one with no worker did not have the run's two API pods and two workers rolled out before its load (load at ${load:-none}): dispatch $(at_load dispatch), dispatch-worker $(at_load dispatch-worker), the worker's scales $(workers_since "$mark")"
! jq -e '.report_notes | any(startswith("no worker ran"))' "$run_dir/state.json" >/dev/null || fail "the window after the one with no worker says that no worker ran: $(jq -c .report_notes "$run_dir/state.json")"
{ grep '^replay-mix-tf ' "$fake/runner-starts" | grep -qF -- '-rate-multiple 10 '; } || fail "the run's own window did not run at its rate after the window low: $(grep '^replay-mix-tf' "$fake/runner-starts")"
[ "$(grep -cF 'vacuum (analyze) public.priority_members' "$fake/kubectl.log")" = 1 ] ||
  fail "a window with other pods of the same build vacuumed the copy again: $(grep -cF 'vacuum (analyze) public.priority_members' "$fake/kubectl.log") times"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down after its last window"
pass "tenfold holds its copy and the lock when a step fails after the load, tries nothing by itself, repeats that step alone on next -- repeat, and with --hold-before-window waits before its window, runs a window of another name and rate, one with one pod of each role and its own --plan, and one with no worker, which stops before the load and is back for the next window, and goes on to its own"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-hold-end
LOADTEST_JOB_DEADLINE_SECONDS=1205 run_cluster tenfold "${HELD_FLAGS[@]}" --warmup 5m
grep -qF "the replay's 3990 s (its lists from the copy, those of a pre-window phase, its window and what --warmup adds to its default)" "$tmp/out" ||
  fail "the held copy's multiply leaves no time for the replay's lists of 3600 s and the 270 s that --warmup 5m adds to a 2 min window: $(grep -F 'the replay' "$tmp/out" | tail -n 2)"
{ ((RC != 0)) && grep -qF 'HOLD: step copy failed' "$tmp/out" && grep -qF "this Job's deadline is 1200 s away and no command came" "$tmp/out" && [ ! -f "$fake/lock.json" ]; } ||
  fail "a hold that reached the end of its Job did not go down: exit $RC: $(tail -n 5 "$tmp/out")"
pass "a hold goes down by itself 1200 s before its Job's deadline"
}

part_tenfold_hold_steps() {

local HELD_FLAGS HELD_PID judged_mix=$tmp/mix-held-judged.json judged_legion=$tmp/held-legion-utc.json step_rates=$tmp/held-step-rates.json held_plan=$tmp/held-plan.json i got want before shipped problems=""
echo '{"share": 1}' >"$held_plan"
export FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
held_args
HELD_FLAGS+=(--layout split --api-replicas 2 --worker-replicas 2)
jq '.source = {from: "2026-11-30T00:00:00Z", to: "2026-12-01T00:00:00Z"}' "$agents_mix_file" >"$judged_mix"
jq '{day, source, lines}' "$legion_sample" >"$judged_legion"
jq -n '{from: "2026-12-02T00:00:00Z", to: "2026-12-03T00:00:00Z", source: "a test", lines: 24,
  deliveries: [{event: "check_run", action: "completed", count: 24, hours: [range(24) | 1]}]}' >"$step_rates"
for ((i = 1; i < ${#HELD_FLAGS[@]}; i++)); do
  case ${HELD_FLAGS[i - 1]} in
    --mix) HELD_FLAGS[i]=$judged_mix ;;
    --legion-sample) HELD_FLAGS[i]=$judged_legion ;;
    --rate-multiple | --session-multiple) HELD_FLAGS[i]=12.5 ;;
  esac
done
reset_fake
printf '{}\n' >"$tmp/judged-items.json"
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-hold-steps
FAKE_JUDGE_INPUT_FAIL=second held_start --hold-before-window --schedule "$replay_schedule_file" --plan "$held_plan" \
  --background-multiple 2 --phase-duration 5m --embed-pending 1500 --phase-mix "$replay_mix_file" --mix-items "$tmp/judged-items.json"
held_until
grep -qF 'HOLD: the copy is ready, and --hold-before-window' "$tmp/held-out" || fail "tenfold with the judged hour's mix did not hold before its window: $(tail -n 5 "$tmp/held-out")"
run_cluster next --namespace "$ns" -- window first
wait_for "the judged hour's window to end" grep -qF 'HOLD: window first ended with status' "$tmp/held-out"
grep -qF 'HOLD: window first ended with status 0' "$tmp/held-out" || fail "the judged hour's window failed: $(tail -n 5 "$tmp/held-out")"
held_work() {
  echo "$(held_loads) $(held_starts copy-multiply) $(held_starts copy-rank-make) $(grep -cF 'vacuum (analyze) public.priority_members' "$fake/kubectl.log")"
}
held_first_files() { find "$run_dir/steps/first" "$fake/runner/work/steps/first" -type f -exec sha256sum {} + | LC_ALL=C sort; }
before=$(held_work)
shipped=$(held_first_files)
[ "$before" = "1 1 1 1" ] || problems+="before the step the run made not one load, multiply, ranking and vacuum: $before"$'\n'
{ grep -q '^first ' "$fake/job-files-names" && grep '^replay-mix-first ' "$fake/runner-starts" | grep -- ' -schedule ' | grep -- ' -mix-items ' | grep -q -- ' -plan ' && [ "$(held_starts phase-first)" = 1 ]; } ||
  problems+="the judged hour's window did not ship its files, or ran without its schedule, its plan, its items or its phase: $(held_started '(replay-mix|phase)-first')"$'\n'
run_cluster next --namespace "$ns" -- window second --mix "$after_mix_file" --rate-multiple 11 --session-multiple 11 --warmup 5m --duration 20m --webhook-rates "$step_rates" \
  --webhook-hour peak --webhook-rate-multiple 10
((RC == 0)) || fail "next -- window second exited $RC: $(cat "$tmp/out")"
wait_for "the step after the judged hour to end" grep -qF 'HOLD: window second ended with status' "$tmp/held-out"
grep -qF 'HOLD: window second ended with status 1' "$tmp/held-out" || problems+="the step whose judge's input failed ended otherwise: $(tail -n 5 "$tmp/held-out")"$'\n'
got=$(grep '^replay-mix-second ' "$fake/runner-starts") || problems+="the step after the judged hour sent no load"$'\n'
for want in " -mix /work/steps/second/${after_mix_file##*/} " " -rate-multiple 11 -session-multiple 11 -duration 20m -warmup 300s "; do
  [[ $got == *"$want"* ]] || problems+="the step after the judged hour lacks '$want': $got"$'\n'
done
[[ $(grep '^webhooks-second ' "$fake/runner-starts") == *" -mix /work/steps/second/${after_mix_file##*/} "*" -hour peak -duration 7820s -rate-multiple 10 "* ]] ||
  problems+="the step after the judged hour sent not its own day's webhooks at its --webhook-hour and --webhook-rate-multiple, for as long as its loadgen run may take, its 3600 s of lists included: $(held_started webhooks-second)"$'\n'
[[ $got != *" -schedule "* && $got != *" -plan "* && $got != *" -mix-items "* && $(held_starts phase-second) = 0 ]] || problems+="the step after the judged hour kept the run's schedule, its plan, its items or its phase: $(held_started '(replay-mix|phase)-second')"$'\n'
[ "$(held_work)" = "$before" ] || problems+="the step after the judged hour loaded, multiplied, ranked or vacuumed the copy again: $(held_work), not $before"$'\n'
{ [ "$(held_first_files)" = "$shipped" ] && ! grep -q '^second ' "$fake/job-files-names"; } || problems+="the failed step changed the judged hour's files, or shipped its own"$'\n'
# held_webhooks WORDS...: what a window after the judged hour leaves of a run's webhook flags.
held_webhooks() (
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  OPT=([webhook-rates]=run.json [webhook-hour]=peak [webhook-rate-multiple]=10)
  LOADTEST_TENFOLD_WINDOW=$(jq -nc '$ARGS.positional' --args -- third --mix "$after_mix_file" "$@")
  held_window_options
  echo "${OPT[webhook-rates]-unset} ${OPT[webhook-hour]-unset} ${OPT[webhook-rate-multiple]-unset}"
)
for want in "--webhook-rates step.json|step.json peak 10" "--webhook-hour 16 --webhook-rate-multiple 2|run.json 16 2" "--webhook-no-record none|unset unset unset"; do
  # shellcheck disable=SC2086 # the window's words
  got=$(held_webhooks ${want%%|*}) || got="exit $?"
  [ "$got" = "${want#*|}" ] || problems+="a window with ${want%%|*} leaves the run's webhook rates, hour and multiple at '$got', not '${want#*|}'"$'\n'
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
run_cluster next --namespace "$ns" -- down --discard-copy
((RC == 0)) || fail "the hold did not go on after the failed step: exit $RC: $(cat "$tmp/out")"
held_ended
[ ! -f "$fake/lock.json" ] || fail "down after the steps left the run: $(tail -n 5 "$tmp/held-out")"
pass "a held run takes the judged hour's window and then, on the same copy, a step at another hour's mix, multiple, warm-up and duration, with no restore, multiply, ranking or vacuum, and without the run's schedule, plan and phase; that step's failure leaves the first one's files, already in the Job's log, as they were, and the hold goes on"
}

# cloudsql_work: each kind of runner job, of loadgen copy call and of call on an instance or a Postgres
# pod that the run made, once, without its window's name.
cloudsql_work() {
  {
    grep -oE '^[a-z][a-z0-9-]+ ' "$fake/runner-starts" | sed -E 's/-(tfr|first|writes|searches)(-| )/\2/'
    grep -oE '/work/loadgen copy -[a-z-]+|statefulsets?[ /]postgres|postgres-0|vacuum' "$fake/kubectl.log"
    [ ! -s "$fake/scratch-sql-calls" ] || cut -d' ' -f2- "$fake/scratch-sql-calls"
  } | LC_ALL=C sort -u
}

# tenfold_held_cloudsql WORK: part_tenfold_reuse's run with --hold-before-window; WORK is the
# cloudsql_work of the same run without it.
tenfold_held_cloudsql() {
  local unheld=$1 HELD_FLAGS HELD_PID bad name end want notes="" left="as this run's earlier windows left it, with what they wrote" root=$tmp/root-tenfold-reuse-held
  HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" "${fake_args[@]}" --private-projects none --public-projects "$public_projects"
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tfr --hold-before-window)

  reset_fake
  run_cluster tenfold "${HELD_FLAGS[@]}"
  { ((RC != 0)) && grep -qF 'tenfold: --hold-before-window with --database cloudsql holds a run on a finished copy, so it needs --reuse-copy' "$tmp/out" && no_create; } ||
    fail "tenfold --database cloudsql took --hold-before-window with no finished copy: exit $RC: $(tail -n 3 "$tmp/out")"
  HELD_FLAGS+=(--reuse-copy "$reuse_file")
  for bad in "--take-over lt-earlier" --snapshot "--from-snapshot earlier" "--dump-claim small-dump"; do
    # shellcheck disable=SC2086 # the flag and its value
    run_cluster tenfold "${HELD_FLAGS[@]}" $bad
    { ((RC != 0)) && grep -qF -- '--snapshot-class and --take-over are of a copy in the Postgres pod, not of --database cloudsql' "$tmp/out" && no_create; } ||
      fail "a held tenfold on a Cloud SQL instance took $bad: exit $RC: $(tail -n 3 "$tmp/out")"
  done
  export LOADTEST_CLUSTER_ROOT=$root-foreign
  FAKE_REUSE=foreign run_cluster tenfold "${HELD_FLAGS[@]}"
  { ((RC == 1)) && grep -qF 'the finished copy did not pass its check (above), so there is none to hold' "$tmp/out" && ! grep -qF 'HOLD:' "$tmp/out" &&
    ! grep -q ' scale deployment ' "$fake/kubectl.log" && [ ! -f "$fake/lock.json" ]; } ||
    fail "tenfold held a run on a foreign copy, scaled a server on it or left the lock: exit $RC: $(tail -n 5 "$tmp/out")"
  pass "tenfold --database cloudsql takes --hold-before-window with --reuse-copy alone, refuses --take-over and every snapshot or claim flag beside it before it creates anything, and takes a run whose finished copy is refused down with no hold"

  reset_fake
  export LOADTEST_CLUSTER_ROOT=$root
  held_start
  held_until
  wait_for "the hold to say when it ends" grep -qF "HOLD: the run goes down, and the copy stays in the instance $cloudsql_instance, after 3600 s without a command" "$tmp/held-out"
  grep -qF 'HOLD: the copy is ready, and --hold-before-window' "$tmp/held-out" || fail "the hold is not the one before the window: $(grep -F HOLD: "$tmp/held-out")"
  ! grep -qE 'HOLD:.*snapshot' "$tmp/held-out" || fail "a hold on a Cloud SQL instance offers a snapshot: $(grep -F HOLD: "$tmp/held-out")"
  grep -qE " cp [^ ]*/${reuse_file##*/} [^ ]*:/work/copy/copy\.json " "$fake/kubectl.log" || fail "the finished copy's record was not put into the runner: $(grep -F /work/copy/copy.json "$fake/kubectl.log" | head -n 3)"
  for bad in "snapshot --private-projects none|run $run's Postgres is a Cloud SQL instance, which a held run does not stop, copy or snapshot, so it takes no snapshot" \
    "copy --private-projects none|run $run's Postgres is a Cloud SQL instance, which a held run does not stop, copy or snapshot, so it takes no copy" \
    "stop|'stop' is no command of a held tenfold"; do
    # shellcheck disable=SC2086 # the command's words
    run_cluster next --namespace "$ns" -- ${bad%%|*}
    { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out" && [ ! -e "$run_dir/next.json" ]; } || fail "next took '${bad%%|*}' on a Cloud SQL instance: exit $RC: $(cat "$tmp/out")"
  done
  run_cluster snapshot --namespace "$ns" --private-projects none
  { ((RC != 0)) && grep -qF "run $run's Postgres is a Cloud SQL instance, and this command takes a snapshot of the disk of the copy's Postgres pod alone" "$tmp/out"; } ||
    fail "snapshot took a run on a Cloud SQL instance: exit $RC: $(tail -n 3 "$tmp/out")"
  for name in first writes searches; do
    run_cluster next --namespace "$ns" -- window "$name" --rate-multiple 1
    ((RC == 0)) || fail "next -- window $name exited $RC: $(cat "$tmp/out")"
    wait_for "the window $name to end" grep -qF "HOLD: window $name ended with status" "$tmp/held-out"
    grep -qF "HOLD: window $name ended with status 0" "$tmp/held-out" || fail "the window $name failed: $(tail -n 5 "$tmp/held-out")"
    notes+=$(jq -c .report_notes "$run_dir/state.json")$'\n'
  done
  want=$(printf '%s\n' '[]' "[\"window writes runs on the copy $left: first\"]" "[\"window searches runs on the copy $left: first, writes\"]")
  [ "${notes%$'\n'}" = "$want" ] || fail "the report of each window does not name the windows before it on the copy: $notes"
  run_cluster next --namespace "$ns" -- go-on
  ((RC == 0)) || fail "next -- go-on exited $RC: $(cat "$tmp/out")"
  held_ended
  { ((RC == 0)) && [ "$(held_starts replay-mix-tfr)" = 1 ] && [ ! -f "$fake/lock.json" ]; } || fail "tenfold did not run its own window and down after its hold: exit $RC: $(tail -n 8 "$tmp/held-out")"
  [ "$(cloudsql_work)" = "$unheld" ] || fail "the held run's work on the instance is not that of the run without a hold: $(diff <(printf '%s\n' "$unheld") <(cloudsql_work))"
  { [ ! -e "$fake/restore-runs" ] && [ ! -e "$fake/run-state.json" ]; } || fail "a held run on a Cloud SQL instance restored a dump or kept its state for a take-over"
  pass "tenfold --database cloudsql --reuse-copy --hold-before-window holds the run on the finished copy, refuses a snapshot, a copy and a stop, runs three windows and its own on that copy, each naming the ones before it, and does to the instance what the run without a hold does"

  reset_fake
  export LOADTEST_CLUSTER_ROOT=$root-idle
  FAKE_RC_FAIL_JOB=reuse-seed-finish run_cluster_override 'HOLD_IDLE_SECONDS=1' tenfold "${HELD_FLAGS[@]}"
  { ((RC == 1)) && grep -qF 'HOLD: step start failed with status 1' "$tmp/out" &&
    grep -qF "no command came in 1 s, and the copy stays in the instance $cloudsql_instance, so the hold ends and run" "$tmp/out" && [ ! -f "$fake/lock.json" ]; } ||
    fail "a run held on a failed start did not go down once no command came: exit $RC: $(tail -n 5 "$tmp/out")"
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$root-deadline
  LOADTEST_JOB_DEADLINE_SECONDS=1201 run_cluster tenfold "${HELD_FLAGS[@]}"
  { ((RC == 1)) && grep -qF 'HOLD: the copy is ready' "$tmp/out" && grep -qF "this Job's deadline is 1200 s away and no command came, so the hold ends and run" "$tmp/out" && [ ! -f "$fake/lock.json" ]; } ||
    fail "a hold on a Cloud SQL instance did not go down before its Job's deadline: exit $RC: $(tail -n 5 "$tmp/out")"
  for end in release down TERM; do
    reset_fake
    export LOADTEST_CLUSTER_ROOT=$root-$end
    held_start
    held_until
    want=0
    if [ "$end" = TERM ]; then
      want=143
      kill -TERM "$HELD_PID"
    else
      run_cluster next --namespace "$ns" -- "$end"
      ((RC == 0)) || fail "next -- $end exited $RC: $(cat "$tmp/out")"
    fi
    held_ended
    { ((RC == want)) && grep -qF "tearing run $run down" "$tmp/held-out" && [ ! -f "$fake/lock.json" ]; } ||
      fail "a hold on a Cloud SQL instance ended by $end did not take its run down: exit $RC, not $want: $(tail -n 5 "$tmp/held-out")"
  done
  pass "a hold on a Cloud SQL instance takes its run down and leaves the copy when no command comes in time, before its Job's deadline, on next -- release, on next -- down with no --discard-copy, and on a signal"
}

part_tenfold_unindexed() {

local HELD_FLAGS HELD_PID
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-unindexed FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
held_args
FAKE_COPY_FULL_FAIL_ONCE=1 held_start --hold-before-window --unindexed-documents 3
held_until
jq -e '.unindexed_documents == 3' "$run_dir/state.json" >/dev/null || fail "tenfold --unindexed-documents 3 is not in the run's state: $(jq -c .unindexed_documents "$run_dir/state.json")"
run_cluster next --namespace "$ns" -- copy --private-projects none --public-projects "$public_projects" --multiple 10 --resume --unindexed-documents 44
((RC == 0)) || fail "next -- copy exited $RC: $(cat "$tmp/out")"
wait_for "the copy given by next to end" grep -qF 'HOLD: copy ended with status' "$tmp/held-out"
{ grep -qF 'HOLD: copy ended with status 0' "$tmp/held-out" && [[ $(seed_finish_of copy-seed-finish) == *" -unindexed-documents 44 "* ]]; } ||
  fail "next -- copy --unindexed-documents 44 failed, or its seed-finish waits for those documents: $(seed_finish_of copy-seed-finish) $(tail -n 5 "$tmp/held-out")"
run_cluster next --namespace "$ns" -- go-on
wait_for "the start step and the hold before the window" grep -qF 'HOLD: the copy is ready, and --hold-before-window' "$tmp/held-out"
{ [[ $(seed_finish_of reuse-seed-finish) == *" -unindexed-documents 44 "* ]] && jq -e '.unindexed_documents == 44' "$run_dir/state.json" >/dev/null; } ||
  fail "a later step of the held run went back to the run's first number: $(seed_finish_of reuse-seed-finish) $(jq -c .unindexed_documents "$run_dir/state.json")"
run_cluster next --namespace "$ns" -- down --discard-copy
held_ended
((RC == 0)) || fail "the held tenfold exited $RC after down: $(tail -n 5 "$tmp/held-out")"
pass "a held tenfold keeps the --unindexed-documents of its last command: next -- copy's 44 takes the place of the run's 3 in that copy and in every step after it"
}

part_tenfold_take_over() {

local HELD_FLAGS HELD_PID first before moved commit_other nats_image listener_image quota pvcs applied bus_at
commit_other=$(printf 'b%.0s' {1..40})
reset_fake
go build -o "$tmp/incluster-loadgen" ./loadtest
chmod +x "$tmp/incluster-loadgen"
go build -o "$tmp/incluster-fixturebuckets" ./internal/testnats/cmd/fixturebuckets
export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-a FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
held_args
FAKE_COPY_FULL_FAIL_ONCE=1 held_start
held_until
first=$run
kill -TERM "$HELD_PID"
held_ended
{ ((RC == 143)) && [ "$(jq -r .data.run "$fake/lock.json" 2>/dev/null)" = "$first" ]; } ||
  fail "a tenfold ended while it held its copy did not leave the lock: exit $RC: $(tail -n 5 "$tmp/held-out")"
! grep -qF 'tearing run' "$tmp/held-out" || fail "a tenfold ended while it held its copy tore it down: $(tail -n 5 "$tmp/held-out")"
pvcs=$tmp/take-over-pvcs.json quota=$tmp/take-over-quota.json
jq -n '{items: ([{metadata: {name: "data-postgres-0"}, spec: {resources: {requests: {storage: "100Gi"}}}}] +
  [range(3) | {metadata: {name: "nats-js-nats-\(.)"}, spec: {resources: {requests: {storage: "20Gi"}}}}])}' >"$pvcs"
jq '.data["state.json"] |= (@base64d | fromjson | del(.listeners, .listener_cpu, .listener_memory, .dispatch_listener_cpu, .dispatch_listener_memory) | .hub_claim_gi = 20 | .window_open = "abandoned"
    | .migrate_jobs = {"migrate-dispatch-rank": {job: "migrate-dispatch-rank", end: "Complete", seconds: 3600, log: "migrate-dispatch-rank.log"}} | tojson | @base64)' \
  "$fake/run-state.json" >"$fake/run-state.json.new" && mv -- "$fake/run-state.json.new" "$fake/run-state.json"
nats_image=registry.example.com/hub/nats@sha256:$(printf 'd%.0s' {1..64})
listener_image=registry.example.com/listener@sha256:$(printf 'e%.0s' {1..64})

export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-b POD_UID=99999999-1111-2222-3333-444444444444
export "LOADTEST_CLUSTER_LOADGEN=$tmp/incluster-loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$tmp/incluster-fixturebuckets"
before=$(cat "$fake/lock.json")
FAKE_SNAPSHOT_RIGHT=no FAKE_HOLDER_PHASE=Running run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first" --snapshot-class example-delete
grep -qF 'this identity may not create a VolumeSnapshot' "$tmp/out" || fail "a take-over with --snapshot-class did not check its right to take a snapshot: $(tail -n 3 "$tmp/out")"
{ ((RC != 0)) && grep -qF 'its holder, pod test-worker-0, still runs' "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run whose holder still runs: exit $RC: $(tail -n 3 "$tmp/out")"
other=${first%?}0
[ "$other" != "$first" ] || other=${first%?}1
run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$other"
{ ((RC != 0)) && grep -qF "names $first, so run $other holds no copy there" "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run the lock does not name: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster tenfold "${HELD_FLAGS[@]/$commit_ok/$commit_other}" --take-over "$first"
{ ((RC != 0)) && grep -qF "the copy runs Dispatch at $commit_ok, not --dispatch-commit $commit_other" "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run of another Dispatch commit: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first" --nats-image registry.example.com/hub/nats:latest
{ ((RC != 0)) && grep -qF "tenfold: --nats-image 'registry.example.com/hub/nats:latest' is not registry/repository@sha256:" "$tmp/out" &&
  [ "$(cat "$fake/lock.json")" = "$before" ]; } || fail "take-over took a NATS image with no digest, or changed the lock before refusing it: exit $RC: $(tail -n 4 "$tmp/out")"
HELD_FLAGS+=(--nats-image "$nats_image" --nats-volume 1467Gi --listener-image "$listener_image" --listener-cpu 4 --unindexed-documents 44)
export FAKE_PVCS_FILE=$pvcs FAKE_QUOTA_JSON=$quota
jq -n '{items: [{metadata: {name: "storage"}, status: {hard: {"requests.storage": "4500Gi",
  "premium-rwo.storageclass.storage.k8s.io/requests.storage": "4501Gi"}, used: {"requests.storage": "160Gi",
  "premium-rwo.storageclass.storage.k8s.io/requests.storage": "160Gi"}}}]}' >"$quota"
held_start --take-over "$first" --hold-before-window
held_until
{ grep -qF 'HOLD: step bus failed with status 1' "$tmp/held-out" && grep -qF 'do not fit quota storage' "$tmp/held-out" &&
  ! grep -q ' delete statefulset/nats ' "$fake/kubectl.log"; } ||
  fail "take-over did not hold before removing a hub whose replacement exceeds quota: $(tail -n 8 "$tmp/held-out")"
{ jq -e '.copy.migrate_jobs["migrate-dispatch-rank"] == {job: "migrate-dispatch-rank", end: "Complete", seconds: 3600, log: "copy-migrate-dispatch-rank.log", log_lost: true}' \
  "$run_dir/state.json" >/dev/null && [ ! -e "$run_dir/stage-logs/copy-migrate-dispatch-rank.log" ] &&
  grep -qF 'migrate-dispatch-rank.log went with the pod that held this run before' "$tmp/held-out"; } ||
  fail "the copy of a take-over does not keep the first holder's migrate Job without its log: $(jq -c .copy.migrate_jobs "$run_dir/state.json")"
run_cluster next --namespace "$ns" -- release
held_ended
((RC == 0)) || fail "release after quota refusal exited $RC: $(tail -n 5 "$tmp/held-out")"
jq '.items[0].status.hard["requests.storage"] = "4501Gi"' "$quota" >"$quota.new" && mv -- "$quota.new" "$quota"
applied=$(grep -c 'StatefulSet/nats' "$fake/applies-ok.log")
local before_bus_log=$(wc -l <"$fake/kubectl.log")
mkdir -p "$fake/runner/work/logs"
python3 -c 'import signal, sys, time; signal.signal(signal.SIGTERM, lambda *_: (time.sleep(10), sys.exit(0))); print("ready", flush=True); time.sleep(300)' >"$tmp/abandoned-ready" &
local abandoned_pid=$!
export FAKE_ACTIVE_CLIENT_PID=$abandoned_pid
printf '%s\n' "$abandoned_pid" >"$fake/runner/work/logs/replay-mix-abandoned.pid"
wait_for "the interrupted window's client to start" grep -q ready "$tmp/abandoned-ready"

held_start --take-over "$first" --hold-before-window
held_until
[ "$run" = "$first" ] || fail "the take-over made another run, $run"
[ "$(jq -r '.data."holder-uid"' "$fake/lock.json")" = "$POD_UID" ] || fail "the lock does not name the pod that took the run over: $(cat "$fake/lock.json")"
moved=$(grep -o 'patch job runner --type merge -p .*' "$fake/kubectl.log" | grep -oE '[0-9]+' | tail -n 1) || moved=0
((moved >= EPOCHSECONDS - $(date -u -d 2026-12-29T00:00:00Z +%s) + 43000)) || fail "the take-over left the runner Job the first Job's deadline: ${moved:-none}"
[ "$(held_loads) $(held_starts copy-multiply) $(held_starts copy-rank-make)" = "1 2 1" ] ||
  fail "the take-over did not go on at the failed multiply: $(cat "$fake/runner-starts")"
jq -e --arg i "$nats_image" --arg l "$listener_image" '.images.nats == $i and .images.listener == $l and .hub_claim_gi == 1467
  and .listeners == ["listener", "dispatch-listener"] and .listener_cpu == "4" and .dispatch_listener_memory == "1Gi" and .steps.bus.ended_at != null and .steps.start.ended_at != null
  and .steps.copy.ended_at != null and .steps.window == null and .bus_open == null' "$run_dir/state.json" >/dev/null ||
  fail "take-over held before recording its new bus and both listeners: $(jq -c '{images, hub_claim_gi, listeners, steps, bus_open}' "$run_dir/state.json")"
[[ $(seed_finish_of copy-seed-finish) == *" -unindexed-documents 44 "* ]] || fail "take-over --unindexed-documents 44 does not pass it to the copy it goes on with: $(seed_finish_of copy-seed-finish)"
grep -qF "image: $nats_image" <<<"$(doc_of StatefulSet nats)" || fail "take-over did not apply the requested NATS image"
grep -q 'storage: 1467Gi$' <<<"$(doc_of StatefulSet nats)" || fail "take-over did not apply 1467Gi hub claims"
grep -qF "image: $listener_image" <<<"$(doc_of Deployment listener)" || fail "take-over did not apply the requested listener image"
[ "$(grep -cxF '              cpu: "4"' <<<"$(doc_of Deployment listener)")" = 2 ] || fail "take-over did not apply --listener-cpu 4 to its listener"
grep -qF "image: $(jq -r .images.dispatch "$run_dir/state.json")" <<<"$(doc_of Deployment dispatch-listener)" ||
  fail "take-over did not apply dispatch-listener with Dispatch's image"
{ [ "$(grep -c ' delete statefulset/nats ' "$fake/kubectl.log")" = 1 ] &&
  [ "$(grep -c 'StatefulSet/nats' "$fake/applies-ok.log")" = "$((applied + 1))" ] &&
  jq -e '[.items[] | select(.metadata.name | startswith("nats-js-")) | .spec.resources.requests.storage] == ["1467Gi","1467Gi","1467Gi"]' "$pvcs" >/dev/null; } ||
  fail "take-over did not remove the old hub and claims before creating three 1467Gi claims"
! kill -0 "$abandoned_pid" 2>/dev/null ||
  fail "take-over replaced NATS while an interrupted window's client was still exiting"
wait "$abandoned_pid" || true
rm -f -- "$fake/runner/work/logs/replay-mix-abandoned.pid"
unset FAKE_ACTIVE_CLIENT_PID
awk -v start="$before_bus_log" 'NR > start {
    if ($0 ~ / scale deployment dispatch --replicas 0/) dispatch = 1
    if ($0 ~ / scale deployment listener --replicas 0/) listener = 1
    if ($0 ~ / scale deployment dispatch-listener --replicas 0/) dedicated = 1
    if ($0 ~ / delete statefulset\/nats /) { found = 1; if (!dispatch || !listener || !dedicated) exit 1 }
  } END { if (!found) exit 1 }' "$fake/kubectl.log" ||
  fail "take-over removed NATS before Dispatch and both listeners were stopped"
bus_at=$(jq -c .steps.bus "$run_dir/state.json")
applied=$(grep -c 'StatefulSet/nats' "$fake/applies-ok.log")
run_cluster next --namespace "$ns" -- release
held_ended
{ ((RC == 0)) && [ "$(jq -r .data.run "$fake/lock.json" 2>/dev/null)" = "$first" ]; } || fail "next -- release did not leave the run: exit $RC: $(tail -n 5 "$tmp/held-out")"
jq '.data["state.json"] |= (@base64d | fromjson | del(.steps.bus.ended_at, .steps.hold) | tojson | @base64)' \
  "$fake/run-state.json" >"$fake/run-state.json.new" && mv -- "$fake/run-state.json.new" "$fake/run-state.json"
held_start --take-over "$first" --hold-before-window
held_until
jq -e '.steps.bus.ended_at != null' "$run_dir/state.json" >/dev/null ||
  fail "take-over skipped an unfinished bus step whose image, claims and listener record already matched"
{ [ "$(grep -c ' delete statefulset/nats ' "$fake/kubectl.log")" = 1 ] &&
  [ "$(grep -c 'StatefulSet/nats' "$fake/applies-ok.log")" = "$applied" ]; } ||
  fail "resuming the unfinished listener apply replaced a matching bus"
bus_at=$(jq -c .steps.bus "$run_dir/state.json")
run_cluster next --namespace "$ns" -- release
held_ended
((RC == 0)) || fail "release after the resumed listener apply exited $RC"

export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-c POD_UID=88888888-1111-2222-3333-444444444444
before=$(held_starts copy-multiply)
run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first"
((RC == 0)) || fail "the second take-over exited $RC: $(tail -n 8 "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$first
{ [ "$(held_starts copy-multiply)" = "$before" ] && [ "$(held_starts replay-mix-tf)" = 1 ]; } ||
  fail "the second take-over did not run its window alone: $(cat "$fake/runner-starts")"
{ [ "$(jq -c .steps.bus "$run_dir/state.json")" = "$bus_at" ] &&
  [ "$(grep -c ' delete statefulset/nats ' "$fake/kubectl.log")" = 1 ] &&
  [ "$(grep -c 'StatefulSet/nats' "$fake/applies-ok.log")" = "$applied" ]; } ||
  fail "a second take-over with the recorded image, claim size and listeners ran the bus step again"
jq -e --arg i "$nats_image" --arg l "$listener_image" '.bus == {image: $i, servers: 3, claim_gib: 1467, storage_class: "premium-rwo"}
  and .listeners[0] == {name: "listener", image: $l} and .listeners[1].name == "dispatch-listener"' "$run_dir/steps/tf/layout.json" >/dev/null ||
  fail "the window's layout does not keep the bus and listeners its take-over started: $(cat "$run_dir/steps/tf/layout.json")"
[ ! -f "$fake/lock.json" ] || fail "the second take-over did not run down"
pass "take-over refuses invalid images and claims beyond quota before removal, replaces the hub and records both listeners before its hold, then skips the completed bus step on a second take-over"
unset FAKE_PVCS_FILE FAKE_QUOTA_JSON
}

part_take_over_postgres() {

local mark
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-postgres
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=tenfold NS=$ns
  set_run "$run"
  stops() { awk -v b="$mark" 'NR > b && / scale statefulset postgres --replicas 0/ { n++ } END { print n + 0 }' "$fake/kubectl.log"; }
  # refuses WHY COMMAND...: COMMAND stops and says WHY, with no clean stop recorded and no new Postgres.
  refuses() {
    local why=$1
    shift
    if ("$@") >"$tmp/out" 2>&1; then fail "the take-over went on where it should say '$why': $(cat "$tmp/out")"; fi
    grep -qF -- "$why" "$tmp/out" || fail "the take-over's stop does not say '$why': $(cat "$tmp/out")"
    jq -e '.postgres_log == null' "$STATE" >/dev/null || fail "a stop that was not clean is recorded as one: $(jq -c .postgres_log "$STATE")"
    [ "$(grep -c 'StatefulSet/postgres' "$fake/applies-ok.log")" = "$applied" ] || fail "the new Postgres was applied after '$why'"
  }
  applied=$(grep -c 'StatefulSet/postgres' "$fake/applies-ok.log")
  state_set '.steps = {load: {ended_at: "2026-12-20T09:00:00Z"}}'

  mark=$(wc -l <"$fake/kubectl.log")
  held_postgres_private
  [ "$(stops)" = 0 ] || fail "a Postgres that already logs to its private volume was stopped"

  : >"$fake/pg-old-log"
  for begun in '.copy_stages = {"rank-clone": "2026-12-20T09:20:00Z"}' '.copy_stages = null | .steps.copy.ended_at = "2026-12-20T09:20:00Z"' 'del(.steps.copy, .steps.load.ended_at)'; do
    state_set "$begun"
    held_postgres_private >"$tmp/out" 2>&1 || fail "a take-over of a copy that has begun, or whose restore has not ended, stopped: $(cat "$tmp/out")"
    { [ "$(stops)" = 0 ] && grep -qF 'and it stays, since the restore has not ended or the copy has begun to write' "$tmp/out"; } || fail "Postgres was stopped under '$begun': $(cat "$tmp/out")"
  done
  state_set '.steps.load.ended_at = "2026-12-20T09:00:00Z"'

  FAKE_PG_SESSIONS=2 refuses "2 other sessions are connected to the copy's Postgres" held_postgres_private
  [ "$(stops)" = 0 ] || fail "Postgres was stopped under two connected sessions"
  FAKE_EXEC_RAW='-c checkpoint' refuses "the checkpoint before Postgres's stop failed" held_postgres_private
  { ! grep -qF PRIVATE-5be1 "$tmp/out" && grep -qF 'PRIVATE-5be1' "$RUN_DIR/logs/private.log" && [ "$(stops)" = 0 ]; } ||
    fail "the take-over prints what its failed checkpoint said, or stopped Postgres after it: $(cat "$tmp/out")"
  FAKE_PG_UNCLEAN_ONCE=1 refuses 'did not say that Postgres shut down cleanly' held_postgres_private
  [ "$(stops)" = 1 ] || fail "Postgres was not stopped once for the unclean stop: $(stops)"

  mark=$(wc -l <"$fake/kubectl.log")
  if (
    apply_manifest() { exit 9; }
    held_postgres_private
  ) >"$tmp/out" 2>&1; then fail "a take-over that ended before its new Postgres was applied passed"; fi
  jq -e '.postgres_log | .stopped_at != null and .started_at == null' "$STATE" >/dev/null || fail "the clean stop is not kept before the new Postgres is applied: $(jq -c .postgres_log "$STATE")"
  [ "$(jq -r '.data["state.json"] | @base64d | fromjson | .postgres_log.stopped_at' "$fake/run-state.json")" = "$(jq -r .postgres_log.stopped_at "$STATE")" ] ||
    fail "the run's Secret does not hold the clean stop, so the next take-over would not know it"
  held_postgres_private >"$tmp/out" 2>&1 || fail "the take-over after an interrupted one failed: $(cat "$tmp/out")"
  { [ "$(stops)" = 1 ] && [ "$(grep -c 'StatefulSet/postgres' "$fake/applies-ok.log")" = $((applied + 1)) ] && [ ! -e "$fake/pg-old-log" ] &&
    jq -e '.postgres_log | .stopped_at != null and .started_at != null' "$STATE" >/dev/null; } ||
    fail "the interrupted take-over was not gone on with, with one stop and one new Postgres: $(jq -c .postgres_log "$STATE"): $(cat "$tmp/out")"
  awk -v b="$mark" 'NR <= b { next }
    / scale deployment dispatch --replicas 0/ { dispatch = NR }
    / -c checkpoint/ { checkpoint = NR }
    / scale statefulset postgres --replicas 0/ { down = NR }
    / apply --server-side / && down && !apply && NR > down { apply = NR }
    / delete .*(statefulset|pvc|persistentvolumeclaim)/ { deleted = 1 }
    END { exit !(dispatch && dispatch < checkpoint && checkpoint < down && down < apply && !deleted) }' "$fake/kubectl.log" ||
    fail "the take-over did not stop Dispatch, write a checkpoint, stop Postgres and then apply the new one on the same claim: $(awk -v b="$mark" 'NR > b' "$fake/kubectl.log" | grep -E ' (scale|apply|delete) |checkpoint')"
  held_postgres_private
  [ "$(stops)" = 1 ] || fail "a take-over after the new Postgres's start stopped it again"

  state_set 'del(.steps.start)'
  # shellcheck disable=SC2329 # held_step calls held_child, and run_state_keep kube, by name
  (
    held_child() { jq -r '.data["state.json"] | @base64d | fromjson | .steps.start.tries' "$fake/run-state.json" >"$tmp/kept-tries"; }
    held_step start
    state_set 'del(.steps.start.ended_at)'
    held_step start
  ) >"$tmp/out" 2>&1 || fail "a held step did not end: $(cat "$tmp/out")"
  [ "$(cat "$tmp/kept-tries")" = 2 ] || fail "the run's Secret does not hold a step's second try while the step runs: $(cat "$tmp/kept-tries")"
  state_set 'del(.steps.start.ended_at)'
  # shellcheck disable=SC2329 # held_step calls held_child, and run_state_keep kube, by name
  if (
    held_child() { : >"$tmp/step-ran"; }
    kube() { return 1; }
    held_step start
  ) >"$tmp/out" 2>&1; then fail "the end of a step whose state the cluster refused to keep passed"; fi
  [ -e "$tmp/step-ran" ] || fail "a refused write of the run's Secret at a step's start kept the step from running: $(cat "$tmp/out")"

  : >"$fake/pg-old-log"
  sed -i -E 's#(^| )Deployment/dispatch-listener( |$)#\2#' "$fake/applies-ok.log"
  jq '.data["state.json"] |= (@base64d | fromjson | del(.listeners, .postgres_log, .copy_stages, .steps.copy) | tojson | @base64)' \
    "$fake/run-state.json" >"$fake/run-state.json.new" && mv -- "$fake/run-state.json.new" "$fake/run-state.json"
  applied=$(grep -c 'StatefulSet/postgres' "$fake/applies-ok.log")
  cp -- "$LOADGEN" "$tmp/take-over-loadgen"
  cp -- "$FIXTUREBUCKETS" "$tmp/take-over-fixturebuckets"
  (
    export LOADTEST_CLUSTER_LOADGEN=$tmp/take-over-loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$tmp/take-over-fixturebuckets
    held_take_over "$run"
  ) >"$tmp/out" 2>&1 || fail "a take-over of a run with no Deployment dispatch-listener, whose Postgres it stops, failed: $(cat "$tmp/out")"
  { [ "$(grep -c 'StatefulSet/postgres' "$fake/applies-ok.log")" = $((applied + 1)) ] && grep -q 'Deployment/dispatch-listener' "$fake/applies-ok.log"; } ||
    fail "a take-over of a run with one listener did not apply dispatch-listener and the new Postgres: $(cat "$tmp/out")"
)
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "a take-over starts Postgres on the same claim with its log on a private volume after a checkpoint and a clean stop, once, and goes on after an interruption; it leaves Postgres as it is once the copy has begun or before the restore has ended, and refuses under another session or after a stop that was not clean; where the run has no Deployment dispatch-listener, it applies that one before it stops the copy"
}

part_tenfold_snapshot() {

local HELD_FLAGS HELD_PID first name line stop pg_down taken pg_up up role
reset_fake
rm -rf -- "$fake/pgdisk"
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-snapshot FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
held_args
echo list >"$fake/sweep-verbs"
FAKE_PG_UNCLEAN_ONCE=1 FAKE_SNAPSHOT_RIGHT=no held_start --snapshot-class example-delete
held_until
{ grep -qF 'HOLD: step snapshot failed' "$tmp/held-out" && grep -qF "does not give its sweep list and delete on VolumeSnapshots" "$tmp/held-out" && ! grep -qF 'scale statefulset postgres --replicas 0' "$fake/kubectl.log"; } ||
  fail "tenfold went on to a snapshot that no sweep ends: $(tail -n 5 "$tmp/held-out")"
run_cluster next --namespace "$ns" -- snapshot --private-projects none --public-projects "$public_projects" --snapshot-class example-delete --snapshot-ends 2026-01-01T00:00:00Z --snapshot-ends-reason "a trial"
wait_for "a snapshot whose end has passed to be refused" grep -qF 'is not an RFC3339 UTC time that is still to come' "$tmp/held-out"
wait_for "that command to end" grep -qF 'HOLD: snapshot ended with status 1' "$tmp/held-out"
run_cluster next --namespace "$ns" -- snapshot --private-projects none --public-projects "$public_projects" --snapshot-class example-delete --snapshot-ends 2099-01-01T00:00:00Z --snapshot-ends-reason "a trial"
wait_for "the snapshot with an end of its own to go on" grep -qF "the pod postgres-0 did not say that Postgres shut down cleanly" "$tmp/held-out"
wait_for "that command to end too" grep -qzE 'HOLD: snapshot ended with status 1.*HOLD: snapshot ended with status 1' "$tmp/held-out"
! grep -qE 'ACME|BETA' "$tmp/held-out" || fail "the log of a tenfold and of its two snapshots names a private project"
grep -qF 'sweep deletes it at 2099-01-01T00:00:00Z (a trial)' "$tmp/held-out" || fail "the log does not say that the sweep deletes the snapshot at its own end, and why: $(tail -n 5 "$tmp/held-out")"
echo list delete >"$fake/sweep-verbs"
grep -qF 'this identity may not create a VolumeSnapshot' "$tmp/held-out" || fail "tenfold did not say that the right to take a snapshot is missing: $(head -n 5 "$tmp/held-out")"
{ ! compgen -G "$fake/snapshot.*" >/dev/null; } ||
  fail "tenfold took a snapshot of a disk whose Postgres did not shut down cleanly: $(tail -n 5 "$tmp/held-out")"
first=$run name=copy-$run
line=$(wc -l <"$fake/kubectl.log")
run_cluster next --namespace "$ns" -- repeat
held_repeated
((RC == 0)) || fail "tenfold with --snapshot-class exited $RC: $(tail -n 8 "$tmp/held-out")"
[ -f "$fake/snapshot.$name.json" ] || fail "down deleted the snapshot, or none was taken"
jq -e --arg r "$first" '.spec == {volumeSnapshotClassName: "example-delete", source: {persistentVolumeClaimName: "data-postgres-0"}} and .metadata.labels["dispatch-loadtest/copy"] == $r
    and (.metadata.labels | has("dispatch-loadtest/run") | not)' "$fake/snapshot.$name.json" >/dev/null || fail "the snapshot is not of the copy's claim, or down would delete it: $(cat "$fake/snapshot.$name.json")"
after() { awk -v b="$1" -v p="$2" 'NR > b && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }
pg_down=$(after "$line" 'scale statefulset postgres --replicas 0') taken=$(awk '{ print $1 }' "$fake/snapshot-created")
stop=$(after "$line" 'scale deployment dispatch --replicas 0')
pg_up=$(after "${taken:-0}" 'scale statefulset postgres --replicas 1') up=$(after "${pg_up:-0}" 'scale deployment dispatch --replicas 1')
{ [ -n "$stop$pg_down$taken$pg_up$up" ] && ((stop < pg_down && pg_down < taken && taken < pg_up && pg_up < up)); } ||
  fail "the snapshot's order is not Dispatch down, Postgres down, snapshot, Postgres up, Dispatch up (lines ${stop:-none}, ${pg_down:-none}, ${taken:-none}, ${pg_up:-none}, ${up:-none})"
pass "tenfold --snapshot-class takes the snapshot of the finished copy's disk with Dispatch and Postgres stopped and Postgres's clean shutdown seen, holds the copy where that is not seen, starts both again for its window, and down leaves the snapshot"

# holds_mark TAR: a member of TAR, as it is or decompressed, holds the private marker.
holds_mark() {
  local member dir=$tmp/records-read
  rm -rf -- "$dir"
  mkdir -p "$dir"
  tar -C "$dir" -xf "$1"
  while IFS= read -r member; do
    if { cat -- "$member" && { gzip -dc -- "$member" 2>/dev/null || true; }; } | grep -aF PRIVATE-c0de >/dev/null; then return 0; fi
  done < <(find "$dir" -type f)
  return 1
}
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=snapshot NS=$ns RUN=$first RUN_DIR=$tmp/records STATE=$tmp/records/state.json RUNNER_POD=$runner_pod
  copy_is_ours() { :; }
  mkdir -p "$RUN_DIR/tmp" "$tmp/records-kept"
  cp -- "$fake/pgdisk/run-records.tar" "$tmp/records-kept/"
  jq -n '{run: "r", dispatch_commit: "c", restore: {snapshot: "s"}, copy_stages: {"copy-multiply": "t"},
    copy: {multiple: 7, migrate_jobs: {"migrate-dispatch": {log: "copy-migrate-dispatch.log", seconds: 3600, end: "Complete", error: "PRIVATE-c0de"}}}}' >"$STATE"
  work=$fake/runner/work
  mkdir -p "$work/copy" "$work/stage-logs"
  for file in copy/copy.json copy/copy-steps.json copy/census-2026-12-20.md copy/rank-clone.json copy/rank-copy.json copy/rank-clone.done stage-logs/postgres-copy.json; do
    [ -e "$work/$file" ] || echo '{}' >"$work/$file"
  done
  statement='LOG:  duration: 1500.000 ms  statement: update issues set title = '"'PRIVATE-c0de'"
  gzip -c <<<"$statement" >"$work/stage-logs/postgres-copy.log"
  for file in stage-logs/copy-migrate-dispatch.log stage-logs/copy-rank-clone.log stage-logs/private.log copy/rank-clone.log copy/exec.out copy/copy.json.partial; do
    echo "$statement" >"$work/$file"
  done
  snapshot_records_put
  want=$(cd "$work" && printf '%s\n' copy/copy.json copy/copy-steps.json copy/census-*.md copy/rank-*.json copy/rank-clone.done stage-logs/postgres-*.json stage-logs/run-records.json | sort)
  [ "$(tar -tf "$fake/pgdisk/run-records.tar" | sort)" = "$want" ] || fail "the disk's records are not the copy's own: $(tar -tf "$fake/pgdisk/run-records.tar" | tr '\n' ' ')"
  ! holds_mark "$fake/pgdisk/run-records.tar" || fail "a record kept on the snapshot's disk holds text of the source"
  tar -xOf "$fake/pgdisk/run-records.tar" stage-logs/run-records.json |
    jq -e '.copy.multiple == 7 and .copy.migrate_jobs["migrate-dispatch"] == {log: "copy-migrate-dispatch.log", seconds: 3600, end: "Complete"} and .restore.snapshot == "s" and .copy_stages["copy-multiply"] == "t"' >/dev/null ||
    fail "the disk's records do not keep the copy's structured record: $(tar -xOf "$fake/pgdisk/run-records.tar" stage-logs/run-records.json)"
  tar -C "$work" -cf "$tmp/records/all.tar" copy stage-logs
  holds_mark "$tmp/records/all.tar" || fail "the marker is not found in a tar that holds the runner's two directories whole"
  gzip -c <<<"$statement" >"$tmp/records/copy-log.gz"
  tar -C "$tmp/records" -cf "$tmp/records/one.tar" copy-log.gz
  holds_mark "$tmp/records/one.tar" || fail "the marker is not found in a compressed log"
  mv -- "$tmp/records-kept/run-records.tar" "$fake/pgdisk/run-records.tar"
)
{ ! tar -tf "$fake/pgdisk/run-records.tar" | grep -qE '\.log$' && tar -tf "$fake/pgdisk/run-records.tar" | grep -qx 'stage-logs/postgres-copy.json'; } ||
  fail "tenfold's own snapshot keeps a log, or not the copy stage's span: $(tar -tf "$fake/pgdisk/run-records.tar" | tr '\n' ' ')"
pass "the records kept on the snapshot's disk are the copy's record, stages, census, rankings and each stage's span, and no log or other file of the runner, whose private text the same reading finds in a tar of the whole directories"

rm -rf -- "$fake/runner" "$fake/restore-runs" "$fake/runner-starts"
: >"$fake/applied.yaml"
HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" "${HELD_FLAGS[@]:$((${#up_args[@]} + 6))}")
jq '.status.readyToUse = false' "$fake/snapshot.$name.json" >"$fake/snapshot.early.json"
jq 'del(.metadata.labels)' "$fake/snapshot.$name.json" >"$fake/snapshot.other.json"
for line in "early|it is not ready to use yet" "other|it holds no label dispatch-loadtest/copy" "none|holds no such VolumeSnapshot"; do
  run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "${line%%|*}"
  { ((RC != 0)) && grep -qF "${line#*|}" "$tmp/out" && [ ! -f "$fake/lock.json" ]; } || fail "tenfold took the snapshot ${line%%|*}: exit $RC: $(tail -n 3 "$tmp/out")"
done
FAKE_PVCS="data-postgres-0" run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "$name"
{ ((RC != 0)) && grep -qF 'still holds the claim data-postgres-0 of another copy' "$tmp/out" && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --from-snapshot started beside another copy's claim: exit $RC: $(tail -n 3 "$tmp/out")"
local migrate_image mark failed fallback again loads at_limit='migrate: decisions-phase-1: read the ask rows their marker does not mark: ERROR: canceling statement due to statement timeout (SQLSTATE 57014)'
migrate_image=ghcr.io/example/envoy@sha256:$(printf 'e%.0s' {1..64})
mark=$(wc -l <"$fake/kubectl.log")
FAKE_COPY_PROBES=1 FAKE_MIGRATE=carries FAKE_MIGRATE_FAIL=$at_limit FAKE_MIGRATE_FAIL_JOBS=migrate-dispatch \
  run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "$name" --migrate-image "$migrate_image"
((RC == 0)) || fail "tenfold --from-snapshot exited $RC: $(tail -n 8 "$tmp/out")"
failed=$(job_event poll migrate-dispatch "$mark" Failed)
fallback=$(job_event poll migrate-image-dispatch "$mark" Complete)
again=$(job_event poll migrate-again-dispatch "$mark" Complete)
{ [ -n "$failed" ] && [ -n "$fallback" ] && [ -n "$again" ] && ((failed < fallback && fallback < again)); } ||
  fail "a start from a snapshot whose migrate Job met the object read's limit did not run --migrate-image and then its own image again (failed ${failed:-none}, fallback ${fallback:-none}, again ${again:-none})"
grep -qF "dataSource: {apiGroup: snapshot.storage.k8s.io, kind: VolumeSnapshot, name: $name}" "$fake/applied.yaml" || fail "the Postgres claim is not made from the snapshot: $(grep -n -A3 storageClassName "$fake/applied.yaml")"
grep -q '^ *storage: 20Gi$' "$fake/applied.yaml" || fail "the claim has not the snapshot's restore size, 20Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
# After --migrate-image the restore's pod reads the fill's state, so its runs hold that SQL and no dump's load.
loads=$(grep -cE '/work/loadgen restore | sh /dump ' "$fake/restore-runs") || true
{ [ "$loads" = 0 ] && [ "$(held_starts copy-multiply)" = 0 ] && [ "$(held_starts replay-mix-tf)" = 1 ]; } || fail "tenfold --from-snapshot did not run its window alone: $(cat "$fake/restore-runs" 2>/dev/null) $(cat "$fake/runner-starts")"
[ "$(held_starts copy-probe)" = 0 ] || fail "tenfold --from-snapshot wrote the probe projects again on a copy whose record names them: $(cat "$fake/runner-starts")"
role=$(sed -n 1p "$fake/snapshot-sql")
[[ $role =~ ^alter\ role\ dispatch\ password\ \'([0-9a-f]+)\'\;$ ]] || fail "the snapshot's database was not given the run's password: $role"
! grep -qF "${BASH_REMATCH[1]}" "$fake/kubectl.log" || fail "a recorded command line holds the run's Postgres password"
! grep -q 'meaning_vectors_fill' "$fake/snapshot-sql" || fail "tenfold --from-snapshot held the fill of meaning_vectors with no --hold-meaning-fill: $(cat "$fake/snapshot-sql")"
pass "tenfold --from-snapshot makes the claim from a ready snapshot that cluster.sh took, at its restore size, gives its database the run's password on standard input, reads the copy's records back from the disk, runs --migrate-image where its own migrate Job met the object read's limit, and runs its window with no load and no multiply; it refuses any other snapshot before it takes the lock"

HELD_CLUSTER=$tmp/cluster-override.sh CLUSTER_TEST_OVERRIDE='HOLD_IDLE_SECONDS=1 HOLD_POLL_SECONDS=1' FAKE_MIGRATE=carries FAKE_MIGRATE_FAIL=$at_limit FAKE_MIGRATE_FAIL_JOBS=migrate-dispatch \
  held_start --from-snapshot "$name" --hold-before-window
held_until
"$real_sleep" 3
{ kill -0 "$HELD_PID" 2>/dev/null && ! grep -qF 'no command came' "$tmp/held-out"; } ||
  fail "a hold on a copy from an earlier run's snapshot took its run down after an hour without a command: $(tail -n 3 "$tmp/held-out")"
grep -qF 'HOLD: step start failed with status 1' "$tmp/held-out" || fail "a start from a snapshot whose migrate Job failed is not held: $(tail -n 5 "$tmp/held-out")"
run_cluster next --namespace "$ns" -- go-on
wait_for "the failed step to be passed over and the hold before the window, or the end" grep -qE 'HOLD: the copy is ready, and --hold-before-window|exiting with status' "$tmp/held-out"
grep -qF 'HOLD: the copy is ready, and --hold-before-window' "$tmp/held-out" || fail "go-on over a failed step ended the held run: $(tail -n 5 "$tmp/held-out")"
jq -e '.steps.start | .passed_over and .ended_at != null' "$run_dir/state.json" >/dev/null || fail "state.json does not say that the step start was passed over: $(jq -c .steps.start "$run_dir/state.json")"
run_cluster next --namespace "$ns" -- down --discard-copy
held_ended
pass "go-on passes over a failed step: the run keeps its hold, and its record says so"

run_cluster snapshot --namespace "$ns" --delete other
{ ((RC != 0)) && [ -f "$fake/snapshot.other.json" ]; } || fail "snapshot --delete took a snapshot cluster.sh did not take: exit $RC: $(cat "$tmp/out")"
run_cluster snapshot --namespace "$ns" --delete "$name"
{ ((RC == 0)) && [ ! -f "$fake/snapshot.$name.json" ]; } || fail "snapshot --delete left $name: exit $RC: $(cat "$tmp/out")"
pass "snapshot --delete deletes a snapshot that cluster.sh took and no other"
}

part_named_tenfold() {

local HELD_FLAGS HELD_PID name other_lock first
reset_fake
rm -rf -- "$fake/pgdisk"
export LOADTEST_CLUSTER_ROOT=$tmp/root-named-tenfold FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
write_lock "$other_run" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
other_lock=$(cat "$fake/lock.json")
held_args
export LOADTEST_RUN_NAME=own7 DSN_HOST=own7-postgres.$ns.svc
run_cluster tenfold "${HELD_FLAGS[@]}" --snapshot-class example-delete
((RC == 0)) || fail "tenfold of own7 with its database in the cluster, beside another run's lock, exited $RC: $(tail -n 8 "$tmp/out")"
first=$(jq -r '.metadata.labels["dispatch-loadtest/copy"]' "$fake"/snapshot.copy-*.json) name=copy-$first
[ "$(grep -F '"persistentVolumeClaimName": ' "$fake/named.yaml" | tr -d ' ')" = '"persistentVolumeClaimName":"own7-data-own7-postgres-0"' ] ||
  fail "tenfold of own7 did not take one snapshot, of its own claim: $(grep -F '"persistentVolumeClaimName": ' "$fake/named.yaml")"
named_postgres_holds own7 tenfold
named_calls_hold tenfold
{ [ "$(cat "$fake/lock.json")" = "$other_lock" ] && [ ! -f "$fake/own7-lock.json" ] && [ -f "$fake/own7-run-state.json" ] && [ ! -e "$fake/run-state.json" ]; } ||
  fail "own7's tenfold changed the other run's lock, left its own, or kept its state under a name that every run shares"
pass "a named tenfold on a dump loads, copies, takes the snapshot of its own claim, runs its window and goes down beside another run's lock, naming only its own Postgres"

rm -rf -- "$fake/runner" "$fake/restore-runs" "$fake/runner-starts" "$fake/named.yaml"
: >"$fake/applied.yaml"
: >"$fake/kubectl.log"
export LOADTEST_RUN_NAME=own8 DSN_HOST=own8-postgres.$ns.svc
HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" "${HELD_FLAGS[@]:$((${#up_args[@]} + 6))}")
FAKE_PVCS="data-postgres-0 own7-data-own7-postgres-0" run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "$name"
((RC == 0)) || fail "tenfold --from-snapshot of own8 beside the claims of two other copies exited $RC: $(tail -n 8 "$tmp/out")"
grep -qF "dataSource: {apiGroup: snapshot.storage.k8s.io, kind: VolumeSnapshot, name: $name}" "$fake/named.yaml" || fail "own8's claim is not made from the snapshot"
named_postgres_holds own8 "tenfold --from-snapshot"
named_calls_hold "tenfold --from-snapshot" own8
[ "$(cat "$fake/lock.json")" = "$other_lock" ] || fail "own8's tenfold changed the other run's lock"
FAKE_PVCS="own8-data-own8-postgres-0" run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "$name"
{ ((RC != 0)) && grep -qF 'still holds the claim own8-data-own8-postgres-0 of another copy' "$tmp/out"; } || fail "own8 started on a claim of its own name that an earlier copy left: exit $RC: $(tail -n 3 "$tmp/out")"
unset LOADTEST_RUN_NAME
pass "a second named tenfold starts from a clone of the first one's snapshot beside the claims of two other copies, naming only its own objects, and is still refused where a claim of its own name stands"
}

part_tenfold_copy_record() {

local HELD_FLAGS base bad flags record=$tmp/outside-copy.json records=$tmp/outside-records started
reset_fake
rm -rf -- "$fake/pgdisk"
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-copy-record FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
export "${pod_dsn_env[@]}"
held_args
base=("${up_args[@]}" --dispatch-commit "$commit_ok" "${HELD_FLAGS[@]:$((${#up_args[@]} + 6))}")
HELD_FLAGS=("${base[@]}" --from-snapshot outside)
jq -n '{metadata: {name: "outside", labels: {"dispatch-loadtest/copy": "outside"}},
  status: {creationTime: "2026-12-20T11:00:00Z", readyToUse: true, restoreSize: "20Gi"}}' >"$fake/snapshot.outside.json"
jq -n '{schema: 1, copy_id: "outside", multiple: 1, finished_at: "2026-12-20T10:00:00Z",
  source: {kind: "dump", snapshot_time: "2026-12-19T03:00:00Z", build_started_at: "2026-12-19T04:00:00Z", dump_prefix: "dumps/earlier/"}}' >"$record"
jq 'del(.source)' "$record" >"$record.sourceless"
jq '. + {project_spans: [{project: "ACME"}, {project: "ZULU"}]}' "$record" >"$record.closed"

run_cluster tenfold "${base[@]}" --copy-record "$record" --tree-fill-wait 1h
{ ((RC != 0)) && grep -qF -- '--copy-record and --hold-meaning-fill are of a copy that --from-snapshot starts from' "$tmp/out"; } ||
  fail "tenfold took --copy-record with no --from-snapshot: exit $RC: $(tail -n 3 "$tmp/out")"
for bad in "$record|the copy's record $record names no ready_at" "$record.sourceless --tree-fill-wait 1h|is not the copy.json of a finished copy" \
  "$record.closed --tree-fill-wait 1h|that are not public in production: 1"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${HELD_FLAGS[@]}" --copy-record "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold took --copy-record ${flags[*]}: exit $RC: $(tail -n 3 "$tmp/out")"
done
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold created something or took the lock before it refused a --copy-record"
pass "tenfold refuses --copy-record with no --from-snapshot, a file that is no finished copy's record, a record with a project that is not public, and one that names no ready time with no --tree-fill-wait, before it creates anything"

mkdir -p "$records/copy" "$records/stage-logs"
cp -- "$record" "$records/copy/copy.json"
echo '{"restore": {"snapshot": "2026-12-19T03:00:00Z", "dump_prefix": "dumps/earlier/"}, "copy": {"multiple": 1}, "copy_stages": {}}' >"$records/stage-logs/run-records.json"
for bad in "|the snapshot's disk holds no /var/lib/postgresql/copy/run-records.tar" "|run-records-copy.json names no ready_at" \
  "--tree-fill-wait 1h --hold-meaning-fill|seed-finish waits for the fill of meaning_vectors on such a copy"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${HELD_FLAGS[@]}" ${flags[@]+"${flags[@]}"}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out" && ! grep -q ' scale deployment dispatch --replicas 1' "$fake/kubectl.log" && [ ! -f "$fake/lock.json" ]; } ||
    fail "tenfold --from-snapshot ${flags[*]} did not end before a server starts with '${bad#*|}': exit $RC: $(tail -n 4 "$tmp/out")"
  mkdir -p "$fake/pgdisk"
  tar -C "$records" -cf "$fake/pgdisk/run-records.tar" copy stage-logs
done
rm -rf -- "$fake/pgdisk"
pass "tenfold --from-snapshot names the records that the snapshot's disk does not hold, a record of theirs that names no ready time with no --tree-fill-wait, and a hold of the meaning_vectors fill on a copy that its own image migrated, each before a server starts"

export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-copy-record-run
rm -f -- "$fake/runner-starts" "$fake/snapshot-sql"
: >"$fake/kubectl.log"
run_cluster tenfold "${HELD_FLAGS[@]}" --copy-record "$record" --tree-fill-wait 1h --hold-meaning-fill
((RC == 0)) || fail "tenfold --from-snapshot --copy-record exited $RC: $(tail -n 8 "$tmp/out")"
grep -qE " cp [^ ]*/${record##*/} [^ ]*:/work/copy/copy\.json " "$fake/kubectl.log" || fail "the record was not put into the runner: $(grep -F /work/copy/copy.json "$fake/kubectl.log" | head -n 3)"
jq -e '.restore == {kind: "dump", snapshot: "2026-12-19T03:00:00Z", build_started_at: "2026-12-19T04:00:00Z", restored_at: null} and .copy.multiple == 1 and .snapshot == {name: "outside", ready: true}' \
  "$LOADTEST_CLUSTER_ROOT"/*/state.json >/dev/null || fail "the run's state does not hold the copy of --copy-record: $(jq -c '{restore, copy, snapshot}' "$LOADTEST_CLUSTER_ROOT"/*/state.json)"
pass "tenfold --from-snapshot --copy-record runs its window on a snapshot whose disk holds no records, from the copy.json that it is given"

started=$(grep -oE '^(copy-probe|reuse-seed-finish|replay-mix-tf) ' "$fake/runner-starts" | awk '!seen[$1]++ { printf "%s ", $1 }')
[ "$started" = "copy-probe reuse-seed-finish replay-mix-tf " ] || fail "the probe projects of a copy whose record names none were not written before seed-finish and the window: $started"
pass "a run from a snapshot writes the probe projects itself, before seed-finish, where the copy's record names none"

[ "$(grep -c 'insert into public.server_build_announcements ' "$fake/snapshot-sql")" = 1 ] || fail "the run did not write the row of server_build_announcements once: $(cat "$fake/snapshot-sql")"
grep -qF 'update public.meaning_vectors_fill set paused = true where not done and not paused' "$fake/snapshot-sql" || fail "--hold-meaning-fill did not hold the fill: $(cat "$fake/snapshot-sql")"
jq -e '.meaning_fill_held and (.report_notes | length == 1 and (.[0] | startswith("the fill of meaning_vectors was held")))' "$LOADTEST_CLUSTER_ROOT"/*/state.json >/dev/null ||
  fail "the run's report does not say that the fill of meaning_vectors was held: $(jq -c '{meaning_fill_held, report_notes}' "$LOADTEST_CLUSTER_ROOT"/*/state.json)"
pass "a run from a snapshot writes the row of server_build_announcements, and with --hold-meaning-fill holds the fill of meaning_vectors and says so in its report"
}

# held_identity_controls WHAT COMMAND...: COMMAND is refused on a copy with a project that turned
# private and on one that other rules scrubbed, each before it scales a server.
held_identity_controls() {
  local what=$1
  shift
  export FAKE_COPY_PROJECTS=ACME,BETA
  FAKE_COPY_PROJECTS=ACME,BETA,ZULU identity_refused "$what, with a project that turned private," 'not public in production, as read at' "$@"
  FAKE_SCRUB_RULES_CHANGED=1 identity_refused "$what, on a copy that other rules scrubbed," 'other privacy rules' "$@"
}

part_scrub_identity_resume() {

local resume
reuse_up "$tmp/root-scrub-identity-resume"
: >"$fake/rank-clone-done"
identity_state '.copy_stages = {"copy-multiply": "2026-12-20T10:00:00Z"}'
resume=(copy --namespace "$ns" "${copy_args[@]}" --resume)
held_identity_controls "copy --resume after a finished multiply" "${resume[@]}"
run_cluster "${resume[@]}"
{ ((RC == 0)) && [ "$(held_starts copy-multiply)" = 0 ] && [ -s "$fake/reuse-checks" ]; } ||
  fail "copy --resume after a finished multiply, with every project of the copy public, exited $RC, multiplied again, or did not check the copy: $(tail -n 4 "$tmp/out")"
pass "copy --resume after a finished multiply is refused with a project that turned private or other rules before it scales a server, and goes on once every project of the copy is public"

identity_state '.copy_stages = {}'
# shellcheck disable=SC2016 # expanded by the command under test
FAKE_COPY_PROJECTS=ACME,BETA,ZULU run_cluster_override 'runner_runs() { [ "$1" = copy-multiply ]; }' "${resume[@]}"
{ ((RC == 1)) && grep -qF 'copy-multiply' "$fake/kubectl.log" && grep -qsF 'not public in production, as read at' "$tmp/out" "$run_dir/logs/private.log" && [ "$(held_starts copy-multiply)" = 0 ] &&
  [ "$(grep -c 'scale deployment dispatch --replicas 1' "$fake/kubectl.log")" = 1 ]; } ||
  fail "copy --resume that waited for the multiply of a copy with a project that turned private exited $RC or started Dispatch: $(tail -n 4 "$tmp/out")"
pass "copy --resume that joins the multiply of a copy with a project that turned private is refused before Dispatch starts"
}

part_scrub_identity_held() {

local HELD_FLAGS
pod_up "$tmp/root-scrub-identity-held" --source-size-gib 10 --claim-multiple 7
held_args
identity_state '.copy_up = true'
export LOADTEST_TENFOLD_STEP=start
held_identity_controls "a tenfold's step on a copy whose Dispatch runs" tenfold "${HELD_FLAGS[@]}"
own=$(wc -l <"$fake/kubectl.log")
run_cluster tenfold "${HELD_FLAGS[@]}"
{ ((RC == 0)) && [ -z "$(kube_after "$own" ' scale deployment ')" ]; } ||
  fail "a tenfold's step on a copy whose Dispatch runs, with every project of the copy public, exited $RC or started it again: $(tail -n 4 "$tmp/out")"
pass "a tenfold's step on a copy whose Dispatch runs is refused with a project that turned private or other rules, and leaves that Dispatch as it is once every project of the copy is public"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  held_child() { return 1; }
  # shellcheck disable=SC2034 # the sourced cluster.sh reads it
  NS=$ns
  held_command "" snapshot --private-projects "ACME, BETA" --name identity
) >"$tmp/out" 2>&1 || true
{ grep -qF 'HOLD: the command is: snapshot --private-projects (not printed) --name identity' "$tmp/out" && ! grep -qE 'ACME|BETA' "$tmp/out"; } ||
  fail "a held tenfold's log does not give the command without its private projects"
pass "a held tenfold's log gives a command without its private projects"
}

part_scrub_identity_snapshot() {

local take
pod_up "$tmp/root-scrub-identity-snapshot" --source-size-gib 10 --claim-multiple 7
identity_state '.restore = {snapshot: "2026-12-19T03:00:00Z"}'
take=(snapshot --namespace "$ns" --name identity)
identity_refused "snapshot with no --private-projects" 'snapshot: --private-projects none is required' "${take[@]}"
identity_refused "snapshot with no list of the public projects" 'snapshot: --public-projects FILE is required on production' "${take[@]}" --private-projects none
take+=(--private-projects none --public-projects "$public_projects")
held_identity_controls "snapshot" "${take[@]}"
: >"$fake/rank-database"
identity_refused "snapshot beside the ranking copy" 'the unscrubbed ranking copy dispatch_rank still stands' "${take[@]}"
rm -- "$fake/rank-database"
: >"$fake/rank-deployment"
identity_refused "snapshot beside the ranking's server" "the ranking's Deployment dispatch-rank still stands" "${take[@]}"
rm -- "$fake/rank-deployment"
FAKE_EXEC_RAW="datname = 'dispatch_rank'" identity_refused "snapshot that cannot read the databases" 'reading whether dispatch_rank is gone failed' "${take[@]}"
[ ! -e "$fake/snapshot.identity.json" ] || fail "a refused snapshot was taken"
run_cluster "${take[@]}"
{ ((RC == 0)) && [ -f "$fake/snapshot.identity.json" ]; } || fail "snapshot with every project of the copy public exited $RC or took none: $(tail -n 4 "$tmp/out")"
pass "snapshot is refused with no --private-projects, no list of the public projects, a project that turned private, other rules, or the ranking's database or server still there, before it stops the copy, and is taken once every project of the copy is public"
}

part_scrub_identity_from_snapshot() {

local HELD_FLAGS from records=$tmp/snapshot-records
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-scrub-identity-from-snapshot FAKE_FAST_SLEEP=$replay_fast_sleep LOADTEST_JOB_DEADLINE_SECONDS=1201
export "${pod_dsn_env[@]}"
held_args
from=(tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --from-snapshot identity "${HELD_FLAGS[@]:$((${#up_args[@]} + 10))}")
mkdir -p "$records/stage-logs" "$records/copy" "$fake/pgdisk"
echo '{"ready_at": "2026-12-20T10:30:00Z"}' >"$records/copy/copy.json"
jq -n '{restore: {snapshot: "2026-12-19T03:00:00Z"}, copy: {multiple: 7}, copy_stages: {"copy-multiply": "2026-12-20T10:00:00Z"}}' >"$records/stage-logs/run-records.json"
jq -n '{metadata: {name: "identity", labels: {"dispatch-loadtest/copy": "lt-earlier"}},
  status: {creationTime: "2026-12-20T11:00:00Z", readyToUse: true, restoreSize: "20Gi"}}' >"$fake/snapshot.identity.json"
tar -C "$records" -cf "$fake/pgdisk/run-records.tar" copy stage-logs
identity_refused "tenfold --from-snapshot with no --private-projects" 'tenfold: --private-projects none is required' "${from[@]}"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --from-snapshot with no --private-projects created something or took the lock"
from+=(--private-projects none --public-projects "$public_projects")
held_identity_controls "tenfold --from-snapshot" "${from[@]}"
! grep -qF 'loadgen copy: copy was scrubbed' "$tmp/out" || fail "tenfold --from-snapshot prints what loadgen said of a copy that came from a dump: $(grep -F 'loadgen copy:' "$tmp/out")"
grep -qF 'HOLD: step start failed with status 1' "$tmp/out" || fail "tenfold --from-snapshot does not name the step that refused the copy: $(grep -F HOLD: "$tmp/out")"
FAKE_COPY_FILE_SEARCH=all FAKE_BUILD_SETTINGS=DISPATCH_FILE_SEARCH run_cluster "${from[@]}" --hold-before-window
{ grep -qF 'HOLD: the copy is ready' "$tmp/out" && [ -s "$fake/reuse-checks" ]; } || fail "tenfold --from-snapshot with every project of the copy public was not held before its window: $(tail -n 4 "$tmp/out")"
in_order "file-search=$(kline 'set env deployment/dispatch DISPATCH_FILE_SEARCH=all')" "serves=$(kline 'scale deployment dispatch --replicas 1')"
pass "tenfold --from-snapshot is refused with no --private-projects before it creates anything and with a project that turned private or other rules before it scales a server, and starts the copy once every project of it is public, its servers with DISPATCH_FILE_SEARCH=all where the copy's record has file_search all"
}

part_scrub_identity_take_over() {

local HELD_FLAGS first take
pod_up "$tmp/root-scrub-identity-take-over" --source-size-gib 10 --claim-multiple 7
first=$run
identity_state '.copy_up = true | .steps = (["load", "copy", "start"] | map({key: ., value: {ended_at: "2026-12-20T10:00:00Z"}}) | from_entries)'
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads it
  CMD=tenfold NS=$ns
  set_run "$first"
  run_state_keep
)
go build -o "$tmp/incluster-loadgen" ./loadtest
chmod +x "$tmp/incluster-loadgen"
go build -o "$tmp/incluster-fixturebuckets" ./internal/testnats/cmd/fixturebuckets
export "LOADTEST_CLUSTER_LOADGEN=$tmp/incluster-loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$tmp/incluster-fixturebuckets"
export POD_UID=99999999-1111-2222-3333-444444444444 FAKE_FAST_SLEEP=$replay_fast_sleep
held_args
take=(tenfold "${HELD_FLAGS[@]}" --take-over "$first" --hold-before-window)
export LOADTEST_JOB_DEADLINE_SECONDS=1201
held_identity_controls "a take-over of a finished copy" "${take[@]}"
[ "$(jq -r .data.run "$fake/lock.json")" = "$first" ] || fail "a refused take-over gave the copy up: $(cat "$fake/lock.json")"
run_cluster "${take[@]}"
{ grep -qF 'HOLD: the copy is ready' "$tmp/out" && [ -s "$fake/reuse-checks" ]; } || fail "a take-over with every project of the copy public was not held before its window: $(tail -n 4 "$tmp/out")"
pass "a take-over of a finished copy is refused with a project that turned private or other rules before it scales a server and keeps the copy, and takes it once every project of the copy is public"
}
