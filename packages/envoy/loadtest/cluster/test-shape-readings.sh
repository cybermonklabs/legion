# shellcheck shell=bash
# shellcheck disable=SC2154

part_shape_late_jobs() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-late-jobs
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 0)) || fail "a shape run exited $RC, not 0: $(cat "$tmp/out")"
[ "$(cat "$fake/late-jobs" 2>/dev/null)" = "postgres://LOGIN@$scratch_addr:5432/dispatch?sslmode=require" ] ||
  fail "shape did not count the overdue background work once on the clone's own database: $(cat "$fake/late-jobs" 2>/dev/null)"
in_order "count=$(kline '# late-jobs')" "shipped=$(awk '/job-files -step/ && /late-jobs-before.json/ { print NR; exit }' "$fake/kubectl.log")" \
  "serves=$(kline 'scale deployment dispatch --replicas 1')"
grep -qF "overdue background work on the clone before its servers start: delivery_changes 401093; left out: ci_receipt_debts (late-jobs-before.json)" "$tmp/out" ||
  fail "the Job's log does not name the work that is due before the servers start: $(grep -i 'overdue' "$tmp/out")"
[ "$(sort -u "$fake/keyword-parts" 2>/dev/null)" = "postgres://LOGIN@$scratch_addr:5432/dispatch?sslmode=require" ] && [ "$(wc -l <"$fake/keyword-parts")" = 2 ] ||
  fail "shape did not read the parts of the keyword indexes twice on the clone's own database: $(cat "$fake/keyword-parts" 2>/dev/null)"
in_order "built=$(awk '/job-files -step/ && /keyword-parts-before.json/ { print NR; exit }' "$fake/kubectl.log")" "serves=$(kline 'scale deployment dispatch --replicas 1')" \
  "after=$(awk '/job-files -step/ && /keyword-parts-after.json/ { print NR; exit }' "$fake/kubectl.log")" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
grep -qF "parts of the keyword indexes on the clone before its servers start: search_items_bm25 1 in 9501 MB (keyword-parts-before.json)" "$tmp/out" ||
  fail "the Job's log does not give the indexes as the build left them: $(grep -i 'keyword indexes' "$tmp/out")"
pass "a shape run counts the overdue background work on its clone, names it in the Job's log and ships the count before its servers start; it reads the parts of the keyword indexes then and at its end"
}

part_shape_round_trip() {

local direct
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-round-trip
direct="direct postgres://LOGIN@$scratch_addr:5432/postgres?sslmode=require"
FAKE_ROUND_TRIP_LOST=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 0)) || fail "a shape run whose first round trip could not be read exited $RC, not 0: $(cat "$tmp/out")"
[ "$(cat "$fake/round-trips" 2>/dev/null)" = "$direct
$direct" ] || fail "a run with no Auth Proxy did not read its round trip twice on the instance's own address: $(cat "$fake/round-trips" 2>/dev/null)"
grep -qF 'the run ships no round-trip-before.json: loadgen server-round-trip: connect to the instance: connection refused' "$tmp/out" && ! grep -q round-trip-before.json "$fake/job-files-runs" ||
  fail "the round trip that could not be read is not said with its file and its cause, or its file was shipped: $(grep -i 'round' "$tmp/out"); $(cat "$fake/job-files-runs")"
grep -q '^replay-mix-shape ' "$fake/runner-starts" && grep -qE '^shape .* round-trip-after.json( |$)' "$fake/job-files-runs" ||
  fail "the run whose first round trip could not be read did not replay, or did not ship its second: $(cat "$fake/job-files-runs")"
pass "a shape run with no Auth Proxy reads the round trip of one open connection on the instance's own address, before the load and on the idle instance after the run; a reading that fails is said with its file and its cause, ships no file and ends nothing"
}

fixed_calculation_of() {
  jq -c '[.[] | [.when, .where, .node, .seconds, .error]]' "$fake/runner/work/steps/$1/fixed-calculation.json" 2>/dev/null
}

part_shape_fixed_calculation() {

local step waited held database server published replay ended after every
shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-fixed-calculation
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --neighbour-profile "$nprofile" --headroom 1.2 --headroom-duration 1m
((RC == 0)) || fail "shape exited $RC: $(cat "$tmp/out")"
every='[["before","database",null,[3.25,3.5,3.75],null],["before","dispatch-5d9c","node-1",[1.125,1.25,1.375],null],["after","database",null,[3.25,3.5,3.75],null],["after","dispatch-5d9c","node-1",[1.125,1.25,1.375],null]]'
after=0
for step in shape headroom-1.2; do
  [ "$(fixed_calculation_of "$step")" = "$every" ] ||
    fail "the step $step does not hold every time of the database and of the server, before the load and after it: $(fixed_calculation_of "$step")"
  waited=$(kline_after "$after" "/work/steps/$step/graphs-warm")
  held=$(kline_after "$waited" '/loadgen/publishing?mode=hold')
  database=$(kline_after "$held" '# fixed-calculation')
  server=$(kline_after "$database" 'exec dispatch-5d9c -c envoy-dispatch -- /opt/loadgen/loadgen fixed-calculation -here')
  published=$(kline_after "$server" '/loadgen/publishing?mode=window')
  replay=$(kline "run -source mix -allow-foreign -name $step ")
  ended=$(awk -v s="$step" '/kill -TERM/ && index($0, "scrape-" s) { print NR; exit }' "$fake/kubectl.log")
  in_order "$step-graphs=$waited" "held=$held" "database=$database" "server=$server" "published=$published" "replay=$replay" "ended=$ended"
  held=$(kline_after "$ended" '/loadgen/publishing?mode=hold')
  database=$(kline_after "$held" '# fixed-calculation')
  server=$(kline_after "$database" '/opt/loadgen/loadgen fixed-calculation -here')
  after=$(kline_after "$server" 'scale deployment dispatch --replicas 0')
  in_order "$step-ended=$ended" "held=$held" "database=$database" "server=$server" "stopped=$after"
done
in_order "database=$(kline '# fixed-calculation')" "neighbour=$(kline '/work/loadgen neighbour-drive ')" "statements=$(kline '/work/loadgen pg-statements ')"
[ "$(grep -c '# fixed-calculation' "$fake/kubectl.log")" = 4 ] || fail "the two steps did not each time the database twice"
grep -qE '^shape .* fixed-calculation.json( |$)' "$fake/job-files-runs" && grep -qE '^headroom-1.2 .* fixed-calculation-headroom-1.2.json( |$)' "$fake/job-files-runs" ||
  fail "a step did not ship its fixed calculation: $(cat "$fake/job-files-runs")"
pass "each replay of a shape run times the fixed calculation on the database and then on its server, once the graphs are walkable and before its neighbour load, and again after the load and before the servers stop, with the Legion stand-in held, and ships every time"
}

part_shape_fixed_calculation_lost() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-fixed-calculation-lost
FAKE_FIXED_DATABASE_FAIL=1 FAKE_FIXED_POD_LOST=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 0)) || fail "a run whose fixed calculation failed exited $RC, not 0: $(cat "$tmp/out")"
[ "$(jq -c '[.[] | [.when, .where, .seconds, .error]]' "$fake/runner/work/steps/shape/fixed-calculation.json")" = '[["before","database",[3.25],"loadgen fixed-calculation: run the calculation: connection reset; command terminated with exit code 1"],["before","dispatch-5d9c",[],"ended with 0 and no reason"],["after","database",[3.25],"loadgen fixed-calculation: run the calculation: connection reset; command terminated with exit code 1"],["after","dispatch-5d9c",[],"ended with 0 and no reason"]]' ] ||
  fail "the failed readings do not keep their times and their reasons: $(cat "$fake/runner/work/steps/shape/fixed-calculation.json" 2>/dev/null)"
grep -qF 'the fixed calculation before the load: database 3.25 s failed: loadgen fixed-calculation: run the calculation: connection reset; command terminated with exit code 1; dispatch-5d9c failed: ended with 0 and no reason' "$tmp/out" ||
  fail "the run's log does not name the failed readings: $(grep -i 'fixed calculation' "$tmp/out")"
grep -q '^replay-mix-shape ' "$fake/runner-starts" && grep -qE '^shape .* fixed-calculation.json( |$)' "$fake/job-files-runs" ||
  fail "the run whose fixed calculation failed did not replay, or did not ship the file: $(cat "$fake/job-files-runs")"
pass "a fixed calculation that fails keeps the times it has with its reason, in the run's file and its log, and the run replays and ends with 0"
}

part_shape_fixed_calculation_unheld() {

shape_setup
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-fixed-calculation-unheld
FAKE_LEGION_PUBLISHING_FAIL=hold run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 0)) || fail "a run whose Legion stand-in went on publishing exited $RC, not 0: $(cat "$tmp/out")"
! grep -q 'fixed-calculation -' "$fake/kubectl.log" || fail "the fixed calculation was timed beside the Legion stand-in's publishing"
jq -e '[.[] | [.when, .where, .seconds]] == [["before", "every machine", []], ["after", "every machine", []]] and all(.[]; .error | test("did not stop its publishing"))' \
  "$fake/runner/work/steps/shape/fixed-calculation.json" >/dev/null ||
  fail "the file does not say why nothing was timed: $(cat "$fake/runner/work/steps/shape/fixed-calculation.json" 2>/dev/null)"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-fixed-calculation-silent FAKE_FAST_SLEEP="$FAKE_FAST_SLEEP 5"
FAKE_LEGION_PUBLISHING_FAIL=window run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
{ ((RC != 0)) && grep -qF 'did not publish again in 3 tries' "$tmp/out" && ! grep -q '^replay-mix-shape ' "$fake/runner-starts"; } ||
  fail "a run whose Legion stand-in stayed silent after the fixed calculation exited $RC or replayed: $(tail -n 20 "$tmp/out")"
pass "where the Legion stand-in does not stop publishing, nothing is timed beside it, the file says why and the run goes on; where it does not start again in three tries, the run stops before its load"
}

part_shape_swap_log() {

local dir=$tmp/root-swap-unit-log here_log there_log said kept left
local -a took
local near_text='time=2026-12-22T10:20:13.5Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues status=201 elapsed_ms=84 near_copy_step=checked near_copy_ms=12'
local near_json='{"time":"2026-12-22T10:20:14.5Z","severity":"INFO","message":"dispatch: request","method":"POST","route":"/api/v1/issues","path":"/api/v1/issues","status":201,"elapsed_ms":84,"near_copy_step":"checked","near_copy_ms":12}'
local built_json='{"time":"2026-12-22T10:20:15Z","severity":"INFO","message":"dispatch: building a search index","index":"search_items_search_next","leftover":false}'
local closed='time=2026-12-22T10:20:16Z level=DEBUG msg="dispatch: request closed by its client"'
# shellcheck disable=SC2034 # the body that swap_unit runs reads them
local plain_text='level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/api/v1/search user_agent="cli \"near_copy_step\" 1" status=200 elapsed_ms=9' \
  plain_json='"severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/search","path":"/api/v1/search","user_agent":"cli \"near_copy_step\": 1","status":200,"elapsed_ms":9'
reset_fake
# shellcheck disable=SC2016 # the body's variables are the sourcing shell's
said=$(swap_unit log '
  here_log=$RUN_DIR/steps/shape there_log=$FAKE_DIR/runner/work/steps/shape
  replay_log_follows() { cat -- "$RUN_DIR/tmp/log-$1"; }
  request() { printf "time=2026-12-22T10:20:%sZ %s\n{\"time\":\"2026-12-22T10:20:%s.25Z\",%s}\n" "$1" "$plain_text" "$1" "$plain_json"; }
  took() {
    local from=${EPOCHREALTIME/./}
    printf "%s\n" "$1" >&3
    until grep -qxF -- "$1" "$here_log/swap-busy.log" 2>/dev/null && grep -qxF -- "$1" "$there_log/swap-busy.log" 2>/dev/null; do
      ((${EPOCHREALTIME/./} - from < 10000000)) || { printf "never "; return 0; }
      "$real_sleep" 0.02
    done
    printf "%s " "$(((${EPOCHREALTIME/./} - from) / 1000))"
  }
  AFTER_HOUR_SEEN=" " AFTER_HOUR_STREAM_PIDS=()
  mkfifo "$RUN_DIR/tmp/log-busy" "$RUN_DIR/tmp/log-whole"
  after_hour_follow "[{\"pod\": \"busy\", \"running\": true, \"started_at\": \"1\"}]" "$here_log" /work/steps/shape swap
  after_hour_follow "[{\"pod\": \"whole\", \"running\": true, \"started_at\": \"1\"}]" "$here_log" /work/steps/shape
  { printf "%s\n" "$swap_start_line"; request 01; printf "%s\n" "$near_text"; } | tee "$RUN_DIR/sent" >"$RUN_DIR/tmp/log-whole"
  exec 3>"$RUN_DIR/tmp/log-busy"
  took "$swap_start_line"
  request 01 >&3
  request 02 >&3
  request 12 >&3
  took "$near_text"
  took "$near_json"
  took "$built_json"
  request 15 >&3
  took "$closed"
  took "$swap_failed_line"
  swap_build_lines
  request 31 >&3
  exec 3>&-
  wait "${AFTER_HOUR_STREAM_PIDS[@]}" || :
  [ "$SWAP_START_LINE" = "$swap_start_line" ] && [ "$SWAP_FAIL_LINE" = "$swap_failed_line" ] && printf "read" || printf "unread(%s|%s)" "$SWAP_START_LINE" "$SWAP_FAIL_LINE"')
[ "${said##* }" = read ] || fail "the swap's watch did not read the build's lines from the log while it grew: $said"
read -r -a took <<<"${said% *}"
((${#took[@]} == 6)) && [[ " ${took[*]} " != *" never "* ]] || fail "a line that the swap's log keeps did not come while the server was silent after it (milliseconds: $said)"
awk 'BEGIN { for (i = 2; i < ARGC; i++) if (ARGV[i] < 1000) quick++; exit !(quick >= 3) }' "${took[@]}" ||
  fail "the swap's log gave its lines later than a second after the server wrote them (milliseconds: ${took[*]})"
here_log=$dir/steps/shape/swap-busy.log there_log=$fake/runner/work/steps/shape/swap-busy.log
cmp "$here_log" "$there_log" || fail "the swap's log here is not the runner's"
kept=$(printf '%s\n' "$swap_start_line" "$near_text" "$near_json" "$built_json" "$closed" "$swap_failed_line")
[ "$(grep -xF -- "$kept" "$here_log")" = "$kept" ] || fail "the swap's log does not hold the build's lines, a request closed by its client and the near-copy requests in both forms, in order: $(cat "$here_log")"
left=$(grep -vxF -- "$kept" "$here_log")
! grep -qE 'api/v1/search|near_copy_step' <<<"$left" || fail "the swap's log holds a request line with no near_copy_step: $left"
[ "$(sed -nE 's/^time=2026-12-22T10:20:([0-9.]+)Z .* count=([0-9]+)$/\1 \2/p' <<<"$left" | paste -sd,)" = "02.25 4,12.25 2,15.25 2,31.25 2" ] && [ "$(wc -l <<<"$left")" = 4 ] ||
  fail "the swap's log does not count the 10 request lines it left out, by ten seconds, each count at its last line's time: $left"
cmp "$dir/sent" "$dir/steps/shape/after-whole.log" && cmp "$dir/sent" "$fake/runner/work/steps/shape/after-whole.log" ||
  fail "item 2's log of a restarted pod is not the pod's whole log: $(cat "$dir/steps/shape/after-whole.log")"
pass "the index swap's log of a pod leaves out each request line with no near_copy_step, as text and as JSON, and counts those by ten seconds at the last one's time; it gives each other line, here and in the runner, within a second though the server then writes nothing, and the swap's watch reads the build's lines from it as it grows; item 2's log stays whole"
}
