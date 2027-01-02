# shellcheck shell=bash
# shellcheck disable=SC2154

readonly argument_bytes=131072
long_loadgen=${CLUSTER_TEST_LOADGEN:-}
[[ -z $long_loadgen || $long_loadgen == /* ]] || long_loadgen=$here/../../../../$long_loadgen

shape_long_log() {
  jq -nr --argjson sessions "$1" --argjson rebuilds "$2" --argjson t "$3" '
    def line($s; $msg; $fields): "time=\($t + $s | todateiso8601) level=INFO msg=\"\($msg)\" \($fields)";
    line(-3500; "dispatch: starting the index upkeep"; ""),
    (range(0; $rebuilds) | "public.meaning_vectors_p_project\(1000 + .)" as $table
      | line(-3400 + . * 4; "dispatch: index upkeep started"; "table=\($table) statement=rebuild index=\($table)_issue_hnsw busy_cores=3.5 current_cores=48"),
        line(-3398 + . * 4; "dispatch: index upkeep rebuild"; "table=\($table) index=\($table)_issue_hnsw outcome=completed")),
    (range(-100; 240) | line(. * 30; "dispatch: request"; "method=GET route=/api/v1/search path=/api/v1/search status=200 elapsed_ms=\(140 + . % 7)")),
    (range(0; $sessions) | (if . < 90 then 19398656 + . else 0 end) as $read
      | line(600 + . * 6; "dispatch: meaning vector prewarm session read";
        "pass=\(54 + (. / 3 | floor)) session=\(. % 3) scope=rerank sequential_bytes=\($read * 2) sequential_seconds=0.689308973 probe_bytes=0 probe_seconds=0.137098835 graphs_recorded=18 graphs_left=0 read_bytes=\($read) read_ms=396"))'
}

readonly long_override='copy_is_ours() { :; }'$'\n'$one_look_to_arms

shape_long_run() {
  local from=$1 sessions=$2 rebuilds=$3 code=$long_override$'\n'${4:-} step dir window prewarm=""
  local -A items=([stop]=stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3
    [restart]=restart:DISPATCH_MEANING_PREWARM_SESSIONS=3
    [restart-2]=restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs,DISPATCH_MEANING_PREWARM_SESSIONS=3)
  for step in "${long_steps[@]}"; do prewarm+=${prewarm:+,}${items[$step]}; done
  [ -x "$long_loadgen" ] || fail "this part runs the real loadgen: name its binary in CLUSTER_TEST_LOADGEN"
  shape_setup
  reset_fake
  export FAKE_REAL_LOADGEN=$long_loadgen FAKE_STALL_LINES=$sessions FAKE_BUILD_SETTINGS="${production_settings[*]}"
  for step in shape "${long_steps[@]/#/prewarm-}"; do
    dir=$fake/runner/work/steps/$step window='[-240, 7200]'
    [ "$step" != shape ] || window='[-3600, -30]'
    mkdir -p "$dir"
    jq -n --argjson t "$from" --argjson w "$window" '{window_start: ($t + $w[0] | todateiso8601), window_end: ($t + $w[1] | todateiso8601)}' >"$dir/meta.json"
    jq -n --arg s "$step" '{step: $s, request_line_p95: {search: 0.8}}' >"$dir/judge-input.json"
    jq -n --arg s "$step" '{config: {step: $s}, mix: {mix_sha256: "mix", copy_sha256: "copy", corpus_multiple: 1, rate_multiple: 1, session_multiple: 1, entries: []}}' >"$dir/summary.json"
  done
  jq -nc --argjson t "$from" '{address: "10.0.0.1:8766", pod: "dispatch-5d9c", start_time: ($t - 7200 | todateiso8601),
    scrapes: [range(-3610; 0; 5) | {at: ($t + . | todateiso8601), series: {requests_count: (. + 4000)}}]}' >"$fake/runner/work/steps/shape/envoy-processes.jsonl"
  shape_long_log "$sessions" "$rebuilds" "$from" >"$fake/followlog.dispatch-5d9c"
  run_cluster_override "$code" shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" "${production_flags[@]}" --drop-neighbours --prewarm "$prewarm" \
    --prewarm-duration 4m --prewarm-at 33m --prewarm-past-60 "${long_steps[0]}" --prewarm-past-60-size 6m --prewarm-scope-bytes 10000000000
}

job_log_files() {
  local out=$1 dir=$2 name
  mkdir -p "$dir"
  awk -v d="$dir" '$1 != "loadtest-file" { next }
    $4 == "begin" {
      sub_dir = $3
      if (sub(/\/[^\/]*$/, "", sub_dir) && !made[sub_dir]++) system("mkdir -p \"" d "/" sub_dir "\"")
      printf "" >(d "/" $3 ".b64")
      close(d "/" $3 ".b64")
      sums[$3] = $6
    }
    NF == 5 { print $5 >>(d "/" $3 ".b64"); close(d "/" $3 ".b64") }
    END { for (name in sums) print sums[name] "  " name >(d "/.sums") }' "$out"
  while read -r _ name; do
    base64 -d <"$dir/$name.b64" >"$dir/$name" || fail "the Job's log holds a line of $name that is no base64"
    rm -f -- "$dir/$name.b64"
  done <"$dir/.sums"
  (cd -- "$dir" && sha256sum --quiet -c .sums) || fail "the Job's log does not hold each file whole (above)"
}

shape_long_kept() {
  local sessions=$1 rebuilds=$2 got=$tmp/long-kept report=$tmp/long-report step id file runner=$fake/runner/work/steps first=${long_steps[0]} next started line name want=clone
  local -a files
  local -A ended=()
  ((RC == 0)) || fail "shape with $sessions prewarm sessions and $rebuilds rebuilds exited $RC: $(cat "$tmp/out")"
  for id in "${long_steps[@]}"; do case $id in stop) want+=" stop start" ;; *) want+=" restart" ;; esac; done
  [ "$(scratch_verbs | cut -d' ' -f1 | grep -vx set | paste -sd' ')" = "$want delete" ] ||
    fail "the run did not stop and start its instance for the step stop, restart it for each other step and delete it: $(scratch_verbs)"
  job_log_files "$tmp/out" "$got"
  for file in judge-input.json meta.json summary.json graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json run-measured.json run.json verbs.json shape.json \
    related-checks.json kept-lines.json kept-lines.jsonl.gz server-speed.json round-trip-before.json round-trip-after.json network-limit.json; do
    cmp "$got/$file" "$runner/shape/$file" || fail "the Job's log lacks the measured step's $file, or holds other bytes than the runner's"
  done
  while IFS=' ' read -r line _ name _; do
    [ -n "${ended[$name]:-}" ] || ended[$name]=${line%%:*}
  done < <(grep -nE '^loadtest-file [^ ]+ [^ ]+ end$' "$tmp/out")
  for id in "${long_steps[@]}"; do
    step=prewarm-$id
    files=("judge-input-$id.json" "meta-$id.json" "summary-$id.json" "prewarm-log-$id.txt" "prewarm-rate-$id.json" "graphs-warm-$id.json" "prewarm-$id.json" "prewarm-arm-$id.json")
    [ "$id" != "$first" ] || files+=("prewarm-end-$id.json")
    case $id in stop) next=${long_steps[1]:+prewarm-${long_steps[1]}} ;; restart) next=prewarm-restart-2 ;; *) next="" ;; esac
    name="shape: index upkeep: "
    [ -z "$next" ] || name="replay-mix $next: mix "
    started=$(grep -nF -m1 "$name" "$tmp/out" | cut -d: -f1)
    for file in "${files[@]}"; do
      cmp "$got/$file" "$runner/$step/$file" || fail "the Job's log lacks the restart step $step's $file, or holds other bytes than the runner's"
      ((${ended[$file]:-999999999} < ${started:-0})) || fail "the restart step $step's $file did not go to the Job's log before the step ${next:-of the end} started"
    done
    jq -e --arg p "steps/$step/" '[.files[] | select(has("held_as") or has("left_out") | not) | .name] | length > 0 and all(.[]; startswith($p))' "$got/steps/$step/files.json" >/dev/null ||
      fail "the restart step $step handed none of its other files over as it ended: $(cat "$got/steps/$step/files.json" 2>/dev/null)"
    while IFS= read -r file; do
      cmp "$got/$file" "$runner/${file#steps/}" || fail "the restart step $step handed $file over with other bytes than the runner's"
    done < <(jq -r '.files[] | select(has("held_as") or has("left_out") | not) | .name' "$got/steps/$step/files.json")
    ((${ended[steps/$step/files.json]:-999999999} < ${started:-0})) || fail "the restart step $step's other files did not go to the Job's log before the step ${next:-of the end} started"
    jq -e --argjson s "$sessions" '.session_totals.lines == $s and (.session_reads | length) == $s and .session_totals.read_bytes > 0' "$got/prewarm-rate-$id.json" >/dev/null ||
      fail "prewarm-rate-$id.json does not hold the $sessions sessions with their bytes: $(jq -c .session_totals "$got/prewarm-rate-$id.json")"
    jq -e --arg id "$id" --arg first "$first" '.name == $id and ($id != $first or .to_prewarm_end.length_s > 0)' "$got/prewarm-$id.json" >/dev/null ||
      fail "prewarm-$id.json is not the step's report: $(jq -c '{name, to_prewarm_end}' "$got/prewarm-$id.json")"
  done
  jq -e --slurpfile r "$got/prewarm-rate-$first.json" '.ended == "prewarm_end" and .bytes_read > 0 and .bytes_read == $r[0].session_totals.read_bytes
    and .bytes_left == 10000000000 - .bytes_read and .projected_end == null and (has("bytes_missing") | not)' "$got/prewarm-end-$first.json" >/dev/null ||
    fail "prewarm-end-$first.json does not hold the bytes that prewarm-rate-$first.json totals: $(cat "$got/prewarm-end-$first.json"), $(jq -c .session_totals "$got/prewarm-rate-$first.json")"
  jq -e --argjson n "$rebuilds" --arg ids "${long_steps[*]}" '($ids | split(" ") | map("prewarm-" + .)) as $steps
    | .index_upkeep.in_build == true and (.index_upkeep.started | length) == $n and (.index_upkeep.rebuilds | length) == $n
    and ([.prewarm_steps[].step] == $steps) and all(.prewarm_steps[]; .restart_to_accepting_s > 5 and (has("skipped") | not))
    and .prewarm_steps[0].past_60.ended == "prewarm_end" and .prewarm_rate_exit == ({shape: 0} + ([$steps[] | {(.): 0}] | add))
    and .void_step == null and .warmup.replay == null and ([.steps[].step] == ["graphs-warm-shape"]) and .settings != null and .hub_claim != null' "$got/shape.json" >/dev/null ||
    fail "shape.json does not hold the run's $rebuilds rebuilds, its restart steps ${long_steps[*]} and their exits: $(jq -c '{index_upkeep: (.index_upkeep | {in_build, started: (.started | length)}), prewarm_steps, prewarm_rate_exit, void_step, steps, warmup}' "$got/shape.json")"
  mkdir -p "$report/run"
  find "$got" -maxdepth 1 -type f ! -name .sums -exec cp -- {} "$report/run/" \;
  jq -e '.void.server_metrics.gaps == []' "$got/judge-input.json" >/dev/null ||
    fail "the measured step's judge-input.json holds no reading of its servers' metrics: $(jq -c .void "$got/judge-input.json")"
  jq --slurpfile s "$got/shape.json" '. + {layout: "A", server_commit: "c0ffee0", production_settings: [$s[0].production_env | to_entries[] | {name: .key, rule: "the run gave it"} + .value]}' "$got/run.json" >"$report/run/run.json"
  jq -n '{monthly_usd: {zonal: {total: 500}, regional: {total: 1000}}}' >"$report/run/price.json"
  "$long_loadgen" judge -step "$report/run" -vcpus 96 >"$report/judged" 2>&1 || true
  [ -s "$report/run/report.json" ] || fail "loadgen judge wrote no report of the measured step: $(tail -n 5 "$report/judged")"
  "$long_loadgen" shapes-report -recall-not-gating -rehearsal "a trial that replays no hour" -run "long:alone:$report/run" -alone-extra "$report/run/price.json" -out "$report/out" >"$report/said" 2>&1 || true
  jq -e --argjson n "$rebuilds" --arg ids "${long_steps[*]}" '.shapes[0].runs[0] | ([.prewarm[].step] | sort) == ($ids | split(" ") | sort) and all(.prewarm[]; .restart_to_ready_s >= 0)
    and (.index_upkeep.rebuilds | length) == $n and all(.index_upkeep.rebuilds[]; .ended.outcome == "completed")' "$report/out/shapes.json" >/dev/null ||
    fail "shapes-report does not read the restart steps ${long_steps[*]} and the $rebuilds rebuilds of the run: $(cat "$report/said"); $(jq -c '.shapes[0].runs[0] | {prewarm, upkeep: (.index_upkeep.rebuilds | length)}' "$report/out/shapes.json" 2>/dev/null)"
  jq -e '.shapes[0].runs[0] | (.not_counted // "") == "" and any(.lines[]; .id == "void.server_metrics" and .state == "pass")' "$report/out/shapes.json" >/dev/null ||
    fail "the report of the run finds no version pass or no reading of its servers' metrics in what the run recorded: $(jq -c '.shapes[0].runs[0] | {not_counted, void_reasons}' "$report/out/shapes.json" 2>/dev/null)"
}

shape_long_sessions() {
local from=$EPOCHSECONDS record
long_steps=("$@")
record=$fake/runner/work/steps/prewarm-$1/prewarm-rate-$1.json
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-long-prewarm
shape_long_run "$from" 360 2
[ -s "$record" ] && (($(wc -c <"$record") > argument_bytes)) ||
  fail "loadgen prewarm-rate wrote no record over $argument_bytes bytes, the most that one argument takes: $(wc -c <"$record")"
shape_long_kept 360 2
pass "a shape run whose restarts each log 360 prewarm sessions, a prewarm-rate record over $argument_bytes bytes, ends after its restart steps ($*) with prewarm-end-$1.json's bytes_read the record's own total, each step's files byte for byte in the Job's log before the next step or the run's last files start, those files (shape.json, related checks, kept lines, idle readings) too, and shapes-report reads each restart"
}

part_shape_long_prewarm() { shape_long_sessions stop; }

part_shape_long_restarts() { shape_long_sessions restart restart-2; }

part_shape_three_restarts() {

local code got=$tmp/three-kept runner=$fake/runner/work/steps id step kind asked ready file last=1
local -a files order=()
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-three-restarts
code='eval "with_$(declare -f replay_mix_run)"
replay_mix_run() { if [ "$1" = shape ]; then mkdir -p "$RUN_DIR/steps/shape"; else with_replay_mix_run "$@"; fi; }
shape_idle_readings() { :; }'
long_steps=(stop restart restart-2)
shape_long_run "$EPOCHSECONDS" 3 2 "$code"
((RC == 0)) || fail "shape with the steps ${long_steps[*]} and no measured replay exited $RC: $(cat "$tmp/out")"
[ "$(paste -sd' ' "$fake/steps-current")" = "prewarm-stop prewarm-restart prewarm-restart-2" ] &&
  [ "$(scratch_verbs | cut -d' ' -f1 | grep -vx set | paste -sd' ')" = "clone stop start restart restart delete" ] ||
  fail "the run did not stop and start its instance, restart it, restart it again and delete it, a step for each: $(paste -sd' ' "$fake/steps-current"); $(scratch_verbs)"
jq -e '[.prewarm_steps[] | [.step, .kind, .settings, .skipped]] == [
    ["prewarm-stop", "stop", {DISPATCH_MEANING_PREWARM_SCOPE: "rerank", DISPATCH_MEANING_PREWARM_SESSIONS: "3"}, null],
    ["prewarm-restart", "restart", {DISPATCH_MEANING_PREWARM_SESSIONS: "3"}, null],
    ["prewarm-restart-2", "restart", {DISPATCH_MEANING_PREWARM_SCOPE: "graphs", DISPATCH_MEANING_PREWARM_SESSIONS: "3"}, null]]' "$runner/shape/shape.json" >/dev/null ||
  fail "shape.json does not hold the stop and the two restarts in their order, each with its own settings: $(jq -c .prewarm_steps "$runner/shape/shape.json")"
job_log_files "$tmp/out" "$got"
for id in "${long_steps[@]}"; do
  step=prewarm-$id kind=${id%-2}
  order+=("$id-served=$(kline_after "$last" 'scale deployment dispatch --replicas 1')")
  asked=$(awk -v v="$kind" -v n="$last" '$2 == v && $1 > n { print $1; exit }' "$fake/scratch-sql-calls")
  order+=("$id-asked=$asked")
  if [ "$id" = stop ]; then
    asked=$(awk '$2 == "start" { print $1 }' "$fake/scratch-sql-calls")
    order+=("stop-started=$asked")
  fi
  ready=$(kline_after "${asked:-0}" '# prewarm-ready') last=$(kline "job-files -tree /work/steps/$step ")
  order+=("$id-accepts=$ready" "$id-walkable=$(kline "-out /work/steps/$step/graphs-warm-$id.json")" "$id-reports=$(kline "prewarm-report -step /work/steps/$step ")" "$id-kept=$last")
  files=("judge-input-$id.json" "meta-$id.json" "summary-$id.json" "prewarm-log-$id.txt" "prewarm-rate-$id.json" "graphs-warm-$id.json" "prewarm-$id.json" "prewarm-arm-$id.json")
  [ "$id" != stop ] || files+=("prewarm-end-$id.json")
  for file in "${files[@]}"; do
    cmp "$got/$file" "$runner/$step/$file" || fail "the Job's log lacks the step $step's $file, or holds other bytes than the runner's"
  done
  jq -e --arg d "steps/$step/" --arg id "$id" --arg ids "${long_steps[*]}" '[.files[] | select(has("left_out") | not) | .name] as $in | [.files[].name] as $all
    | all($ARGS.positional[]; ($d + .) as $own | any($in[]; . == $own))
    and all($ids | split(" ")[] | select(. != $id); "-\(.)." as $other | all($all[]; contains($other) | not))' "$got/steps/$step/files.json" --args "${files[@]}" >/dev/null ||
    fail "the handover's list of the step $step does not name each of its own files as in the log, or names another step's: $(jq -c '[.files[] | {name, left_out}]' "$got/steps/$step/files.json")"
  jq -e --arg id "$id" --arg kind "$kind" --slurpfile arm "$got/prewarm-arm-$id.json" --slurpfile v "$runner/shape/verbs.json" '
    def s: capture("^(?<t>[^.Z]+)(?<f>\\.[0-9]+)?Z$") | (.t + "Z" | fromdateiso8601) + ("0" + (.f // ".0") | tonumber);
    ([$v[0] | to_entries[] | select(.value.verb == $kind) | .key][if $id == "restart-2" then 1 else 0 end]) as $k
    | (.restart_requested_at | s) as $at | .name == $id and $at == ($arm[0].requested_at | s)
    and $at >= ($v[0][$k - 1].returned_at | s) and $at <= ($v[0][$k].requested_at | s)' "$got/prewarm-$id.json" >/dev/null ||
    fail "the step $step's report does not count from its own restart's request: $(jq -c '[.name, .restart_requested_at]' "$got/prewarm-$id.json"), $(jq -c 'map([.verb, .requested_at, .returned_at])' "$runner/shape/verbs.json")"
done
in_order "${order[@]}" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" "deleted=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
pass "in one shape run the stop step, a restart and a second restart follow one another with the real runs' settings, each once the step before it is reported and handed over; the stopped instance is started again and accepts a fresh connection before anything follows; each step's files are in the Job's log and in the handover's list under its own id, its report counts from its own restart's request, and the run's clean-up follows the last"
}

agents_load() {
  jq --argjson target "$1" --arg s "$(sha256sum <"$replay_schedule_file" | cut -d' ' -f1)" '
    3600 as $n | {schema: 2, families_version, source,
      routes: [.routes[] | select(.method == "GET" and (.route == "/api/v1/priorities" or .route == "/api/v1/references/questions"))
        | del(.forms, .search_shapes, .calls, .db_ms, .modeled)
        + {requests_per_day: (24 * $n), requests_per_hour: [range(24) | if . == 22 then $n else 0 end], in_hour: {agents: $n, browsers: 0, once: 0},
          caller_kinds: {session: $n}, user_agents: [{product: "pi-envoy", requests: $n}]}],
      agents: {target: $target, registered: 2289, connected: 2289, multiple: ($target / 2289), hour: "2026-11-30T22:00:00Z", page: {rules: "4", rates: "7"},
        week_sha256: "week", hour_sha256: "hour", capture_sha256: ["capture"], schedule_sha256: $s, closes: {share: 0, source: "given"}}}' "$here/../testdata/mix/mix-fixture.json"
}

part_shape_agents_order() {

local public=$tmp/public-projects-agents.json load=$tmp/mix-agents-22890.json step_load=$tmp/mix-agents-27468.json args=() a prev="" step start want run_dir sender_s shape=$fake/runner/work/steps/shape states=/work/steps/memory/connection-memory-states-memory.json
local -a order=(shape headroom-1.2 memory prewarm-stop prewarm-restart prewarm-restart-2 swap-index)
[ -x "$long_loadgen" ] || fail "this part runs the real loadgen: name its binary in CLUSTER_TEST_LOADGEN"
agents_load 22890 >"$load" && agents_load 27468 >"$step_load" || fail "the loads by agents could not be made from the fixture"
swap_setup
webhook_rates_setup
jq --slurpfile full "$here/../testdata/mix/copy.json" '$full[0] + .' "$reuse" >"$reuse.full" && mv -- "$reuse.full" "$reuse"
jq --slurpfile copy "$reuse" '.public_projects += [$copy[0].project_spans[].project] | del(.count, .created_at)' "$public_projects" >"$public"
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-agents-order FAKE_REAL_PLAN=$long_loadgen FAKE_FAST_SLEEP="1800 $FAKE_FAST_SLEEP"
mkdir -p "${shape%/*}/memory" "${shape%/*}/prewarm-stop" && printf '{"states": []}\n' >"$fake/runner$states"
jq -n '{window_start: (now - 240 | todateiso8601), window_end: (now + 7200 | todateiso8601)}' >"${shape%/*}/prewarm-stop/meta.json"
printf '%s\n' "$swap_start_line" "$swap_failed_line" >"$fake/followlog.dispatch-5d9c-r2"
for a in "${start_args[@]}"; do
  case $prev in --mix) a=$load ;; --rate-multiple | --session-multiple) a=10 ;; --duration) a=15m ;; --public-projects) a=$public ;; esac
  args+=("$a") prev=$a
done
FAKE_KILL_REPLACES=dispatch-5d9c-r2 run_cluster_override "$one_look_to_arms" shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${args[@]}" --delete-after "$da" \
  --share 0.1 --schedule "$replay_schedule_file" --schedule-start-minute 39 \
  --github-fake sample --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})" --merges-per-day 1450 \
  --merge-window-no-record "the test's merge window worker has no record of the day" --webhook-rates "$wrates" \
  --headroom 1.2 --headroom-mix "1.2=$step_load" --headroom-duration 1m --connection-memory-split \
  --prewarm stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3,restart:DISPATCH_MEANING_PREWARM_SESSIONS=3,restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs,DISPATCH_MEANING_PREWARM_SESSIONS=3 --prewarm-duration 4m --prewarm-at 33m --prewarm-past-60 stop --prewarm-scope-bytes 10000000000 \
  --swap-index swap --swap-index-bytes 1073741824 --hub-claim-bytes 64424509440
((RC == 0)) || fail "shape with a load by agents exited $RC after the steps $(paste -sd' ' "$fake/steps-current"); loadgen refused: $(cat "$fake"/graph-jobs/*.refusal); $(tail -n 5 "$tmp/out")"
# The swap writes its step's name twice: as it asks the campaign, and as its replay starts.
[ "$(paste -sd' ' "$fake/steps-current")" = "${order[*]} swap-index" ] || fail "the run's steps are not ${order[*]}: $(paste -sd' ' "$fake/steps-current")"
[ "$(scratch_verbs | cut -d' ' -f1 | grep -vx set | paste -sd' ')" = "clone stop start restart restart delete" ] ||
  fail "the run did not make its instance, stop and start it, restart it twice and delete it: $(scratch_verbs)"
for step in "${order[@]}"; do
  start=$(grep "^replay-mix-$step " "$fake/runner-starts") || fail "the step $step sent no load"
  want=" -mix /work/steps/$step/${load##*/} * -rate-multiple 10 -session-multiple 10 "
  [ "$step" != headroom-1.2 ] || want=" -mix /work/steps/$step/${step_load##*/} * -rate-multiple 12 -session-multiple 12 "
  # shellcheck disable=SC2053 # the pattern
  [[ $start == *$want* && $start == *" -share 0.1 "* ]] || fail "the step $step does not send its own load at its multiple and the run's share: $start"
  want=10 && [ "$step" != headroom-1.2 ] || want=12
  grep -qE "^webhooks-$step .* -rates /work/steps/$step/webhook-rates.json .* -rate-multiple $want -share 0.1 -out /work/steps/$step/webhooks.json$" "$fake/runner-starts" ||
    fail "the step $step sends no webhook of the day at its own multiple and the run's share: $(grep '^webhooks-' "$fake/runner-starts")"
  if [ "$step" = shape ]; then
    sender_s=$(sed -nE "s/^webhooks-shape .* -duration ([0-9]+)s -meta .*/\\1/p" "$fake/runner-starts")
    [[ $start == *" -duration 15m "*" -warmup 7200s "*" -warmup-end-file "* ]] && ((${sender_s:-0} >= 7200 + 900)) ||
      fail "the measured step's sender does not last for the warm-up's limit of 2 hours and the window after it: it sends for ${sender_s:-no} s beside $start"
  fi
  replay_ended=$(grep -nF -- "cat /work/logs/replay-mix-$step.rc" "$fake/kubectl.log" | tail -n 1 | cut -d: -f1)
  sender_stopped=$(grep -nE -- " sh webhooks-$step *$" "$fake/kubectl.log" | head -n 1 | cut -d: -f1)
  { [ -n "$replay_ended" ] && [ -n "$sender_stopped" ] && ((replay_ended < sender_stopped)); } ||
    fail "the step $step did not stop its webhook sender once its replay had ended: the replay's end is line ${replay_ended:-none} and the stop line ${sender_stopped:-none} of the calls"
  grep -qE "^ci-records-$step .* -out /work/steps/$step/ci-records.json$" "$fake/runner-starts" ||
    fail "the step $step does not read how late the CI record watch is: $(grep '^ci-records-' "$fake/runner-starts")"
  want=webhooks-${step#prewarm-}.json && [ "$step" != shape ] || want=webhooks.json
  [ "$step" = memory ] || grep -qE "^$step [^ ]+ (.* )?${want//./\\.}( |$)" "$fake/job-files-runs" ||
    fail "the step $step does not ship its sender's record as $want, a name of its own: $(cat "$fake/job-files-runs")"
  want=" -merges-per-day 1450 " && [ "$step" != headroom-1.2 ] || want=" -merges-per-day 1740 "
  [[ $start == *"$want"* ]] || fail "the step $step does not publish the hour's merges, 1.2 times them in the step at 1.2: $start"
  if [ "$step" = shape ]; then
    [[ $start == *" -schedule "* && $start != *" -mean-rate "* ]] || fail "the measured step does not send its hour minute by minute: $start"
  else
    [[ $start != *" -schedule "* && $start == *" -mean-rate "* ]] || fail "the step $step after the measured one does not send its hour's mean rate: $start"
  fi
  jq -e --arg step "$step" '(.schedule | has("mean_rate")) == ($step != "shape")' "$fake/graph-jobs/replay-mix-$step.plan" >/dev/null ||
    fail "loadgen's own plan of the step $step does not say whether it runs at the mean rate: $(jq -c .schedule "$fake/graph-jobs/replay-mix-$step.plan")"
done
[ "$(sed -E 's/^.* -step ([^ ]+).*$/\1/' "$fake/judge-input-runs" | paste -sd' ')" = "/work/steps/shape /work/steps/headroom-1.2 /work/steps/prewarm-stop /work/steps/prewarm-restart /work/steps/prewarm-restart-2 /work/steps/swap-index" ] ||
  fail "the steps that are judged did not each leave their judge's input: $(cat "$fake/judge-input-runs")"
jq -e '.void_step == null and .schedule == {file: $schedule, start_minute: 39, steps: ["shape"]}
  and [.prewarm_steps[] | [.step, .skipped]] == [["prewarm-stop", null], ["prewarm-restart", null], ["prewarm-restart-2", null]] and .prewarm_steps[0].past_60.ended == "prewarm_end"
  and .merges_per_day == 1450' --arg schedule "${replay_schedule_file##*/}" "$shape/shape.json" >/dev/null ||
  fail "shape.json does not hold the hour's schedule, the three restarts, the first of them past 60 minutes, and the hour's merges: $(jq -c '{void_step, schedule, prewarm_steps, merges_per_day}' "$shape/shape.json")"
jq -e '.ended == "build_failed"' "$shape/swap-index.json" >/dev/null || fail "the index swap did not run to the end of its build: $(cat "$shape/swap-index.json")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
jq -e --arg f "${load##*/}" --arg s "$(sha256sum <"$load" | cut -d' ' -f1)" --arg hf "${step_load##*/}" --arg hs "$(sha256sum <"$step_load" | cut -d' ' -f1)" \
  '.load == {mix: {file: $f, sha256: $s, schema: 2, multiple: 10, target: 22890}, share: 0.1, headroom: {"1.2": {file: $hf, sha256: $hs, schema: 2, multiple: 12, target: 27468}}}' "$run_dir/run.json" >/dev/null ||
  fail "run.json does not name both loads by their SHA-256, and the share: $(jq -c .load "$run_dir/run.json")"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-agents-ended
FAKE_LIVE_JOB=webhooks-shape FAKE_TERM_ON='cat /work/logs/replay-mix-shape.rc' run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${args[@]}" --delete-after "$da" \
  --share 0.1 --schedule "$replay_schedule_file" --schedule-start-minute 39 \
  --github-fake sample --github-fake-image "ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})" --merges-per-day 1450 \
  --merge-window-no-record "the test's merge window worker has no record of the day" --webhook-rates "$wrates"
((RC != 0)) || fail "a shape run that was sent a SIGTERM in its measured replay exited 0"
sender_gone shape "a shape run that ended while its measured replay went on"
pass "a shape run with a load by agents goes through every step in one run, each replay taken by the real loadgen's plan: the measured hour by its schedule, then at the hour's mean rate the step at 1.2 times with its own load and 1.2 times the merges, the connections' memory, the stop past 60 minutes, two restarts and the index swap, each at the run's share, and its record names both loads and the share"
}

part_shape_long_upkeep() {

local from=$EPOCHSECONDS record=$tmp/long-kept/shape.json
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-long-upkeep
long_steps=(stop)
shape_long_run "$from" 12 800
shape_long_kept 12 800
(($(jq -c .index_upkeep "$record" | wc -c) > argument_bytes)) ||
  fail "the index upkeep's record is not over $argument_bytes bytes, the most that one argument takes: $(jq -c .index_upkeep "$record" | wc -c)"
pass "a shape run whose pods log 800 index rebuilds, an index_upkeep over $argument_bytes bytes, writes them all into shape.json after its restart step, goes on to its related checks, kept lines and idle readings and its instance's delete, and shapes-report reads the 800 rebuilds"
}

shape_failed_run() {
  local from=$EPOCHSECONDS step=$fake/runner/work/steps/prewarm-stop got=$1 frames down
  long_steps=(stop restart)
  shape_long_run "$from" 360 2 "$jq_fault"
  ((RC == 1)) && grep -qF 'replay-mix prewarm-stop: writing ' "$tmp/out" || fail "the failure forced after prewarm-rate wrote its record did not end the run with its own status 1: exit $RC: $(cat "$tmp/out")"
  [ -s "$step/prewarm-rate-stop.json" ] || fail "the forced failure came before prewarm-rate wrote its record"
  job_log_files "$tmp/out" "$got"
  frames=$(grep -n '^loadtest-file ' "$tmp/out" | tail -n1 | cut -d: -f1) down=$(grep -nF 'tearing run ' "$tmp/out" | cut -d: -f1 | tail -n1)
  [ -n "$down" ] && ((frames < down)) || fail "the steps' files did not go to the Job's log before the teardown (the last frame's line $frames, the teardown's ${down:-none})"
  [ -n "$(kline 'delete jobs -l dispatch-loadtest/run=' last)" ] && [ "$(scratch_verbs | tail -n1)" = "delete $inst" ] ||
    fail "the failed run did not tear itself down and delete its instance: $(scratch_verbs)"
}

part_shape_failed_files() {

local got=$tmp/failed-kept step=$fake/runner/work/steps/prewarm-stop file held key secret secrets=0
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-failed-files
CLUSTER_TEST_JQ_FAULT=projected_end shape_failed_run "$got"
cmp "$got/steps/prewarm-stop/prewarm-rate-stop.json" "$step/prewarm-rate-stop.json" || fail "the failed run's prewarm-rate-stop.json is not in the Job's log byte for byte"
for file in prewarm-log-stop.txt graphs-warm-stop.json meta.json; do
  held=$(jq -r --arg n "steps/prewarm-stop/$file" '.files[] | select(.name == $n) | .held_as // .name' "$got/steps/files.json")
  [ -n "$held" ] && cmp "$got/$held" "$step/$file" || fail "the failed run's $file is not in the Job's log byte for byte, there as '$held'"
done
in_order "handover=$(kline 'job-files -tree /work/steps ' last)" "down=$(kline 'delete jobs -l dispatch-loadtest/run=')"
jq -e '[.files[] | select(.name == "steps/shape/judge-input.json" and .held_as == "judge-input.json")] | length == 1' "$got/steps/files.json" >/dev/null &&
  [ ! -e "$got/steps/shape/judge-input.json" ] ||
  fail "a file that the measured step's own frames hold went to the Job's log twice, or files.json does not name them: $(jq -c . "$got/steps/files.json")"
jq -e 'map(.verb) | index("stop") != null and index("start") != null' "$got/steps-job/shape/verbs.json" >/dev/null || fail "the failed run's verbs.json is not in the Job's log"
for file in prewarm-stop/pods-window-start.json shape/final-metrics-dispatch-5d9c.log shape/pods-window-end.json; do
  [ -s "${step%/*}/$file" ] || fail "the failed run wrote no $file, so the handover has none to leave out"
  jq -e --arg n "steps/$file" --arg s "$(sha256sum <"${step%/*}/$file" | cut -d' ' -f1)" --argjson b "$(wc -c <"${step%/*}/$file")" \
    '[.files[] | select(.name == $n and .sha256 == $s and .bytes == $b and (.left_out | startswith("its name is not on the list of files that may go to the log")))] | length == 1' \
    "$got/steps/files.json" >/dev/null && [ ! -e "$got/steps/$file" ] ||
    fail "the handover does not leave out $file, which may hold what people wrote, and name it with its bytes and its sha256: $(jq -c --arg n "steps/$file" '.files[] | select(.name == $n)' "$got/steps/files.json"), $(ls -- "$got/steps/$file" 2>&1)"
done
while IFS=$'\t' read -r key secret; do
  secrets=$((secrets + 1))
  ! file=$(grep -rlF -- "$secret" "$got") || fail "the handover carries state.json's secret $key into the Job's log, in $file"
done < <(jq -r '.secrets | .file_store_account |= .private_key? | paths(strings) as $p | getpath($p) | split("\n")[] | select(length > 11 and (startswith("-----") | not)) | [($p | join(".")), .] | @tsv' \
  "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json)
((secrets > 3)) || fail "state.json held $secrets secret values, so the handover was not checked for them"
pass "a shape run that fails right after loadgen prewarm-rate wrote its record hands the files that its steps wrote over to the Job's log, that record byte for byte, before it tears itself down and deletes its instance, names the files that the log held already and, with their bytes and sha256, those that may hold what people wrote and so stay behind, and exits with the first failure's status"
}

part_shape_failed_handover() {

local got=$tmp/failed-kept elapsed out run_dir=$tmp/root-handover/run readings=$tmp/readings
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-failed-handover
CLUSTER_TEST_JQ_FAULT=projected_end FAKE_HANDOVER_FAIL=1 shape_failed_run "$got"
grep -qF 'container not found ("runner")' "$tmp/out" && grep -qF "shape: the runner pod's files of the steps were not handed over" "$tmp/out" ||
  fail "a handover that the runner pod refused is not said with its cause: $(cat "$tmp/out")"
[ ! -e "$got/steps/files.json" ] && jq -e '.files | length > 0' "$got/steps-job/files.json" >/dev/null || fail "the Job's own files of the steps were not handed over where the runner pod's could not be"
mkdir -p "$run_dir/steps/shape"
elapsed=$EPOCHSECONDS
# shellcheck disable=SC2034
out=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  exec 2>&1
  NS=$ns RUNNER_POD=$runner_pod RUN=lt-handover RUN_DIR=$run_dir CMD=shape LOADGEN=$long_loadgen FILES_SAVE_SECONDS=2
  runner_exec() { "$real_sleep" 300; }
  isolated run_files_save
  echo "the teardown runs, $ISOLATED_RC"
) || fail "a handover that hangs ended the exit before its teardown: $out"
elapsed=$((EPOCHSECONDS - elapsed))
[[ $out == *"did not end within 2 s"* && $out == *"the teardown runs, 0" ]] && ((elapsed < 20)) || fail "a handover that hangs was not stopped at its bound of 2 s and said: $elapsed s: $out"
printf '%s\n' '{"at":"2026-12-22T10:00:00Z","role":"dispatch","pod":"dispatch-5d9c","usage_usec":7,"error":""}' \
  '{"at":"2026-12-22T10:00:05Z","role":"dispatch","pod":"dispatch-5d9c","usage_usec":null,"error":"kubectl quotes a title"}' >"$run_dir/cgroup.jsonl"
printf '%s\n' '{"at":"2026-12-22T10:00:00Z","pod":"nats-0","used_bytes":7}' '{"at":"2026-12-22T10:00:05Z","pod":"nats-0","error":"kubectl quotes a title"}' >"$run_dir/hub-store.jsonl"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns RUNNER_POD=$runner_pod RUN=lt-handover RUN_DIR=$run_dir CMD=shape LOADGEN=$long_loadgen
  runner_exec() { return 1; }
  isolated run_files_save
) >"$tmp/readings.out" 2>&1 || fail "the handover of the Job's own readings failed: $(cat "$tmp/readings.out")"
job_log_files "$tmp/readings.out" "$readings"
gzip -d "$readings"/steps-job/shape/*-readings.jsonl.gz || fail "the Job's readings did not reach the log: $(cat "$tmp/readings.out")"
jq -es 'map([.at, .usage_usec, .error]) == [["2026-12-22T10:00:00Z", 7, ""], ["2026-12-22T10:00:05Z", null, "the reading failed"]]' "$readings/steps-job/shape/cgroup-readings.jsonl" >/dev/null &&
  jq -es 'map([.at, .used_bytes, .error]) == [["2026-12-22T10:00:00Z", 7, null], ["2026-12-22T10:00:05Z", null, "the reading failed"]]' "$readings/steps-job/shape/hub-store-readings.jsonl" >/dev/null &&
  ! grep -rqF 'kubectl quotes a title' "$readings" ||
  fail "the Job's readings do not reach the log with their numbers and without the words of a reading that failed: $(cat "$tmp/readings.out"); $(grep -rlF 'kubectl quotes a title' "$readings")"
pass "a handover that the runner pod refuses is said with its cause and stops neither the handover of the Job's own files, the teardown nor the instance's delete, and leaves the exit status as it was; one that hangs is stopped at its bound in time and said; the Job's readings of its pods and its hub go with their numbers, and of one that failed only that it did"
}

lost_record_run() {
  exec 2>&1
  NS=$ns RUNNER_POD=$runner_pod RUN=lt-lost RUN_DIR=$lost_dir CMD=shape STATE=$lost_dir/state.json
  copy_is_ours() { :; }
}

stored_order_evidence_kept() {

local lost_dir=$tmp/root-stored-order/run got dir=$tmp/root-stored-order/run/steps/smoke
reset_fake
mkdir -p "$dir"
printf '{}\n' >"$lost_dir/state.json"
printf '{"window_start": "2026-12-22T10:00:00Z"}\n' >"$dir/meta.json"
# shellcheck disable=SC2034
got=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  lost_record_run
  STORED_ORDER_BIN=$lost_dir/envoy-dispatch
  stored_order_checker() { echo checker; }
  put_executable() { :; }
  stored_order_run() { : >"$3" && echo 0; }
  typing_stop() { :; }
  stored_order_summary() { echo '{"exit": 1}'; }
  stored_order_note() { :; }
  stored_order_evidence() { jq -nc '[range(2000) | {artifact: "document-\(.)", files: {"doc_updates.csv.gz": 12, "doc_checkpoints.csv.gz": 3}, versions: []}]'; }
  stored_order_check smoke "$dir"
) || fail "the evidence of 2000 documents ended the stored-order check: $got"
(($(jq -c .evidence "$dir/stored-order.json" | wc -c) > argument_bytes)) &&
  jq -e '.exit == 1 and (.evidence | length) == 2000 and .evidence[1999].artifact == "document-1999"' "$dir/stored-order.json" >/dev/null ||
  fail "stored-order.json does not hold the evidence of 2000 documents: $(head -c 300 "$dir/stored-order.json"); $got"
pass "stored-order.json takes the evidence of 2000 documents, over $argument_bytes bytes"
}

part_shape_lost_records() {

stored_order_evidence_kept
local lost_dir=$tmp/root-lost-records/run got lost word step=$fake/runner/work/steps/prewarm-stop end
reset_fake
export FAKE_REAL_LOADGEN=1
mkdir -p "$lost_dir/steps/shape" "$lost_dir/steps/prewarm-stop" "$step"
printf '{}\n' >"$lost_dir/state.json"
for lost in "absent|No such file" "cut|is no record with a total of the bytes read"; do
  word=${lost#*|} end=$step/prewarm-end-stop.json
  rm -f -- "$step/prewarm-rate-stop.json" "$end"
  [ "${lost%%|*}" = absent ] || printf '{"session_totals": {"read_by' >"$step/prewarm-rate-stop.json"
  # shellcheck disable=SC2034
  got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    lost_record_run
    PREWARM_STEP=stop SHAPE_PAST_60=stop SHAPE_PAST_60_ENDED=yield SHAPE_PAST_60_AT=2026-12-22T10:00:00Z SHAPE_SCOPE_BYTES=10
    PREWARM_STEPS_JSON='[{"step": "prewarm-stop"}]'
    shape_past_60_end prewarm-stop
  ) || fail "a prewarm record that is ${lost%%|*} ended the step: $got"
  jq -e --arg w "$word" '.ended == "yield" and .bytes_read == null and .bytes_left == null and .projected_end == null and (.bytes_missing | contains($w))' "$end" >/dev/null ||
    fail "a prewarm record that is ${lost%%|*} does not read as missing with its cause: $(cat "$end")"
done
for lost in none SHAPE_UPKEEP=index_upkeep SCRATCH_STEPS=steps PREWARM_STEPS_JSON=prewarm_steps SCRATCH_SETTINGS=settings SHAPE_GATE=prewarm SHAPE_PREWARM_RATES=prewarm_rate_exit summary=warmup.replay; do
  rm -f -- "$lost_dir/shape.json"
  printf '{"warmup": null}\n' >"$lost_dir/steps/shape/summary.json"
  # shellcheck disable=SC2034
  if got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    lost_record_run
    SHAPE_UPKEEP=null SCRATCH_STEPS='[]' SHAPE_GATE='{}'
    case $lost in
      none) ;;
      summary=*) : >"$RUN_DIR/steps/shape/summary.json" ;;
      *) printf -v "${lost%%=*}" '%s' "" ;;
    esac
    shape_record
  ); then
    [ "$lost" = none ] && jq -e 'has("index_upkeep") and .index_upkeep == null and .steps == []' "$lost_dir/shape.json" >/dev/null ||
      fail "shape.json was written with its record ${lost#*=} lost: $(cat "$lost_dir/shape.json")"
  else
    [ "$lost" != none ] && [[ $got == *"shape.json: ${lost#*=} is lost"* ]] || fail "a lost record ($lost) was not refused by its name: $got"
  fi
done
pass "shape.json is refused where its index upkeep, its steps, its prewarm steps, their gate or exits, its settings or its warm-up is lost, by the record's name, and takes a record that is null; a prewarm record that is absent or cut gives prewarm-end no bytes, never 0, and says why"
}

history_periods() {
  REPLAY_STOPPED_AT=2026-12-22T11:00:00Z
  kept_periods_measured shape "$history_step"
  jq -e 'map(.pods | length) == [450, 450] and all(.[].pods[]; .restarts == 0)' "$history_step/$KEPT_PERIODS_FILE"
}

history_after_hour() {
  local pods stub
  pods=$(<"$RUN_DIR/pods.json")
  for stub in after_hour_stand_ins endpoints runner_start after_hour_counted after_hour_servers_up runner_stop dispatch_stop kube_read; do eval "$stub() { :; }"; done
  after_hour_first_ready() { AFTER_HOUR_PODS=$pods; }
  after_hour_job_wait() { AFTER_HOUR_RC=0; }
  after_hour_pods() { printf '%s\n' "$pods"; }
  runner_wait() { echo 0; }
  AFTER_HOUR_BOUND_S=60
  printf '[]\n' >"$history_step/$KEPT_PERIODS_FILE"
  after_hour_run
  jq -e '.first_ready_at == "2026-12-22T10:01:00Z" and (.first_pod | startswith("dispatch-"))' "$history_step/$AFTER_HOUR_READY_FILE" &&
    jq -e 'length == 1 and .[0].name == "after_hour" and (.[0].pods | length) == 450' "$history_step/$KEPT_PERIODS_FILE"
}

history_swap() {
  after_hour_follow() { :; }
  printf '[]\n' >"$history_step/$KEPT_PERIODS_FILE"
  SWAP_PODS_SEEN='[]'
  swap_follow "$(<"$RUN_DIR/pods.json")"
  SWAP_MODE=swap SWAP_ENDED=build_failed SWAP_SCALE_UP_S=1797933600 SWAP_SERVERS_STOPPED_S=1797937200 SWAP_ENDED_S=1797937200
  SWAP_FAIL_LINE="time=2026-12-22T10:30:00Z level=ERROR msg=\"dispatch: building a search index failed\" error=$(printf '%0120000d' 0)"
  SWAP_WHY="the build's first failure line: $SWAP_FAIL_LINE"
  swap_post
  jq -e '(.servers | length) == 450 and .build_failure.at == "2026-12-22T10:30:00Z" and .build_failure.line == "2026-12-22T10:30:00Z" and (.why | length) > 120000' "$history_step/$SWAP_FILE" &&
    jq -e 'length == 1 and .[0].name == "swap_index" and (.[0].pods | length) == 450' "$history_step/$KEPT_PERIODS_FILE"
}

history_layout() {
  local pod
  REPLAY_LOG_SEEN=$(jq -r '.[].pod' "$RUN_DIR/pods.json")
  for pod in $REPLAY_LOG_SEEN; do REPLAY_POD_DEPLOYMENT[$pod]=dispatch; done
  unset "REPLAY_POD_DEPLOYMENT[$pod]"
  replay_layout_json shape "$history_step"
  jq -e '(.pods | length) == 450 and .pods[0].deployment == "dispatch" and .pods[0].roles == ["all"] and .pods[449].deployment == "" and .pods[449].roles == []' "$history_step/layout.json"
}

history_copy_meta() {
  psql_at() { echo PostgreSQL; }
  save_pg_settings() { echo settings >"$1"; }
  running_pod() { echo dispatch-1; }
  cpu_model() { echo model; }
  COPY_PODS=$(jq -c '{items: map({metadata: {name: .pod}, spec: {nodeName: "node-1", containers: [{name: "envoy-dispatch", image: "registry.example.com/envoy", resources: {}}]}})}' "$RUN_DIR/pods.json")
  write_copy_meta "$history_step/copy-meta.json" "$history_step" after false
  jq -e '(.pods | length) == 450 and .pods[449].containers[0].name == "envoy-dispatch" and .reads_only == false' "$history_step/copy-meta.json"
}

history_stored_order() {
  local entry versions
  stored_order_psql() { [[ ${!#} == *" and number = "[12]" offset"* ]] && echo aGk= >"$2"; }
  stored_order_failure() { printf 'exit 1: %0300d\n' 0; }
  stored_order_probe() { probe_answer=false; }
  stored_order_forms() { :; }
  mapfile -t versions < <(seq 400)
  entry=$(stored_order_export document-1 "$RUN_DIR/evidence" $((EPOCHSECONDS + 600)) 2026-12-22T10:00:00Z "" "${versions[@]}")
  jq -e '.artifact == "document-1" and .versions == [1, 2] and (.error | length) > 398 and (.error | any(startswith("version 400: exit 1: ")))' <<<"$entry"
}

history_typing() {
  mapfile -t TYPING_LIST < <(jq -nr 'range(3000) | "10000000-0000-4000-8000-\(100000000000 + .)"')
  TYPING_PLANNED=$(printf '%s\n' "${TYPING_LIST[@]}" | jq -Rnc '[inputs | {key: ., value: 12}] | from_entries') TYPING_PEERS=2 TYPING_RATE=5
  : >"$RUN_DIR/typing.out"
  typing_summary "$RUN_DIR/typing.out" 0 >"$history_step/browsertype.json"
  jq -e '(.docs | length) == 3000 and (.planned_versions | length) == 3000 and .peers == 2 and .sent == null' "$history_step/browsertype.json"
}

history_errors() {
  hub_store_read() { printf '%0120000d\n' 0 && return 1; }
  pg_disk() { hub_store_read; }
  hub_store_poll "$RUN_DIR/store.jsonl"
  pg_disk_sample "$RUN_DIR/disk.jsonl" || :
  kube_read() {
    [[ $* == *" events "* ]] || { echo '{"items": []}' && return 0; }
    hub_store_read >&2
  }
  disturbed_pods_json "$RUN_DIR/disturbed.json" shape
  jq -es 'length == 4 and all(.[]; .error | length == 120000)' "$RUN_DIR/store.jsonl" "$RUN_DIR/disk.jsonl" &&
    jq -e '(.events_error | length) == 120000 and .pods == []' "$RUN_DIR/disturbed.json"
}

history_registry() {
  runner_exec() { echo '{"ids": ["s-1"]}'; }
  find_pod() { echo dispatch-1; }
  kube_read() { jq -nc '{session_id: "s-1", state: "live", topics: [range(4000) | "notifications.issue.EXAMPLE-\(.)"]}'; }
  session_list_registry_live shape
  jq -e '.session_list.sessions.added_registry_live' "$STATE"
}

history_phase() {
  local stub
  for stub in replay_phase_count stub_legion_publishing scale_to prewindow_rooms_start endpoints prewindow_probe_start runner_start prewindow_probe_ended prewindow_rooms_end prewindow_probe_finish; do eval "$stub() { :; }"; done
  dispatch_replicas() { echo "$DISPATCH_WORKER 1"; }
  runner_wait() { echo 0; }
  prewindow_probe_records() { echo '[]'; }
  replay_phase_stop_pods() { jq -c '{cutoff: "2026-12-22T10:00:00Z", rooms_stopped_at: "2026-12-22T10:00:01Z", pods: .}' "$RUN_DIR/pods.json"; }
  echo '{}' >"$RUN_DIR/mix.json"
  OPT=([mix]=$RUN_DIR/mix.json [background-multiple]=10 [phase-duration]=1m [embed-pending]=2000) PHASE_EMBED_FLOOR=1000 PREWINDOW_EXIT="" REPLAY_CREDENTIAL_FLAGS=()
  replay_prewindow shape mix.json peak
  jq -e --arg sha "$(sha256_of "$RUN_DIR/mix.json")" '(.pods | length) == 450 and .cutoff == "2026-12-22T10:00:00Z" and .multiple == 10 and .receipt_probes == [] and
    .mix == {file: "mix.json", sha256: $sha}' "$history_step/$PREWINDOW_FILE"
}

history_lost_pods() {
  local out
  SWAP_PODS_SEEN='' SWAP_MODE=swap SWAP_ENDED=built
  if out=$(swap_post 2>&1); then return 1; fi
  printf '%s\n' "$out"
  [[ $out == *"the swap's pods is lost: 0 JSON documents, not one"* ]]
}

part_long_histories() {

local history history_dir=$tmp/root-histories/run history_step=$tmp/root-histories/run/steps/shape out program missed=()
reset_fake
check_arguments_of_every_program
mkdir -p "$history_step" "$history_dir/logs"
jq -nc '[range(450) | {pod: ("dispatch-" + ("x" * 230) + "-\(1000 + .)"), started_at: "2026-12-22T10:00:00Z", running: true, ready_at: "2026-12-22T10:01:00Z", restarts: 0}]' >"$history_dir/pods.json"
(($(wc -c <"$history_dir/pods.json") > argument_bytes)) || fail "the pods' history is not over $argument_bytes bytes"
printf '{"window_start": "2026-12-22T10:00:00Z", "window_end": "2026-12-22T11:00:00Z"}\n' >"$history_step/meta.json"
jq -c 'map({pod, start_time: .started_at})' "$history_dir/pods.json" >"$history_step/pods.json"

[ "$(jq -n --arg a "$(printf '%0*d' "$argument_limit" 0)" '$a | length')" = "$argument_limit" ] && [ ! -e "$long_arguments" ] || fail "an argument of $argument_limit bytes did not reach jq"
if out=$(jq -n --arg a "$(printf '%0*d' "$((argument_limit + 1))" 0)" '$a | length' 2>&1); then fail "jq took an argument over $argument_limit bytes"; fi
[ "$(cat "$long_arguments")" = "jq was given an argument of $((argument_limit + 1)) bytes, after \"a\"" ] || fail "an argument over $argument_limit bytes is not on record: $out"
for program in awk kubectl; do
  if "$program" "$(printf '%0*d' "$((argument_limit + 1))" 0)" </dev/null >/dev/null 2>&1; then fail "$program took an argument over $argument_limit bytes"; fi
  grep -q "^$program was given an argument of $((argument_limit + 1)) bytes" "$long_arguments" || fail "$program's argument over $argument_limit bytes is not on record: $(cat "$long_arguments")"
done
rm -- "$long_arguments"

for history in periods after_hour swap lost_pods layout copy_meta stored_order typing errors registry phase; do
  printf '{"session_list": {"sessions": {}}}\n' >"$history_dir/state.json"
  # shellcheck disable=SC2034
  out=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    exec 2>&1
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-histories RUN_DIR=$history_dir CMD=shape STATE=$history_dir/state.json JOB_SECRETS=/work/secrets/histories ENDPOINTS=()
    for stub in copy_is_ours runner_put step_job_files; do eval "$stub() { :; }"; done
    "history_$history"
  ) || missed+=("$history: $(tail -n 3 <<<"$out" | cut -c1-400)")
done
((${#missed[@]} == 0)) || fail "$(printf '%s\n' "${#missed[@]} records lost their history:" "${missed[@]}")"
pass "each record that a long run's history goes into takes 450 pods, 400 versions, 3000 documents, a log line or an error of 120000 bytes whole, a swap whose pods are lost is refused by their name, and no program is given one of them as an argument"
}
