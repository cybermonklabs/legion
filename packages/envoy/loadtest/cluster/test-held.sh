# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets cluster, tmp, ns, fake, up_args, embed_args, replay_mix_file, restore_bucket, restore_prefix, restore_snapshot, restore_start and commit_ok

held_loads() { grep -c "/work/loadgen restore -dump " "$fake/restore-runs" || true; }

part_restore_finish() {

pod_up "$tmp/root-restore-finish" --source-size-gib 10 --claim-multiple 7
run_cluster restore --namespace "$ns" --dump-claim small-dump --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20
{ ((RC != 0)) && grep -qF -- '--dump-bucket and --dump-claim are two places of one dump' "$tmp/out"; } || fail "restore took a bucket and a claim: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster restore --namespace "$ns" --finish
{ ((RC != 0)) && grep -qF 'the database records no finished load of a dump' "$tmp/out"; } ||
  fail "restore --finish took a database no dump was loaded into: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster restore --namespace "$ns" --finish --dump-bucket "$restore_bucket"
{ ((RC != 0)) && grep -qF -- '--finish loads nothing, so it takes no --dump-bucket' "$tmp/out"; } ||
  fail "restore --finish took a dump's flag: exit $RC: $(tail -n 3 "$tmp/out")"

FAKE_RESTORE=analyze-fails FAKE_RC_FAIL_JOB=restore-finish run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20
{ ((RC != 0)) && grep -qF 'after it had loaded the dump, so only its finish is left' "$tmp/out"; } ||
  fail "a restore whose analyze failed twice did not say that only its finish is left: exit $RC: $(tail -n 4 "$tmp/out")"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster restore --namespace "$ns" --finish
((RC == 0)) || fail "restore --finish on a loaded database exited $RC: $(tail -n 5 "$tmp/out")"
[ "$(held_loads)" = 1 ] || fail "restore --finish loaded the dump again: $(cat "$fake/restore-runs")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF '/work/loadgen restore -finish -dsn-file "$f"' "$fake/runner-starts" || fail "restore --finish did not run loadgen restore -finish: $(cat "$fake/runner-starts")"
[ "$(jq -r '"\(.restore.bucket) \(.restore.snapshot) \(.restore.dump_prefix) \(.restore.build_started_at) \(.restore.size_bytes)"' "$run_dir/state.json")" = \
  "$restore_bucket $restore_snapshot $restore_prefix $restore_start 10737418240" ] || fail "restore --finish did not record the restore: $(jq -c .restore "$run_dir/state.json")"
run_cluster restore --namespace "$ns" --dump-claim small-dump --dump-prefix "$restore_prefix" --dump-stage-gib 20 --accept-dump "$restore_snapshot"
{ ((RC != 0)) && grep -qF -- '--accept-dump needs --accept-dump-reason' "$tmp/out"; } || fail "restore took an old dump with no reason: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-claim small-dump --dump-prefix "$restore_prefix" --dump-stage-gib 20 --accept-dump "$restore_snapshot" --accept-dump-reason "the first run's dump"
((RC == 0)) || fail "restore --dump-claim exited $RC: $(tail -n 5 "$tmp/out")"
{ grep -qF " sh /dump $restore_prefix 4 /stage $restore_snapshot the first run's dump" "$fake/restore-runs" &&
  jq -e --arg s "$restore_snapshot" '.restore.accept == {snapshot: $s, reason: "the first run\u0027s dump"}' "$run_dir/state.json" >/dev/null; } ||
  fail "restore did not pass the accepted dump to loadgen, or state.json does not keep it: $(tail -n 1 "$fake/restore-runs") $(jq -c .restore "$run_dir/state.json")"
{ [ "$(grep -c 'persistentVolumeClaim: {claimName: small-dump, readOnly: true}' "$fake/created.yaml")" = 1 ] && [ "$(grep -c 'gcsfuse.csi.storage.gke.io' "$fake/created.yaml")" = 1 ] &&
  [ "$(jq -c '.restore | [.claim, .bucket]' "$run_dir/state.json")" = '["small-dump",null]' ]; } || fail "restore --dump-claim did not mount the claim in place of the bucket: $(grep -n -A2 'name: dump$' "$fake/created.yaml") $(jq -c .restore "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after restore --finish exited $RC: $(cat "$tmp/out")"
pass "a restore whose analyze fails after the load ends naming its finish; restore --finish then analyzes and records the source without a second load, and refuses a database with no loaded dump and a dump's flags; restore --dump-claim mounts a claim that holds the dump in place of the bucket"
}

held_args() {
  local fimg
  fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
  HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20
    --private-projects "ACME,BETA" --github-fake sample --github-fake-image "$fimg"
    --merge-window-no-record "the test's merge window worker has no record of the day"
    --webhook-no-record "the test's day holds no delivery"
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf "${embed_args[@]}")
}

held_start() {
  bash "$cluster" tenfold "${HELD_FLAGS[@]}" "$@" >"$tmp/held-out" 2>&1 &
  HELD_PID=$!
}

held_or_ended() { compgen -G "$LOADTEST_CLUSTER_ROOT/*/held" >/dev/null || ! kill -0 "$HELD_PID" 2>/dev/null; }

held_until() {
  wait_for "tenfold to hold its copy or end" held_or_ended
  compgen -G "$LOADTEST_CLUSTER_ROOT/*/held" >/dev/null || fail "tenfold ended without a hold: $(tail -n 8 "$tmp/held-out")"
  run=$(jq -r .data.run "$fake/lock.json")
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

held_capture_cancel_check() {
  local dir=$tmp/held-capture-cancel held_capture_dir=$tmp/held-capture-cancel mode pid rc tries stat
  local -a pids=()
  mkdir -p "$dir/run/tmp" "$dir/step"
  for mode in startup following; do
    (
      # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
      source "$cluster"
      NS=$ns RUN=held-capture RUN_DIR=$held_capture_dir/run LOADTEST_TENFOLD_STEP=window
      name=$mode mix="" rate=1 sess=1 hour=peak duration=1m probe=""
      note() { :; }
      use_run() { :; }
      require_own_issuer() { :; }
      state() { printf '1\n'; }
      state_set() { :; }
      held_replicas() { :; }
      held_copy_up() { :; }
      snapshot_wait_ready() { :; }
      outbox_watch_end() { :; }
      replay_deleted_watch_cancel() { :; }
      pg_log_follow_cancel() { :; }
      hub_store_stop_say() { :; }
      dispatch_stop() { :; }
      dispatch_start() {
        printf '%s\n' "$BASHPID" >"$held_capture_dir/$mode.start"
        if [ "$mode" = startup ]; then
          (trap - EXIT HUP INT TERM; printf '%s\n' "$BASHPID" >"$held_capture_dir/$mode.child"; for ((n = 0; n < 3000; n++)); do command sleep 0.01; done) &
          wait "$!"
        fi
      }
      kube() {
        printf '%s\n' '{"items":[{"metadata":{"name":"dispatch-held","labels":{}},"status":{"podIP":"10.0.0.1","containerStatuses":[{"name":"envoy-dispatch","state":{"running":{"startedAt":"2026-12-01T12:00:00Z"}}}]}}]}'
      }
      replay_log_lines() {
        local n
        printf '%s\n' "$BASHPID" >"$held_capture_dir/$mode.follower"
        printf 'time=2026-12-01T12:00:01Z level=INFO msg="captured"\n'
        for ((n = 0; n < 3000; n++)); do
          [ ! -e "$3.stop" ] || return 0
          command sleep 0.01
        done
        return 1
      }
      replay_mix_run() {
        replay_outbox_logs_start "$mode" "$dir/step"
        : >"$dir/$mode.ready"
        local n
        for ((n = 0; n < 3000; n++)); do command sleep 0.01; done
      }
      held_step_run
    ) >"$dir/$mode.out" 2>&1 &
    pid=$!
    for ((tries = 0; tries < 300; tries++)); do
      [ -s "$dir/$mode.follower" ] && {
        if [ "$mode" = startup ]; then [ -s "$dir/$mode.child" ]; else [ -e "$dir/$mode.ready" ]; fi
      } && break
      kill -0 "$pid" 2>/dev/null || break
      command sleep 0.01
    done
    [ -s "$dir/$mode.follower" ] && {
      if [ "$mode" = startup ]; then [ -s "$dir/$mode.child" ]; else [ -e "$dir/$mode.ready" ]; fi
    } || { kill -TERM "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fail "held $mode capture did not reach interruption: $(cat "$dir/$mode.out")"; }
    pids=("$pid" "$(cat "$dir/$mode.start")" "$(cat "$dir/$mode.follower")")
    [ "$mode" != startup ] || pids+=("$(cat "$dir/$mode.child")")
    kill -TERM "$pid"
    rc=0
    wait "$pid" || rc=$?
    ((rc == 143)) || fail "interrupted held $mode exited $rc: $(cat "$dir/$mode.out")"
    all_gone "$pid" || fail "the held $mode entry process was not joined"
    for pid in "${pids[@]}"; do
      if { read -r stat <"/proc/$pid/stat"; } 2>/dev/null; then
        [[ ${stat##*) } == Z\ * ]] || fail "held $mode left process $pid running after its EXIT trap"
      fi
    done
    [ -e "$dir/run/tmp/follow-$mode-dispatch-held.done" ] ||
      fail "held $mode did not join its compressed log pipeline"
    gzip -t "$dir/step/final-metrics-dispatch-held.log" ||
      fail "held $mode left a truncated compressed log"
  done
}

part_tenfold_hold() {

local HELD_FLAGS HELD_PID bad migrate_image
held_capture_cancel_check
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-hold FAKE_FAST_SLEEP=$replay_fast_sleep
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
FAKE_MIGRATE=carries FAKE_COPY_FULL_FAIL_ONCE=1 held_start --hold-before-window --migrate-image "$migrate_image"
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
doc_of Job migrate-dispatch "$fake/jobs.yaml" | grep -qF "image: $migrate_image" ||
  fail "tenfold --migrate-image did not give the migrate Job that image: $(doc_of Job migrate-dispatch "$fake/jobs.yaml" | grep image:)"
! doc_of Deployment dispatch | grep -qF "$migrate_image" || fail "tenfold --migrate-image gave the server that image too"
[ "$(jq -c '[.steps.copy.tries, .steps.load.tries, (.steps.window == null)]' "$run_dir/state.json")" = "[2,1,true]" ] ||
  fail "state.json does not record each step's tries: $(jq -c .steps "$run_dir/state.json")"
run_cluster next --namespace "$ns" -- window low --rate-multiple 1
((RC == 0)) || fail "next -- window exited $RC: $(cat "$tmp/out")"
wait_for "the window low to end" grep -qF 'HOLD: window low ended with status' "$tmp/held-out"
grep -qF 'HOLD: window low ended with status 0' "$tmp/held-out" || fail "the window low failed: $(tail -n 5 "$tmp/held-out")"
{ grep '^replay-mix-low ' "$fake/runner-starts" | grep -qF -- '-rate-multiple 1 '; } || fail "the window low did not run at its own rate: $(grep '^replay-mix-low' "$fake/runner-starts")"
for bad in "--worker-replicas 0|is not a whole number from 1 to 99" "--db-reading a|takes no --db-reading"; do
  # shellcheck disable=SC2086 # the command's words
  run_cluster next --namespace "$ns" -- window bad ${bad%%|*}
  wait_for "the window with ${bad%%|*} to be refused" grep -qF "${bad#*|}" "$tmp/held-out"
done
run_cluster next --namespace "$ns" -- window one-pod --api-replicas 1 --worker-replicas 1 --report-note "one pod of each role"
wait_for "the window one-pod to end" grep -qF 'HOLD: window one-pod ended with status' "$tmp/held-out"
grep -qF 'HOLD: window one-pod ended with status 0' "$tmp/held-out" || fail "the window one-pod failed: $(tail -n 5 "$tmp/held-out")"
{ [ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/one-pod/layout.json")" = "[1,1]" ] && [ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/low/layout.json")" = "[2,2]" ]; } ||
  fail "the window one-pod did not run with one pod of each role after one with two: $(jq -c .deployments "$run_dir/steps/one-pod/layout.json")"
jq -e '.report_notes | index("one pod of each role")' "$run_dir/state.json" >/dev/null || fail "the window one-pod's note is not kept: $(jq -c .report_notes "$run_dir/state.json")"
run_cluster next --namespace "$ns" -- down
wait_for "the hold to refuse to lose its copy" grep -qF "HOLD: run $run stays: no snapshot holds the finished copy of run $run" "$tmp/held-out"
run_cluster down --namespace "$ns" --run "$run"
{ ((RC != 0)) && grep -qF "down: nothing was removed: no snapshot holds the finished copy of run $run" "$tmp/out" && [ -f "$fake/lock.json" ]; } ||
  fail "down removed a finished copy that no snapshot holds: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster next --namespace "$ns" -- go-on
held_ended
((RC == 0)) || fail "tenfold after its holds exited $RC: $(tail -n 8 "$tmp/held-out")"
[ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/tf/layout.json")" = "[2,2]" ] || fail "the run's own window did not run with the run's pods after the window one-pod: $(jq -c .deployments "$run_dir/steps/tf/layout.json")"
{ grep '^replay-mix-tf ' "$fake/runner-starts" | grep -qF -- '-rate-multiple 10 '; } || fail "the run's own window did not run at its rate after the window low: $(grep '^replay-mix-tf' "$fake/runner-starts")"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down after its last window"
pass "tenfold holds its copy and the lock when a step fails after the load, tries nothing by itself, repeats that step alone on next -- repeat, and with --hold-before-window waits before its window, runs a window of another name and rate and one with one pod of each role there, and goes on to its own"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-hold-end
LOADTEST_JOB_DEADLINE_SECONDS=1205 run_cluster tenfold "${HELD_FLAGS[@]}"
{ ((RC != 0)) && grep -qF 'HOLD: step copy failed' "$tmp/out" && grep -qF "this Job's deadline is 1200 s away and no command came" "$tmp/out" && [ ! -f "$fake/lock.json" ]; } ||
  fail "a hold that reached the end of its Job did not go down: exit $RC: $(tail -n 5 "$tmp/out")"
pass "a hold goes down by itself 1200 s before its Job's deadline"
}

part_tenfold_take_over() {

local HELD_FLAGS HELD_PID first before moved commit_other
commit_other=$(printf 'b%.0s' {1..40})
reset_fake
go build -o "$tmp/incluster-loadgen" ./loadtest
chmod +x "$tmp/incluster-loadgen"
go build -o "$tmp/incluster-fixturebuckets" ./internal/testnats/cmd/fixturebuckets
export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-a FAKE_FAST_SLEEP=$replay_fast_sleep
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

export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-b POD_UID=99999999-1111-2222-3333-444444444444
export "LOADTEST_CLUSTER_LOADGEN=$tmp/incluster-loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$tmp/incluster-fixturebuckets"
before=$(cat "$fake/lock.json")
FAKE_HOLDER_PHASE=Running run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first"
{ ((RC != 0)) && grep -qF 'its holder, pod test-worker-0, still runs' "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run whose holder still runs: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "${first%?}0"
{ ((RC != 0)) && grep -qF "names $first, so run ${first%?}0 holds no copy there" "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run the lock does not name: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster tenfold "${HELD_FLAGS[@]/$commit_ok/$commit_other}" --take-over "$first"
{ ((RC != 0)) && grep -qF "the copy runs Dispatch at $commit_ok, not --dispatch-commit $commit_other" "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run of another Dispatch commit: exit $RC: $(tail -n 3 "$tmp/out")"

held_start --take-over "$first" --hold-before-window
held_until
[ "$run" = "$first" ] || fail "the take-over made another run, $run"
[ "$(jq -r '.data."holder-uid"' "$fake/lock.json")" = "$POD_UID" ] || fail "the lock does not name the pod that took the run over: $(cat "$fake/lock.json")"
moved=$(grep -o 'patch job runner --type merge -p .*' "$fake/kubectl.log" | grep -oE '[0-9]+' | tail -n 1) || moved=0
((moved >= EPOCHSECONDS - $(date -u -d 2026-12-29T00:00:00Z +%s) + 43000)) || fail "the take-over left the runner Job the first Job's deadline: ${moved:-none}"
[ "$(held_loads) $(held_starts copy-multiply) $(held_starts copy-rank-make)" = "1 2 1" ] ||
  fail "the take-over did not go on at the failed multiply: $(cat "$fake/runner-starts")"
run_cluster next --namespace "$ns" -- release
held_ended
{ ((RC == 0)) && [ "$(jq -r .data.run "$fake/lock.json" 2>/dev/null)" = "$first" ]; } || fail "next -- release did not leave the run: exit $RC: $(tail -n 5 "$tmp/held-out")"

export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-c POD_UID=88888888-1111-2222-3333-444444444444
before=$(held_starts copy-multiply)
run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first"
((RC == 0)) || fail "the second take-over exited $RC: $(tail -n 8 "$tmp/out")"
{ [ "$(held_starts copy-multiply)" = "$before" ] && [ "$(held_starts replay-mix-tf)" = 1 ]; } ||
  fail "the second take-over did not run its window alone: $(cat "$fake/runner-starts")"
[ ! -f "$fake/lock.json" ] || fail "the second take-over did not run down"
pass "a tenfold ended or released while it holds a copy leaves the copy, the lock and its state.json; tenfold --take-over refuses a holder that still runs, a run the lock does not name and another Dispatch commit, changing nothing, and else goes on at the first step that did not end, with no second load"
}

part_tenfold_snapshot() {

local HELD_FLAGS HELD_PID first name line stop pg_down taken pg_up up role
reset_fake
rm -rf -- "$fake/pgdisk"
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-snapshot FAKE_FAST_SLEEP=$replay_fast_sleep
export "${pod_dsn_env[@]}"
held_args
echo list >"$fake/sweep-verbs"
FAKE_PG_UNCLEAN_ONCE=1 FAKE_SNAPSHOT_RIGHT=no held_start --snapshot-class example-delete
held_until
{ grep -qF 'HOLD: step snapshot failed' "$tmp/held-out" && grep -qF "does not give its sweep list and delete on VolumeSnapshots" "$tmp/held-out" && ! grep -qF 'scale statefulset postgres --replicas 0' "$fake/kubectl.log"; } ||
  fail "tenfold went on to a snapshot that no sweep ends: $(tail -n 5 "$tmp/held-out")"
run_cluster next --namespace "$ns" -- snapshot --snapshot-class example-delete --snapshot-ends 2026-01-01T00:00:00Z --snapshot-ends-reason "a trial"
wait_for "a snapshot whose end has passed to be refused" grep -qF 'is not an RFC3339 UTC time that is still to come' "$tmp/held-out"
wait_for "that command to end" grep -qF 'HOLD: snapshot ended with status 1' "$tmp/held-out"
run_cluster next --namespace "$ns" -- snapshot --snapshot-class example-delete --snapshot-ends 2099-01-01T00:00:00Z --snapshot-ends-reason "a trial"
wait_for "the snapshot with an end set by hand to go on" grep -qF "Postgres's log does not say that it shut down cleanly" "$tmp/held-out"
wait_for "that command to end too" grep -qzE 'HOLD: snapshot ended with status 1.*HOLD: snapshot ended with status 1' "$tmp/held-out"
grep -qF 'to be deleted by 2099-01-01T00:00:00Z with cluster.sh snapshot --delete (a trial)' "$tmp/held-out" || fail "the log does not give the end set by hand: $(tail -n 5 "$tmp/held-out")"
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

rm -rf -- "$fake/runner" "$fake/restore-runs" "$fake/runner-starts"
: >"$fake/applied.yaml"
HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" "${HELD_FLAGS[@]:$((${#up_args[@]} + 10))}")
jq '.status.readyToUse = false' "$fake/snapshot.$name.json" >"$fake/snapshot.early.json"
jq 'del(.metadata.labels)' "$fake/snapshot.$name.json" >"$fake/snapshot.other.json"
for line in "early|it is not ready to use yet" "other|it holds no label dispatch-loadtest/copy" "none|holds no such VolumeSnapshot"; do
  run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "${line%%|*}"
  { ((RC != 0)) && grep -qF "${line#*|}" "$tmp/out" && [ ! -f "$fake/lock.json" ]; } || fail "tenfold took the snapshot ${line%%|*}: exit $RC: $(tail -n 3 "$tmp/out")"
done
FAKE_PVCS="data-postgres-0" run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "$name"
{ ((RC != 0)) && grep -qF 'still holds the claim data-postgres-0 of another copy' "$tmp/out" && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --from-snapshot started beside another copy's claim: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster tenfold "${HELD_FLAGS[@]}" --from-snapshot "$name"
((RC == 0)) || fail "tenfold --from-snapshot exited $RC: $(tail -n 8 "$tmp/out")"
grep -qF "dataSource: {apiGroup: snapshot.storage.k8s.io, kind: VolumeSnapshot, name: $name}" "$fake/applied.yaml" || fail "the Postgres claim is not made from the snapshot: $(grep -n -A3 storageClassName "$fake/applied.yaml")"
grep -q '^ *storage: 20Gi$' "$fake/applied.yaml" || fail "the claim has not the snapshot's restore size, 20Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
{ [ ! -e "$fake/restore-runs" ] && [ "$(held_starts copy-multiply)" = 0 ] && [ "$(held_starts replay-mix-tf)" = 1 ]; } || fail "tenfold --from-snapshot did not run its window alone: $(cat "$fake/runner-starts")"
role=$(cat "$fake/snapshot-role")
[[ $role =~ ^alter\ role\ dispatch\ password\ \'([0-9a-f]+)\'\;$ ]] || fail "the snapshot's database was not given the run's password: $role"
! grep -qF "${BASH_REMATCH[1]}" "$fake/kubectl.log" || fail "a recorded command line holds the run's Postgres password"
pass "tenfold --from-snapshot makes the claim from a ready snapshot that cluster.sh took, at its restore size, gives its database the run's password on standard input, reads the copy's records back from the disk and runs its window with no load and no multiply; it refuses any other snapshot before it takes the lock"

run_cluster snapshot --namespace "$ns" --delete other
{ ((RC != 0)) && [ -f "$fake/snapshot.other.json" ]; } || fail "snapshot --delete took a snapshot cluster.sh did not take: exit $RC: $(cat "$tmp/out")"
run_cluster snapshot --namespace "$ns" --delete "$name"
{ ((RC == 0)) && [ ! -f "$fake/snapshot.$name.json" ]; } || fail "snapshot --delete left $name: exit $RC: $(cat "$tmp/out")"
pass "snapshot --delete deletes a snapshot that cluster.sh took and no other"
}
