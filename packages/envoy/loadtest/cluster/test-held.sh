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
    --private-projects "ACME,BETA" --public-projects "$public_projects" --github-fake sample --github-fake-image "$fimg"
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

part_tenfold_hold() {

local HELD_FLAGS HELD_PID bad migrate_image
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
{ grep -qxF "          image: $(jq -r .images.dispatch "$run_dir/state.json")" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" && ! grep -qF "$migrate_image" "$fake/jobs.yaml" &&
  jq -e --arg i "$migrate_image" '.migrate_image == $i' "$run_dir/state.json" >/dev/null; } ||
  fail "tenfold --migrate-image did not keep that image for a migrate Job that meets its limit, or ran it with none that did: $(grep -E '^  name: migrate|image:' "$fake/jobs.yaml" | tr '\n' ' ')"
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
run_cluster next --namespace "$ns" -- window one-pod --api-replicas 1 --worker-replicas 1 --report-note "one pod of each role" \
  --schedule "$replay_schedule_file" --mix-change "$mix_add_one" --mix-change "$mix_add_two"
wait_for "the window one-pod to end" grep -qF 'HOLD: window one-pod ended with status' "$tmp/held-out"
grep -qF 'HOLD: window one-pod ended with status 0' "$tmp/held-out" || fail "the window one-pod failed: $(tail -n 5 "$tmp/held-out")"
{ [ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/one-pod/layout.json")" = "[1,1]" ] && [ "$(jq -c '[.deployments[].replicas]' "$run_dir/steps/low/layout.json")" = "[2,2]" ]; } ||
  fail "the window one-pod did not run with one pod of each role after one with two: $(jq -c .deployments "$run_dir/steps/one-pod/layout.json")"
jq -e '.report_notes | index("one pod of each role")' "$run_dir/state.json" >/dev/null || fail "the window one-pod's note is not kept: $(jq -c .report_notes "$run_dir/state.json")"
mix_changes_in_argv "$fake/plan-argv.jsonl" "$run_dir/tmp/replay-mix-one-pod-copy.json" ||
  fail "next window did not give replay-plan both mix additions as two ordered arguments"
mix_changes_in_argv "$fake/runner-argv.jsonl" replay-mix-one-pod ||
  fail "next window did not give loadgen run both mix additions as two ordered arguments"
run_cluster next --namespace "$ns" -- window invalid-change --mix-change "$mix_add_one" --mix-change 'add malformed'
wait_for "the second mix change to be refused" grep -qF -- "--mix-change 'add malformed' is not" "$tmp/held-out"
! grep -q '^replay-mix-invalid-change ' "$fake/runner-starts" || fail "a held window started with a malformed second mix change"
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

local HELD_FLAGS HELD_PID first other before moved commit_other nats_image listener_image quota pvcs applied bus_at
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
pvcs=$tmp/take-over-pvcs.json quota=$tmp/take-over-quota.json
jq -n '{items: ([{metadata: {name: "data-postgres-0"}, spec: {resources: {requests: {storage: "100Gi"}}}}] +
  [range(3) | {metadata: {name: "nats-js-nats-\(.)"}, spec: {resources: {requests: {storage: "20Gi"}}}}])}' >"$pvcs"
jq '.data["state.json"] |= (@base64d | fromjson | del(.listeners) | .hub_claim_gi = 20 | .window_open = "abandoned" | tojson | @base64)' \
  "$fake/run-state.json" >"$fake/run-state.json.new" && mv -- "$fake/run-state.json.new" "$fake/run-state.json"
nats_image=registry.example.com/hub/nats@sha256:$(printf 'd%.0s' {1..64})
listener_image=registry.example.com/listener@sha256:$(printf 'e%.0s' {1..64})

export LOADTEST_CLUSTER_ROOT=$tmp/root-take-over-b POD_UID=99999999-1111-2222-3333-444444444444
export "LOADTEST_CLUSTER_LOADGEN=$tmp/incluster-loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$tmp/incluster-fixturebuckets"
before=$(cat "$fake/lock.json")
FAKE_HOLDER_PHASE=Running run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first"
{ ((RC != 0)) && grep -qF 'its holder, pod test-worker-0, still runs' "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run whose holder still runs: exit $RC: $(tail -n 3 "$tmp/out")"
other=${first%?}0
[ "$other" != "$first" ] || other=${first%?}1
[ "$other" != "$first" ] || fail "the run that the lock does not name has the name of the lock's own run, $first"
run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$other"
{ ((RC != 0)) && grep -qF "names $first, so run $other holds no copy there" "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run the lock does not name: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster tenfold "${HELD_FLAGS[@]/$commit_ok/$commit_other}" --take-over "$first"
{ ((RC != 0)) && grep -qF "the copy runs Dispatch at $commit_ok, not --dispatch-commit $commit_other" "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } ||
  fail "tenfold took a run of another Dispatch commit: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first" --nats-image registry.example.com/hub/nats:latest
{ ((RC != 0)) && grep -qF "tenfold: --nats-image 'registry.example.com/hub/nats:latest' is not registry/repository@sha256:" "$tmp/out" &&
  [ "$(cat "$fake/lock.json")" = "$before" ]; } || fail "take-over took a NATS image with no digest, or changed the lock before refusing it: exit $RC: $(tail -n 4 "$tmp/out")"
HELD_FLAGS+=(--nats-image "$nats_image" --nats-volume 1467Gi --listener-image "$listener_image")
export FAKE_PVCS_FILE=$pvcs FAKE_QUOTA_JSON=$quota
jq -n '{items: [{metadata: {name: "storage"}, status: {hard: {"requests.storage": "4500Gi",
  "premium-rwo.storageclass.storage.k8s.io/requests.storage": "4501Gi"}, used: {"requests.storage": "160Gi",
  "premium-rwo.storageclass.storage.k8s.io/requests.storage": "160Gi"}}}]}' >"$quota"
held_start --take-over "$first" --hold-before-window
held_until
{ grep -qF 'HOLD: step bus failed with status 1' "$tmp/held-out" && grep -qF 'do not fit quota storage' "$tmp/held-out" &&
  ! grep -q ' delete statefulset/nats ' "$fake/kubectl.log"; } ||
  fail "take-over did not hold before removing a hub whose replacement exceeds quota: $(tail -n 8 "$tmp/held-out")"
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
  and .listeners == ["listener", "dispatch-listener"] and .steps.bus.ended_at != null and .steps.start.ended_at != null
  and .steps.copy.ended_at != null and .steps.window == null and .bus_open == null' "$run_dir/state.json" >/dev/null ||
  fail "take-over held before recording its new bus and both listeners: $(jq -c '{images, hub_claim_gi, listeners, steps, bus_open}' "$run_dir/state.json")"
grep -qF "image: $nats_image" <<<"$(doc_of StatefulSet nats)" || fail "take-over did not apply the requested NATS image"
grep -q 'storage: 1467Gi$' <<<"$(doc_of StatefulSet nats)" || fail "take-over did not apply 1467Gi hub claims"
grep -qF "image: $listener_image" <<<"$(doc_of Deployment listener)" || fail "take-over did not apply the requested listener image"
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
  state_set '.steps = {load: {ended_at: "2026-12-20T09:00:00Z"}, finish: {ended_at: "2026-12-20T09:10:00Z"}}'

  mark=$(wc -l <"$fake/kubectl.log")
  held_postgres_private
  [ "$(stops)" = 0 ] || fail "a Postgres that already logs to its private volume was stopped"

  : >"$fake/pg-old-log"
  for begun in '.copy_stages = {"rank-clone": "2026-12-20T09:20:00Z"}' '.copy_stages = null | .steps.copy.ended_at = "2026-12-20T09:20:00Z"' 'del(.steps.copy, .steps.finish.ended_at)'; do
    state_set "$begun"
    held_postgres_private >"$tmp/out" 2>&1 || fail "a take-over of a copy that has begun, or whose restore has not ended, stopped: $(cat "$tmp/out")"
    { [ "$(stops)" = 0 ] && grep -qF 'and it stays, since the restore has not ended or the copy has begun to write' "$tmp/out"; } || fail "Postgres was stopped under '$begun': $(cat "$tmp/out")"
  done
  state_set '.steps.finish.ended_at = "2026-12-20T09:10:00Z"'

  FAKE_PG_SESSIONS=2 refuses "2 other sessions are connected to the copy's Postgres" held_postgres_private
  [ "$(stops)" = 0 ] || fail "Postgres was stopped under two connected sessions"
  FAKE_EXEC_RAW='-c checkpoint' refuses "the checkpoint before Postgres's stop failed" held_postgres_private
  { ! grep -qF PRIVATE-5be1 "$tmp/out" && grep -qF 'PRIVATE-5be1' "$RUN_DIR/logs/before-scrub.log" && [ "$(stops)" = 0 ]; } ||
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
)
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "a take-over starts Postgres on the same claim with its log on a private volume after a checkpoint and a clean stop, once, and goes on after an interruption; it leaves Postgres as it is once the copy has begun or before the restore has ended, and refuses under another session or after a stop that was not clean"
}

part_tenfold_snapshot() {

local HELD_FLAGS HELD_PID first name line stop pg_down taken pg_up up role kept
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
run_cluster next --namespace "$ns" -- snapshot --private-projects ACME,BETA --snapshot-class example-delete --snapshot-ends 2026-01-01T00:00:00Z --snapshot-ends-reason "a trial"
wait_for "a snapshot whose end has passed to be refused" grep -qF 'is not an RFC3339 UTC time that is still to come' "$tmp/held-out"
wait_for "that command to end" grep -qF 'HOLD: snapshot ended with status 1' "$tmp/held-out"
run_cluster next --namespace "$ns" -- snapshot --private-projects ACME,BETA --snapshot-class example-delete --snapshot-ends 2099-01-01T00:00:00Z --snapshot-ends-reason "a trial"
wait_for "the snapshot with an end set by hand to go on" grep -qF "the pod postgres-0 did not say that Postgres shut down cleanly" "$tmp/held-out"
wait_for "that command to end too" grep -qzE 'HOLD: snapshot ended with status 1.*HOLD: snapshot ended with status 1' "$tmp/held-out"
! grep -qE 'ACME|BETA' "$tmp/held-out" || fail "the log of a tenfold and of its two snapshots names a private project"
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
  for file in stage-logs/copy-migrate-dispatch.log stage-logs/copy-rank-clone.log stage-logs/before-scrub.log copy/rank-clone.log copy/exec.out copy/copy.json.partial; do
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
kept=$(tar -tf "$fake/pgdisk/run-records.tar") || fail "the snapshot's run-records.tar cannot be listed"
{ ! grep -qE '\.log$' <<<"$kept" && grep -qx 'stage-logs/postgres-copy.json' <<<"$kept"; } ||
  fail "tenfold's own snapshot keeps a log, or not the copy stage's span: $(tr '\n' ' ' <<<"$kept")"
pass "the records kept on the snapshot's disk are the copy's record, stages, census, rankings and each stage's span, and no log or other file of the runner, whose private text the same reading finds in a tar of the whole directories"

rm -rf -- "$fake/runner" "$fake/restore-runs" "$fake/runner-starts"
: >"$fake/applied.yaml"
HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" "${HELD_FLAGS[@]:$((${#up_args[@]} + 8))}")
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

identity_refused() {
  local what=$1 words=$2 mark scaled
  shift 2
  mark=$(wc -l <"$fake/kubectl.log" 2>/dev/null) || mark=0
  run_cluster "$@"
  { ((RC == 1)) && grep -qF -- "$words" "$tmp/out"; } || fail "$what exited $RC, not 1 with '$words'"
  scaled=$(awk -v b="$mark" 'NR > b && / scale deployment /' "$fake/kubectl.log" 2>/dev/null) || scaled=""
  [ -z "$scaled" ] || fail "$what scaled a server of the copy: $scaled"
  ! grep -qE 'ACME|BETA|ZULU' "$tmp/out" || fail "$what names a private project"
}

identity_controls() {
  local what=$1
  shift
  export FAKE_SCRUB_PROJECTS=ACME,BETA
  identity_refused "$what, with a newly private project," 'other -private-projects' "${@/ACME,BETA/ACME,BETA,ZULU}"
  FAKE_SCRUB_RULES_CHANGED=1 identity_refused "$what, on a copy that other rules scrubbed," 'other privacy rules' "$@"
}

identity_state() {
  jq "$1" "$run_dir/state.json" >"$run_dir/state.json.new"
  mv -- "$run_dir/state.json.new" "$run_dir/state.json"
}

public_projects_closed() {
  local what=$1
  shift
  FAKE_COPY_PROJECTS=ACME,ZULU identity_refused "$what, with a project that turned private," 'that are not public in production, as read at' "$@"
  grep -qE -- "delete the copy: cluster\.sh down --namespace $ns --run [a-z0-9-]+ --discard-copy" "$tmp/out" ||
    fail "$what, with a project that turned private, does not name the command that deletes the copy: $(cat "$tmp/out")"
}

public_projects_file_refused() {
  local what=$1 i now kind words file=$tmp/refused-public-projects.json
  local -a args
  shift
  now=$(date +%s)
  while IFS='|' read -r kind words; do
    args=("$@")
    for ((i = 0; i < ${#args[@]}; i++)); do [ "${args[i]}" != --public-projects ] || break; done
    args[i + 1]=$file
    public_projects_at "$now" ACME BETA >"$file"
    case $kind in
      missing) args=("${args[@]:0:i}" "${args[@]:i+2}") ;;
      old) public_projects_at $((now - 86410)) ACME BETA >"$file" ;;
      future) public_projects_at $((now + 600)) ACME BETA >"$file" ;;
      empty) public_projects_at "$now" >"$file" ;;
      other) printf 'ZULU\n' >"$file" ;;
      gone) rm -f -- "$file" ;;
    esac
    identity_refused "$what, with a list of the public projects that is $kind," "$words" "${args[@]}"
    { no_create && [ ! -f "$fake/lock.json" ]; } || fail "$what created something or took the lock with a list of the public projects that is $kind"
  done <<'KINDS'
missing|--public-projects FILE is required
old|was not read within the last 24 hours
future|was not read within the last 24 hours
empty|names no project
other|is not what public-projects.sql prints
gone|is not a file
KINDS
}

part_public_projects_start() {

local start
reuse_up "$tmp/root-public-projects-start"
start=(start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects none)
FAKE_COPY_PROJECTS=ACME identity_refused "start --reuse-copy with no list of the public projects" '-public-projects FILE is required' "${start[@]}"
start+=(--public-projects "$public_projects")
public_projects_closed "start --reuse-copy" "${start[@]}"
FAKE_COPY_PROJECTS=ACME,BETA run_cluster "${start[@]}"
((RC == 0)) || fail "start --reuse-copy of a copy whose projects are all public exited $RC: $(tail -n 4 "$tmp/out")"
pass "start --reuse-copy is refused before it scales a server where a project of the copy turned private in production, names the command that deletes the copy and no project, and goes on where every project is public, though production has one more"
}

part_public_projects_copy() {

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-public-projects-copy
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
copy_closed() {
  local job=$1 words=$2 mark
  shift 2
  mark=$(wc -l <"$fake/kubectl.log")
  FAKE_COPY_PROJECTS=ACME,ZULU run_cluster copy --namespace "$ns" "${copy_args[@]/ACME,BETA/none}" "$@"
  { ((RC == 1)) && grep -qF "$words ended with 1" "$tmp/out" && [ -e "$fake/runner/refused-$job" ] && grep -qE "delete the copy: cluster.sh down .* --discard-copy" "$tmp/out" && ! grep -qE 'ACME|ZULU' "$tmp/out"; } ||
    fail "copy $* of a database with a project that turned private exited $RC, did not name the command that deletes it, or names a project: $(cat "$tmp/out")"
  ! tail -n +"$((mark + 1))" "$fake/kubectl.log" | grep -qE 'scale deployment dispatch(-rank)? --replicas [1-9]' || fail "copy $* started a server on a database with a project that turned private"
}
copy_closed copy-rank-make 'loadgen copy -make-rank-copy'
FAKE_COPY_PROJECTS=ACME,BETA FAKE_COPY_FULL_FAIL_ONCE=1 run_cluster copy --namespace "$ns" "${copy_args[@]/ACME,BETA/none}"
{ ((RC == 1)) && [ ! -e "$fake/runner/refused-copy-multiply" ] && grep -q '^copy-multiply ' "$fake/runner-starts"; } || fail "copy whose multiply stopped exited $RC or did not reach it: $(tail -n 4 "$tmp/out")"
copy_closed copy-multiply 'the multiply (loadgen copy)' --resume
FAKE_COPY_PROJECTS=ACME,BETA FAKE_COPY_FULL_FAIL_ONCE=1 run_cluster copy --namespace "$ns" "${copy_args[@]/ACME,BETA/none}" --resume
((RC == 0)) || fail "copy --resume of a copy whose projects are all public exited $RC: $(tail -n 4 "$tmp/out")"
pass "copy and copy --resume are refused before a server starts, dispatch-rank among them, where a project of the database turned private in production, name the command that deletes the copy and no project, and go on where every project is public"
}

part_public_projects_held() {

local HELD_FLAGS take
pod_up "$tmp/root-public-projects-held" --source-size-gib 10 --claim-multiple 7
held_args
HELD_FLAGS=("${HELD_FLAGS[@]/ACME,BETA/none}")
identity_state '.copy_up = true'
for LOADTEST_TENFOLD_STEP in start window; do
  export LOADTEST_TENFOLD_STEP
  public_projects_closed "a tenfold's step $LOADTEST_TENFOLD_STEP" tenfold "${HELD_FLAGS[@]}"
  FAKE_COPY_PROJECTS=ACME,BETA run_cluster_override 'replay_mix_run() { note "the window runs"; }' tenfold "${HELD_FLAGS[@]}"
  { ((RC == 0)) && { [ "$LOADTEST_TENFOLD_STEP" = start ] || grep -qF 'the window runs' "$tmp/out"; }; } ||
    fail "a tenfold's step $LOADTEST_TENFOLD_STEP on a copy whose projects are all public exited $RC: $(tail -n 4 "$tmp/out")"
done
unset LOADTEST_TENFOLD_STEP
take=(snapshot --namespace "$ns" --name closed --private-projects none --public-projects "$public_projects")
identity_state '.snapshot = {name: "earlier"}'
public_projects_closed "snapshot" "${take[@]}"
grep -qF "and cluster.sh snapshot --namespace $ns --delete earlier" "$tmp/out" || fail "the refusal does not name the command that deletes the copy's snapshot: $(cat "$tmp/out")"
[ ! -e "$fake/snapshot.closed.json" ] || fail "a refused snapshot was taken"
identity_state 'del(.snapshot)'
FAKE_COPY_PROJECTS=ACME,BETA run_cluster "${take[@]}"
{ ((RC == 0)) && [ -f "$fake/snapshot.closed.json" ]; } || fail "snapshot of a copy whose projects are all public exited $RC or took none: $(tail -n 4 "$tmp/out")"
pass "a held tenfold's steps start and window, and snapshot, are refused before they stop or start a server where a project of the copy turned private in production, and go on where every project is public"
}

part_public_projects_from_snapshot() {

local HELD_FLAGS from records=$tmp/snapshot-records
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-public-projects-from-snapshot FAKE_FAST_SLEEP=$replay_fast_sleep LOADTEST_JOB_DEADLINE_SECONDS=1201
export "${pod_dsn_env[@]}"
held_args
from=(tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --from-snapshot identity --private-projects none "${HELD_FLAGS[@]:$((${#up_args[@]} + 10))}")
mkdir -p "$records/stage-logs" "$fake/pgdisk"
jq -n '{restore: {snapshot: "2026-12-19T03:00:00Z"}, copy: {multiple: 7}, copy_stages: {"copy-multiply": "2026-12-20T10:00:00Z"}}' >"$records/stage-logs/run-records.json"
jq -n '{metadata: {name: "identity", labels: {"dispatch-loadtest/copy": "lt-earlier"}},
  status: {creationTime: "2026-12-20T11:00:00Z", readyToUse: true, restoreSize: "20Gi"}}' >"$fake/snapshot.identity.json"
tar -C "$records" -cf "$fake/pgdisk/run-records.tar" stage-logs
public_projects_file_refused "tenfold --from-snapshot" "${from[@]}"
public_projects_closed "tenfold --from-snapshot" "${from[@]}"
grep -qF "and cluster.sh snapshot --namespace $ns --delete identity" "$tmp/out" || fail "the refusal does not name the command that deletes the snapshot: $(cat "$tmp/out")"
grep -qF 'HOLD: step start failed with status 1' "$tmp/out" || fail "tenfold --from-snapshot does not name the step that refused the copy: $(grep -F HOLD: "$tmp/out")"
[ -f "$fake/snapshot.identity.json" ] || fail "a refused copy's snapshot was deleted"
FAKE_COPY_PROJECTS=ACME,BETA run_cluster "${from[@]}" --hold-before-window
grep -qF 'HOLD: the copy is ready' "$tmp/out" || fail "tenfold --from-snapshot of a copy whose projects are all public was not held before its window: $(tail -n 4 "$tmp/out")"
pass "tenfold --from-snapshot is refused before it creates anything with a list of the public projects that is missing, old, from the future, empty or of another form, and before it scales a server where a project of the copy turned private in production, names both commands that delete the copy, deletes nothing of it by itself, and starts the copy where every project is public"
}

part_public_projects_run_job() {

local image job source flags
reset_fake
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
for source in "--dump-bucket $restore_bucket" "--from-snapshot identity"; do
  read -r -a flags <<<"$source"
  job=(run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- tenfold --namespace dispatch-scratch --private-projects none --public-projects "$public_projects" "${flags[@]}")
  public_projects_file_refused "run-job -- tenfold $source" "${job[@]}"
  ! grep -q '"kind"' "$tmp/out" || fail "run-job printed a manifest with a list of the public projects that it refused"
done
run_cluster "${job[@]}"
((RC == 0)) || fail "run-job with a list of the public projects exited $RC: $(cat "$tmp/out")"
jq -e --slurpfile file "$public_projects" '([.items[] | select(.kind == "Job")][0].spec.template.spec.containers[0].args | index("--public-projects") as $i | .[$i + 1] == "/etc/loadtest-run-job/public-projects/public-projects.json")
  and ([.items[] | select(.kind == "ConfigMap")][0].data["public-projects"] | fromjson) == $file[0]' "$tmp/out" >/dev/null ||
  fail "run-job's Job does not carry the list of the public projects: $(cat "$tmp/out")"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- tenfold --namespace dispatch-scratch --seed
((RC == 0)) || fail "run-job of a made-up seed asks for the public projects: $(cat "$tmp/out")"
pass "run-job prints no manifest for production's data with a list of the public projects that is missing, old, from the future, empty or of another form, carries one that holds, and asks for none with a made-up seed"
}

part_public_projects_rolls() {

local command roll mix commit_next=dddddddddddddddddddddddddddddddddddddddd
export FAKE_COPY_PROJECTS=ACME,BETA
for command in "redeploy --dispatch-commit" "rollout --to-commit"; do
  read -r -a roll <<<"$command"
  roll=("${roll[0]}" --namespace "$ns" --public-projects "$public_projects" "${roll[1]}" "$commit_next")
  reuse_up "$tmp/root-public-projects-${roll[0]}"
  run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects none --public-projects "$public_projects"
  ((RC == 0)) || fail "start --reuse-copy exited $RC: $(tail -n 4 "$tmp/out")"
  public_projects_closed "${roll[0]}" "${roll[@]}"
  [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ] || fail "a refused ${roll[0]} changed the run's build"
  run_cluster "${roll[@]}"
  { ((RC == 0)) && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_next" ]; } || fail "${roll[0]} on a copy whose projects are all public exited $RC: $(tail -n 4 "$tmp/out")"
done
unset FAKE_COPY_PROJECTS
mix=(--public-projects "$public_projects" --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}")
replay_mix_setup "$tmp/root-public-projects-replay-mix"
public_projects_closed "replay-mix" replay-mix --namespace "$ns" closed "${mix[@]}"
[ ! -e "$run_dir/steps/closed" ] || fail "a refused replay-mix made its step directory"
FAKE_COPY_PROJECTS=ACME,BETA run_cluster replay-mix --namespace "$ns" whole "${mix[@]}"
((RC == 0)) || fail "replay-mix on a copy whose projects are all public exited $RC: $(tail -n 4 "$tmp/out")"
pass "redeploy, rollout and replay-mix are refused before they start or stop a server where a project of the copy turned private in production, and go on where every project is public"
}

part_scrub_identity_resume() {

local resume
reuse_up "$tmp/root-scrub-identity-resume"
: >"$fake/rank-clone-done"
identity_state '.copy_stages = {"copy-multiply": "2026-12-20T10:00:00Z"}'
resume=(copy --namespace "$ns" "${copy_args[@]}" --resume)
identity_controls "copy --resume after a finished multiply" "${resume[@]}"
run_cluster "${resume[@]/ACME,BETA/BETA,ACME,BETA}"
{ ((RC == 0)) && [ "$(held_starts copy-multiply)" = 0 ] && grep -q ' ACME,BETA$' "$fake/reuse-checks"; } ||
  fail "copy --resume after a finished multiply, with the same projects in another order, exited $RC, multiplied again, or gave loadgen another list: $(tail -n 4 "$tmp/out")"
pass "copy --resume after a finished multiply is refused with a newly private project or other rules before it scales a server, and goes on with the same projects in another order"

identity_state '.copy_stages = {}'
# shellcheck disable=SC2016 # expanded by the command under test
run_cluster_override 'runner_runs() { [ "$1" = copy-multiply ]; }' "${resume[@]/ACME,BETA/ACME,BETA,ZULU}"
{ ((RC == 1)) && grep -qF 'copy-multiply' "$fake/kubectl.log" && grep -qF 'other -private-projects' "$tmp/out" && [ "$(held_starts copy-multiply)" = 0 ] &&
  [ "$(grep -c 'scale deployment dispatch --replicas 1' "$fake/kubectl.log")" = 1 ]; } ||
  fail "copy --resume that waited for a multiply of other private projects exited $RC or started Dispatch: $(tail -n 4 "$tmp/out")"
pass "copy --resume that joins a multiply started with other private projects is refused before Dispatch starts"
}

part_scrub_identity_held() {

local HELD_FLAGS
pod_up "$tmp/root-scrub-identity-held" --source-size-gib 10 --claim-multiple 7
held_args
identity_state '.copy_up = true'
export LOADTEST_TENFOLD_STEP=start
identity_controls "a tenfold's step on a copy whose Dispatch runs" tenfold "${HELD_FLAGS[@]}"
own=$(wc -l <"$fake/kubectl.log")
run_cluster tenfold "${HELD_FLAGS[@]/ACME,BETA/BETA,ACME,BETA}"
{ ((RC == 0)) && [ -z "$(kube_after "$own" ' scale deployment ')" ]; } ||
  fail "a tenfold's step on a copy whose Dispatch runs, with the same projects in another order, exited $RC or started it again: $(tail -n 4 "$tmp/out")"
pass "a tenfold's step on a copy whose Dispatch runs is refused with a newly private project or other rules, and leaves that Dispatch as it is with the same projects in another order"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  held_child() { return 1; }
  # shellcheck disable=SC2034 # the sourced cluster.sh reads it
  NS=$ns
  held_command "" snapshot --private-projects "ACME, BETA" --name identity
  held_command "" snapshot --private-projects=ACME,BETA --name identity
  held_command "" snapshot --private-projects ACME, BETA --name identity
) >"$tmp/out" 2>&1 || true
{ grep -qF 'HOLD: the command is: snapshot --private-projects (not printed) --name identity' "$tmp/out" &&
  grep -qF 'HOLD: the command is: snapshot --private-projects=(not printed) --name identity' "$tmp/out" &&
  grep -qF 'HOLD: the command is: snapshot --private-projects (not printed) (not printed) --name identity' "$tmp/out" && ! grep -qE 'ACME|BETA' "$tmp/out"; } ||
  fail "a held tenfold's log does not give each command without its private projects"
pass "a held tenfold's log gives a command without its private projects, also with the list behind an equals sign or split by a space"

export LOADTEST_TENFOLD_STEP=window LOADTEST_TENFOLD_WINDOW='["again","--private-projects=ACME,BETA","x"]'
identity_refused "a window with a list of private projects" 'tenfold: window again takes no --private-projects: it takes' tenfold "${HELD_FLAGS[@]}"
identity_refused "next with a list in the place of the command" "next: '--private-projects' is no command of a held tenfold" next --namespace "$ns" -- --private-projects=ACME,BETA
pass "a window and next refuse a list of private projects by its option's name alone"
}

part_scrub_identity_start() {

local start
reuse_up "$tmp/root-scrub-identity-start"
start=(start --namespace "$ns" --reuse-copy "$reuse_file")
identity_refused "start --reuse-copy with no list of private projects" 'start: --private-projects <keys|none> is required' "${start[@]}"
[ ! -e "$fake/guard-runs" ] || fail "start --reuse-copy with no list of private projects went on to the copy: $(cat "$fake/guard-runs")"
identity_refused "start --reuse-copy with a lowercase key" "start: --private-projects is not a comma-separated list of project keys" "${start[@]}" --private-projects ACME,beta
identity_refused "start --reuse-copy with the list behind an equals sign" 'start takes no --private-projects (see cluster.sh --help)' "${start[@]}" --private-projects=ACME,BETA
identity_refused "start --reuse-copy with a list that a space splits" 'start takes no positional arguments (got 1 arguments: not printed)' "${start[@]}" --private-projects ACME, BETA
identity_controls "start --reuse-copy" "${start[@]}" --private-projects ACME,BETA
run_cluster "${start[@]}" --private-projects BETA,ACME,BETA
((RC == 0)) || fail "start --reuse-copy with the same projects in another order exited $RC: $(tail -n 4 "$tmp/out")"
pass "start --reuse-copy is refused with no list of private projects, a newly private project or other rules before it scales a server, and goes on with the same projects in another order"
}

part_scrub_identity_reuse() {

local reuse
reuse_file=$tmp/reuse-copy.json
jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-scrub-identity-reuse FAKE_FAST_SLEEP=$replay_fast_sleep
export "${dsn_sentinel_env[@]}"
reuse=(tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" --reuse-copy "$reuse_file"
  --github-fake sample --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})"
  --merge-window-no-record "the test's merge window worker has no record of the day" --webhook-no-record "the test's day holds no delivery"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tfi --public-projects "$public_projects")
identity_refused "tenfold --reuse-copy with no list of private projects" 'tenfold: --private-projects <keys|none> is required' "${reuse[@]}"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --reuse-copy with no list of private projects created something or took the lock"
identity_controls "tenfold --reuse-copy" "${reuse[@]}" --private-projects ACME,BETA
run_cluster_override 'replay_mix_run() { note "the window runs"; }' "${reuse[@]}" --private-projects BETA,ACME,BETA
{ ((RC == 0)) && grep -qF 'the window runs' "$tmp/out"; } || fail "tenfold --reuse-copy with the same projects in another order exited $RC or ran no window: $(tail -n 4 "$tmp/out")"
pass "tenfold --reuse-copy is refused with no list of private projects before it creates anything and with a newly private project or other rules before it scales a server, and runs its window with the same projects in another order"
}

part_scrub_identity_snapshot() {

local take
pod_up "$tmp/root-scrub-identity-snapshot" --source-size-gib 10 --claim-multiple 7
take=(snapshot --namespace "$ns" --name identity)
identity_refused "snapshot with no list of private projects" 'snapshot: --private-projects <keys|none> is required' "${take[@]}"
identity_controls "snapshot" "${take[@]}" --private-projects ACME,BETA
[ ! -e "$fake/snapshot.identity.json" ] || fail "a refused snapshot was taken"
run_cluster "${take[@]}" --private-projects BETA,ACME,BETA
{ ((RC == 0)) && [ -f "$fake/snapshot.identity.json" ]; } || fail "snapshot with the same projects in another order exited $RC or took none: $(tail -n 4 "$tmp/out")"
pass "snapshot is refused with no list of private projects, a newly private project or other rules before it stops the copy, and is taken with the same projects in another order"
}

part_scrub_identity_from_snapshot() {

local HELD_FLAGS from records=$tmp/snapshot-records
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-scrub-identity-from-snapshot FAKE_FAST_SLEEP=$replay_fast_sleep LOADTEST_JOB_DEADLINE_SECONDS=1201
export "${pod_dsn_env[@]}"
held_args
from=(tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --from-snapshot identity "${HELD_FLAGS[@]:$((${#up_args[@]} + 10))}")
mkdir -p "$records/stage-logs" "$fake/pgdisk"
jq -n '{restore: {snapshot: "2026-12-19T03:00:00Z"}, copy: {multiple: 7}, copy_stages: {"copy-multiply": "2026-12-20T10:00:00Z"}}' >"$records/stage-logs/run-records.json"
jq -n '{metadata: {name: "identity", labels: {"dispatch-loadtest/copy": "lt-earlier"}},
  status: {creationTime: "2026-12-20T11:00:00Z", readyToUse: true, restoreSize: "20Gi"}}' >"$fake/snapshot.identity.json"
tar -C "$records" -cf "$fake/pgdisk/run-records.tar" stage-logs
identity_refused "tenfold --from-snapshot with no list of private projects" 'tenfold: --private-projects <keys|none> is required' "${from[@]}"
{ no_create && [ ! -f "$fake/lock.json" ]; } || fail "tenfold --from-snapshot with no list of private projects created something or took the lock"
identity_controls "tenfold --from-snapshot" "${from[@]}" --private-projects ACME,BETA
grep -qF 'HOLD: step start failed with status 1' "$tmp/out" || fail "tenfold --from-snapshot does not name the step that refused the copy: $(grep -F HOLD: "$tmp/out")"
run_cluster "${from[@]}" --private-projects BETA,ACME,BETA --hold-before-window
{ grep -qF 'HOLD: the copy is ready' "$tmp/out" && grep -q ' ACME,BETA$' "$fake/reuse-checks"; } || fail "tenfold --from-snapshot with the same projects in another order was not held before its window: $(tail -n 4 "$tmp/out")"
pass "tenfold --from-snapshot is refused with no list of private projects before it creates anything and with a newly private project or other rules before it scales a server, and starts the copy with the same projects in another order"
}

identity_keep() (
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads it
  CMD=tenfold NS=$ns
  set_run "$1"
  run_state_keep
)

part_scrub_identity_take_over() {

local HELD_FLAGS HELD_PID first take
pod_up "$tmp/root-scrub-identity-take-over" --source-size-gib 10 --claim-multiple 7
first=$run
identity_state '.copy_up = true | .steps = (["load", "finish", "copy", "start"] | map({key: ., value: {ended_at: "2026-12-20T10:00:00Z"}}) | from_entries) | .steps.copy.passed_over = true'
identity_keep "$first"
go build -o "$tmp/incluster-loadgen" ./loadtest
chmod +x "$tmp/incluster-loadgen"
go build -o "$tmp/incluster-fixturebuckets" ./internal/testnats/cmd/fixturebuckets
export "LOADTEST_CLUSTER_LOADGEN=$tmp/incluster-loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$tmp/incluster-fixturebuckets"
export POD_UID=99999999-1111-2222-3333-444444444444 FAKE_FAST_SLEEP=$replay_fast_sleep
held_args
take=(tenfold "${HELD_FLAGS[@]}" --take-over "$first" --hold-before-window)
export LOADTEST_JOB_DEADLINE_SECONDS=1201
FAKE_SCRUB_RULES_CHANGED=1 identity_refused "a take-over of a copy that serves although its step copy was passed over, and that other rules scrubbed," 'other privacy rules' "${take[@]}"
pass "a take-over of a copy that serves although its step copy was passed over is refused with other rules before it scales a server"

identity_state 'del(.steps.copy.passed_over)'
identity_keep "$first"
identity_controls "a take-over of a finished copy" "${take[@]}"
[ "$(jq -r .data.run "$fake/lock.json")" = "$first" ] || fail "a refused take-over gave the copy up: $(cat "$fake/lock.json")"
export LOADTEST_JOB_DEADLINE_SECONDS=21600
bash "$cluster" "${take[@]/ACME,BETA/BETA,ACME,BETA}" >"$tmp/held-out" 2>&1 &
HELD_PID=$!
held_until
{ grep -qF 'HOLD: the copy is ready' "$tmp/held-out" && grep -q ' ACME,BETA$' "$fake/reuse-checks"; } || fail "a take-over with the same projects in another order was not held before its window: $(tail -n 4 "$tmp/held-out")"
run_cluster next --namespace "$ns" -- snapshot --private-projects=ACME,BETA
((RC == 0)) || fail "next -- snapshot with a list behind an equals sign exited $RC: $(cat "$tmp/out")"
wait_for "the held tenfold to end the snapshot" grep -q 'HOLD: snapshot ended with status' "$tmp/held-out"
run_cluster next --namespace "$ns" -- release
((RC == 0)) || fail "next -- release exited $RC: $(cat "$tmp/out")"
held_ended
{ ((RC == 0)) && grep -qF 'HOLD: the command is: snapshot --private-projects=(not printed)' "$tmp/held-out" && grep -qF 'snapshot takes no --private-projects (see cluster.sh --help)' "$tmp/held-out"; } ||
  fail "a held tenfold did not refuse a snapshot with a list behind an equals sign, or did not end at its release: exit $RC"
! grep -qE 'ACME|BETA' "$tmp/held-out" || fail "the log of a held tenfold's Job names a private project"
pass "the log of a held tenfold's Job names no private project of its own list or of next -- snapshot --private-projects=KEYS"

pass "a take-over of a finished copy is refused with a newly private project or other rules before it scales a server and keeps the copy, and takes it with the same projects in another order"
}

roll_refused() {
  local mark
  mark=$(wc -l <"$fake/kubectl.log")
  identity_refused "$@"
  [ -z "$(kube_after "$mark" " apply ")" ] || fail "$1 applied a manifest"
}

identity_rolls() {
  local command=$1 commit_next=dddddddddddddddddddddddddddddddddddddddd roll source
  shift
  roll=("$command" --namespace "$ns" "$@" "$commit_next")
  reuse_up "$tmp/root-scrub-identity-$command"
  run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects BETA,ACME
  ((RC == 0)) || fail "start --reuse-copy exited $RC: $(tail -n 4 "$tmp/out")"
  FAKE_REUSE=foreign roll_refused "$command on a copy that stopped" "$command: copy copy-20261201T040000Z-m10 is not a complete copy" "${roll[@]}"
  FAKE_SCRUB_RULES_CHANGED=1 roll_refused "$command on a copy that other rules scrubbed" 'other privacy rules' "${roll[@]}"
  identity_state 'del(.checked_copy)'
  roll_refused "$command on production's data that no copy has scrubbed" "$command: run $run holds production's data and no copy" "${roll[@]}"
  identity_state '.checked_copy = "copy-20261201T040000Z-m10"'
  [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ] || fail "a refused $command changed the run's build"
  rm -f -- "$fake/reuse-checks"
  run_cluster "${roll[@]}"
  { ((RC == 0)) && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_next" ] && grep -q ' copy-20261201T040000Z-m10 *$' "$fake/reuse-checks"; } ||
    fail "$command on a complete copy exited $RC, or did not check the copy that the run started on: $(tail -n 4 "$tmp/out")"
  ! grep -qE 'ACME|BETA' "$run_dir/state.json" || fail "state.json names a private project"
  pass "$command on production's data is refused before it starts or stops a server with no copy, a copy that stopped or other rules, and goes on with a complete copy; state.json names no private project"

  pod_up "$tmp/root-scrub-identity-$command-made-up"
  for source in '.from_snapshot = "copy-of-another-run"' '.copy = {multiple: 7}'; do
    identity_state "$source"
    roll_refused "$command on a run whose state.json holds $source" "$command: run $run holds production's data and no copy" "${roll[@]}"
    identity_state 'del(.from_snapshot, .copy)'
  done
  FAKE_HOLDS_PROJECTS=t roll_refused "$command on a database that somebody loaded by hand" "$command: run $run holds production's data and no copy" "${roll[@]}"
  run_cluster "${roll[@]}"
  { ((RC == 0)) && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_next" ] && [ ! -e "$fake/reuse-checks" ]; } ||
    fail "$command on made-up data exited $RC or looked for a copy: $(tail -n 4 "$tmp/out")"
  pass "$command on made-up data goes on without a copy"
}

part_scrub_identity_redeploy() {

identity_rolls redeploy --dispatch-commit
}

part_scrub_identity_rollout() {

identity_rolls rollout --to-commit
}

part_scrub_identity_replay() {

local commit_next=dddddddddddddddddddddddddddddddddddddddd restore rollout redeploy
restore=(restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20)
rollout=(rollout --namespace "$ns" --to-commit "$commit_next") redeploy=(redeploy --namespace "$ns" --dispatch-commit "$commit_ok")
pod_up "$tmp/root-scrub-identity-replay" --source-size-gib 10 --claim-multiple 7
run_cluster "${restore[@]}"
((RC == 0)) || fail "restore exited $RC: $(tail -n 4 "$tmp/out")"
identity_refused "rollout on a restored dump" "rollout: run $run holds production's data and no copy" "${rollout[@]}"
FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare exited $RC: $(tail -n 4 "$tmp/out")"
run_cluster "${rollout[@]}"
((RC == 0)) || fail "rollout after replay-prepare exited $RC: $(tail -n 4 "$tmp/out")"
run_cluster "${redeploy[@]}"
((RC == 0)) || fail "redeploy after replay-prepare exited $RC: $(tail -n 4 "$tmp/out")"
run_cluster "${restore[@]}"
((RC == 0)) || fail "the second restore exited $RC: $(tail -n 4 "$tmp/out")"
identity_refused "redeploy on a second restored dump" "redeploy: run $run holds production's data and no copy" "${redeploy[@]}"
pass "rollout and redeploy go on once replay-prepare has put its fixed seed in the place of a restored dump, and are refused again after another restore"
}

part_scrub_identity_seeded() {

local restore redeploy from source want answer json got problems="" commit_next=dddddddddddddddddddddddddddddddddddddddd
restore=(restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --dump-stage-gib 20)
redeploy=(redeploy --namespace "$ns" --dispatch-commit "$commit_ok")
pod_up "$tmp/root-scrub-identity-seeded" --source-size-gib 10 --claim-multiple 7
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(tail -n 4 "$tmp/out")"
run_cluster "${redeploy[@]}"
{ ((RC == 0)) && grep -q 'create database dispatch template dispatch_seed' "$fake/kubectl.log"; } ||
  fail "redeploy on a seeded run exited $RC or did not make the database again from the seed: $(tail -n 4 "$tmp/out")"
identity_state '.copy = {multiple: 1}'
run_cluster rollout --namespace "$ns" --to-commit "$commit_next"
((RC == 0)) || fail "rollout on a copy of the seed exited $RC: $(tail -n 4 "$tmp/out")"
run_cluster "${redeploy[@]}"
((RC == 0)) || fail "redeploy on a copy of the seed exited $RC: $(tail -n 4 "$tmp/out")"
[ ! -e "$fake/reuse-checks" ] || fail "redeploy or rollout on the seed's data looked for a copy of production's: $(cat "$fake/reuse-checks")"
pass "redeploy and rollout on a seeded run, also once the seed is copied, go on with no copy to check and no list of private projects"

run_cluster "${restore[@]}"
((RC == 0)) || fail "restore into the seeded run exited $RC: $(tail -n 4 "$tmp/out")"
roll_refused "redeploy on a dump restored into a seeded run" "redeploy: run $run holds production's data and no copy" "${redeploy[@]}"
identity_state '.checked_copy = "copy-20261201T040000Z-m10"'
from=$(wc -l <"$fake/kubectl.log")
run_cluster "${redeploy[@]}"
{ ((RC == 0)) && [ -s "$fake/reuse-checks" ]; } || fail "redeploy on a finished copy in a seeded run exited $RC or did not check the copy: $(tail -n 4 "$tmp/out")"
[ -z "$(kube_after "$from" 'create database dispatch template')$(kube_after "$from" 'drop database if exists dispatch')" ] ||
  fail "redeploy put the seed in the place of the finished copy of production's data"
pass "redeploy on a finished copy of production's data keeps it in a run that was seeded before"

pod_up "$tmp/root-scrub-identity-loaded" --source-size-gib 10 --claim-multiple 7
FAKE_HOLDS_PROJECTS=t identity_refused "seed on a database that somebody loaded by hand" "seed: run $run's database holds data that this run did not make up" seed --namespace "$ns"
for source in 'yes|f|{"run":"r"}' 'yes|f|{"database":"incluster"}' 'yes|t|{"made_up_template":"dispatch_seed","copy":{}}' 'yes|t|{"made_up_template":"dispatch_replay","database":"cloudsql"}' \
  'no|t|{"run":"r"}' 'no||{"run":"r"}' 'no|f|{"restore":{}}' 'no|f|{"copy":{}}' 'no|f|{"from_snapshot":"s"}' 'no|f|{"raw_snapshot":"s"}' \
  'no|f|{"database":"cloudsql"}' 'no|f|{"database":"elsewhere"}' 'no|f|' 'no|f|[]' 'no|f|{"restore"'; do
  IFS='|' read -r want answer json <<<"$source"
  printf '%s\n' "$json" >"$tmp/source.json"
  got=no
  if (
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
    source "$cluster"
    psql_at() { [ -n "$answer" ] && echo "$answer"; }
    # shellcheck disable=SC2034 # the sourced cluster.sh reads it
    CMD=redeploy STATE=$tmp/source.json
    made_up_data
  ) >/dev/null 2>&1; then got=yes; fi
  [ "$got" = "$want" ] || problems+=" '$json' with the answer '$answer' counts as made up: $got;"
done
[ -z "$problems" ] || fail "the source of a run's data is read wrong:$problems"
pass "only a run whose state.json records made-up data, or names no source while its own Postgres holds no project, goes on unchecked; a database loaded by hand, a failed read and an unreadable state.json do not, and seed refuses a database loaded by hand"
}

part_scrub_identity_replay_mix() {

local mix
mix=(--mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}")
replay_mix_setup "$tmp/root-scrub-identity-replay-mix"
identity_state 'del(.checked_copy)'
roll_refused "replay-mix on production's data that no copy has scrubbed" "replay-mix none: run $run holds production's data and no copy" replay-mix --namespace "$ns" none "${mix[@]}"
identity_state '.checked_copy = "copy-20261201T040000Z-m10"'
FAKE_REUSE=foreign roll_refused "replay-mix on a copy that stopped" "replay-mix stopped: copy copy-20261201T040000Z-m10 is not a complete copy" replay-mix --namespace "$ns" stopped "${mix[@]}"
[ ! -e "$run_dir/steps" ] || [ -z "$(ls "$run_dir/steps")" ] || fail "a refused replay-mix made its step directory: $(ls "$run_dir/steps")"
pass "replay-mix starts no window on production's data with no copy or a copy that stopped"
}

part_scrub_identity_replay_mix_window() {

local mix
mix=(--mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}")
replay_mix_setup "$tmp/root-scrub-identity-replay-mix-window"
rm -f -- "$fake/reuse-checks"
run_cluster replay-mix --namespace "$ns" whole "${mix[@]}"
{ ((RC == 0)) && [ "$(grep -c ' copy-20261201T040000Z-m10 *$' "$fake/reuse-checks")" = 1 ]; } ||
  fail "replay-mix on a complete copy exited $RC or did not check it once: $(tail -n 4 "$tmp/out")"
FAKE_SCRUB_RULES_CHANGED=1 roll_refused "replay-mix after a window on the same copy, with other rules," 'other privacy rules' replay-mix --namespace "$ns" other "${mix[@]}"
{ [ -d "$run_dir/steps/whole" ] && [ ! -e "$run_dir/steps/other" ]; } || fail "a refused replay-mix made its step directory: $(ls "$run_dir/steps")"
pass "replay-mix checks a complete copy of production's data once before its window, and checks it again before the next, which other rules stop"
}

part_scrub_identity_run_job() {

local image job list flags
reset_fake
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
job=(run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- tenfold --namespace dispatch-scratch)
for list in '--private-projects ACME,BETA' '--private-projects=ACME,BETA' '--private-projects ACME, BETA' '--private-projects none BETA' '--private-projects none --private-projects ACME' \
  '-private-projects ACME' '--private-projects'; do
  read -r -a flags <<<"$list"
  identity_refused "run-job with the wrong list ${#flags[@]}" 'run-job: a manifest takes --private-projects none alone, and none was printed' "${job[@]}" "${flags[@]}" --multiple 1
  { ! grep -q '"kind"' "$tmp/out" && [ ! -s "$fake/kubectl.log" ]; } || fail "run-job printed a manifest or called kubectl before it refused a list"
done
identity_refused "run-job with a list inside a command line" 'run-job: a manifest takes --private-projects none alone, and none was printed' "${job[@]}" "loadgen copy -private-projects ACME,BETA -multiple 1"
! grep -q '"kind"' "$tmp/out" || fail "run-job printed a manifest with a list inside a command line"
grep -qF 'restore from a newer recovery point' "$tmp/out" || fail "run-job's refusal does not say what to do: $(cat "$tmp/out")"
run_cluster "${job[@]}" --private-projects none --multiple 1
((RC == 0)) || fail "run-job with --private-projects none exited $RC: $(cat "$tmp/out")"
jq -e '.items[] | select(.kind == "Job") | .spec.template.spec.containers[0].args | index("--private-projects") as $i | .[$i + 1] == "none"' "$tmp/out" >/dev/null ||
  fail "run-job's Job does not carry --private-projects none: $(cat "$tmp/out")"
pass "run-job refuses a project's key before it prints a manifest and names none, and carries --private-projects none"
}
