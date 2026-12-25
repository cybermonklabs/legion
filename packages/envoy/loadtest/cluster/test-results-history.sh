# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets tmp, ns, fake, embed_args, up_args, replay_mix_file, replay_fast_sleep, cloudsql_args, copy_args, dsn_sentinel_env and commit_ok, and its pod_up and replay_mix_setup set run and run_dir

results_history_fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
results_history_main=$(printf 'c%.0s' {1..40})

results_history_flags() {
  results_history_args=(--mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 2m)
  results_history_rates=$tmp/results-history-webhook-rates.json
  jq -n '{from: "2026-11-30T04:00:00Z", to: "2026-12-01T04:00:00Z", source: "the relay'"'"'s access lines of POST /webhook/github", lines: 24,
    deliveries: [{event: "check_run", action: "completed", count: 24, hours: [range(24) | 1]}]}' >"$results_history_rates"
}

results_history_up() {
  pod_up "$1" --github-fake 0 --github-fake-image "$results_history_fimg" --merge-window-no-record "the test's merge window worker has no record of the day"
  export FAKE_FAST_SLEEP="$replay_fast_sleep 90"
  results_history_flags
  base=$(wc -l <"$fake/kubectl.log")
}

results_history_bare() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  results_history_flags
}

results_history_start() { awk -v b="$base" -v j="secrets='/work/secrets/$1." 'NR > b && index($0, j) && index($0, "sh -c name=") { print NR; exit }' "$fake/kubectl.log"; }

results_history_after() { awk -v a="$1" -v p="$2" 'NR > a && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }

results_history_fill_line() { awk -v b="$base" 'NR > b && index($0, " -c envoy-dispatch -- sh -c f=$1; shift; ") { print NR; exit }' "$fake/kubectl.log"; }

results_history_last_line() { grep . "$1" 2>/dev/null | tail -n 1; }

results_history_names() {
  local word
  for word in "${@:2}"; do
    grep -qF -- "$word" "$1" || return 1
  done
}

results_history_step_files() { find "$run_dir/steps/$1" -maxdepth 1 -name 'results-history-*' -printf '%f\n' 2>/dev/null | sort | tr '\n' ' '; }

part_results_history_run() {

local main_image head_image hook token listener_token bodies rolled plan feed fill polled results before bg run_at webhooks window window_wait pg_stop head_at stop_at probes main_probe head_probe up_at main_at got at prev steps want job log warmup
results_history_up "$tmp/root-results-history-run"
hook=$(jq -r .secrets.github_webhook_secret "$run_dir/state.json")
token=$(jq -r .secrets.dispatch_token "$run_dir/state.json") listener_token=$(jq -r .secrets.listener_token "$run_dir/state.json")
head_image=$(jq -r .images.dispatch "$run_dir/state.json")
main_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$results_history_main")
run_cluster replay-mix --namespace "$ns" rh1 "${results_history_args[@]}" --webhook-rates "$results_history_rates" \
  --results-history --results-history-main-commit "$results_history_main"
((RC == 0)) || fail "replay-mix --results-history exited $RC: $(tail -n 5 "$tmp/out")"

bodies=$(rline 'set env deployment/listener ENVOY_GITHUB_BODIES=on') rolled=$(results_history_after "${bodies:-$base}" 'rollout status deployment/listener')
plan=$(rline ' sh results-history-plan-rh1 /work/loadgen results-history-plan ')
feed=$(results_history_start results-history-feed-rh1) fill=$(results_history_fill_line)
polled=$(awk '$2 == "/home/envoy/results-fill-rh1" { n = $1 } END { print n }' "$fake/results-fill-polls" 2>/dev/null)
results=$(results_history_start results-history-results-rh1) before=$(results_history_start results-history-capture-before-rh1)
bg=$(results_history_start background-start-rh1) run_at=$(results_history_start replay-mix-rh1)
webhooks=$(results_history_start webhooks-rh1) window=$(results_history_start results-history-window-rh1)
window_wait=$(rline 'cat /work/logs/results-history-window-rh1.rc') pg_stop=$(rline2 pg-rh1 'kill -TERM')
head_at=$(results_history_start results-history-capture-head-rh1)
stop_at=$(results_history_after "${head_at:-0}" 'scale deployment dispatch --replicas 0')
probes=$(jobs_created migrate-probe "${stop_at:-0}")
main_probe=$(awk 'NR == 1 { print $1 }' <<<"$probes") head_probe=$(awk 'NR == 2 { print $1 }' <<<"$probes")
up_at=$(results_history_after "${main_probe:-0}" 'scale deployment dispatch --replicas 1')
main_at=$(results_history_start results-history-capture-main-rh1)
steps=(
  "the listener's GitHub bodies|$bodies" "the listener's roll to them|$rolled"
  "the plan|$plan" "the feed of CI, events and documents|$feed" "the fill's start|$fill" "the fill's last poll|$polled"
  "the results written before the window|$results" "the before capture|$before" "the window's start count|$bg" "the window's run|$run_at"
  "the window's webhook sender|$webhooks" "the window's driver|$window" "the wait for the window's driver|$window_wait"
  "the stop of pg-statements at the window's end|$pg_stop" "the head capture|$head_at" "the stop of Dispatch for its final metrics|$stop_at"
  "main's probe|$main_probe" "main's start|$up_at" "the main capture|$main_at" "the head's probe again|$head_probe" "judge-input|$(rline 'loadgen judge-input')"
)
prev=0
for at in "${steps[@]}"; do
  { [ -n "${at#*|}" ] && ((${at#*|} > prev)); } || fail "the results history's ${at%%|*} is not after what comes before it (kubectl.log lines: ${steps[*]})"
  prev=${at#*|}
done
[ "$(cat "$fake/listener-bodies" 2>/dev/null)" = on ] ||
  fail "the listener's Deployment does not carry ENVOY_GITHUB_BODIES=on after replay-mix --results-history: '$(cat "$fake/listener-bodies" 2>/dev/null)'"
[ "$(awk '{ print $2 }' <<<"$probes" | tr '\n' ' ')" = "$main_image $head_image " ] ||
  fail "the main capture's probes are not of main's image and then the head's ($main_image, $head_image): $probes"
jq -e --arg c "$commit_ok" --arg i "$head_image" '.dispatch_commit == $c and .images.dispatch == $i' "$run_dir/state.json" >/dev/null ||
  fail "after the main capture the run's state does not name the head's build again: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qF "image: $main_image" "$fake/applied.yaml" ||
  fail "main's build was not rendered for the main capture"

warmup=$(grep '^replay-mix-rh1 ' "$fake/runner-starts" | grep -oE -- ' -warmup [^ ]+' | awk '{ print $2 }')
[ -n "$warmup" ] || fail "the window's run names no -warmup: $(grep '^replay-mix-rh1 ' "$fake/runner-starts")"
for want in \
  "results-history-plan-rh1 /work/loadgen results-history-plan -heads /work/copy/seeded-heads.json -out /work/steps/rh1/results-history-plan.json" \
  "results-history-feed-rh1 /work/loadgen results-history-feed -plan /work/steps/rh1/results-history-plan.json -fake http://github-fake.$ns.svc:9022 -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/results-history-feed-rh1.*/github-webhook-secret -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-feed-rh1.*/dispatch-token -out /work/steps/rh1/results-history-feed.json" \
  "results-history-results-rh1 /work/loadgen results-history-feed -plan /work/steps/rh1/results-history-plan.json -fake http://github-fake.$ns.svc:9022 -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/results-history-results-rh1.*/github-webhook-secret -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-results-rh1.*/dispatch-token -results -out /work/steps/rh1/results-history-feed.json" \
  "results-history-window-rh1 /work/loadgen results-history-window -plan /work/steps/rh1/results-history-plan.json -fake http://github-fake.$ns.svc:9022 -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/results-history-window-rh1.*/github-webhook-secret -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-window-rh1.*/dispatch-token -pg-file /work/secrets/results-history-window-rh1.*/pg-url -warmup $warmup -duration 2m -out /work/steps/rh1/results-history-window.json"; do
  job=${want%% *}
  got=$(grep "^$job " "$fake/runner-starts") || fail "replay-mix --results-history started no $job"
  # shellcheck disable=SC2053 # want is a glob: each * stands for a job's secrets directory
  [[ $got == $want ]] || fail "$job is not '$want': $got"
done
for want in before head main; do
  got=$(grep "^results-history-capture-$want-rh1 " "$fake/runner-starts") || fail "replay-mix --results-history took no $want capture"
  # shellcheck disable=SC2053 # the right side is a glob: each * stands for the job's secrets directory
  [[ $got == "results-history-capture-$want-rh1 /work/loadgen results-history-capture -plan /work/steps/rh1/results-history-plan.json -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/results-history-capture-$want-rh1."*"/dispatch-token -pg-file /work/secrets/results-history-capture-$want-rh1."*"/pg-url -label $want -fake http://github-fake.$ns.svc:9022 -concurrency "*" -out /work/steps/rh1/results-history-answers-$want.json" ]] ||
    fail "the $want capture is not loadgen results-history-capture -label $want on the copy's DSN with the fake's counts: $got"
  { [[ $got =~ \ -concurrency\ ([0-9]+)\  ]] && ((BASH_REMATCH[1] > 1)); } ||
    fail "the $want capture of every fed and filled issue reads them one at a time: $got"
done
got=$(grep '^webhooks-rh1 ' "$fake/runner-starts") || fail "the window started no webhook sender"
[[ $got == *" -rate-multiple 1 -history-plan /work/steps/rh1/results-history-plan.json -out /work/steps/rh1/webhooks.json" ]] ||
  fail "the window's webhook sender does not take the history's plan (-history-plan): $got"
grep '^replay-mix-rh1 ' "$fake/runner-starts" | grep -qE -- ' -step-parts [^ ]*,results_history(,| )' ||
  fail "the window's run does not declare the results_history part: $(grep '^replay-mix-rh1 ' "$fake/runner-starts")"
for job in results-history-feed-rh1 results-history-results-rh1 results-history-window-rh1; do
  for want in "github-webhook-secret 600 700 $hook" "dispatch-token 600 700 $token" "listener-token 600 700 $listener_token" \
    "pg-url 600 700 postgres://%64%69%73%70%61%74%63%68:"; do
    grep -qF -- "$job $want" "$fake/runner-credentials" ||
      fail "$job read no '${want%% *}' of mode 600 in a directory of mode 700 holding the run's: $(grep "^$job " "$fake/runner-credentials")"
  done
done
! grep -qF -- "$hook" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$tmp/out" 2>/dev/null ||
  fail "the listener's webhook secret is on a recorded command line or in the output"

[ "$(cut -d' ' -f2- "$fake/results-fill-runs")" = "/home/envoy/results-fill-rh1 /usr/local/bin/envoy-dispatch results-fill" ] ||
  fail "the fill is not one envoy-dispatch results-fill of the build under test: $(cat "$fake/results-fill-runs")"
grep -qF -- "-n $ns exec dispatch-5d9c -c envoy-dispatch -- sh -c f=\$1;" "$fake/kubectl.log" ||
  fail "the fill did not run in the copy's Dispatch pod: $(grep -F 'results-fill' "$fake/kubectl.log")"
{ [ "$(grep -c ' /home/envoy/results-fill-rh1$' "$fake/results-fill-polls")" = 2 ] && grep -qx 30 "$fake/sleep.log"; } ||
  fail "the fill's wait did not read it running, wait 30 s and read its exit status: $(cat "$fake/results-fill-polls")"
log=$run_dir/steps/rh1/results-history-fill.log
[ -s "$log" ] || fail "the step keeps no log of the fill"
jq -e --arg l "$(results_history_last_line "$log")" '.command == "/usr/local/bin/envoy-dispatch results-fill" and .placement == "before-window" and .exit == 0
  and (.started | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$")) and (.ended | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))
  and .last_line == $l and (has("absent") | not) and (has("why") | not)' "$run_dir/steps/rh1/results-history-fill.json" >/dev/null ||
  fail "results-history-fill.json does not record the fill before the window, its exit 0 and its log's last line: $(cat "$run_dir/steps/rh1/results-history-fill.json" 2>/dev/null)"
cmp -s "$run_dir/steps/rh1/results-history-fill.json" "$fake/runner/work/steps/rh1/results-history-fill.json" ||
  fail "results-history-fill.json did not reach the runner's step directory"
got=$(grep -F 'loadgen job-files ' "$fake/kubectl.log" | tail -n 1)
for want in results-history-fill.json results-history-feed.json results-history-window.json results-history-answers-before.json \
  results-history-answers-head.json results-history-answers-main.json results-history-unread-head.json; do
  [[ " $got " == *" $want "* ]] || fail "job-files does not ship $want: $got"
done
pass "replay-mix --results-history sets ENVOY_GITHUB_BODIES=on on the listener and waits for its roll before the history, plans one history, feeds it, fills before the window, writes the results before it and takes the before capture, runs the window's driver beside the replay with the webhook sender given the plan, takes the head capture after the drain and main's capture on main's rendered build after the final metrics, then renders the head's build back; its feed and window jobs read the copy's tokens, DSN and webhook secret by file; the fill runs in a Dispatch pod and its record holds placement, exit and its log's last line; job-files ships the history's records"
}

part_results_history_fill_absent() {

local got
results_history_up "$tmp/root-results-history-fill-absent"
FAKE_RESULTS_FILL=absent run_cluster replay-mix --namespace "$ns" rh2 "${results_history_args[@]}" --results-history
((RC == 0)) || fail "replay-mix on a build with no results-fill stopped: exit $RC: $(tail -n 5 "$tmp/out")"
got=$(jq -r 'select(.placement == "before-window" and .absent == true and .exit == 2) | .why // empty' "$run_dir/steps/rh2/results-history-fill.json" 2>/dev/null)
{ [ -n "$got" ] && [[ $got == *results-fill* ]] && grep -qxF -- "$got" "$run_dir/steps/rh2/results-history-fill.log"; } ||
  fail "results-history-fill.json does not record the fill absent, exit 2, with the line of its log that names results-fill: $(cat "$run_dir/steps/rh2/results-history-fill.json" 2>/dev/null)"
{ [ -n "$(results_history_start results-history-results-rh2)" ] && [ -n "$(results_history_start replay-mix-rh2)" ]; } ||
  fail "the run did not go on to the results before the window and the window past a build with no results-fill"
! grep -q '^results-history-capture-main-rh2 ' "$fake/runner-starts" || fail "a run with no --results-history-main-commit took a main capture"
pass "a build without results-fill is recorded absent, exit 2, with its log's line, and the run goes on to the results before the window and the window, taking no main capture without --results-history-main-commit"
}

part_results_history_fill_fails() {

local log
results_history_up "$tmp/root-results-history-fill-fails"
FAKE_RESULTS_FILL=fail run_cluster replay-mix --namespace "$ns" rh3 "${results_history_args[@]}" --results-history
((RC != 0)) || fail "a fill that failed did not stop the run: exit $RC"
log=$run_dir/steps/rh3/results-history-fill.log
jq -e --arg l "$(results_history_last_line "$log")" '.exit == 1 and $l != "" and .last_line == $l and (has("absent") | not)' "$run_dir/steps/rh3/results-history-fill.json" >/dev/null ||
  fail "the failed fill's record does not hold exit 1 and its log's last line: $(cat "$run_dir/steps/rh3/results-history-fill.json" 2>/dev/null)"
! grep -qE '^(results-history-results|results-history-capture-before|replay-mix)-rh3 ' "$fake/runner-starts" || fail "the run went on past a fill that failed"
pass "a fill before the window that fails stops the run before the results, the before capture and the window, its record holding exit 1 and its log's last line"
}

part_results_history_fill_off() {

results_history_up "$tmp/root-results-history-fill-off"
run_cluster replay-mix --namespace "$ns" off "${results_history_args[@]}" --results-history --results-fill off
((RC == 0)) || fail "replay-mix --results-fill off exited $RC: $(tail -n 5 "$tmp/out")"
[ ! -s "$fake/results-fill-runs" ] || fail "--results-fill off ran the fill: $(cat "$fake/results-fill-runs")"
jq -e '. == {command: "/usr/local/bin/envoy-dispatch results-fill", placement: "off"}' "$run_dir/steps/off/results-history-fill.json" >/dev/null ||
  fail "results-history-fill.json does not record the fill off and nothing else: $(cat "$run_dir/steps/off/results-history-fill.json" 2>/dev/null)"
{ [ -n "$(results_history_start results-history-results-off)" ] && [ -n "$(results_history_start results-history-capture-before-off)" ] &&
  [ -n "$(results_history_start results-history-window-off)" ]; } || fail "--results-fill off left out a phase of the results history other than the fill"
pass "--results-fill off runs no fill, records only its command and placement, and runs every other phase of the results history"
}

part_results_history_fill_at_minute() {

local run_at window fill results got pg_stop warmup
results_history_up "$tmp/root-results-history-fill-at-minute"
run_cluster replay-mix --namespace "$ns" minute "${results_history_args[@]}" --results-history --results-fill at-minute:1
((RC == 0)) || fail "replay-mix --results-fill at-minute:1 exited $RC: $(tail -n 5 "$tmp/out")"
results=$(results_history_start results-history-results-minute) run_at=$(results_history_start replay-mix-minute)
window=$(results_history_start results-history-window-minute) fill=$(results_history_fill_line) pg_stop=$(rline2 pg-minute 'kill -TERM')
got=$(awk '$2 == "/home/envoy/results-fill-minute" { n = $1 } END { print n }' "$fake/results-fill-polls" 2>/dev/null)
{ [ -n "$results" ] && [ -n "$run_at" ] && [ -n "$window" ] && [ -n "$fill" ] && [ -n "$got" ] && [ -n "$pg_stop" ] &&
  ((results < run_at && run_at < window && window < fill && fill < got && got < pg_stop)); } ||
  fail "the fill at minute 1 did not start after the window's run and driver and end before the window's end handling (kubectl.log lines: results ${results:-none}, run ${run_at:-none}, driver ${window:-none}, fill ${fill:-none}, last poll ${got:-none}, pg-statements stop ${pg_stop:-none})"
warmup=$(grep '^replay-mix-minute ' "$fake/runner-starts" | grep -oE -- ' -warmup [0-9]+s' | awk '{ print $2 }')
{ [ -n "$warmup" ] && grep -qx "$((${warmup%s} + 60))" "$fake/sleep.log"; } ||
  fail "the fill at minute 1 did not start a minute past the run's warm-up (${warmup:-none}) into the run: $(tr '\n' ' ' <"$fake/sleep.log")"
jq -e '.placement == "at-minute:1" and .exit == 0' "$run_dir/steps/minute/results-history-fill.json" >/dev/null ||
  fail "results-history-fill.json does not record the fill at minute 1: $(cat "$run_dir/steps/minute/results-history-fill.json" 2>/dev/null)"
cmp -s "$run_dir/steps/minute/results-history-fill.json" "$fake/runner/work/steps/minute/results-history-fill.json" ||
  fail "the window's fill record did not reach the runner's step directory before judge-input"
pass "--results-fill at-minute:1 starts the fill a minute past the run's warm-up, after the window's run and driver, and waits for it before the window's end handling, its record in the runner's step directory"
}

part_results_history_fill_alone() {

local got
results_history_up "$tmp/root-results-history-fill-alone"
run_cluster replay-mix --namespace "$ns" alone "${results_history_args[@]}" --webhook-rates "$results_history_rates" --results-fill before-window
((RC == 0)) || fail "replay-mix --results-fill before-window alone exited $RC: $(tail -n 5 "$tmp/out")"
{ [ -n "$(results_history_fill_line)" ] && jq -e '.placement == "before-window" and .exit == 0' "$run_dir/steps/alone/results-history-fill.json" >/dev/null; } ||
  fail "--results-fill alone did not run and record the fill: $(cat "$run_dir/steps/alone/results-history-fill.json" 2>/dev/null)"
[ "$(results_history_step_files alone)" = "results-history-fill.json results-history-fill.log " ] ||
  fail "--results-fill alone wrote another file of the results history than the fill's record and log: $(results_history_step_files alone)"
! grep -qE '^results-history-[a-z-]+-alone ' "$fake/runner-starts" || fail "--results-fill alone ran a job of the results history: $(grep -E '^results-history-' "$fake/runner-starts")"
got=$(grep '^replay-mix-alone ' "$fake/runner-starts")
[[ $got != *results_history* ]] || fail "--results-fill alone declared the results_history part: $got"
[[ $(grep '^webhooks-alone ' "$fake/runner-starts") != *-history-plan* ]] || fail "--results-fill alone gave the webhook sender a history plan"
[ ! -e "$fake/listener-bodies" ] || fail "--results-fill alone set ENVOY_GITHUB_BODIES on the listener"
pass "--results-fill before-window alone fills and writes only the fill's record and log, runs no other job of the results history, declares no results_history part, gives the webhook sender no plan and sets nothing on the listener"
}

part_results_history_neither() {

local got
results_history_up "$tmp/root-results-history-neither"
run_cluster replay-mix --namespace "$ns" plain "${results_history_args[@]}" --webhook-rates "$results_history_rates"
((RC == 0)) || fail "replay-mix with neither flag exited $RC: $(tail -n 5 "$tmp/out")"
{ [ ! -s "$fake/results-fill-runs" ] && [ -z "$(results_history_step_files plain)" ] && ! grep -qE '^results-history-[a-z-]+-plain ' "$fake/runner-starts" &&
  [ ! -e "$fake/listener-bodies" ]; } ||
  fail "a run with neither --results-history nor --results-fill ran, recorded or set something of them: $(results_history_step_files plain)"
got=$(grep '^webhooks-plain ' "$fake/runner-starts")
[[ $got == *" -rate-multiple 1 -out /work/steps/plain/webhooks.json" ]] || fail "the webhook sender of a run without --results-history changed: $got"
pass "a run with neither --results-history nor --results-fill runs, records and sets none of them, and its webhook sender is unchanged"
}

part_results_history_flag_refusals() {

local bad flags words main_image
results_history_bare "$tmp/root-results-history-flag-refusals"
main_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$results_history_main")
for bad in "--results-history --merges-per-day 100|--results-history|--merges-per-day" \
  "--results-history-main-commit $results_history_main|--results-history-main-commit|--results-history" \
  "--results-history --results-history-main-image $main_image|--results-history-main-image|--results-history-main-commit" \
  "--results-history --results-history-main-commit cafe|--results-history-main-commit 'cafe'" \
  "--results-history --results-history-main-commit $results_history_main --results-history-main-image $main_image|--results-history-main-image|LOADTEST_CLUSTER_IN_CLUSTER" \
  "--results-fill sometimes|--results-fill 'sometimes'" \
  "--results-fill at-minute:2|--results-fill 'at-minute:2'|--duration 2m" \
  "--results-history --results-fill at-minute:x|--results-fill 'at-minute:x'"; do
  read -r -a flags <<<"${bad%%|*}"
  IFS='|' read -r -a words <<<"${bad#*|}"
  run_cluster replay-mix --namespace "$ns" bad "${results_history_args[@]}" "${flags[@]}"
  { ((RC != 0)) && results_history_names "$tmp/out" "${words[@]}"; } ||
    fail "replay-mix took ${bad%%|*}, or its refusal does not name ${words[*]}: exit $RC: $(tail -n 3 "$tmp/out")"
done
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" bad "${results_history_args[@]}" --results-history --results-history-main-commit "$results_history_main"
{ ((RC != 0)) && results_history_names "$tmp/out" --results-history-main-image "$results_history_main"; } ||
  fail "in-cluster replay-mix took a main commit with no image, or its refusal does not name the image flag and the commit: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -s "$fake/kubectl-count" ] || fail "a refused replay-mix called kubectl: $(cat "$fake/kubectl.log")"
pass "replay-mix refuses, before any kubectl call, naming the flag and value it refuses: --results-history beside --merges-per-day, its main flags without it or each other, a main commit that is no sha, a main image outside in-cluster mode and none in it, and --results-fill other than before-window, off or a whole minute of the window"
}

part_results_history_no_fake() {

local bad flags words
replay_mix_setup "$tmp/root-results-history-no-fake"
results_history_flags
for bad in "--results-history|--results-history|--github-fake" "--results-fill off --results-history|--results-history|--github-fake" \
  "--results-fill before-window|--results-fill before-window|--github-fake"; do
  read -r -a flags <<<"${bad%%|*}"
  IFS='|' read -r -a words <<<"${bad#*|}"
  run_cluster replay-mix --namespace "$ns" nofake "${results_history_args[@]}" "${flags[@]}"
  { ((RC != 0)) && results_history_names "$tmp/out" "${words[@]}" && [ ! -d "$run_dir/steps/nofake" ] && ! grep -q -- '-nofake ' "$fake/runner-starts" 2>/dev/null; } ||
    fail "replay-mix on a copy with no GitHub fake took ${bad%%|*}, made its step or started a job, or its refusal does not name ${words[*]}: exit $RC: $(tail -n 3 "$tmp/out")"
done
pass "on a copy with no GitHub fake, replay-mix refuses --results-history and a --results-fill other than off before it makes its step or starts a job, naming the flag and --github-fake"
}

part_results_history_outside_pod() {

replay_mix_setup "$tmp/root-results-history-outside-pod" --github-fake 0 --github-fake-image "$results_history_fimg" \
  --merge-window-no-record "the test's merge window worker has no record of the day"
results_history_flags
run_cluster replay-mix --namespace "$ns" outside "${results_history_args[@]}" --results-history
{ ((RC != 0)) && results_history_names "$tmp/out" "--results-fill before-window" "--results-fill off" && [ ! -d "$run_dir/steps/outside" ] &&
  ! grep -q -- '-outside ' "$fake/runner-starts" 2>/dev/null; } ||
  fail "replay-mix on a database outside the pod took the fill before the window, or its refusal does not name the placement and off: exit $RC: $(tail -n 3 "$tmp/out")"
pass "on a database outside the copy's Postgres pod, replay-mix --results-history refuses the fill before the window before it makes its step or starts a job, naming the placement and off"
}

part_results_history_tenfold_outside() {

results_history_bare "$tmp/root-results-history-tenfold-outside"
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${results_history_args[@]}" \
  --github-fake 0 --github-fake-image "$results_history_fimg" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery" --results-history
{ ((RC != 0)) && results_history_names "$tmp/out" "--results-fill before-window" "--database cloudsql" && no_create && [ ! -s "$fake/kubectl-count" ]; } ||
  fail "tenfold --database cloudsql took --results-history's fill, called kubectl before refusing it, or its refusal does not name the placement and the database: exit $RC: $(tail -n 3 "$tmp/out")"
pass "tenfold --database cloudsql --results-history refuses the fill before the window before any kubectl call, naming the placement and the database"
}

part_results_history_run_job() {

local bad flags words main_image wrong job
results_history_bare "$tmp/root-results-history-run-job"
main_image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$results_history_main")
wrong=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_ok")
job=(run-job --name results-history-job --namespace "$ns" --image "$results_history_fimg" --active-deadline-seconds 3600 -- tenfold --namespace "$ns" --dispatch-commit "$commit_ok" --results-history)
run_cluster "${job[@]}" --results-history-main-commit "$results_history_main" --results-history-main-image "$main_image" --results-fill at-minute:5
((RC == 0)) || fail "run-job with the main capture's flags exited $RC: $(tail -n 3 "$tmp/out")"
jq -e --arg c "$results_history_main" --arg i "$main_image" '.items[] | select(.kind == "Job") | .spec.template.spec.containers[0].args
  | index(["--results-history"]) != null and index(["--results-history-main-commit", $c]) != null
    and index(["--results-history-main-image", $i]) != null and index(["--results-fill", "at-minute:5"]) != null' "$tmp/out" >/dev/null ||
  fail "run-job did not pass the results history's flags through to the Job: $(cat "$tmp/out")"
for bad in "--results-history-main-commit $results_history_main|--results-history-main-image|$results_history_main" \
  "--results-history-main-image $main_image|--results-history-main-image|--results-history-main-commit" \
  "--results-history-main-commit $results_history_main --results-history-main-image $wrong|'$wrong'|$main_image" \
  "--results-history-main-commit $results_history_main --results-history-main-image $main_image --results-history-main-image $main_image|--results-history-main-image"; do
  read -r -a flags <<<"${bad%%|*}"
  IFS='|' read -r -a words <<<"${bad#*|}"
  run_cluster "${job[@]}" "${flags[@]}"
  { ((RC != 0)) && results_history_names "$tmp/out" "${words[@]}" && ! grep -q '"kind"' "$tmp/out"; } ||
    fail "run-job printed a Job for ${bad%%|*}, or its refusal does not name ${words[*]}: exit $RC: $(tail -n 3 "$tmp/out")"
done
pass "run-job passes the results history's flags to the Job and refuses, printing no manifest and naming the flag and value, a main commit with no image, an image with no commit, another commit's image and a flag given twice"
}
