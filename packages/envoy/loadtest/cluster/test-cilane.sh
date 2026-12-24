# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets tmp, ns, fake, here, embed_args, up_args, replay_mix_file, cloudsql_args, copy_args, dsn_sentinel_env, replay_fast_sleep and commit_ok, and its pod_up and replay_mix_setup set run and run_dir

ci_lane_hooked() {
  local pace=packages/envoy/cmd/dispatch/ci_backfill_pace.go
  grep -qxF "$pace" "$fake/git-trees/$1" || printf '%s\n' "$pace" >>"$fake/git-trees/$1"
  mkdir -p "$fake/git-files/$1/${pace%/*}"
  printf 'const backfillSpacingSetting = "DISPATCH_TEST_CI_BACKFILL_SPACING"\n' >"$fake/git-files/$1/$pace"
}

ci_lane_clear() {
  rm -f -- "$fake/ci-lane" "$fake/ci-lane-calls" "$fake/ci-backfill-runs" "$fake/ci-backfill-polled" "$fake/github-fake-admin" \
    "$fake/fixturebuckets-runs" "$fake/ci-backfill-pod.log" "$fake/ci-lane-guarded" "$fake/ci-lane-reads" "$fake/listener-copies" "$fake/listener-verify"
}

ci_lane_restored() {
  local name=$1 after=$2 at
  at=$(rline 'set env deployment/listener ENVOY_GITHUB_CI_COPIES- ENVOY_CI_VERIFY=on')
  { grep -qF "replay-mix $name: the CI lane's switch stopped the run before load (above), and deployment listener is back to ENVOY_GITHUB_CI_COPIES- ENVOY_CI_VERIFY=on, its settings before the switch" "$tmp/out" &&
    [ -n "$at" ] && ((at > after)) && [ ! -e "$fake/listener-copies" ] && [ "$(cat "$fake/listener-verify")" = on ]; } ||
    fail "replay-mix $name's failed switch did not put the listener back off CI copies with ENVOY_CI_VERIFY=on after kubectl.log line $after (restored at ${at:-none}): $(grep -F 'set env deployment/listener' "$fake/kubectl.log" | tail -n 3)"
}

part_ci_lane() {

local fimg lane_args lane activate backfill serve read_at run_at hooked made_at up_at back_at polled streams claim
fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
lane_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-ci-lane-refused
run_cluster replay-mix --namespace "$ns" refused "${lane_args[@]}" --ci-lane always
{ ((RC != 0)) && grep -qF "replay-mix: --ci-lane 'always' is not serve" "$tmp/out" && [ ! -s "$fake/kubectl.log" ]; } ||
  fail "replay-mix took --ci-lane always, or called kubectl before refusing it: exit $RC: $(tail -n 3 "$tmp/out")"
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${lane_args[@]}" \
  --github-fake 0 --github-fake-image "$fimg" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery" --ci-lane serve
{ ((RC != 0)) && grep -qF "tenfold: --ci-lane serve reads the copy's CI lane in its Postgres pod, and --database cloudsql is a database outside the pod" "$tmp/out" && no_create; } ||
  fail "tenfold --database cloudsql took --ci-lane serve, or created something before refusing it: exit $RC: $(tail -n 3 "$tmp/out")"

pod_up "$tmp/root-ci-lane" --github-fake 0 --github-fake-image "$fimg" --merge-window-no-record "the test's merge window worker has no record of the day"
ci_lane_hooked "$commit_ok"
export FAKE_FAST_SLEEP=$replay_fast_sleep
base=$(wc -l <"$fake/kubectl.log")
FAKE_CI_LANE='f|2|suspend|f' run_cluster replay-mix --namespace "$ns" lane1 "${lane_args[@]}" --ci-lane serve
((RC == 0)) || fail "replay-mix --ci-lane serve exited $RC: $(tail -n 5 "$tmp/out")"
[ "$(cut -d' ' -f2- "$fake/ci-lane-calls")" = "$(printf '%s\n' "ci-lane activate --generation 3 --id loadtest-$run-lane1-activate --evidence -" "ci-lane serve --generation 3")" ] ||
  fail "the switch of a lane whose latest control is a suspension is not ci-lane activate and ci-lane serve at generation 3: $(cat "$fake/ci-lane-calls")"
[ "$(cut -d' ' -f2- "$fake/ci-backfill-runs")" = "/home/envoy/ci-backfill-lane1 env DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_CI_BACKFILL_SPACING=50ms /usr/local/bin/envoy-dispatch ci-backfill --steady-hour acme=0 --steady-hour cybermonklabs=0" ] ||
  fail "the switch's backfill is not one envoy-dispatch ci-backfill under DISPATCH_TEST_HOOKS=1 and DISPATCH_TEST_CI_BACKFILL_SPACING=50ms with a reading for each owner of the copy's heads: $(cat "$fake/ci-backfill-runs")"
hooked=$(awk -v b="$base" 'NR > b && /DISPATCH_TEST_/' "$fake/kubectl.log")
{ [ "$(wc -l <<<"$hooked")" = 1 ] && [[ $hooked == *" env DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_CI_BACKFILL_SPACING=50ms /usr/local/bin/envoy-dispatch ci-backfill "* ]] &&
  ! grep -qF DISPATCH_TEST_ "$fake/applied.yaml"; } ||
  fail "a call other than envoy-dispatch ci-backfill, or a manifest, carries a DISPATCH_TEST_ setting: $hooked"
[ "$(cut -d' ' -f2- "$fake/github-fake-admin" 2>/dev/null)" = "$(printf '%s\n' "POST http://github-fake.$ns.svc:9022/_githubfake/ci-made" \
  "PUT -H Content-Type: application/json --data {\"core\":250000} http://github-fake.$ns.svc:9022/_githubfake/limits" \
  "DELETE http://github-fake.$ns.svc:9022/_githubfake/limits")" ] ||
  fail "the switch did not stamp the fake's CI as made, raise the fake's core limit to 250000 and lower it back, once each: $(cat "$fake/github-fake-admin" 2>/dev/null)"
grep -qF -- "exec dispatch-5d9c -c envoy-dispatch -- curl -fsS --max-time 30 -X PUT " "$fake/kubectl.log" ||
  fail "the fake's core limit was not raised from the copy's Dispatch pod: $(grep -F '_githubfake' "$fake/kubectl.log")"
grep -qF -- "exec -i dispatch-5d9c -c envoy-dispatch -- /usr/local/bin/envoy-dispatch ci-lane activate --generation 3 --id loadtest-$run-lane1-activate --evidence -" "$fake/kubectl.log" ||
  fail "ci-lane activate did not run in the copy's Dispatch pod: $(grep -F 'ci-lane activate' "$fake/kubectl.log")"
# shellcheck disable=SC2016 # $1 is the backfill pod's sh's, as kubectl.log holds it
grep -qF -- "exec dispatch-5d9c -c envoy-dispatch -- sh -c b=\$1;" "$fake/kubectl.log" ||
  fail "a build that takes the spacing hook did not run its backfill in its own Dispatch pod: $(grep -F 'sh -c b=$1' "$fake/kubectl.log")"
[ ! -s "$fake/ci-backfill-pod.log" ] || fail "a build that takes the spacing hook made a backfill pod of its own: $(cat "$fake/ci-backfill-pod.log")"
activate=$(awk '$3 == "activate" { print $1; exit }' "$fake/ci-lane-calls")
serve=$(awk '$3 == "serve" { print $1; exit }' "$fake/ci-lane-calls")
backfill=$(cut -d' ' -f1 "$fake/ci-backfill-runs")
made_at=$(awk '$2 == "POST" { print $1; exit }' "$fake/github-fake-admin")
up_at=$(awk '$2 == "PUT" { print $1; exit }' "$fake/github-fake-admin")
back_at=$(awk '$2 == "DELETE" { print $1; exit }' "$fake/github-fake-admin")
polled=$(awk -v b="$base" 'NR > b && index($0, ".rc\" 2>/dev/null") { n = NR } END { print n }' "$fake/kubectl.log")
read_at=$(awk -v s="$serve" '$1 > s && $2 == "t|3|activate|t" { print $1; exit }' "$fake/ci-lane-reads")
run_at=$(rline 'run -source mix')
{ [ -n "$activate" ] && [ -n "$backfill" ] && [ -n "$serve" ] && [ -n "$read_at" ] && [ -n "$run_at" ] &&
  ((activate < backfill && backfill < serve && serve < read_at && read_at < run_at)); } ||
  fail "the switch did not activate, backfill, serve and read ci_lane_serving true, in that order, before its load (kubectl.log lines ${activate:-none}, ${backfill:-none}, ${serve:-none}, ${read_at:-none}, run ${run_at:-none})"
grep -qF "replay-mix lane1: the CI lane: waiting 30 s, until the database's clock is 10 minutes past activation 3" "$tmp/out" ||
  fail "the switch did not wait for the database's clock to pass the activation by 10 minutes before the backfill"
jq -e '.receivers == [{name: "Service listener of the load test'"'"'s own copy, run '"$run"'", platform: "namespace loadtest-test", endpoints: ["listener-6b8f"],
  replicas: [{id: "listener-6b8f", copies: true, terminating: false}]}] and (.observed_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))' \
  "$fake/ci-lane-evidence" >/dev/null || fail "ci-lane activate's evidence record is not the listener's own replicas, each copying: $(cat "$fake/ci-lane-evidence")"
copies_at=$(rline 'set env deployment/listener ENVOY_GITHUB_CI_COPIES=on') verify_at=$(rline 'set env deployment/listener ENVOY_CI_VERIFY=off')
{ [ -n "$copies_at" ] && [ -n "$verify_at" ] && ((copies_at < activate && backfill < verify_at && verify_at < serve)); } ||
  fail "the listener did not roll to ENVOY_GITHUB_CI_COPIES=on before the activation and to ENVOY_CI_VERIFY=off between the backfill and the serve (kubectl.log lines ${copies_at:-none}, ${verify_at:-none}; activate $activate, backfill $backfill, serve $serve)"
claim=$(jq -r '.hub_claim_gi // 31' "$run_dir/state.json")
streams=$(awk -v b="$base" -v want="-replicas 3 -ci-evidence -ci-evidence-max-bytes $((claim * 1073741824))" '$1 >= b && index($0, want) { print $1; exit }' "$fake/fixturebuckets-runs")
{ [ -n "$streams" ] && ((streams < copies_at)) && [ "$(awk -v b="$base" '$1 >= b' "$fake/fixturebuckets-runs" | wc -l)" = 1 ]; } ||
  fail "the switch did not make the CI copy and receipt streams with their consumers, each limited to the hub's ${claim}Gi claim, once, through fixturebuckets on the copy's NATS before the listener copied onto them and the activation (kubectl.log lines: streams ${streams:-none}, copies $copies_at, activate $activate): $(cat "$fake/fixturebuckets-runs" 2>/dev/null)"
{ [ -n "$made_at" ] && [ -n "$up_at" ] && [ -n "$polled" ] && [ -n "$back_at" ] &&
  ((activate < made_at && made_at < up_at && up_at < backfill && backfill < polled && polled < back_at && back_at < verify_at)); } ||
  fail "the switch did not stamp the fake's CI and raise its core limit after the activation and before the backfill, and lower it back after the backfill ended and before the listener's ENVOY_CI_VERIFY=off (kubectl.log lines: activate $activate, made ${made_at:-none}, up ${up_at:-none}, backfill $backfill, last poll ${polled:-none}, back ${back_at:-none}, verify $verify_at)"
lane=$run_dir/steps/lane1/ci-lane.json
jq -e --arg c "$commit_ok" --arg i "ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_ok")" '.copied == {generation: 2, op: "suspend", serving: false} and .switched == true and .why == "--ci-lane serve" and (has("suspended") | not) and .activated == 3
  and (.backfill | .started_at == "2026-12-24T09:12:00Z" and .ended_at == "2026-12-24T10:02:30Z" and .heads_listed == 1300 and .heads_written == 1234
    and .objects_published == 5678 and (.last_line | startswith("ci-backfill: started 2026-12-24T09:12:00Z, "))
    and .spacing == "50ms" and .fake_core_limit == 250000 and .fake_core_limit_after == 15000 and .fake_ci_made_at == "2026-12-24T09:11:00Z"
    and .commit == $c and .measured_commit == $c and .image == $i and .pod == "dispatch-5d9c" and (has("check") | not))
  and .evidence.receivers[0].replicas == [{id: "listener-6b8f", copies: true, terminating: false}] and .listener == {ENVOY_GITHUB_CI_COPIES: "on", ENVOY_CI_VERIFY: "off"}
  and .window.mode == "serving" and .window.check_runs == true' "$lane" >/dev/null ||
  fail "ci-lane.json does not hold the lane as restored, the switch, the backfill's start, end, heads written, spacing, the fake's core limits and the build that ran it, and the mode at the window: $(cat "$lane" 2>/dev/null)"
cmp -s "$lane" "$fake/runner/work/steps/lane1/ci-lane.json" || fail "replay-mix did not put ci-lane.json into the runner's step directory"
grep -qE 'job-files .*ci-lane.json' "$fake/kubectl.log" || fail "job-files did not ship ci-lane.json"
grep '^replay-mix-lane1 ' "$fake/runner-starts" | grep -qE -- ' -step-parts [^ ]*,ci_lane(,| )' ||
  fail "replay-mix's run does not declare the ci_lane part: $(grep '^replay-mix-lane1 ' "$fake/runner-starts")"
grep -qF 'ci-backfill: started 2026-12-24T09:12:00Z' "$run_dir/steps/lane1/ci-backfill.log" || fail "the step keeps no log of the switch's backfill"

ci_lane_clear
FAKE_CI_LANE='f|0|none|f' FAKE_CI_LANE_SERVE_READS=f run_cluster replay-mix --namespace "$ns" lane2 "${lane_args[@]}" --ci-lane serve
{ ((RC != 0)) && grep -qF "replay-mix lane2: the CI lane's step stopped the run before load: ci_lane_serving reads 'f' after envoy-dispatch ci-lane serve --generation 1" "$tmp/out"; } ||
  fail "replay-mix went on past ci_lane_serving reading false after the switch: exit $RC: $(tail -n 3 "$tmp/out")"
[ "$(cut -d' ' -f3 "$fake/ci-lane-calls" | tr '\n' ' ')" = "activate serve " ] || fail "the stopped run's switch is not activate and serve: $(cat "$fake/ci-lane-calls")"
! grep -qE '^[^ ]+-lane2 ' "$fake/runner-starts" || fail "replay-mix started a runner job after ci_lane_serving read false: $(grep -E '^[^ ]+-lane2 ' "$fake/runner-starts")"
ci_lane_restored lane2 "$(awk '$3 == "serve" { print $1; exit }' "$fake/ci-lane-calls")"

ci_lane_clear
FAKE_CI_LANE='t|3|activate|f' FAKE_CI_LANE_EMPTY_BY_WINDOW=1 run_cluster replay-mix --namespace "$ns" lane3 "${lane_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix lane3: the copy serves the CI lane (ci_lane_serving true) and ci_check_runs holds no row as its window would open, so its results routes would read an empty CI record; the run stops before load" "$tmp/out"; } ||
  fail "replay-mix went on with a copy that serves the lane and an empty ci_check_runs as its window would open: exit $RC: $(tail -n 3 "$tmp/out")"
grep -qF "replay-mix lane3: the CI lane: the copy serves the CI lane as restored, from its latest control, generation 3" "$tmp/out" ||
  fail "replay-mix did not say the copy serves the lane as restored"
[ "$(cut -d' ' -f2- "$fake/ci-lane-calls")" = "$(printf '%s\n' "ci-lane suspend --generation 4 --id loadtest-$run-lane3-suspend" "ci-lane activate --generation 5 --id loadtest-$run-lane3-activate --evidence -" "ci-lane serve --generation 5")" ] ||
  fail "a copy that serves the lane as restored did not take the switch's path, a suspension first: $(cat "$fake/ci-lane-calls")"
activate=$(awk '$3 == "activate" { print $1; exit }' "$fake/ci-lane-calls")
serve=$(awk '$3 == "serve" { print $1; exit }' "$fake/ci-lane-calls")
backfill=$(cut -d' ' -f1 "$fake/ci-backfill-runs")
{ [ -n "$backfill" ] && ((activate < backfill && backfill < serve)); } || fail "the served copy's backfill did not come between its activation and its serve"
! grep -q '^replay-mix-lane3 ' "$fake/runner-starts" || fail "replay-mix started its replay with an empty ci_check_runs as its window opened"

ci_lane_clear
base=$(wc -l <"$fake/kubectl.log")
FAKE_CI_LANE='f|2|suspend|f' FAKE_CI_BACKFILL_RC=1 run_cluster replay-mix --namespace "$ns" lane4 "${lane_args[@]}" --ci-lane serve
{ ((RC != 0)) && grep -qF "replay-mix lane4: the CI lane's step stopped the run before load: envoy-dispatch ci-backfill exited 1" "$tmp/out"; } ||
  fail "replay-mix went on past a backfill that exited 1: exit $RC: $(tail -n 3 "$tmp/out")"
backfill=$(cut -d' ' -f1 "$fake/ci-backfill-runs")
back_at=$(awk '$2 == "DELETE" { print $1; exit }' "$fake/github-fake-admin")
polled=$(awk -v b="$base" 'NR > b && index($0, ".rc\" 2>/dev/null") { n = NR } END { print n }' "$fake/kubectl.log")
{ [ "$(cut -d' ' -f2 "$fake/github-fake-admin" | tr '\n' ' ')" = "POST PUT DELETE " ] && [ -n "$backfill" ] && [ -n "$polled" ] &&
  ((backfill < polled && polled < back_at)); } ||
  fail "the fake's core limit was not lowered back once a backfill that failed ended (backfill ${backfill:-none}, last poll ${polled:-none}): $(cat "$fake/github-fake-admin" 2>/dev/null)"
! grep -q '^replay-mix-lane4 ' "$fake/runner-starts" || fail "replay-mix started its replay after a backfill that exited 1"
ci_lane_restored lane4 "$back_at"

ci_lane_clear
FAKE_CI_LANE='f|2|suspend|f' FAKE_GITHUB_FAKE_LIMITS_FAIL=1 run_cluster replay-mix --namespace "$ns" lane5 "${lane_args[@]}" --ci-lane serve
{ ((RC != 0)) && grep -qF "replay-mix lane5: the CI lane's step stopped the run before load: PUT /_githubfake/limits of the GitHub fake, sent from dispatch-5d9c, failed" "$tmp/out"; } ||
  fail "replay-mix went on past the fake refusing the backfill's core limit: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -s "$fake/ci-backfill-runs" ] || fail "replay-mix started the backfill with the fake answering production's core limit: $(cat "$fake/ci-backfill-runs")"
! grep -q '^replay-mix-lane5 ' "$fake/runner-starts" || fail "replay-mix started its replay after the fake refused the backfill's core limit"

ci_lane_clear
FAKE_CI_LANE='f|2|suspend|f' FAKE_FIXTUREBUCKETS_FAIL=-ci-evidence run_cluster replay-mix --namespace "$ns" lane6 "${lane_args[@]}" --ci-lane serve
{ ((RC != 0)) && grep -qF "fixturebuckets could not create the CI copy and receipt streams with their consumers, each stream's byte limit a hub pod's whole claim of ${claim}Gi in the copy's NATS on 3 replicas" "$tmp/out" &&
  grep -qF 'provision fixture stream ENVOY_CI_COPIES' "$tmp/out"; } ||
  fail "replay-mix went on past fixturebuckets refusing the CI streams: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ ! -s "$fake/ci-lane-calls" ] && ! grep -q '^replay-mix-lane6 ' "$fake/runner-starts"; } ||
  fail "replay-mix activated the lane or started its replay with no CI streams on the copy's NATS: $(cat "$fake/ci-lane-calls" 2>/dev/null)"

ci_lane_clear
FAKE_CI_LANE='f|2|suspend|f' FAKE_CI_LANE_MODE_BY_WINDOW=f run_cluster replay-mix --namespace "$ns" lane7 "${lane_args[@]}" --ci-lane serve
{ ((RC != 0)) && grep -qF "replay-mix lane7: the CI lane reads legacy as the window would open, and the run's setup left it serving; the run stops before load" "$tmp/out"; } ||
  fail "replay-mix went on with a switched lane that reads legacy as its window would open: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -q '^replay-mix-lane7 ' "$fake/runner-starts" || fail "replay-mix started its replay with the lane in another mode than its setup chose"

ci_lane_clear
FAKE_CI_LANE='f|2|suspend|t' FAKE_CI_LANE_MODE_BY_WINDOW=t run_cluster replay-mix --namespace "$ns" lane8 "${lane_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix lane8: the CI lane reads serving as the window would open, and the run's setup left it legacy; the run stops before load" "$tmp/out"; } ||
  fail "replay-mix went on with a lane its setup left legacy that reads serving as its window would open: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -q '^replay-mix-lane8 ' "$fake/runner-starts" || fail "replay-mix started its replay with the lane in another mode than its setup left it"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the CI lane's runs exited $RC: $(cat "$tmp/out")"
pass "replay-mix --ci-lane serve refuses another value before any kubectl call, and tenfold refuses it on a database outside the pod before creating anything; the switch makes the CI copy and receipt streams with their consumers on the copy's NATS, each limited to a hub pod's claim, before the listener copies onto them, then runs ci-lane activate, envoy-dispatch ci-backfill and ci-lane serve in the copy's Dispatch pod, in that order, waits for the database's clock to pass the activation by 10 minutes, reads ci_lane_serving true before its load, and records the lane as restored, the switch, the backfill's start, end, heads written and the build and pod that ran it, and the mode at the window in ci-lane.json, which job-files ships; the backfill alone runs under DISPATCH_TEST_HOOKS=1 and DISPATCH_TEST_CI_BACKFILL_SPACING=50ms, after the fake stamps its CI as made and answers a core limit of 250000, which it lowers back to production's once the backfill ends, failed or not; a fake that refuses the limit, and streams the copy's NATS refuses, stop the run before the backfill; a false read stops the run before load; a switch that fails puts the listener back off CI copies with ENVOY_CI_VERIFY=on, as before it; a copy that serves the lane as restored takes the same path, a suspension first; a serving copy whose ci_check_runs is empty as its window would open stops before load, naming that gap; and a window that reads another mode than the setup chose, serving or legacy, stops before load"
}

ci_lane_commit() {
  local sha=$1 parent=$2 entry file
  shift 2
  mkdir -p "$fake/git-parents" "$fake/git-diffs"
  cp -- "$fake/git-trees/$commit_ok" "$fake/git-trees/$sha"
  printf '%s\n' "$parent" >"$fake/git-parents/$sha"
  : >"$fake/git-diffs/$commit_ok..$sha"
  for entry in "$@"; do
    file=${entry%%=*}
    grep -qxF -- "$file" "$fake/git-trees/$sha" || printf '%s\n' "$file" >>"$fake/git-trees/$sha"
    mkdir -p "$fake/git-files/$sha/${file%/*}"
    printf '%s\n' "${entry#*=}" >"$fake/git-files/$sha/$file"
    printf 'diff --git a/%s b/%s\n' "$file" "$file" >>"$fake/git-diffs/$commit_ok..$sha"
  done
}

ci_lane_untouched() {
  [ ! -s "$fake/ci-lane-calls" ] && [ ! -s "$fake/ci-backfill-pod.log" ] && [ -z "$(rline 'set env deployment/listener')" ] && ! grep -q "^replay-mix-$1 " "$fake/runner-starts"
}

part_ci_lane_backfill_pod() {

local fimg lane_args head bf extra orphan differ other hooked=() file case created deleted suspend activate serve backfill exec_at pod_image job check
fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
lane_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
head=$(printf 'c%.0s' {1..40}) bf=$(printf 'b%.0s' {1..40}) extra=$(printf 'e%.0s' {1..40}) orphan=$(printf 'd%.0s' {1..40})
differ=$(printf '8%.0s' {1..40}) other=$(printf '9%.0s' {1..40})
pod_up "$tmp/root-ci-lane-pod" --github-fake 0 --github-fake-image "$fimg" --merge-window-no-record "the test's merge window worker has no record of the day"
export FAKE_FAST_SLEEP=$replay_fast_sleep
for file in packages/envoy/cmd/dispatch/ci-backfill-job.jq packages/envoy/cmd/dispatch/ci_backfill.go packages/envoy/cmd/dispatch/ci_backfill_pace.go \
  packages/envoy/cmd/dispatch/ci_backfill_spacing_test.go packages/envoy/cmd/dispatch/test_hooks.go; do
  hooked+=("$file=the head's $file, which reads DISPATCH_TEST_CI_BACKFILL_SPACING")
done
ci_lane_commit "$head" "$commit_ok" "${hooked[@]}" "packages/envoy/cmd/dispatch/main.go=the head's main.go"
ci_lane_commit "$bf" "$commit_ok" "${hooked[@]}"
ci_lane_commit "$extra" "$commit_ok" "${hooked[@]}" "packages/envoy/cmd/dispatch/main.go=another main.go"
ci_lane_commit "$orphan" "$head" "${hooked[@]}"
ci_lane_commit "$differ" "$commit_ok" "${hooked[@]}" "packages/envoy/cmd/dispatch/ci_backfill.go=not the head's ci_backfill.go"
printf '%s\n' "$head" >"$fake/git-head"
printf '%s\n' "$commit_ok" >"$fake/git-merge-base"
pod_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$bf")

base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" nohook "${lane_args[@]}" --ci-lane serve
{ ((RC != 0)) && grep -qF "replay-mix: the CI lane's switch runs the full backfill, and measured build $commit_ok's packages/envoy/cmd/dispatch/ci_backfill_pace.go reads no DISPATCH_TEST_CI_BACKFILL_SPACING" "$tmp/out"; } ||
  fail "replay-mix --ci-lane serve on a measured build without the spacing hook went on with no --ci-backfill-commit: exit $RC: $(tail -n 3 "$tmp/out")"
ci_lane_untouched nohook || fail "replay-mix switched something before refusing a measured build without the spacing hook"

for case in "$extra|replay-mix: --ci-backfill-commit $extra changes, beside the spacing hook's files, the measured build $commit_ok's packages/envoy/cmd/dispatch/main.go," \
  "$orphan|replay-mix: --ci-backfill-commit $orphan's parents are '$head', not the measured build $commit_ok alone" \
  "$differ|replay-mix: --ci-backfill-commit $differ's packages/envoy/cmd/dispatch/ci_backfill.go is not byte-equal to this checkout's head $head's" \
  "$bf|replay-mix: the measured build $commit_ok is not $other, the main commit this checkout's head $head last merged"; do
  ci_lane_clear
  [ "${case%%|*}" != "$bf" ] || printf '%s\n' "$other" >"$fake/git-merge-base"
  base=$(wc -l <"$fake/kubectl.log")
  FAKE_CI_LANE='f|2|suspend|f' run_cluster replay-mix --namespace "$ns" stopped "${lane_args[@]}" --ci-lane serve --ci-backfill-commit "${case%%|*}"
  { ((RC != 0)) && grep -qF -- "${case#*|}" "$tmp/out"; } ||
    fail "replay-mix --ci-backfill-commit ${case%%|*} went on, or did not name why: exit $RC: $(tail -n 3 "$tmp/out")"
  ci_lane_untouched stopped || fail "replay-mix switched the lane, made the backfill pod or started its replay before its check refused backfill commit ${case%%|*}"
done
printf '%s\n' "$commit_ok" >"$fake/git-merge-base"

ci_lane_clear
FAKE_CI_LANE='t|3|activate|t' run_cluster replay-mix --namespace "$ns" restored "${lane_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix restored: the CI lane's switch runs the full backfill, and measured build $commit_ok's packages/envoy/cmd/dispatch/ci_backfill_pace.go reads no DISPATCH_TEST_CI_BACKFILL_SPACING" "$tmp/out" &&
  grep -qF "replay-mix restored: the CI lane: the copy serves the CI lane as restored" "$tmp/out"; } ||
  fail "replay-mix switched a copy that serves the lane as restored with a measured build without the spacing hook and no --ci-backfill-commit: exit $RC: $(tail -n 3 "$tmp/out")"
ci_lane_untouched restored || fail "replay-mix switched something of a copy served as restored before its hook check refused it"

ci_lane_clear
base=$(wc -l <"$fake/kubectl.log")
FAKE_CI_LANE='t|3|activate|t' run_cluster replay-mix --namespace "$ns" lanepod "${lane_args[@]}" --ci-backfill-commit "$bf"
((RC == 0)) || fail "replay-mix --ci-backfill-commit on a copy that serves the lane as restored exited $RC: $(tail -n 5 "$tmp/out")"
jq -e --arg i "$pod_image" --arg run "$run" '.metadata.name == "ci-backfill" and .metadata.labels["dispatch-loadtest/run"] == $run
  and .metadata.labels["dispatch-loadtest/role"] == "ci-backfill" and .spec.restartPolicy == "Never"
  and (.spec.containers | length == 1) and .spec.containers[0].name == "envoy-dispatch" and .spec.containers[0].image == $i
  and .spec.containers[0].command == ["sleep", "infinity"] and (.spec.containers[0].resources.limits.memory == "2Gi")
  and (tostring | contains("DISPATCH_TEST_") | not)' "$fake/ci-backfill-pod.json" >/dev/null ||
  fail "the backfill pod is not one container envoy-dispatch of backfill commit $bf's image $pod_image under the run's labels, with no DISPATCH_TEST_ setting: $(cat "$fake/ci-backfill-pod.json" 2>/dev/null)"
created=$(awk '$1 == "create" { print $2; exit }' "$fake/ci-backfill-pod.log") deleted=$(awk '$1 == "delete" { print $2; exit }' "$fake/ci-backfill-pod.log")
suspend=$(awk '$3 == "suspend" { print $1; exit }' "$fake/ci-lane-calls")
activate=$(awk '$3 == "activate" { print $1; exit }' "$fake/ci-lane-calls") serve=$(awk '$3 == "serve" { print $1; exit }' "$fake/ci-lane-calls")
# shellcheck disable=SC2016 # $1 is the backfill pod's sh's, as kubectl.log holds it
backfill=$(cut -d' ' -f1 "$fake/ci-backfill-runs") exec_at=$(rline 'exec ci-backfill -c envoy-dispatch -- sh -c b=$1;')
{ [ -n "$suspend" ] && [ -n "$created" ] && [ -n "$deleted" ] && [ -n "$exec_at" ] &&
  ((suspend < created && created < activate && activate < exec_at && exec_at <= backfill && backfill < deleted && deleted < serve)); } ||
  fail "the restored copy's switch did not suspend, then run the backfill in its own pod, made before the activation and deleted after the backfill and before the serve (kubectl.log lines: suspend ${suspend:-none}, created ${created:-none}, activate $activate, exec ${exec_at:-none}, backfill $backfill, deleted ${deleted:-none}, serve $serve)"
{ grep -qF -- "exec -i dispatch-5d9c -c envoy-dispatch -- /usr/local/bin/envoy-dispatch ci-lane activate --generation 5" "$fake/kubectl.log" &&
  grep -qF -- "exec -i dispatch-5d9c -c envoy-dispatch -- /usr/local/bin/envoy-dispatch ci-lane serve --generation 5" "$fake/kubectl.log" &&
  [ "$(cut -d' ' -f2- "$fake/ci-backfill-runs")" = "/home/envoy/ci-backfill-lanepod env DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_CI_BACKFILL_SPACING=50ms /usr/local/bin/envoy-dispatch ci-backfill --steady-hour acme=0 --steady-hour cybermonklabs=0" ]; } ||
  fail "ci-lane activate and serve did not run with the measured build's binary in its Dispatch pod, or the backfill pod's run is not the hooked ci-backfill: $(cat "$fake/ci-backfill-runs")"
check=$run_dir/steps/lanepod/ci-lane.json
jq -e --arg h "$head" --arg b "$bf" --arg m "$commit_ok" --arg i "$pod_image" '.switched == true and (.why | startswith("the copy serves the CI lane as restored"))
  and (.backfill | .commit == $b and .head == $h and .measured_commit == $m and .image == $i and .pod == "ci-backfill" and .spacing == "50ms"
    and .check.main == $m and .check.backfill == $b and .check.head == $h and .check.image == $i and (.check.files | length == 5) and (.check.hook | length == 5))
  and .window.mode == "serving"' "$check" >/dev/null ||
  fail "ci-lane.json does not name the head, the measured main, the backfill commit, its image, the spacing and the check: $(cat "$check" 2>/dev/null)"
grep -qF "the CI lane's backfill runs envoy-dispatch of backfill commit $bf ($pod_image), measured build $commit_ok with head $head's spacing hook files alone" "$tmp/out" ||
  fail "replay-mix did not say which backfill commit runs the backfill beside which measured build and head"

run_cluster run-job --name ci-lane-job --namespace "$ns" --image "$fimg" --active-deadline-seconds 3600 -- \
  tenfold --namespace "$ns" --dispatch-commit "$commit_ok" --ci-lane serve --ci-backfill-commit "$bf" --ci-backfill-image "$pod_image" \
  --webhook-no-record $'one line\n--ci-lane\nserve'
((RC == 0)) || fail "run-job with --ci-backfill-commit exited $RC: $(tail -n 3 "$tmp/out")"
job=$(cat "$tmp/out")
jq -e --arg h "$head" --arg b "$bf" --arg m "$commit_ok" --arg i "$pod_image" '(.items[] | select(.kind == "ConfigMap") | .data["ci-backfill-check"] | fromjson
    | .main == $m and .backfill == $b and .head == $h and .image == $i and (.files | length == 5))
  and (.items[] | select(.kind == "Job") | .spec.template.spec.containers[0].args
    | .[-2:] == ["--ci-backfill-check", "/etc/loadtest-run-job/ci-backfill-check/ci-backfill-check.json"]
      and index(["one line\n--ci-lane\nserve"]) != null and (map(select(. == "--ci-lane")) | length == 1))' <<<"$job" >/dev/null ||
  fail "run-job did not carry its check of the backfill commit into the Job's ConfigMap and args, or split a value at its newlines into args: $job"
for case in "$(printf 'ghcr.io/cybermonklabs/legion/envoy@sha256:%s' "$(image_digest_of "$head")")|$bf|run-job: --ci-backfill-image 'ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$head")' is not backfill commit $bf's image $pod_image" \
  "$pod_image|$extra|run-job: --ci-backfill-commit $extra changes, beside the spacing hook's files, the measured build $commit_ok's packages/envoy/cmd/dispatch/main.go,"; do
  IFS='|' read -r file check job <<<"$case"
  run_cluster run-job --name ci-lane-job --namespace "$ns" --image "$fimg" --active-deadline-seconds 3600 -- \
    tenfold --namespace "$ns" --dispatch-commit "$commit_ok" --ci-lane serve --ci-backfill-commit "$check" --ci-backfill-image "$file"
  { ((RC != 0)) && grep -qF -- "$job" "$tmp/out" && ! grep -q '"kind"' "$tmp/out"; } ||
    fail "run-job printed a Job for backfill commit $check with --ci-backfill-image $file: exit $RC: $(tail -n 3 "$tmp/out")"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the backfill pod's runs exited $RC: $(cat "$tmp/out")"
pass "replay-mix --ci-lane serve refuses, before anything, a measured build whose ci-backfill reads no spacing hook unless --ci-backfill-commit names a backfill commit; it refuses one, naming why, whose diff from the measured build holds a file beside the hook's, whose parent is not the measured build, whose hook file is not the checkout's head's, or whose measured build is not the main commit the head last merged; a copy that serves the lane as restored takes the same check, refused with no backfill commit and accepted with one, whose hooked ci-backfill runs from its own image in a pod of its own made from the Dispatch pod's settings, with ci-lane activate and serve from the measured build's binary; ci-lane.json names the head, the measured main, the backfill commit, its image, the spacing and the check; run-job runs the same check in the checkout, carries its record into the Job, keeps a value with newlines one arg, and prints no Job for an image of another commit or a backfill commit the check refuses"
}

part_ci_lane_incluster_check() {

local fimg lane_args head bf img hook record bad case lane
fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
lane_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
head=$(printf 'c%.0s' {1..40}) bf=$(printf 'b%.0s' {1..40}) img=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '9%.0s' {1..64})
pod_up "$tmp/root-ci-lane-incluster" --github-fake 0 --github-fake-image "$fimg" --merge-window-no-record "the test's merge window worker has no record of the day"
export FAKE_FAST_SLEEP=$replay_fast_sleep
hook='["packages/envoy/cmd/dispatch/ci-backfill-job.jq","packages/envoy/cmd/dispatch/ci_backfill.go","packages/envoy/cmd/dispatch/ci_backfill_pace.go","packages/envoy/cmd/dispatch/ci_backfill_spacing_test.go","packages/envoy/cmd/dispatch/test_hooks.go"]'
record=$tmp/ci-backfill-check.json
jq -n --arg m "$commit_ok" --arg h "$head" --arg b "$bf" --arg i "$img" --argjson hook "$hook" \
  '{head: $h, main: $m, backfill: $b, image: $i, checked_at: "2026-12-24T09:00:00Z", hook: $hook, files: $hook}' >"$record"

for case in "backfill|.backfill = \"$(printf 'e%.0s' {1..40})\"" "main|.main = \"$head\"" "image|.image = \"${img%9}8\"" "hook|.hook |= .[:4]"; do
  bad=$tmp/ci-backfill-check-${case%%|*}.json
  jq "${case#*|}" "$record" >"$bad"
  ci_lane_clear
  base=$(wc -l <"$fake/kubectl.log")
  FAKE_CI_LANE='f|2|suspend|f' LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" "bad${case%%|*}" "${lane_args[@]}" \
    --ci-lane serve --ci-backfill-commit "$bf" --ci-backfill-image "$img" --ci-backfill-check "$bad"
  { ((RC != 0)) && grep -qF "replay-mix: --ci-backfill-check '$bad' is not run-job's record of backfill commit $bf, its image $img, on measured build $commit_ok under this cluster.sh's hook files; nothing was started" "$tmp/out"; } ||
    fail "in-cluster replay-mix took a check record of another ${case%%|*}: exit $RC: $(tail -n 3 "$tmp/out")"
  { ci_lane_untouched "bad${case%%|*}" && [ ! -s "$fake/fixturebuckets-runs" ] && [ -z "$(rline ' apply ')" ] && [ ! -e "$run_dir/steps/bad${case%%|*}" ]; } ||
    fail "in-cluster replay-mix made or started something before refusing a check record of another ${case%%|*}"
done
ci_lane_clear
FAKE_CI_LANE='f|2|suspend|f' LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" nocheck "${lane_args[@]}" \
  --ci-lane serve --ci-backfill-commit "$bf" --ci-backfill-image "$img"
{ ((RC != 0)) && grep -qF "replay-mix (in-cluster): --ci-backfill-check FILE is required with --ci-backfill-commit" "$tmp/out" && [ ! -s "$fake/ci-lane-calls" ]; } ||
  fail "in-cluster replay-mix ran the backfill commit's backfill with no check record: exit $RC: $(tail -n 3 "$tmp/out")"

ci_lane_clear
base=$(wc -l <"$fake/kubectl.log")
FAKE_CI_LANE='t|3|activate|t' LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" served "${lane_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix served: the copy serves the CI lane as restored, so the run switches it, and in-cluster mode has no git to read whether measured build $commit_ok's ci-backfill takes the spacing hook" "$tmp/out"; } ||
  fail "in-cluster replay-mix switched a copy that serves the lane as restored with no hook check: exit $RC: $(tail -n 3 "$tmp/out")"
ci_lane_untouched served || fail "in-cluster replay-mix switched something of a copy served as restored before refusing it"

ci_lane_clear
rm -f "$fake/gh.log"
FAKE_CI_LANE='f|2|suspend|f' LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" incl "${lane_args[@]}" \
  --ci-lane serve --ci-backfill-commit "$bf" --ci-backfill-image "$img" --ci-backfill-check "$record"
((RC == 0)) || fail "in-cluster replay-mix with run-job's check record exited $RC: $(tail -n 5 "$tmp/out")"
jq -e --arg i "$img" '.spec.containers[0].image == $i' "$fake/ci-backfill-pod.json" >/dev/null ||
  fail "the in-cluster backfill pod does not run --ci-backfill-image $img: $(jq -c '.spec.containers[0].image' "$fake/ci-backfill-pod.json" 2>/dev/null)"
[ ! -s "$fake/gh.log" ] || fail "in-cluster replay-mix walked gh for the backfill commit's image: $(cat "$fake/gh.log")"
lane=$run_dir/steps/incl/ci-lane.json
jq -e --arg h "$head" --arg b "$bf" --arg m "$commit_ok" --arg i "$img" --slurpfile r "$record" \
  '.switched == true and (.backfill | .commit == $b and .head == $h and .measured_commit == $m and .image == $i and .pod == "ci-backfill" and .check == $r[0])' "$lane" >/dev/null ||
  fail "ci-lane.json of the in-cluster run does not carry run-job's check record, the head and the backfill commit's image: $(cat "$lane" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the in-cluster check record's runs exited $RC: $(cat "$tmp/out")"
pass "in-cluster, replay-mix --ci-backfill-commit refuses before anything is made a --ci-backfill-check record that names another backfill commit, another measured build, another image than --ci-backfill-image or other hook files than this cluster.sh's, and refuses to go on with no record; a copy served as restored, which has no git for its hook check, is refused before its switch; with run-job's own record it runs the backfill commit's backfill from --ci-backfill-image in a pod of its own, walks no gh, and carries the record and the head into ci-lane.json"
}

part_ci_lane_outside() {

local lane_args guarded run_at lane
lane_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
replay_mix_setup "$tmp/root-ci-lane-outside"
ci_lane_clear
run_cluster replay-mix --namespace "$ns" out1 "${lane_args[@]}"
((RC == 0)) || fail "replay-mix on a database outside the pod exited $RC: $(tail -n 5 "$tmp/out")"
guarded=$(cut -d' ' -f1 "$fake/ci-lane-guarded" 2>/dev/null | tr '\n' ' ') run_at=$(rline 'run -source mix')
read -r -a guarded <<<"$guarded"
{ ((${#guarded[@]} == 2)) && [ -n "$run_at" ] && ((guarded[1] < run_at)) &&
  [ "$(cut -d' ' -f2- "$fake/ci-lane-guarded" | sort -u)" = "-target cloudsql -dsn-file \"\$f\" -instance \"\$DSN_INSTANCE\" -prod-address $(jq -r .cloudsql.prod_address "$run_dir/state.json") -instance-prefix $(jq -r .cloudsql.instance_prefix "$run_dir/state.json")" ]; } ||
  fail "replay-mix did not read the lane of its database outside the pod through the copy target guard at its setup and as its window opened, before its load: $(cat "$fake/ci-lane-guarded" 2>/dev/null)"
lane=$run_dir/steps/out1/ci-lane.json
jq -e '. == {copied: {generation: 0, op: "none", serving: false}, switched: false, window: {at: .window.at, mode: "legacy", check_runs: false}}' "$lane" >/dev/null ||
  fail "ci-lane.json of a database outside the pod is not the lane it read: $(cat "$lane" 2>/dev/null)"

ci_lane_clear
FAKE_CI_LANE_GUARD=production run_cluster replay-mix --namespace "$ns" out2 "${lane_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix out2: the CI lane: loadgen ci-lane read nothing of run $run's database through the copy target guard (-target cloudsql" "$tmp/out" &&
  grep -qF "refusing Cloud SQL target: DSN host 10.20.0.5 matches production address 10.20.0.5" "$tmp/out" && grep -qF "the run stops before load" "$tmp/out"; } ||
  fail "replay-mix went on past the guard refusing its database outside the pod: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -q '^replay-mix-out2 ' "$fake/runner-starts" || fail "replay-mix started its replay on a database the guard refused"

ci_lane_clear
FAKE_CI_LANE='t|3|activate|f' run_cluster replay-mix --namespace "$ns" out3 "${lane_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix out3: the CI lane: the copy serves the CI lane as restored, from its latest control, generation 3, on run $run's database outside the pod, where the run cannot switch it" "$tmp/out"; } ||
  fail "replay-mix went on with a copy outside the pod that serves the lane as restored: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -q '^replay-mix-out3 ' "$fake/runner-starts" || fail "replay-mix started its replay on a copy outside the pod that serves the lane"

ci_lane_clear
FAKE_CI_LANE='f|2|suspend|t' FAKE_CI_LANE_MODE_BY_WINDOW=t run_cluster replay-mix --namespace "$ns" out4 "${lane_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix out4: the CI lane reads serving as the window would open, and the run's setup left it legacy; the run stops before load" "$tmp/out"; } ||
  fail "replay-mix went on with a lane outside the pod that reads serving as its window would open: exit $RC: $(tail -n 3 "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the outside database's runs exited $RC: $(cat "$tmp/out")"
pass "on a database outside the pod, replay-mix reads the CI lane through loadgen ci-lane and the copy target guard at its setup and as its window opens, records what it read, and stops before load where the guard refuses the database, where the copy serves the lane as restored, which the run cannot switch there, and where the window reads another mode than the setup left"
}
