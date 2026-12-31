# shellcheck shell=bash
# shellcheck disable=SC2154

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

# testdata/server-log holds the same records in each form that a build of the server writes.
part_server_log_forms() {

local form fixture said want
want="build logged: 2026-12-31T09:00:00Z
swap start: 2026-12-31T09:00:01.25Z index=search_items_search_next, at $(date -u -d 2026-12-31T09:00:01Z +%s)
swap failure: 2026-12-31T09:01:41Z index=search_items_search_next SQLSTATE 55P03, no end
swap end: 2026-12-31T09:03:48Z, at $(date -u -d 2026-12-31T09:03:48Z +%s), no failure
prepare's build: {\"outcome\":\"built\",\"line\":\"2026-12-31T09:03:48Z\",\"failures\":[\"2026-12-31T09:01:41Z index=search_items_search_next SQLSTATE 55P03\"]}
largest graph: {\"index\":\"meaning_vectors_p1_hnsw\",\"bytes\":144000000,\"build_took_s\":3723.5}
settler: 3 failed reads of a head's CI record and 2 other lines
settler's codes: SQLSTATE 23514 in 1, SQLSTATE 57P01 in 1
settler's file: BGW-4 BGW-5 BGW-6 BGW-2 BGW-3"
for form in cloud text; do
  fixture=$here/../testdata/server-log/records-$form.txt
  said=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    # shellcheck disable=SC2034 # the sourced cluster.sh reads them
    NS=$ns RUN=lt-forms RUN_DIR=$tmp/root-log-forms-$form CMD=shape STATE=$tmp/root-log-forms-$form/state.json RUNNER_POD=$runner_pod PREWINDOW_SINCE=2026-12-31T13:00:00Z
    mkdir -p "$RUN_DIR/steps/shape" "$RUN_DIR/logs" "$RUN_DIR/tmp"
    kube_read() {
      case "$*" in
        *hnsw-m10.json) echo '{"indexes":[{"name":"public.meaning_vectors_p0_hnsw","bytes":7,"meaning":true},{"name":"public.meaning_vectors_p1_hnsw","bytes":144000000,"meaning":true}]}' ;;
        "get pods "*) echo '{"items":[{"metadata":{"name":"dispatch-a"}}]}' ;;
        *" -timestamps "*) awk '{ match($0, /2026-12-31T[0-9:.]+Z/); at = substr($0, RSTART, RLENGTH - 1); if (!index(at, ".")) at = at "."; print substr(at "000000000", 1, 29) "Z", $0 }' "$fixture" ;;
        *) cat -- "$fixture" ;;
      esac
    }
    replay_dispatch_pods() { echo dispatch-a; }
    sql_pod_psql() { echo '0|0'; }

    cp -- "$fixture" "$RUN_DIR/steps/shape/swap-dispatch-a.log"
    echo "build logged: $(swap_build_logged | server_log_typed)"
    swap_build_lines
    echo "swap start: $(server_log_typed <<<"$SWAP_START_LINE"), at $(swap_line_at "$SWAP_START_LINE")"
    echo "swap failure: $(server_log_typed <<<"$SWAP_FAIL_LINE"), ${SWAP_END_LINE:-no end}"
    grep -vF 'the background build of the search indexes failed' "$fixture" >"$RUN_DIR/steps/shape/swap-dispatch-a.log"
    swap_build_lines
    echo "swap end: $(server_log_typed <<<"$SWAP_END_LINE"), at $(swap_line_at "$SWAP_END_LINE"), ${SWAP_FAIL_LINE:-no failure}"
    prepare_search_build_wait "$RUN_DIR/logs/sql.log" 2>/dev/null
    echo "prepare's build: $PREPARE_SEARCH_BUILD"
    prepare_largest_graph 2>/dev/null
    echo "largest graph: $(jq -c '.build_took_s *= 1' <<<"$PREPARE_LARGEST_GRAPH")$PREPARE_LARGEST_GRAPH_NOTE"
    replay_settler_log forms 2>&1 | sed -n -e "s/^.* began at [^ ]*: /settler: /p" -e "s/^.* codes in them: /settler's codes: /p"
    echo "settler's file: $(grep -oE 'issue(=|":")BGW-[0-9]' "$RUN_DIR/logs/settler-forms.log" | grep -oE 'BGW-[0-9]' | paste -sd' ')"
  ) || fail "the readers of the server's log ended with $? on its $form form: $said"
  [ "$(sed -E 's/(:[0-9]{2})\.000Z/\1Z/g; s/(\.[0-9]*[1-9])0+Z/\1Z/g' <<<"$said")" = "$want" ] || fail "the readers of the server's log read its $form form as
$said
want
$want"
done
pass "each reader of the server's log finds its lines and their values in the form that the server writes, one JSON object a line, and in the key=value text of an older build: the search indexes' background build in the swap's log and in prepare's, the largest meaning graph's build time, and the check states settler's failures"
}
