# shellcheck shell=bash

cmd_shape() {
  scratch_shape_split "$@"
  dispatch_env_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  graph_bound_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  flag_differs_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  headroom_mix_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  parse "$UP_VALUE_FLAGS prepared instance-part delete-after tool-configmap tool-key scratch-sql-image reuse-copy private-projects prepare-record search-index-fix headroom headroom-duration prewarm prewarm-last prewarm-duration prewarm-at prewarm-past-60 prewarm-past-60-size prewarm-scope-bytes search-burst prewarm-log-pattern neighbour-profile neighbour-conns neighbour-start-minute wave run-kind hub-claim-bytes pause-max start-by after-hour-bound swap-index swap-index-bytes $SQL_PROXY_FLAGS $PRODUCTION_FLAGS $REPLAY_MIX_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS keep-instance drop-neighbours base-build pause-after-measured print-requests connection-memory-split prewarm-past-search-limit search-replace-missing" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  if [ -n "${OPT[print-requests]:-}" ]; then
    shape_requests
    return 0
  fi
  local prepared=${OPT[prepared]:-} part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-} reuse=${OPT[reuse-copy]:-} f neighbour_start neighbour_seconds
  scratch_target_opts shape
  scratch_tool_opts shape
  production_flags_opts shape
  sql_proxy_opts shape
  scratch_clone_opts shape "$prepared" "$part" "$delete_after"
  [ -n "$reuse" ] || die "shape: --reuse-copy <copy.json> is required: the copy.json of the copy the run clones, which start --reuse-copy brings up on the clone"
  [ -f "$reuse" ] || die "shape: --reuse-copy '$reuse' is not a file"
  private_projects_check shape
  public_projects_check shape "${OPT[public-projects]:-}" "$reuse" "$prepared"
  file_search_fits shape "$(given_settings)" "$reuse"
  search_index_rule shape
  [ -z "${OPT[ci-lane]+set}${OPT[ci-backfill-commit]:+set}" ] ||
    die "shape: --ci-lane and --ci-backfill-commit switch the copy's CI lane in its Postgres pod, and shape's copy is a clone on Cloud SQL, outside the pod: give neither. Nothing was cloned"
  replay_mix_check_opts shape
  webhook_rates_needed shape "${OPT[github-fake]:-}" true "the run"
  [ -n "${OPT[legion-sample]:-}" ] ||
    die "shape: --legion-sample FILE is required: its replay of production's day runs the Legion daemons' stand-in on that day's whole read lines"
  [ -z "${OPT[merges-per-day]:-}" ] || [ -n "${OPT[github-fake]:-}" ] ||
    die "shape: --merges-per-day merges the open heads the GitHub fake's run seeds, so it needs --github-fake"
  shape_headroom_opts
  shape_hub_bytes_opt
  shape_prewarm_opts
  for f in ${PREWARM_LIST[@]+"${PREWARM_LIST[@]}"}; do
    file_search_fits "shape --prewarm ${PREWARM_ITEM[$f]}" "$(given_settings "$(prewarm_settings_json "${PREWARM_SETTING[$f]}")")" "$reuse"
  done
  SHAPE_PAUSE_MAX_SECONDS=0
  if [ -n "${OPT[pause-after-measured]:-}" ]; then
    valid duration "${OPT[pause-max]:-}" ||
      die "shape: --pause-after-measured needs --pause-max D, a whole number of s, m or h, not '${OPT[pause-max]:-}': the longest the run waits after its measured step for /work/steps/resume"
    SHAPE_PAUSE_MAX_SECONDS=$(duration_seconds "${OPT[pause-max]}")
  else
    [ -z "${OPT[pause-max]:-}" ] || die "shape: --pause-max belongs to --pause-after-measured: the wait after the measured step"
  fi
  [[ ${OPT[wave]:-} =~ ^[1-9][0-9]{0,5}$ ]] ||
    die "shape: --wave N is required, a whole number of 1 or more: the campaign's wave this run belongs to, which run.json records"
  [[ ${OPT[run-kind]:-} =~ ^(first|second|control|control-delay|rerun|ladder)$ ]] ||
    die "shape: --run-kind '${OPT[run-kind]:-}' is not first, second, control, control-delay, rerun or ladder: the kind of run run.json records for the campaign's late-run rule"
  case ${OPT[run-kind]} in
    control | control-delay)
      for f in headroom prewarm connection-memory-split; do
        [ -z "${OPT[$f]:-}" ] ||
          die "shape: --run-kind ${OPT[run-kind]} takes no --$f: a control run holds the warm-up, the graph wait and the measured hour alone, since its headroom and prewarm steps would repeat the first run's"
      done
      ;;
    second)
      [ -z "${OPT[connection-memory-split]:-}" ] ||
        die "shape: --run-kind second takes no --connection-memory-split: the split would repeat the first run's"
      ;;
  esac
  [ "${OPT[run-kind]}" != control-delay ] || [ -n "${OPT[fault-delay]:-}" ] ||
    die "shape: --run-kind control-delay is the head's run with a delay on the search route, so it needs --fault-delay (the campaign's is 'GET /api/v1/search=2s')"
  shape_start_opts "$reuse"
  REPLAY_BASE_BUILD=${OPT[base-build]:-}
  if [ -n "$REPLAY_BASE_BUILD" ]; then
    [ "${OPT[run-kind]}" = control ] || die "shape: --base-build runs the control, so its --run-kind is control, not '${OPT[run-kind]}'"
    ((${#GRAPH_BOUNDS[@]} == 0)) || die "shape: --graph-bound belongs to the graph waits, and --base-build runs none: $SHAPE_BASE_BUILD_NOTE"
    [ -z "${OPT[graph-kinds]:-}" ] || die "shape: --graph-kinds belongs to the graph waits, and --base-build runs none: $SHAPE_BASE_BUILD_NOTE"
    [ -z "${OPT[prewarm-log-pattern]+set}" ] || die "shape: --prewarm-log-pattern belongs to the graph waits, and --base-build runs none: $SHAPE_BASE_BUILD_NOTE"
    [ -z "${OPT[after-hour-bound]+set}" ] ||
      die "shape: --after-hour-bound is the bound of item 2's counts after the measured step of a run at the head's build, and --base-build runs the base's control, which has none"
  else
    [ "${OPT[run-kind]}" != control ] || die "shape: --run-kind control is the base's control run, which --base-build runs"
    ((${#GRAPH_BOUNDS[@]} > 0)) ||
      die "shape: --graph-bound is required, once for each kind the server's build bounds (KIND>N or KIND>=N, as loadgen meaning-bounds prints them): every graph wait and every reading of the meaning graphs takes them"
    [ -n "${OPT[graph-kinds]:-}" ] ||
      die "shape: --graph-kinds FILE is required: loadgen meaning-bounds -out's JSON record, whose key, column and predicate match each graph to its kind"
  fi
  AFTER_HOUR_BOUND_S=""
  if [ -n "${OPT[after-hour-bound]+set}" ]; then
    valid duration "${OPT[after-hour-bound]}" && (($(duration_seconds "${OPT[after-hour-bound]}") > 0)) ||
      die "shape: --after-hour-bound '${OPT[after-hour-bound]}' is not a whole number of s, m or h above 0: item 2's bound from the first restarted pod's readiness, which the campaign gives"
    AFTER_HOUR_BOUND_S=$(duration_seconds "${OPT[after-hour-bound]}")
  fi
  SWAP_MODE=${OPT[swap-index]:-} SWAP_BYTES=""
  case $SWAP_MODE in
    "" | swap | first-commands) ;;
    *) die "shape: --swap-index '$SWAP_MODE' is neither swap nor first-commands: the index swap under load after the run's last step, or the dry run's first commands of it with no replay" ;;
  esac
  if [ -n "$SWAP_MODE" ] && { [ -n "$REPLAY_BASE_BUILD" ] || [[ ${OPT[run-kind]} != first && ${OPT[run-kind]} != second ]]; }; then
    die "shape: --swap-index runs on a first or second run, never a control (--run-kind ${OPT[run-kind]}${REPLAY_BASE_BUILD:+ --base-build}), whose build or delay would carry into the swap's replay"
  fi
  if [ -n "${OPT[swap-index-bytes]+set}" ]; then
    [ "$SWAP_MODE" = swap ] || die "shape: --swap-index-bytes belongs to --swap-index swap: the bytes of each hub claim the steps before the swap leave it"
    [[ ${OPT[swap-index-bytes]} =~ ^[1-9][0-9]*$ ]] || die "shape: --swap-index-bytes '${OPT[swap-index-bytes]}' is not a whole number of bytes above 0"
    SWAP_BYTES=${OPT[swap-index-bytes]}
  elif [ "$SWAP_MODE" = swap ]; then
    die "shape: --swap-index swap needs --swap-index-bytes N, the bytes of each hub claim the steps before the swap leave it, which the campaign gives"
  fi
  [ "$SWAP_MODE" != swap ] || [ -n "${OPT[hub-claim-bytes]+set}" ] ||
    die "shape: --swap-index swap needs --hub-claim-bytes, claims that hold the swap's bytes beside the run's store, which the campaign gives"
  SHAPE_WARMUP_S=$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")
  ((SHAPE_WARMUP_S >= SHAPE_WARMUP_MIN_SECONDS && SHAPE_WARMUP_S <= SHAPE_CACHE_WARMUP_SECONDS)) ||
    die "shape: the measured replay's warm-up (--warmup ${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}) must be at least 30 minutes and at most 2 hours"
  shape_cache_planned
  SHAPE_PREWARM_LOG_PATTERN=${OPT[prewarm-log-pattern]-$PREWARM_LOG_PATTERN_DEFAULT}
  [[ -n $SHAPE_PREWARM_LOG_PATTERN && $SHAPE_PREWARM_LOG_PATTERN != *$'\n'* ]] ||
    die "shape: --prewarm-log-pattern is empty or holds a newline: it is the text the Dispatch pods' lines of the meaning-vector prewarm hold, one line"
  [ -z "${OPT[neighbour-start-minute]+set}" ] || [ -n "${OPT[neighbour-profile]:-}" ] ||
    die "shape: --neighbour-start-minute belongs to --neighbour-profile: the first hour minute of the measured neighbour window"
  if [ -n "${OPT[neighbour-profile]:-}" ]; then
    [ -z "${OPT[drop-neighbours]:-}" ] ||
      die "shape: --neighbour-profile (a shared run) and --drop-neighbours (an alone run) are refused together: a shape is shared or alone"
    [ -f "${OPT[neighbour-profile]}" ] || die "shape: --neighbour-profile '${OPT[neighbour-profile]}' is not a file: the profile loadgen neighbour-profile wrote"
    neighbour_conns_opt
    neighbour_start=${OPT[neighbour-start-minute]-0}
    [[ $neighbour_start =~ ^([0-9]|[1-5][0-9])$ ]] ||
      die "shape: --neighbour-start-minute '$neighbour_start' is not a whole minute from 0 to 59"
    neighbour_seconds=$(duration_seconds "${OPT[duration]}")
    ((neighbour_seconds <= 3600 && neighbour_seconds % 60 == 0)) ||
      die "shape: --duration '${OPT[duration]}' with --neighbour-profile must be whole minutes from 1m to 1h"
    ((neighbour_start + neighbour_seconds / 60 <= 60)) ||
      die "shape: --neighbour-start-minute $neighbour_start and --duration ${OPT[duration]} run past the replayed hour's last minute, 59"
    [ -z "${OPT[schedule]:-}" ] || [ "$neighbour_start" = "${OPT[schedule-start-minute]-0}" ] ||
      die "shape: --neighbour-start-minute $neighbour_start differs from --schedule-start-minute ${OPT[schedule-start-minute]-0}: the neighbour load and the scheduled replay measure the same minutes of the hour"
  elif [ -z "${OPT[drop-neighbours]:-}" ]; then
    die "shape: --neighbour-profile FILE (a shared run: loadgen neighbour-drive beside the measured replay) or --drop-neighbours (an alone run: the clone's neighbour databases dropped) is required"
  else
    [ -z "${OPT[neighbour-conns]:-}" ] || die "shape: --neighbour-conns belongs to --neighbour-profile: the neighbour load's connections, which an alone run has none of"
  fi
  if [ -z "$REPLAY_BASE_BUILD" ]; then
    SHAPE_DUMP_SNAPSHOT=$(jq -er '.source.snapshot_time | strings' "$reuse" 2>/dev/null) && f=$(date -u -d "$SHAPE_DUMP_SNAPSHOT" +%s 2>/dev/null) ||
      die "shape: --reuse-copy '$reuse' names no source.snapshot_time: the dump's snapshot, 24 hours after which no replay may start"
    SHAPE_DUMP_DEADLINE_S=$((f + 86400))
    [ -n "${OPT[start-by]:-}" ] || ! jq -e '.source.accepted_dump' "$reuse" >/dev/null ||
      die "shape: --reuse-copy '$reuse' is a copy of a dump accepted past its 24 hours, which end no wait of this run, so give --start-by"
  fi
  replay_mix_validate_arms
  shape_hub_claim
  scratch_free shape
  scratch_up_check
  RUN="" RUN_TAKEN="" SCRATCH_DELETE="" SCRATCH_DELETE_WHAT="the clone" SCRATCH_DELETE_AFTER=$delete_after SHAPE_DELETE_AFTER=$delete_after
  trap scratch_delete_exit EXIT
  exit_on_signal
  shape_run "$prepared" "$part" "$delete_after" "$reuse"
  [ -z "$SHAPE_OWN_LATE" ] || exit "$SHAPE_OWN_LATE_EXIT"
}

shape_cache_planned() {
  SHAPE_CACHE_PLANNED=""
  [[ " ${SHAPE_ARGS[*]-} " != *" --data-cache "* ]] || SHAPE_CACHE_PLANNED=1
}

shape_hub_bytes_opt() {
  HUB_CLAIM_BYTES=${OPT[hub-claim-bytes]:-}
  [ -z "$HUB_CLAIM_BYTES" ] || [[ $HUB_CLAIM_BYTES =~ ^[1-9][0-9]{0,15}$ ]] ||
    die "shape: --hub-claim-bytes '$HUB_CLAIM_BYTES' is not a whole number of bytes above 0: each hub replica's claim, which the campaign sizes from the dry run's measured store growth"
}

shape_hub_claim() {
  local f
  if [ -n "$HUB_CLAIM_BYTES" ]; then
    HUB_CLAIM_GI=$(((HUB_CLAIM_BYTES + 1073741823) / 1073741824))
    HUB_CLAIM_WHY="; each hub claim is --hub-claim-bytes $HUB_CLAIM_BYTES in whole GiB"
    # shellcheck disable=SC2016
    SHAPE_HUB_CLAIM=$(jq -cn --argjson b "$HUB_CLAIM_BYTES" --argjson g "$HUB_CLAIM_GI" '{basis: "hub_claim_bytes", bytes: $b, claim_gi: $g}')
    note "shape: each hub claim is ${HUB_CLAIM_GI}Gi, --hub-claim-bytes $HUB_CLAIM_BYTES in whole GiB; the store watch's stop line is $HUB_STORE_STOP_PCT% of it"
  else
    hub_claim_inputs
    HUB_W=$((HUB_W + SHAPE_CACHE_WARMUP_SECONDS - HUB_WU))
    for f in ${HEADROOM_LIST[@]+"${HEADROOM_LIST[@]}"}; do
      HUB_W=$((HUB_W + $(awk -v f="${f%-*}" -v s=$((HUB_WU + SHAPE_HEADROOM_SECONDS)) 'BEGIN { x = f * s; printf "%d", (x == int(x) ? x : int(x) + 1) }')))
    done
    [ -z "${OPT[connection-memory-split]:-}" ] || HUB_W=$((HUB_W + HUB_WU + SHAPE_HEADROOM_SECONDS + 3 * CONNECTION_MEMORY_STATE_SECONDS))
    HUB_W=$((HUB_W + ${#PREWARM_LIST[@]} * (HUB_WU + SHAPE_PREWARM_SECONDS)))
    [ -z "$SHAPE_PAST_60" ] || HUB_W=$((HUB_W + SHAPE_PAST_60_SIZE_SECONDS - SHAPE_PREWARM_SECONDS))
    hub_claim_size
    HUB_CLAIM_GI=$HUB_NEED_GI HUB_CLAIM_WHY="; $HUB_NEED_WORDS"
    # shellcheck disable=SC2016
    SHAPE_HUB_CLAIM=$(jq -cn --argjson b "$HUB_NEED_BYTES" --argjson g "$HUB_CLAIM_GI" --argjson w "$HUB_WRITE_BYTES_PER_SECOND" --argjson r "$HUB_R" \
      --argjson wu "$HUB_WU" --argjson win "$HUB_W" --argjson p60 "$SHAPE_PAST_60_SIZE_SECONDS" --argjson share "${OPT[share]:-null}" \
      '{basis: "every_byte_sent", bytes: $b, claim_gi: $g, write_bytes_per_second: $w, rate_multiple: $r, warmup_seconds: $wu, window_seconds: $win,
        past_60_size_seconds: (if $p60 == 0 then null else $p60 end)} + (if $share == null then {} else {share: $share} end)')
    note "shape: each hub claim is ${HUB_CLAIM_GI}Gi, for the measured replay, each headroom step and each prewarm step: $HUB_NEED_WORDS"
  fi
}

# The run's requests need neither its copy nor its files, so the campaign asks for them before either is there.
shape_requests() {
  [ -z "${OPT[fleet]:-}" ] || die "shape: --print-requests takes no --fleet: the servers of its builds are not among the pods it adds up"
  sql_proxy_opts shape
  shape_headroom_opts
  shape_hub_bytes_opt
  shape_prewarm_opts
  shape_cache_planned
  shape_hub_claim
  run_requests servers
}

shape_start_opts() {
  local reuse=$1 by=${OPT[start-by]-} by_s ready_s unindexed
  SHAPE_COPY_BUILD_START=$(jq -r '.source.build_started_at // empty' "$reuse") && SHAPE_COPY_READY_AT=$(jq -r '.ready_at // empty' "$reuse") &&
    SHAPE_COPY_SOURCE_KIND=$(jq -r '.source.kind // empty' "$reuse") && unindexed=$(jq -r '.source.unindexed_documents // empty' "$reuse") ||
    die "shape: --reuse-copy '$reuse' is not a copy.json"
  SEED_UNINDEXED_DOCUMENTS=${unindexed:-$SEED_UNINDEXED_DOCUMENTS}
  [ -n "${OPT[start-by]+set}" ] || return 0
  [[ $by =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && by_s=$(date -u -d "$by" +%s 2>/dev/null) && [ "$(hold_at "$by_s")" = "$by" ] ||
    die "shape: --start-by '$by' is not a UTC time YYYY-MM-DDTHH:MM:SSZ"
  [ -n "$SHAPE_COPY_READY_AT" ] ||
    die "shape: --reuse-copy '$reuse' names no ready_at, the time its copy was ready, from which --start-by runs"
  ready_s=$(date -u -d "$SHAPE_COPY_READY_AT" +%s 2>/dev/null) ||
    die "shape: the ready_at '$SHAPE_COPY_READY_AT' of --reuse-copy '$reuse' is not a time"
  ((by_s >= ready_s)) ||
    die "shape: --start-by $by is before the copy's ready time $SHAPE_COPY_READY_AT (--reuse-copy's ready_at): a run on a copy starts once the copy is ready"
  SHAPE_START_BY=$by SHAPE_START_BY_S=$by_s
}

shape_start_passed() { [ -n "$SHAPE_START_BY" ] && (($(now) > SHAPE_START_BY_S)); }

shape_own_late() {
  local at
  at=$(hold_at "$(now)")
  REPLAY_LATE=shape SHAPE_OWN_LATE=1
  # shellcheck disable=SC2016
  SHAPE_LATE=$(jq -cn --arg at "$at" --arg s "$SHAPE_START_BY" '{late: {cause: "own_steps", at: $at, start_by: $s}}') ||
    die "shape: recording the run late from its own steps failed"
  note "shape: LATE from its own steps: at $at the measured replay's warm-up would start past --start-by $SHAPE_START_BY, so no replay runs; the run ends with its record and down, and exits $SHAPE_OWN_LATE_EXIT"
}

headroom_mix_split() {
  REST_ARGS=() HEADROOM_MIX=() HEADROOM_EDITS=() HEADROOM_ITEMS=()
  local f
  while [ $# -gt 0 ]; do
    if [[ $1 != --headroom-mix && $1 != --headroom-edit-documents && $1 != --headroom-mix-items ]]; then
      REST_ARGS+=("$1")
      shift
      continue
    fi
    [ $# -ge 2 ] && [[ $2 =~ ^[0-9]+(\.[0-9]+)?(-[0-2][0-9])?=. ]] ||
      die "shape: $1 '${2:-}' is not F=FILE: a factor of --headroom and the file that its step takes"
    local -n files=HEADROOM_MIX
    [ "$1" != --headroom-edit-documents ] || local -n files=HEADROOM_EDITS
    [ "$1" != --headroom-mix-items ] || local -n files=HEADROOM_ITEMS
    f=${2%%=*}
    [ -z "${files[$f]+set}" ] || die "shape: $1 names the factor $f twice"
    files[$f]=${2#*=}
    [[ $1 == --headroom-mix-items || ${2#*=} != *.gz ]] || files[$f]=$(load_file_unpack "${1#--}" "${2#*=}") || exit 1
    shift 2
  done
}

# A load by agents is sent at its file's one multiple and at a share of at most 1, so a step above the
# measured load needs a load of its own, made of the same week and hour for that many more agents. A step F-HH
# sends the load of the hour that begins at HH:00Z on the same day.
shape_headroom_mixes() {
  local f file why
  for f in "${!HEADROOM_MIX[@]}"; do
    [[ " ${HEADROOM_LIST[*]} " == *" $f "* ]] || die "shape: --headroom-mix $f='${HEADROOM_MIX[$f]}' names no factor of --headroom '${OPT[headroom]:-}'"
  done
  for f in "${!HEADROOM_EDITS[@]}"; do
    [[ $f == *-* && -n "${HEADROOM_MIX[$f]:-}" ]] || die "shape: --headroom-edit-documents $f='${HEADROOM_EDITS[$f]}' names no step of another hour in --headroom '${OPT[headroom]:-}'"
    [ -f "${HEADROOM_EDITS[$f]}" ] || die "shape: --headroom-edit-documents $f='${HEADROOM_EDITS[$f]}' is not a file"
  done
  for f in "${!HEADROOM_ITEMS[@]}"; do
    [[ $f == *-* && -n "${HEADROOM_MIX[$f]:-}" ]] || die "shape: --headroom-mix-items $f='${HEADROOM_ITEMS[$f]}' names no step of another hour in --headroom '${OPT[headroom]:-}'"
    [ -f "${HEADROOM_ITEMS[$f]}" ] || die "shape: --headroom-mix-items $f='${HEADROOM_ITEMS[$f]}' is not a file"
  done
  [ -f "${OPT[mix]:-}" ] || return 0
  if [ "$(mix_schema "${OPT[mix]}")" != 2 ]; then
    ((${#HEADROOM_MIX[@]} == 0)) ||
      die "shape: --headroom-mix is for a load by agents (schema 2), and --mix '${OPT[mix]}' is a day's capture (schema 1), whose headroom steps take its --rate-multiple times the factor"
    [[ " ${HEADROOM_LIST[*]} " != *-* ]] || die "shape: --headroom '${OPT[headroom]}' names another hour, which only a load by agents (schema 2) has: --mix '${OPT[mix]}' is a day's capture (schema 1)"
    return 0
  fi
  for f in ${HEADROOM_LIST[@]+"${HEADROOM_LIST[@]}"}; do
    file=${HEADROOM_MIX[$f]:-}
    [ -n "$file" ] ||
      die "shape: --headroom $f needs --headroom-mix $f=FILE: --mix '${OPT[mix]}' is a load by agents, which no multiple or share takes above its own load; make FILE with loadgen mix-agents and the flags that made --mix, but -target $(headroom_target "$f")"
    [ -f "$file" ] || die "shape: --headroom-mix $f='$file' is not a file"
    # shellcheck disable=SC2016 # jq's variables
    why=$(jq -rn --argjson want "$(headroom_target "$f")" --arg at "$(headroom_hour "$f")" --slurpfile a "${OPT[mix]}" --slurpfile b "$file" '
      $a[0].agents as $a | $b[0] as $file | ($file.agents // {}) as $b
      | if $file.schema != 2 then "has schema \($file.schema), and not 2, a load by agents"
        elif ($b.multiple | type) != "number" then "names no agents.multiple"
        elif $at != "" and $b.hour != ($a.hour | sub("T[0-9]{2}"; "T" + $at)) then "is the load of the hour \($b.hour), and not of \($at):00Z on the day of --mix"
        else first((if $at == "" then "hour", "week_sha256", "hour_sha256", "capture_sha256", "schedule_sha256", "registered", "closes", "chosen_by" else "week_sha256", "capture_sha256" end)
            | select($a[.] != $b[.]) | "has agents.\(.) \($b[.] | tojson), and --mix \($a[.] | tojson): it is no load of the same week and hour"),
          (select($b.target != $want) | "is a load of \($b.target) agents, and not of \($want), the factor times those of --mix"),
          ""
        end' 2>/dev/null) || die "shape: --headroom-mix $f='$file' is not the JSON of loadgen mix-agents"
    why=${why%%$'\n'*}
    [ -z "$why" ] || die "shape: --headroom-mix $f='$file' $why"
  done
}

headroom_hour() { [[ $1 != *-* ]] || printf '%s' "${1#*-}"; }

headroom_target() { jq -r --argjson f "${1%-*}" '.agents.target * $f | round' "${OPT[mix]}"; }

shape_load_json() {
  local f loads items phase=null
  loads=$(shape_load_one "${OPT[mix]}") || return 1
  [ -z "${OPT[phase-mix]:-}" ] || phase=$(shape_load_one "${OPT[phase-mix]}") || return 1
  loads=$(jq -c --argjson share "${OPT[share]:-null}" --argjson mix "$loads" --argjson phase "$phase" -n '{mix: $mix} + (if $share == null then {} else {share: $share} end)
    + (if $phase == null then {} else {phase_mix: $phase} end)') || return 1
  if [ -n "${OPT[mix-items]:-}" ]; then
    items=$(shape_items_one "${OPT[mix-items]}") || return 1
    loads=$(jq -c --argjson items "$items" '.mix_items = $items' <<<"$loads") || return 1
  fi
  for f in "${!HEADROOM_MIX[@]}"; do
    loads=$(jq -c --arg f "$f" --argjson one "$(shape_load_one "${HEADROOM_MIX[$f]}")" '.headroom[$f] = $one' <<<"$loads") || return 1
    [ -n "${HEADROOM_ITEMS[$f]:-}" ] || continue
    items=$(shape_items_one "${HEADROOM_ITEMS[$f]}") || return 1
    loads=$(jq -c --arg f "$f" --argjson items "$items" '.headroom[$f].mix_items = $items' <<<"$loads") || return 1
  done
  printf '%s\n' "$loads"
}

shape_items_one() {
  local sha
  sha=$(gzip -dcf -- "$1" | sha256sum) || return 1
  jq -nc --arg file "${1##*/}" --arg sha "${sha%% *}" '{file: ($file | rtrimstr(".gz")), sha256: $sha}'
}

shape_load_one() {
  jq -c --arg file "${1##*/}" --arg sha "$(sha256_of "$1")" '{file: $file, sha256: $sha, schema} + (if .agents then {multiple: .agents.multiple, target: .agents.target} else {} end)' "$1"
}

# The steps after the hour are planned before anything is made, since a plan refused after it would cost the run.
shape_later_plans_check() (
  local loadgen=$1 copy=$2 f edits=${OPT[edit-documents]:-} items=${OPT[mix-items]:-}
  [ -n "${OPT[schedule]:-}" ] || return 0
  ((${#HEADROOM_LIST[@]} + ${#PREWARM_LIST[@]} > 0)) || [ -n "${OPT[connection-memory-split]:-}$SWAP_MODE" ] || return 0
  unset 'OPT[schedule]' 'OPT[schedule-start-minute]'
  REPLAY_MEAN_RATE=1 OPT[duration]=${SHAPE_HEADROOM_DURATION:-${OPT[duration]}}
  replay_mix_schedule_check shape "$loadgen" "$copy"
  for f in "${!HEADROOM_MIX[@]}"; do
    headroom_mix_take "$f" "$edits" "$items"
    replay_mix_schedule_check shape "$loadgen" "$copy"
  done
)

# headroom_mix_take FACTOR EDITS ITEMS sets the options of one step: its load, and the edited documents of its own hour or,
# where it has none, those of EDITS, the measured step's. ITEMS, the items that production read in the measured hour, are
# for a step of that hour alone: a step of another hour takes the items of its own, or none.
headroom_mix_take() {
  OPT[edit-documents]=${HEADROOM_EDITS[$1]:-$2} EDIT_ANY_HOUR=""
  [ -n "${HEADROOM_EDITS[$1]:-}" ] || EDIT_ANY_HOUR=$(headroom_hour "$1")
  OPT[mix-items]=$3
  [ -z "$(headroom_hour "$1")" ] || OPT[mix-items]=${HEADROOM_ITEMS[$1]:-}
  OPT[mix]=${HEADROOM_MIX[$1]}
  OPT[rate-multiple]=$(jq -er '.agents.multiple' "${OPT[mix]}") || die "shape: reading the multiple of --headroom-mix $1='${OPT[mix]}' failed"
  OPT[session-multiple]=${OPT[rate-multiple]}
}

shape_headroom_opts() {
  local spec=${OPT[headroom]:-} factors=() f seen=" "
  HEADROOM_LIST=() SHAPE_HEADROOM_DURATION="" SHAPE_HEADROOM_SECONDS=0
  if [ -z "$spec" ]; then
    if [ -z "${OPT[connection-memory-split]:-}" ]; then
      ((${#HEADROOM_MIX[@]} == 0)) || die "shape: --headroom-mix belongs to --headroom: the load of a headroom step"
      ((${#HEADROOM_EDITS[@]} == 0)) || die "shape: --headroom-edit-documents belongs to --headroom: the edited documents of a headroom step"
      ((${#HEADROOM_ITEMS[@]} == 0)) || die "shape: --headroom-mix-items belongs to --headroom: the items that a headroom step's requests name"
      [ -z "${OPT[headroom-duration]:-}" ] || die "shape: --headroom-duration belongs to --headroom: the headroom steps after the measured replay"
      return 0
    fi
  else
    local factor='[0-9]+(\.[0-9]+)?(-([01][0-9]|2[0-3]))?'
    [[ $spec =~ ^$factor(,$factor)*$ ]] || die "shape: --headroom '$spec' is not a list of factors above 1 (for example 1.2,1.5), or from 1 on with an hour of the day (1-07), each at most once"
    IFS=, read -r -a factors <<<"$spec"
    for f in "${factors[@]}"; do
      awk -v n="${f%-*}" -v at="$(headroom_hour "$f")" 'BEGIN { exit !(n > 1 || n == 1 && at != "") }' && [[ $seen != *" $f "* ]] ||
        die "shape: --headroom '$spec' is not a list of factors above 1 (for example 1.2,1.5), each at most once"
      seen+="$f "
      HEADROOM_LIST+=("$f")
    done
  fi
  SHAPE_HEADROOM_DURATION=${OPT[headroom-duration]:-}
  if [ -z "$SHAPE_HEADROOM_DURATION" ]; then
    [ -z "$spec" ] || die "shape: --headroom needs --headroom-duration D: each headroom step's window"
    die "shape: --connection-memory-split needs --headroom-duration D: its replay's window, which each headroom step has too"
  fi
  valid duration "$SHAPE_HEADROOM_DURATION" || die "shape: --headroom-duration '$SHAPE_HEADROOM_DURATION' is not a whole number of s, m or h"
  SHAPE_HEADROOM_SECONDS=$(duration_seconds "$SHAPE_HEADROOM_DURATION")
  shape_headroom_mixes
}

prewarm_settings_json() {
  jq -cn --arg s "$1" '$s | if . == "" then {} else split(",") | map(capture("^(?<k>[^=]*)=(?<v>.*)$") | {(.k): .v}) | add end'
}

shape_search_burst_opt() {
  local text=${OPT[search-burst]:-} at="" length="" warmup=${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}
  [ -n "$text" ] || return 0
  [[ ! $text =~ ^[0-9]+(\.[0-9]+)?@([^/]+)/([^/]+)$ ]] || at=${BASH_REMATCH[2]} length=${BASH_REMATCH[3]}
  valid offset "$at" && valid duration "$length" ||
    die "shape: --search-burst '$text' is not RATE@OFFSET/LENGTH, for example 45@15m/2m: searches/s in all, from OFFSET after the load's start, for LENGTH, each of them a whole number of s, m or h"
  (($(duration_seconds "$at") + $(duration_seconds "$length") <= $(duration_seconds "$warmup"))) ||
    die "shape: --search-burst $text ends after the step's --warmup $warmup: a burst inside the window would change what the window measures"
  [ -n "${OPT[prewarm]:-}" ] || note "shape: this run has no --prewarm step, so it sends no --search-burst"
}

shape_prewarm_opts() {
  local spec=${OPT[prewarm]:-} items=() item kind setting pair key id n why f warmup_s
  local -a kinds=() settings=()
  local -A count=() seen=()
  PREWARM_LIST=() PREWARM_KIND=() PREWARM_SETTING=() PREWARM_ITEM=() PREWARM_STEPS_JSON='[]' SHAPE_PREWARM_DURATION="" SHAPE_PREWARM_SECONDS=0
  SHAPE_PAST_60=${OPT[prewarm-past-60]:-} SHAPE_PAST_60_SIZE_SECONDS=0 SHAPE_SCOPE_BYTES=0
  shape_search_burst_opt
  if [ -z "$spec" ]; then
    for f in prewarm-last prewarm-duration prewarm-at prewarm-past-60 prewarm-past-60-size prewarm-scope-bytes prewarm-past-search-limit; do
      [ -z "${OPT[$f]:-}" ] || die "shape: --$f belongs to --prewarm: the prewarm steps after the measured replay"
    done
    return 0
  fi
  why="shape: --prewarm '$spec' is not a list of restart, stop, restart:NAME=VALUE[,NAME=VALUE...] and stop:NAME=VALUE[,NAME=VALUE...] steps, each at most once"
  IFS=, read -r -a items <<<"$spec"
  [[ $spec != *, && $spec != *,,* ]] || items=()
  ((${#items[@]} > 0)) || die "$why"
  for item in "${items[@]}"; do
    case $item in
      restart | stop)
        kinds+=("$item") settings+=("")
        continue
        ;;
      restart:* | stop:*) kinds+=("${item%%:*}") settings+=("") pair=${item#*:} ;;
      *)
        n=${#settings[@]}
        [[ $item == *=* ]] && ((n > 0)) && [ -n "${settings[n - 1]}" ] ||
          die "$why: '$item' is neither restart, stop, KIND:NAME=VALUE nor a further NAME=VALUE of the KIND:NAME=VALUE step before it"
        pair=$item
        ;;
    esac
    n=$((${#settings[@]} - 1))
    [[ $pair == *=* && ${pair%%=*} =~ ^DISPATCH_[A-Z0-9_]+$ && $pair != *$'\n'* ]] ||
      die "$why: '$pair' is no DISPATCH_NAME=VALUE (NAME of upper-case letters, digits and '_' after DISPATCH_; VALUE on one line)"
    [[ ,${settings[n]}, != *",${pair%%=*}="* ]] || die "$why: the step ${kinds[n]}:${settings[n]},$pair names ${pair%%=*} twice"
    settings[n]+=${settings[n]:+,}$pair
  done
  for n in "${!kinds[@]}"; do
    kind=${kinds[n]} setting=${settings[n]}
    item=$kind${setting:+:$setting}
    key=$kind:$(tr , '\n' <<<"$setting" | sort | paste -sd,)
    count[$kind]=$((${count[$kind]:-0} + 1))
    id=$kind
    ((${count[$kind]} == 1)) || id=$kind-${count[$kind]}
    dispatch_env_compatible "$(jq -cn --argjson d "$DISPATCH_ENV_JSON" --argjson p "$PRODUCTION_ENV_JSON" \
      --argjson s "$(prewarm_settings_json "$setting")" '$d + $p + $s')" "shape --prewarm $item"
    [ -z "${seen[$key]:-}" ] || [ "$id" = "$SHAPE_PAST_60" ] || die "$why: the step $item comes twice"
    seen[$key]=1
    PREWARM_LIST+=("$id")
    PREWARM_KIND[$id]=$kind PREWARM_SETTING[$id]=$setting PREWARM_ITEM[$id]=$item
    # shellcheck disable=SC2016
    PREWARM_STEPS_JSON=$(jq -c --arg i "$id" --arg k "$kind" --argjson s "$(prewarm_settings_json "$setting")" \
      '. + [{step: ("prewarm-" + $i), kind: $k, settings: $s}]' <<<"$PREWARM_STEPS_JSON") ||
      die "shape: recording the prewarm steps failed"
  done
  [ -z "${OPT[prewarm-last]:-}" ] || [ -n "${PREWARM_KIND[${OPT[prewarm-last]}]:-}" ] ||
    die "shape: --prewarm-last '${OPT[prewarm-last]}' names no step of --prewarm, whose steps' ids are ${PREWARM_LIST[*]}"
  SHAPE_PREWARM_DURATION=${OPT[prewarm-duration]:-}
  [ -n "$SHAPE_PREWARM_DURATION" ] || die "shape: --prewarm needs --prewarm-duration D: each prewarm step's window"
  valid duration "$SHAPE_PREWARM_DURATION" || die "shape: --prewarm-duration '$SHAPE_PREWARM_DURATION' is not a whole number of s, m or h"
  SHAPE_PREWARM_SECONDS=$(duration_seconds "$SHAPE_PREWARM_DURATION")
  [ -n "${OPT[prewarm-at]:-}" ] || die "shape: --prewarm needs --prewarm-at OFFSET: when, into each prewarm step's replay, the instance restarts"
  valid offset "${OPT[prewarm-at]}" || die "shape: --prewarm-at '${OPT[prewarm-at]}' is not 0 or a whole number of s, m or h"
  PREWARM_AT=$(duration_seconds "${OPT[prewarm-at]}")
  warmup_s=$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")
  ((PREWARM_AT > warmup_s && PREWARM_AT < warmup_s + SHAPE_PREWARM_SECONDS)) ||
    die "shape: --prewarm-at ${OPT[prewarm-at]} gives a restart outside its step's window: it counts from the start of the step's warm-up, while the window opens after --warmup ${OPT[warmup]:-${HUB_WARMUP_SECONDS}s} and lasts --prewarm-duration $SHAPE_PREWARM_DURATION: give --prewarm-at more than ${warmup_s}s and less than $((warmup_s + SHAPE_PREWARM_SECONDS))s"
  if [ -z "$SHAPE_PAST_60" ]; then
    for f in prewarm-past-60-size prewarm-scope-bytes; do
      [ -z "${OPT[$f]:-}" ] || die "shape: --$f belongs to --prewarm-past-60: the restart step that runs until the prewarm's end"
    done
    return 0
  fi
  [ -n "${PREWARM_KIND[$SHAPE_PAST_60]:-}" ] ||
    die "shape: --prewarm-past-60 '$SHAPE_PAST_60' names no step of --prewarm, whose steps' ids are ${PREWARM_LIST[*]}"
  f=${OPT[prewarm-past-60-size]:-}
  if [ -n "$f" ] || [ -z "$HUB_CLAIM_BYTES" ]; then
    valid duration "$f" ||
      die "shape: --prewarm-past-60 needs --prewarm-past-60-size D, a whole number of s, m or h, not '$f': the step's window the hub's claims are sized for, where no --hub-claim-bytes sizes them"
    SHAPE_PAST_60_SIZE_SECONDS=$(duration_seconds "$f")
    ((SHAPE_PAST_60_SIZE_SECONDS >= SHAPE_PREWARM_SECONDS)) ||
      die "shape: --prewarm-past-60-size $f is under --prewarm-duration $SHAPE_PREWARM_DURATION, which the step past 60 minutes runs at least, as every prewarm step does"
  else
    SHAPE_PAST_60_SIZE_SECONDS=$SHAPE_PREWARM_SECONDS
  fi
  [[ ${OPT[prewarm-scope-bytes]:-} =~ ^[1-9][0-9]{0,17}$ ]] ||
    die "shape: --prewarm-past-60 needs --prewarm-scope-bytes N, a whole number above 0, not '${OPT[prewarm-scope-bytes]:-}': the copy's bytes in the restart's prewarm scope, of which the step records those read and left"
  SHAPE_SCOPE_BYTES=${OPT[prewarm-scope-bytes]}
}

shape_run() {
  local prepared=$1 part=$2 delete_after=$3 reuse=$4 name warmup ship=(verbs.json shape.json run.json)
  SCRATCH_STEPS='[]' REPLAY_VOID="" REPLAY_LATE="" SHAPE_GATE='{}' SHAPE_LEFT_OUT='[]'
  (umask 077 && mkdir -p -- "$CLUSTER_ROOT/instances") || die "shape: cannot create $CLUSTER_ROOT/instances"
  SCRATCH_SQL_RECORD=$CLUSTER_ROOT/instances/verbs-$part.json
  printf '[]\n' >"$SCRATCH_SQL_RECORD" || die "shape: writing $SCRATCH_SQL_RECORD failed"
  scratch_clone "$prepared" "$part" "$delete_after"
  name=$SCRATCH_SQL_NAME SCRATCH_DELETE=$SCRATCH_SQL_NAME
  scratch_set "$name" ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"} --insights
  scratch_track_io "$name"
  scratch_log_flags "$name"
  scratch_insights "$name" on
  scratch_up "$name"
  scratch_workers_check "$name"
  ((${#PREWARM_LIST[@]} == 0)) || shape_prewarm_unlisted
  mv -- "$SCRATCH_SQL_RECORD" "$RUN_DIR/verbs.json" || die "shape: moving $SCRATCH_SQL_RECORD into $RUN_DIR failed"
  SCRATCH_SQL_RECORD=$RUN_DIR/verbs.json
  if [ -n "${OPT[probe]:-}" ]; then
    probe_visibility_set shape private
  else
    copy_visibility_check shape public "no server was started; this run's clone goes with it, so give the next command a run whose up names $prepared, which the clone was made from"
  fi
  shape_clone_readings
  reuse_copy_run "$reuse"
  [ -z "${OPT[drop-neighbours]:-}" ] || shape_drop_neighbours
  scratch_settings
  shape_warmup_plan
  REPLAY_STEP_FILES=("$RUN_DIR/instance.json") REPLAY_NEIGHBOUR_PROFILE=${OPT[neighbour-profile]:-}
  [ -n "$REPLAY_BASE_BUILD" ] || REPLAY_GRAPHS_WARM=deadline AFTER_HOUR_STEP=shape
  CONNECTION_MEMORY_STEP=shape ROUND_TRIP_STEP=shape LOAD_HOLD_STEP=shape
  [ -z "$SWAP_BYTES" ] || printf '%s\n' "$SWAP_BYTES" >"$RUN_DIR/$HUB_STORE_RESERVE" || die "shape: writing $RUN_DIR/$HUB_STORE_RESERVE failed"
  REPLAY_STARTED_AT="" warmup=${OPT[warmup]-}
  OPT[warmup]=${SHAPE_CACHE_WARMUP_SECONDS}s REPLAY_WARMUP_MIN=${SHAPE_WARMUP_S}s REPLAY_WARMUP_END_FILE=$SHAPE_WARMUP_END_FILE
  if shape_start_passed; then
    runner_exec mkdir -p /work/steps/shape || die "shape: mkdir /work/steps/shape in the runner failed"
    shape_own_late
    runner_put "$RUN_DIR/instance.json" /work/steps/shape/instance.json
    step_job_files shape instance.json
  else
    replay_mix_run shape "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "${OPT[duration]}" "${OPT[probe]:-}"
  fi
  OPT[warmup]=$warmup REPLAY_WARMUP_MIN="" REPLAY_WARMUP_END_FILE=""
  shape_unschedule
  shape_run_json "$prepared" "$reuse" "$REPLAY_STARTED_AT"
  shape_readings_ship
  [ -z "${OPT[pause-after-measured]:-}" ] || shape_pause_start
  after_hour_step
  [ -z "${OPT[pause-after-measured]:-}" ] || shape_pause_end
  REPLAY_STEP_FILES=() REPLAY_NEIGHBOUR_PROFILE=""
  [ -z "$REPLAY_GRAPHS_WARM" ] || REPLAY_GRAPHS_WARM=stall
  shape_later_steps
  swap_index_step
  shape_upkeep_summary
  shape_record
  runner_put "$RUN_DIR/verbs.json" /work/steps/shape/verbs.json
  runner_put "$RUN_DIR/shape.json" /work/steps/shape/shape.json
  if shape_related_checks; then ship+=(related-checks.json); fi
  step_job_files shape "${ship[@]}"
  kept_lines_ship
  [ -n "$REPLAY_VOID$REPLAY_LATE" ] || shape_idle_readings
  down_run
  RUN_TAKEN=""
  [ -z "${OPT[keep-instance]:-}" ] || return 0
  scratch_sql_run delete "$name"
  SCRATCH_DELETE=""
}

# A route whose requests find no item to write leaves its lines unmeasured after the hour, so the run ends before a
# server is up. The warm-up counts at its bound, since its requests use up items too.
shape_targets_check() {
  local dir=/work/targets mix schedule="" script rc
  mix=$dir/$(mix_step_name "${OPT[mix]}")
  runner_exec mkdir -p "$dir" || die "shape: mkdir $dir in the runner failed"
  runner_put "${OPT[mix]}" "$mix"
  if [ -n "${OPT[schedule]:-}" ]; then
    schedule=$dir/${OPT[schedule]##*/}
    runner_put "${OPT[schedule]}" "$schedule"
  fi
  [ -z "${OPT[mix-top-up]:-}" ] || runner_put "${OPT[mix-top-up]}" "$dir/mix-top-up.json"
  [ -z "${OPT[edit-documents]:-}" ] || runner_put "${OPT[edit-documents]}" "$dir/edit-documents-${OPT[edit-documents]##*/}"
  [ -z "${OPT[mix-items]:-}" ] || runner_put_private "${OPT[mix-items]}" "$dir/mix-items-${OPT[mix-items]##*/}"
  local args=(-mix "$mix" -copy "$COPY_DIR/copy.json" -rate-multiple "${OPT[rate-multiple]}" -session-multiple "${OPT[session-multiple]}"
    -mix-hour "${OPT[mix-hour]}" -warmup "${SHAPE_CACHE_WARMUP_SECONDS}s" -duration "${OPT[duration]}")
  [ -z "${OPT[registered-session-multiple]:-}" ] || args+=(-registered-session-multiple "${OPT[registered-session-multiple]}")
  [ -z "${OPT[share]:-}" ] || args+=(-share "${OPT[share]}")
  [ -z "$schedule" ] || args+=(-schedule "$schedule" -schedule-start-minute "${OPT[schedule-start-minute]-0}")
  [ -z "${OPT[mix-change]:-}" ] || args+=(-mix-change "${OPT[mix-change]}")
  [ -z "${OPT[mix-top-up]:-}" ] || args+=(-mix-top-up "$dir/mix-top-up.json")
  [ -z "${OPT[edit-documents]:-}" ] || args+=(-edit-documents "$dir/edit-documents-${OPT[edit-documents]##*/}")
  [ -z "${OPT[mix-items]:-}" ] || args+=(-mix-items "$dir/mix-items-${OPT[mix-items]##*/}")
  [ -z "${OPT[create-project]:-}" ] || args+=(-mix-create-project "${OPT[create-project]}")
  script=$(printf '%s\n/work/loadgen mix-targets -pg-file "$f" -out %s/targets.json%s\n' "$COPY_DSN_ENV_PREFIX" "$dir" "$(printf ' %q' "${args[@]}")")
  note "shape: counting the planned requests that find no item on the clone (loadgen mix-targets), before a Dispatch is up"
  runner_start mix-targets sh -c "$script" sh
  rc=$(runner_wait mix-targets 7260)
  [ "$rc" != 0 ] || return 0
  [ ! -s "$RUN_DIR/logs/mix-targets.log" ] || note "$(tail -n 60 "$RUN_DIR/logs/mix-targets.log")"
  die "shape: loadgen mix-targets ended with $rc, its words above: it names each route and caller that finds too few items on the clone; no Dispatch was started"
}

shape_upkeep_summary() {
  local out=$RUN_DIR/steps/shape/$UPKEEP_LINES_FILE logs=()
  if ! state_is '.index_upkeep_in_build // false'; then
    SHAPE_UPKEEP='{"in_build": false, "why": "the build lists no DISPATCH_INDEX_UPKEEP_TABLES among its envoy-dispatch settings, so none of its processes keeps an index up"}'
    note "shape: index upkeep: not in the build, which lists no DISPATCH_INDEX_UPKEEP_TABLES"
    return 0
  fi
  mapfile -t logs < <(compgen -G "$RUN_DIR/steps/*/final-metrics-*.log"; compgen -G "$RUN_DIR/steps/*/after-*.log"; compgen -G "$RUN_DIR/steps/*/swap-*.log")
  if ! loadgen_local upkeep-lines -out "$out" ${logs[@]+"${logs[@]}"}; then
    SHAPE_UPKEEP='{"in_build": true, "lost": "loadgen upkeep-lines wrote no summary of the pods logs; the Job log says why"}'
    note "shape: index upkeep: loadgen upkeep-lines failed (above), so shape.json holds no summary of it"
    return 0
  fi
  # shellcheck disable=SC2016 # $pe is jq's variable
  SHAPE_UPKEEP=$(jq -c --argjson pe "$(jq -c '.production_env // {}' "$STATE")" '{in_build: true} + .
    + {tables_set: ($pe.DISPATCH_INDEX_UPKEEP_TABLES.set // false)}' "$out") ||
    die "shape: reading $out failed"
  note "shape: index upkeep: $(jq -r '"its loop started in \(.loop_started_pods | length) pods, \(.started | length) statements started, \(.rebuilds | length) rebuilds ended, the rebuilder started \(.rebuilder_started), the gauge \(.gauge.state)"' <<<"$SHAPE_UPKEEP")"
}

shape_prewarm_unlisted() {
  local unlisted id pair pairs kept
  unlisted=$(jq -r '.production_env // {} | to_entries[] | select(.value.set | not) | .key' "$STATE") ||
    die "shape: reading the run's production_env from $STATE failed"
  [ -n "$unlisted" ] || return 0
  for id in "${PREWARM_LIST[@]}"; do
    pairs=() kept=()
    [ -z "${PREWARM_SETTING[$id]}" ] || IFS=, read -r -a pairs <<<"${PREWARM_SETTING[$id]}"
    for pair in ${pairs[@]+"${pairs[@]}"}; do
      if grep -qxF -- "${pair%%=*}" <<<"$unlisted"; then
        note "shape: the prewarm step $id sets no ${pair%%=*}, which the build does not list (state.json's production_env)"
      else
        kept+=("$pair")
      fi
    done
    PREWARM_SETTING[$id]=$(IFS=,; printf '%s' "${kept[*]-}")
    # shellcheck disable=SC2016
    PREWARM_STEPS_JSON=$(jq -c --arg st "prewarm-$id" --argjson s "$(prewarm_settings_json "${PREWARM_SETTING[$id]}")" \
      'map(if .step == $st then .settings = $s else . end)' <<<"$PREWARM_STEPS_JSON") || die "shape: recording the prewarm step $id's settings failed"
  done
}

shape_run_json() {
  # shellcheck disable=SC2016
  jq -n --arg c "$1" --argjson w "${OPT[wave]}" --arg k "${OPT[run-kind]}" --arg r "$3" --slurpfile u "$2" --argjson sp "$(sql_proxy_record)" --argjson load "$(shape_load_json)" \
    '{dump_snapshot: ($u[0].source.snapshot_time // null), copy: $c, wave: $w, kind: $k, replay_start: (if $r == "" then null else $r end), sql_proxy: $sp, load: $load}' >"$RUN_DIR/run.json" ||
    die "shape: writing $RUN_DIR/run.json failed"
  runner_put "$RUN_DIR/run.json" /work/steps/shape/run.json
  runner_put "$RUN_DIR/run.json" /work/steps/shape/run-measured.json
  step_job_files shape run-measured.json
}

shape_pause_start() {
  local start
  SHAPE_PAUSE_START_S=""
  if [ -n "$REPLAY_VOID$REPLAY_LATE" ]; then
    # shellcheck disable=SC2016
    SHAPE_PAUSE=$(jq -cn --arg why "$SHAPE_PAUSE_SKIP_WHY" --argjson max "$SHAPE_PAUSE_MAX_SECONDS" '{skipped: true, skip_reason: $why, max_s: $max}') ||
      die "shape: recording the skipped pause failed"
    note "shape: no pause after the measured step: $SHAPE_PAUSE_SKIP_WHY"
    return 0
  fi
  SHAPE_PAUSE_START_S=$(now)
  start=$(hold_at "$SHAPE_PAUSE_START_S")
  printf 'shape %s\n' "$start" >"$RUN_DIR/paused" || die "shape: writing $RUN_DIR/paused failed"
  runner_put "$RUN_DIR/paused" /work/steps/paused
  note "shape: paused after the measured step at $start, for at most ${OPT[pause-max]}, until the campaign touches /work/steps/resume: kubectl -n $NS exec $RUNNER_POD -c runner -- touch /work/steps/resume"
}

shape_pause_end() {
  [ -n "$SHAPE_PAUSE_START_S" ] || return 0
  local start ended_by=max left nap ended
  start=$(hold_at "$SHAPE_PAUSE_START_S")
  left=$((SHAPE_PAUSE_MAX_SECONDS - ($(now) - SHAPE_PAUSE_START_S)))
  while :; do
    if kube_read exec "$RUNNER_POD" -c runner -- test -e /work/steps/resume 2>/dev/null; then
      ended_by=resume
      break
    fi
    ((left > 0)) || break
    if ended=$(runner_ended); then die "shape: the runner pod $RUNNER_POD ended ($ended) in the pause after the measured step"; fi
    nap=$((left < SHAPE_PAUSE_POLL_SECONDS ? left : SHAPE_PAUSE_POLL_SECONDS))
    sleep "$nap"
    left=$((left - nap))
  done
  runner_exec rm -f -- /work/steps/paused || die "shape: removing /work/steps/paused from the runner failed, so the campaign would read the run as paused"
  # shellcheck disable=SC2016
  SHAPE_PAUSE=$(jq -cn --arg s "$start" --arg e "$(hold_at "$(now)")" --arg by "$ended_by" --argjson max "$SHAPE_PAUSE_MAX_SECONDS" \
    '{start: $s, end: $e, ended_by: $by, max_s: $max}') || die "shape: recording the pause failed"
  note "shape: the pause after the measured step ended ($ended_by): $SHAPE_PAUSE"
}

shape_unschedule() {
  [ -n "${OPT[schedule]:-}" ] || return 0
  local steps='[]'
  [ -z "$REPLAY_STARTED_AT" ] || steps='["shape"]'
  # shellcheck disable=SC2016
  SHAPE_SCHEDULE=$(jq -cn --arg f "${OPT[schedule]##*/}" --argjson m "${OPT[schedule-start-minute]-0}" --argjson s "$steps" \
    '{file: $f, start_minute: $m, steps: $s}') || die "shape: recording the schedule failed"
  unset 'OPT[schedule]' 'OPT[schedule-start-minute]'
  REPLAY_MEAN_RATE=1
}

shape_record() {
  local bounds record max=$SHAPE_CACHE_WARMUP_SECONDS
  bounds=$(jq -cn '$ARGS.positional' --args ${GRAPH_BOUNDS[@]+"${GRAPH_BOUNDS[@]}"}) || die "shape: recording --graph-bound failed"
  record=$(jq -c '.warmup // null' "$RUN_DIR/steps/shape/summary.json" 2>/dev/null) || record=null
  # shellcheck disable=SC2016
  jq -n --argjson e "$(jq -c '.dispatch_env // {}' "$STATE")" --argjson pe "$(jq -c '.production_env // {}' "$STATE")" --slurpfile up <(printf '%s' "$SHAPE_UPKEEP") --argjson b "$bounds" --arg c "$REPLAY_NEIGHBOUR_CONNS" \
    --argjson gf "$(jq -c '.github_fake // null | if . == null then null else {latency, image} end' "$STATE")" --arg mpd "${OPT[merges-per-day]:-}" \
    --slurpfile steps <(printf '%s' "$SCRATCH_STEPS") --arg v "$REPLAY_VOID" --arg base "$REPLAY_BASE_BUILD" --arg note "$SHAPE_BASE_BUILD_NOTE" \
    --slurpfile p <(printf '%s' "$PREWARM_STEPS_JSON") --slurpfile g <(printf '%s' "$SHAPE_GATE") --argjson late "$SHAPE_LATE" --slurpfile rates <(printf '%s' "$SHAPE_PREWARM_RATES") \
    --slurpfile set <(printf '%s' "$SCRATCH_SETTINGS") --argjson tio "$SCRATCH_TRACK_IO" --arg cache "$SHAPE_CACHE_ON" --arg end "$SHAPE_WARMUP_END_FILE" --argjson min "$SHAPE_WARMUP_S" \
    --argjson max "$max" --slurpfile r <(printf '%s' "$record") --argjson hub "$SHAPE_HUB_CLAIM" --argjson pause "$SHAPE_PAUSE" --argjson sch "$SHAPE_SCHEDULE" \
    --arg cb "$SHAPE_COPY_BUILD_START" --arg cr "$SHAPE_COPY_READY_AT" --arg ck "$SHAPE_COPY_SOURCE_KIND" --arg sb "$SHAPE_START_BY" --argjson sp "$(sql_proxy_record)" \
    --argjson out "$SHAPE_LEFT_OUT" "$ONE_DOCUMENT_JQ"'
    ($up | one("shape.json: index_upkeep")) as $up | ($steps | one("shape.json: steps")) as $steps | ($p | one("shape.json: prewarm_steps")) as $p
    | ($set | one("shape.json: settings")) as $set | ($r | one("shape.json: warmup.replay")) as $r | ($g | one("shape.json: prewarm")) as $g | ($rates | one("shape.json: prewarm_rate_exit")) as $rates
    | {dispatch_env: $e, production_env: $pe, index_upkeep: $up, graph_bound: (if $base != "" then null else $b end), neighbour_conns: (if $c == "" then null else ($c | tonumber) end),
      steps: $steps, void_step: (if $v == "" then null else $v end), base_build: ($base != ""),
      base_build_note: (if $base == "" then null else $note end), prewarm_steps: $p, left_out_steps: $out, prewarm_rate_exit: $rates, settings: $set, track_io_flag: $tio,
      hub_claim: $hub, pause: $pause, github_fake: $gf, merges_per_day: (if $mpd == "" then null else ($mpd | tonumber) end), schedule: $sch,
      warmup: {data_cache: ($cache != ""), end_file: $end, min_s: $min, max_s: $max, replay: $r},
      copy_build_started_at: (if $cb == "" then null else $cb end), copy_ready_at: (if $cr == "" then null else $cr end),
      copy_source_kind: (if $ck == "" then null else $ck end),
      start_by: (if $sb == "" then null else $sb end), run_started_at: ($r.start // null), sql_proxy: $sp}
      + $late + $g' >"$RUN_DIR/shape.json" ||
    die "shape: writing $RUN_DIR/shape.json failed"
}

SHAPE_RELATED_CHECKS_SQL="select json_build_object('columns', (select coalesce(json_agg(attname order by attnum), '[]') from pg_attribute where attrelid = 'related_checks'::regclass and attnum > 0 and not attisdropped and attname = any(array['created_at','outcome','cross_project_ms','cross_project_dropped','cross_project_drop_reason'])), 'rows', coalesce((select json_agg((select json_agg(f.value order by f.n) from json_each(row_to_json(r)) with ordinality f(key, value, n) where f.key = any(array['created_at','outcome','cross_project_ms','cross_project_dropped','cross_project_drop_reason'])) order by r.created_at, r.id) from related_checks r where r.created_at >= '%s' and r.created_at < '%s'), '[]'))"

shape_related_checks() {
  local meta=$RUN_DIR/steps/shape/meta.json out=$RUN_DIR/steps/shape/related-checks.json log=$RUN_DIR/logs/shape-related-checks.log start end doc rc=0
  start=$(jq -r '.window_start // ""' "$meta" 2>/dev/null) && end=$(jq -r '.window_end // ""' "$meta" 2>/dev/null) || start=""
  valid rfc3339 "$start" && valid rfc3339 "$end" || {
    note "shape: the measured step has no window in $meta, so no related checks are read"
    return 1
  }
  sql_pod_up "shape: the related checks"
  # shellcheck disable=SC2059
  doc=$(sql_pod_psql 600 dispatch -c "$(printf "$SHAPE_RELATED_CHECKS_SQL" "$start" "$end")" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && jq -e '(.columns | arrays) and (.rows | arrays)' <<<"$doc" >/dev/null 2>&1 || {
    note "shape: reading the related checks of the measured window ($start to $end) ended with $rc, or its answer is no {columns, rows}; $log says why, and the judge finds no related-checks.json"
    return 1
  }
  printf '%s\n' "$doc" >"$out" || die "shape: writing $out failed"
  note "shape: $(jq '.rows | length' "$out") related checks created in the measured window, $start to $end, into related-checks.json"
  runner_put "$out" /work/steps/shape/related-checks.json
}

kept_periods_measured() {
  local name=$1 dir=$2 pods
  if ! jq -e '(.window_start | strings) and (.window_end | strings)' "$dir/meta.json" >/dev/null 2>&1; then
    note "replay-mix $name: the step's meta.json names no window, so item 4 keeps no line of its hour"
    return 0
  fi
  # shellcheck disable=SC2016 # jq's variables
  pods=$(jq -c --slurpfile l <(cat -- "$dir/pods-window-end.json" 2>/dev/null || echo '{}') '[.[] | .pod as $p | {pod: $p, started_at: .start_time,
    restarts: ([($l[0].items // [])[] | select(.metadata.name == $p) | .status.containerStatuses[]? | select(.name == "envoy-dispatch") | .restartCount][0] // 0)}]' \
    "$dir/pods.json" 2>/dev/null) || pods='[]'
  # shellcheck disable=SC2016 # jq's variables
  jq -n --slurpfile m "$dir/meta.json" --arg stopped "$REPLAY_STOPPED_AT" --slurpfile pods <(printf '%s' "$pods") --argjson gap "$KEPT_HOUR_GAP_AFTER_SECONDS" \
    "$ONE_DOCUMENT_JQ"'($pods | one("the hour'"'"'s pods")) as $pods
    | [{name: "hour", from: $m[0].window_start, to: $m[0].window_end, logs: "final-metrics-", gap_after_s: $gap, pods: $pods},
      {name: "drain", from: $m[0].window_end, to: $stopped, logs: "final-metrics-", ends: "planned_stop", gap_after_s: 0, pods: $pods}]' \
    >"$dir/$KEPT_PERIODS_FILE" || die "replay-mix $name: writing $dir/$KEPT_PERIODS_FILE failed"
}

kept_lines_ship() {
  local dir=$RUN_DIR/steps/shape step=/work/steps/shape
  [ -n "$AFTER_HOUR_STEP" ] || return 0
  if [ ! -s "$dir/$KEPT_PERIODS_FILE" ]; then
    note "shape: item 4 keeps no log line: the measured step counted no hour"
    return 0
  fi
  if ! loadgen_local kept-lines -step "$dir" -periods "$KEPT_PERIODS_FILE" || [ ! -s "$dir/$KEPT_LINES_FILE" ] || [ ! -s "$dir/$KEPT_LINES_GZ_FILE" ]; then
    note "shape: item 4 is lost: loadgen kept-lines wrote no $KEPT_LINES_FILE and $KEPT_LINES_GZ_FILE (above)"
    return 0
  fi
  runner_put "$dir/$KEPT_LINES_FILE" "$step/$KEPT_LINES_FILE"
  runner_put "$dir/$KEPT_LINES_GZ_FILE" "$step/$KEPT_LINES_GZ_FILE"
  step_job_files shape "$KEPT_LINES_FILE" "$KEPT_LINES_GZ_FILE"
  note "shape: item 4: $(jq -r '"\(.lines) lines kept, \(.bytes) bytes, \(.compressed_bytes) gzipped; \([.pods[] | select(.covers | not)] | length) of \(.pods | length) pod periods with a gap"' "$dir/$KEPT_LINES_FILE" 2>/dev/null || echo "$KEPT_LINES_FILE unreadable")"
}

after_hour_step() {
  [ -n "$AFTER_HOUR_STEP" ] || return 0
  if [ -z "$AFTER_HOUR_BOUND_S" ]; then
    note "shape: item 2 does not run: no --after-hour-bound, its bound from the first restarted pod's readiness, was given"
    return 0
  fi
  if [ -n "$REPLAY_VOID$REPLAY_LATE" ]; then
    after_hour_not_run "the measured step replayed nothing (it was ${REPLAY_LATE:+late}${REPLAY_VOID:+void at $REPLAY_VOID}), so there is no hour to count after"
    return 0
  fi
  after_hour_run
}

after_hour_not_run() {
  local dir=$RUN_DIR/steps/shape
  note "shape: item 2 does not run: $1"
  mkdir -p -- "$dir" || die "shape: mkdir $dir failed"
  # shellcheck disable=SC2016 # $why is jq's variable
  jq -n --arg why "$1" '{not_run: $why}' >"$dir/$AFTER_HOUR_FILE" || die "shape: writing $dir/$AFTER_HOUR_FILE failed"
  runner_exec mkdir -p /work/steps/shape || die "shape: mkdir /work/steps/shape in the runner failed"
  runner_put "$dir/$AFTER_HOUR_FILE" "/work/steps/shape/$AFTER_HOUR_FILE"
  step_job_files shape "$AFTER_HOUR_FILE"
}

# shellcheck disable=SC2016 # jq's variables
AFTER_HOUR_PODS_JQ='[.items[] | select(.metadata.deletionTimestamp == null)
  | ([.status.containerStatuses[]? | select(.name == "envoy-dispatch")][0] // {}) as $c
  | {pod: .metadata.name, started_at: ($c.state.running.startedAt // .status.startTime // null), running: ($c.state.running != null),
     ready_at: ([.status.conditions[]? | select(.type == "Ready" and .status == "True") | .lastTransitionTime][0] // null),
     restarts: ($c.restartCount // 0)}]'

after_hour_pods() {
  local listing
  listing=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json) || return 1
  jq -c "$AFTER_HOUR_PODS_JQ" <<<"$listing"
}

after_hour_follow() {
  local pods=$1 dir=$2 step=$3 prefix=${4:-after} pod started keep=(cat)
  # Without -W interactive, mawk reads no line of a pipe before its buffer is full.
  [ "$prefix" != swap ] || keep=(awk -W interactive "$SWAP_LOG_LINES")
  local -
  set -m
  while read -r pod started; do
    [[ $AFTER_HOUR_SEEN != *" $prefix-$pod "* ]] || continue
    AFTER_HOUR_SEEN+="$prefix-$pod "
    (set +m; replay_log_lines "$pod" "$started" "$RUN_DIR/tmp/follow-$prefix-$pod" | "${keep[@]}" | tee -a "$dir/$prefix-$pod.log" |
      kubectl -n "$NS" exec -i "$RUNNER_POD" -c runner -- sh -c "cat >>$step/$prefix-$pod.log") </dev/null >/dev/null 2>&1 &
    AFTER_HOUR_STREAM_PIDS+=("$!")
    note "shape: following the started pod $pod's log into $prefix-$pod.log here and in the runner, apart from the steps' final-metrics logs"
  done < <(jq -r '.[] | select(.running) | "\(.pod) \(.started_at)"' <<<"$pods")
}

# log_streams_end PID...: each a stream of a pod's log in a process group of its own. It asks nothing of the log, so that a
# run which ends because a server's log ended early still hands its files over and deletes its instance.
log_streams_end() {
  local pid
  for pid in "$@"; do
    kill -TERM -- "-$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
}

after_hour_streams_stop() {
  local pid
  log_streams_end ${AFTER_HOUR_STREAM_PIDS[@]+"${AFTER_HOUR_STREAM_PIDS[@]}"}
  AFTER_HOUR_STREAM_PIDS=()
  ! pid=$(server_log_stopped) || die "shape: the log of $pid"
}

after_hour_stand_ins() {
  stub_embed_serve "after-$1" "shape: item 2's stub embedder"
  stub_legion_serve "after-$1" "${OPT[rate-multiple]}" "shape: item 2's Legion daemons' stand-in" -hold
}

after_hour_servers_up() {
  local lines=() line text
  text=$(dispatch_replicas) || die "reading the run's Dispatch Deployments from state.json failed"
  mapfile -t lines <<<"$text"
  if state_is '.migrate_step // false' && state_is '.migrate_job != false'; then
    migrate_job_run "${P}dispatch" || die "$MIGRATE_ERROR"
  fi
  for line in "${lines[@]}"; do
    copy_is_ours "deployment ${line% *}" ||
      die "refusing to scale deployment ${line% *} to ${line#* }: the lock does not give this run that deployment (above)"
    copy_server_change dispatch "" "${line#* }" kube scale deployment "${line% *}" --replicas "${line#* }" >/dev/null ||
      die "kubectl could not scale deployment ${line% *} to ${line#* }"
  done
}

after_hour_first_ready() {
  local dir=$1 step=$2 since=$3 deadline pods
  deadline=$(($(now) + READY_SECONDS))
  while :; do
    pods=$(after_hour_pods) || pods='[]'
    AFTER_HOUR_PODS=$pods
    after_hour_follow "$pods" "$dir" "$step"
    if jq -e 'any(.[]; .ready_at != null)' <<<"$pods" >/dev/null; then
      return 0
    fi
    if (($(now) >= deadline)); then
      AFTER_HOUR_LOST="no restarted Dispatch pod was ready within the start's own bound, $READY_SECONDS s from the scale-up at $since"
      return 1
    fi
    sleep "$AFTER_HOUR_POLL_SECONDS"
  done
}

after_hour_counted() {
  local job=$1 tries
  for ((tries = 0; tries < AFTER_HOUR_BEFORE_TRIES; tries++)); do
    if kube_read exec "$RUNNER_POD" -c runner -- grep -qF "$AFTER_HOUR_BEFORE_LINE" "/work/logs/$job.log" 2>/dev/null; then
      return 0
    fi
    if kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" >/dev/null 2>&1; then
      return 1
    fi
    sleep 3
  done
  return 1
}

after_hour_job_wait() {
  local job=$1 dir=$2 step=$3 deadline got pods
  deadline=$(($(now) + AFTER_HOUR_BOUND_S + AFTER_HOUR_SLACK_SECONDS))
  while :; do
    if got=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $got =~ ^[0-9]+$ ]]; then
      break
    fi
    if (($(now) >= deadline)); then
      note "shape: item 2: loadgen after-hour has not ended $AFTER_HOUR_SLACK_SECONDS s past its bound; it is stopped, and posts its counts as they stand"
      break
    fi
    if pods=$(after_hour_pods); then after_hour_follow "$pods" "$dir" "$step"; fi
    sleep "$AFTER_HOUR_POLL_SECONDS"
  done
  AFTER_HOUR_RC=$(runner_wait "$job" 0 "$dir") || AFTER_HOUR_RC=""
}

after_hour_run() {
  local name=shape dir=$RUN_DIR/steps/shape step=/work/steps/shape job=after-hour-shape lost="" started scale_up rc reads_ended final='[]' ship
  started=$(utc_ms)
  AFTER_HOUR_SEEN=" " AFTER_HOUR_STREAM_PIDS=() AFTER_HOUR_PODS='[]' AFTER_HOUR_LOST=""
  note "shape: item 2: the head's servers start again with no load, after the measured step's collection, judging and the broker's restart, to count search_items_queue and search_term_queue for at most $AFTER_HOUR_BOUND_S s from the first ready pod"
  isolated after_hour_stand_ins "$name"
  ((ISOLATED_RC == 0)) || lost="the stub embedder or the Legion daemons' stand-in, which the servers' background work calls, did not start (exit $ISOLATED_RC, above)"
  endpoints "$job"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen after-hour -step "$step" -pg-file "$JOB_SECRETS/pg-url" \
    -ready "$step/$AFTER_HOUR_READY_FILE" -bound "${AFTER_HOUR_BOUND_S}s" -ready-max "$((MIGRATE_WARM_SECONDS + MIGRATE_DEADLINE_SECONDS + READY_SECONDS + AFTER_HOUR_SLACK_SECONDS))s" \
    -out "$step/$AFTER_HOUR_FILE"
  if [ -z "$lost" ] && ! after_hour_counted "$job"; then
    lost="loadgen after-hour counted neither queue before the restart (its log is /work/logs/$job.log in the runner)"
  fi
  scale_up=$(utc_ms)
  if [ -z "$lost" ]; then
    isolated after_hour_servers_up
    ((ISOLATED_RC == 0)) || lost="the head's servers' start failed (exit $ISOLATED_RC, above)"
  fi
  if [ -z "$lost" ] && ! after_hour_first_ready "$dir" "$step" "$scale_up"; then
    lost=$AFTER_HOUR_LOST
  fi
  # shellcheck disable=SC2016 # jq's variables
  jq -n --arg su "$scale_up" --arg stopping "$REPLAY_STOPPING_AT" --arg stopped "$REPLAY_STOPPED_AT" --arg collected "$started" \
    --arg lost "$lost" --slurpfile pods <(printf '%s' "$AFTER_HOUR_PODS") "$ONE_DOCUMENT_JQ"'def t: if . == "" then null else . end;
    ($pods | one("the restarted pods")) as $pods
    | {scale_up_at: ($su | t), step_stopping_at: ($stopping | t), step_stopped_at: ($stopped | t), collected_at: ($collected | t)}
    + if $lost != "" then {lost: $lost} else ([$pods[] | select(.ready_at != null)] | sort_by(.ready_at) | first) as $f
      | {first_pod: $f.pod, first_ready_at: $f.ready_at, first_started_at: ([$pods[].started_at | strings] | min)} end' \
    >"$dir/$AFTER_HOUR_READY_FILE" || die "shape: writing $dir/$AFTER_HOUR_READY_FILE failed"
  runner_put "$dir/$AFTER_HOUR_READY_FILE" "$step/$AFTER_HOUR_READY_FILE"
  [ -z "$lost" ] || note "shape: item 2 is lost: $lost; the servers it started stop, and the run goes on to its next step"
  after_hour_job_wait "$job" "$dir" "$step"
  reads_ended=$(utc_ms)
  [ "$AFTER_HOUR_RC" = 0 ] || note "shape: item 2: loadgen after-hour ended with ${AFTER_HOUR_RC:-no exit status} (its log is $dir/$job.log)"
  runner_stop "pg-$name" TERM || note "shape: item 1: ending the queue's count after item 2's reads returned non-zero"
  rc=$(runner_wait "pg-$name" 120 "$dir") || rc=""
  [ "$rc" = 0 ] || note "shape: item 1: loadgen pg-statements ended with ${rc:-no exit status}, so the queue's count past the window may be missing (see $dir/pg-$name.log)"
  final=$(after_hour_pods) || final=$AFTER_HOUR_PODS
  isolated dispatch_stop
  ((ISOLATED_RC == 0)) || note "shape: item 2: stopping the restarted servers did not complete (exit $ISOLATED_RC); the next step starts them with its own start"
  after_hour_streams_stop
  runner_stop "stub-embed-after-$name" TERM || note "shape: item 2: stopping its stub embedder returned non-zero"
  runner_stop "stub-legion-after-$name" TERM || note "shape: item 2: stopping its Legion daemons' stand-in returned non-zero"
  if ! kube_read exec "$RUNNER_POD" -c runner -- test -e "$step/$AFTER_HOUR_FILE" 2>/dev/null; then
    # shellcheck disable=SC2016 # jq's variables
    jq -n --arg why "${lost:-loadgen after-hour wrote no record (its log is $dir/$job.log)}" --argjson b "$AFTER_HOUR_BOUND_S" '{bound_s: $b, lost: $why}' \
      >"$dir/$AFTER_HOUR_FILE" || die "shape: writing $dir/$AFTER_HOUR_FILE failed"
    runner_put "$dir/$AFTER_HOUR_FILE" "$step/$AFTER_HOUR_FILE"
  fi
  if [ -z "$lost" ] && [ -s "$dir/$KEPT_PERIODS_FILE" ]; then
    # shellcheck disable=SC2016 # jq's variables
    jq --arg from "$scale_up" --arg to "$reads_ended" --slurpfile pods <(printf '%s' "$final") \
      "$ONE_DOCUMENT_JQ"'($pods | one("the restarted pods")) as $pods
      | . + [{name: "after_hour", from: $from, to: $to, logs: "after-", starts: "planned_restart", gap_after_s: 0, pods: [$pods[] | {pod, started_at, restarts}]}]' \
      "$dir/$KEPT_PERIODS_FILE" >"$dir/$KEPT_PERIODS_FILE.new" && mv -- "$dir/$KEPT_PERIODS_FILE.new" "$dir/$KEPT_PERIODS_FILE" ||
      die "shape: adding item 2's restart to $dir/$KEPT_PERIODS_FILE failed"
  fi
  ship=("$AFTER_HOUR_FILE")
  if kube_read exec "$RUNNER_POD" -c runner -- test -e "$step/$QUEUE_COUNT_FILE" 2>/dev/null; then ship+=("$QUEUE_COUNT_FILE"); fi
  step_job_files shape "${ship[@]}"
  note "shape: item 2 ended; the run goes on to its next step"
}

swap_index_step() {
  [ -n "$SWAP_MODE" ] || return 0
  if [ -n "$REPLAY_VOID$REPLAY_LATE" ]; then
    swap_post_not_run "the measured step replayed nothing (it was ${REPLAY_LATE:+late}${REPLAY_VOID:+void at $REPLAY_VOID}), so the run hosts no swap"
  elif ! swap_ask; then
    swap_post_not_run "$SWAP_NOT_RUN"
  else
    swap_run
  fi
}

swap_post_not_run() {
  local dir=$RUN_DIR/steps/shape
  note "shape: the index swap does not run: $1"
  # shellcheck disable=SC2016 # jq's variables
  jq -n --arg m "$SWAP_MODE" --rawfile why <(printf '%s' "$1") '{mode: $m, not_run: $why}' >"$dir/$SWAP_FILE" || die "shape: writing $dir/$SWAP_FILE failed"
  runner_put "$dir/$SWAP_FILE" "/work/steps/shape/$SWAP_FILE"
  step_job_files shape "$SWAP_FILE"
}

swap_ask() {
  local deadline answer ended
  runner_exec mkdir -p "/work/steps/$SWAP_STEP" || die "shape: mkdir /work/steps/$SWAP_STEP in the runner failed"
  # shellcheck disable=SC2016 # expanded by the runner's sh
  runner_exec sh -c 'printf "%s\n" "$1" >/work/steps/current' sh "$SWAP_STEP" || die "shape: writing /work/steps/current in the runner failed"
  SWAP_ASKED_AT=$(hold_at "$(now)")
  printf '%s\n' "$SWAP_ASKED_AT" >"$RUN_DIR/swap-asked" || die "shape: writing $RUN_DIR/swap-asked failed"
  runner_put "$RUN_DIR/swap-asked" "/work/steps/$SWAP_STEP/asked"
  note "shape: the index swap ($SWAP_MODE) asks at $SWAP_ASKED_AT whether it starts; the campaign answers in /work/steps/$SWAP_STEP/answer, go or skip: WHY, within $SWAP_ASK_SECONDS s"
  deadline=$(($(now) + SWAP_ASK_SECONDS))
  until answer=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/steps/$SWAP_STEP/answer" 2>/dev/null) && [ -n "$answer" ]; do
    if (($(now) >= deadline)); then
      SWAP_NOT_RUN="the campaign gave no answer within $SWAP_ASK_SECONDS s of its ask"
      return 1
    fi
    if ended=$(runner_ended); then die "shape: the runner pod $RUNNER_POD ended ($ended) while the index swap waited for the campaign's answer"; fi
    sleep "$SWAP_POLL_SECONDS"
  done
  [ "$answer" = go ] && return 0
  SWAP_NOT_RUN="the campaign answered: ${answer#skip: }"
  return 1
}

swap_end() {
  SWAP_ENDED=$1 SWAP_WHY=$2 SWAP_ENDED_S=$(now)
  note "shape: the index swap ends ($1) at $(hold_at "$SWAP_ENDED_S"): $2"
}

swap_stand_ins() {
  stub_embed_serve swap "shape: the index swap's stub embedder"
  stub_legion_serve swap "${OPT[rate-multiple]}" "shape: the index swap's Legion daemons' stand-in" -hold
}

swap_follow() {
  # shellcheck disable=SC2016 # jq's variables
  SWAP_PODS_SEEN=$(jq -c --slurpfile n <(printf '%s' "$1") "$ONE_DOCUMENT_JQ"'[(. + ($n | one("the swap'"'"'s pods"))) | group_by(.pod)[] | last]' <<<"$SWAP_PODS_SEEN") || die "shape: recording the swap's pods failed"
  after_hour_follow "$1" "$RUN_DIR/steps/shape" /work/steps/shape swap
}

swap_build_logged() {
  local files=("$RUN_DIR"/steps/shape/swap-*.log)
  [ -e "${files[0]}" ] || return 1
  awk -v r="$PREPARE_SEARCH_BUILD_START_RE|$SWAP_BUILDING_RE" '$0 ~ r { print; found = 1; exit } END { exit !found }' "${files[@]}"
}

swap_servers_ready() {
  local want ready pods line
  want=$(dispatch_replicas | awk '{ n += $2 } END { print n + 0 }')
  while :; do
    pods=$(after_hour_pods) || pods='[]'
    swap_follow "$pods"
    ready=$(jq '[.[] | select(.ready_at != null)] | length' <<<"$pods")
    ((ready < want)) || break
    if (($(now) >= SWAP_SCALE_UP_S + READY_SECONDS)); then
      swap_end server_not_ready "$ready of $want Dispatch servers was ready within the start's own bound, $READY_SECONDS s from the scale-up at $(hold_at "$SWAP_SCALE_UP_S")"
      return 0
    fi
    sleep "$SWAP_POLL_SECONDS"
  done
  # A server logs its build as its readiness opens, so one more look gives the streams that line.
  sleep "$SWAP_POLL_SECONDS"
  if pods=$(after_hour_pods); then swap_follow "$pods"; fi
  if line=$(swap_build_logged); then
    swap_end server_built "a server logged a build before main's index went back, though one that found the head's index builds nothing: $line"
  fi
}

swap_cut_seen() {
  if kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$SWAP_STEP/yield" 2>/dev/null; then
    swap_end yield "its yield file is there: a run waits for this run's place"
  elif kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$SWAP_STEP/fix-room" 2>/dev/null; then
    swap_end fix_room "its fix-room file is there: a named fix to the recall check needs the instance's life"
  elif [ -e "$RUN_DIR/$HUB_STORE_CUT" ]; then
    swap_end hub_store "$(<"$RUN_DIR/$HUB_STORE_CUT")"
  elif [ -n "$SWAP_BOUND_END_S" ] && (($(now) >= SWAP_BOUND_END_S)); then
    swap_end bound "its 2 hours from the start of putting main's index back ended at $(hold_at "$SWAP_BOUND_END_S")"
  else
    return 1
  fi
}

swap_index_back() {
  local what="shape: the index swap's putting main's index back" log=$RUN_DIR/logs/sql-swap-index.log out rc=0
  copy_guard "$what" ", so main's index was not put back; its message is above"
  sql_pod_up "$what"
  SWAP_SQL_POD=$RESTORE_POD
  printf '%s\n' "$SWAP_INDEX_BACK_SQL" >"$RUN_DIR/swap-index.sql" || die "$what: writing $RUN_DIR/swap-index.sql failed"
  if ! copy_is_ours "the SQL pod $RESTORE_POD" || ! kube cp "$RUN_DIR/swap-index.sql" "$RESTORE_POD:/work/swap-index.sql" -c restore >/dev/null; then
    restore_delete
    SWAP_SQL_POD=""
    swap_end index_back_failed "copying swap-index.sql into the SQL pod $RESTORE_POD failed, so main's index was not put back"
    return 0
  fi
  SWAP_BACK_START_S=$(now)
  SWAP_BOUND_END_S=$((SWAP_BACK_START_S + SWAP_BOUND_SECONDS))
  note "$what: main's gin (search) goes back as search_items_search with no load at $(hold_at "$SWAP_BACK_START_S") (psql -f swap-index.sql in $RESTORE_POD); the swap's 2 hours run from here to $(hold_at "$SWAP_BOUND_END_S")"
  out=$(sql_pod_psql "$SWAP_BOUND_SECONDS" dispatch -f /work/swap-index.sql 2>>"$log") || rc=$?
  SWAP_BACK_END_S=$(now)
  SWAP_PSQL_TIMES=$(awk '/^Time: /' <<<"$out" | jq -Rsc 'split("\n") | map(select(. != ""))') || die "$what: recording psql's times failed"
  SWAP_BACK_READ=$(awk '!/^(Time: |Timing is )/ && NF { line = $0 } END { print line }' <<<"$out")
  note "$what: psql gave $(jq -r 'join("; ")' <<<"$SWAP_PSQL_TIMES") and read '$SWAP_BACK_READ'"
  if ((rc != 0)); then
    swap_end index_back_failed "psql -f swap-index.sql ended with $rc; $log says why"
  elif [ "$SWAP_BACK_READ" != "$SWAP_MAIN_READ" ]; then
    swap_end index_back_failed "its read is '$SWAP_BACK_READ', not main's definition, valid ('$SWAP_MAIN_READ')"
  fi
}

swap_build_lines() {
  local files=("$RUN_DIR"/steps/shape/swap-*.log) first
  SWAP_START_LINE="" SWAP_END_LINE="" SWAP_FAIL_LINE=""
  [ -e "${files[0]}" ] || return 0
  SWAP_START_LINE=$(awk -v r="$SWAP_START_RE" '$0 ~ r' "${files[@]}" | LC_ALL=C sort | awk 'NR == 1')
  first=$(awk -v b="$SWAP_BUILT_RE" -v f="$PREPARE_SEARCH_BUILD_FAILED_RE" '$0 ~ b || $0 ~ f' "${files[@]}" | LC_ALL=C sort | awk 'NR == 1')
  if [[ $first =~ $SWAP_BUILT_RE ]]; then SWAP_END_LINE=$first; else SWAP_FAIL_LINE=$first; fi
}

swap_seen() {
  local pods
  # The servers' logs are followed from their start; only the kill's replacement is a pod to find.
  if [ -n "$REPLAY_KILLED_POD" ] && pods=$(after_hour_pods); then swap_follow "$pods"; fi
  swap_build_lines
  if [ -n "$SWAP_END_LINE" ]; then
    swap_end built "the build's end line: $(server_log_typed <<<"$SWAP_END_LINE")"
  elif [ -n "$SWAP_FAIL_LINE" ]; then
    swap_end build_failed "the build's first failure line, after which the server would try again a minute later and start a second build under load: $(server_log_typed <<<"$SWAP_FAIL_LINE"); the line stands in $RUN_DIR/steps/shape of the pod $HOSTNAME"
  elif swap_cut_seen; then
    :
  elif (($(now) >= REPLAY_WINDOW_END_S)); then
    swap_end replay_end "the replay's window ended at $(hold_at "$REPLAY_WINDOW_END_S") with no end of the build"
  else
    return 1
  fi
}

swap_watch() {
  local name=$1 end=${2:-} left
  until swap_seen; do
    if [ -z "$end" ]; then
      sleep "$SWAP_POLL_SECONDS"
      continue
    fi
    left=$((end - $(now)))
    ((left > 0)) || return 0
    sleep $((left < 2 * SWAP_POLL_SECONDS ? left : SWAP_POLL_SECONDS))
    (($(now) < end)) || return 0
  done
  SWAP_STOPPED_S=$(now)
  runner_exec touch "/work/steps/$name/window-end" || die "replay-mix $name: touching /work/steps/$name/window-end in the runner failed, so the swap's replay would run on after its end"
  note "replay-mix $name: the swap's replay stops at $(hold_at "$SWAP_STOPPED_S"), before anything is posted: its loadgen run ends its window at /work/steps/$name/window-end"
  return 1
}

swap_replay() {
  local warmup=${OPT[warmup]-} duration=${OPT[duration]}
  OPT[warmup]=${HUB_WARMUP_SECONDS}s OPT[duration]=$SWAP_REPLAY_DURATION OPT[kill-at]=$SWAP_KILL_AT OPT[kill]=dispatch-pod
  prewarm_window_end "$SWAP_STEP"
  note "shape: the index swap's replay at the measured step's rates with no schedule, for $SWAP_REPLAY_DURATION at the longest; a Dispatch pod is killed at $SWAP_KILL_AT, and its replacement's boot builds the head's index under load"
  replay_mix_run "$SWAP_STEP" "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "$SWAP_REPLAY_DURATION" "${OPT[probe]:-}"
  REPLAY_WINDOW_END_FILE=""
  unset 'OPT[kill-at]' 'OPT[kill]'
  OPT[warmup]=$warmup OPT[duration]=$duration
}

swap_reads() {
  local log=$RUN_DIR/logs/sql-swap-reads.log def left rc=0 next old
  [ -n "$SWAP_SQL_POD" ] || sql_pod_up "shape: the index swap's reads"
  def=$(sql_pod_psql 600 dispatch -c "$PREPARE_SEARCH_INDEX_SQL" 2>>"$log") && left=$(sql_pod_psql 600 dispatch -c "$PREPARE_SEARCH_LEFT_SQL" 2>>"$log") || rc=$?
  restore_delete
  SWAP_SQL_POD=""
  if ((rc != 0)); then
    note "shape: the index swap's reads of search_items_search ended with $rc ($log says why); they are posted unread"
    return 0
  fi
  IFS='|' read -r next old <<<"$left"
  SWAP_DEF=$def SWAP_NEXT=$([ "$next" = t ] && echo true || echo false) SWAP_OLD=$([ "$old" = t ] && echo true || echo false)
}

swap_at() { if [ -n "$1" ]; then hold_at "$1"; fi; }

swap_line_at() {
  local re='time["=:]+([0-9][0-9TZ:.+-]*)' s
  [[ $1 =~ $re ]] && s=$(date -u -d "${BASH_REMATCH[1]}" +%s 2>/dev/null) && echo "$s"
}

swap_post() {
  local dir=$RUN_DIR/steps/shape step=/work/steps/shape start_s="" end_s="" fail_s="" lb=null
  [ -z "$SWAP_START_LINE" ] || start_s=$(swap_line_at "$SWAP_START_LINE") || start_s=""
  [ -z "$SWAP_END_LINE" ] || end_s=$(swap_line_at "$SWAP_END_LINE") || end_s=""
  [ -z "$SWAP_FAIL_LINE" ] || fail_s=$(swap_line_at "$SWAP_FAIL_LINE") || fail_s=""
  if [ "$SWAP_MODE" = swap ] && [ "$SWAP_ENDED" != built ] && [ -n "$start_s" ] && [ -n "$SWAP_STOPPED_S" ]; then
    lb=$((SWAP_STOPPED_S - start_s))
  fi
  # shellcheck disable=SC2016 # jq's variables
  jq -n --arg mode "$SWAP_MODE" --arg asked "$SWAP_ASKED_AT" --arg up "$(swap_at "$SWAP_SCALE_UP_S")" --slurpfile pods <(printf '%s' "$SWAP_PODS_SEEN") \
    --arg bs "$(swap_at "$SWAP_BACK_START_S")" --arg be "$(swap_at "$SWAP_BACK_END_S")" --argjson times "$SWAP_PSQL_TIMES" --rawfile read <(printf '%s' "$SWAP_BACK_READ") \
    --arg main "$SWAP_MAIN_READ" --arg bound "$(swap_at "$SWAP_BOUND_END_S")" --argjson bound_s "$SWAP_BOUND_SECONDS" \
    --arg sl "$(server_log_typed <<<"$SWAP_START_LINE")" --arg sa "$(swap_at "$start_s")" --arg el "$(server_log_typed <<<"$SWAP_END_LINE")" --arg ea "$(swap_at "$end_s")" \
    --arg fl "$(server_log_typed <<<"$SWAP_FAIL_LINE")" --arg fa "$(swap_at "$fail_s")" --arg stopped "$(swap_at "$SWAP_STOPPED_S")" --rawfile def <(printf '%s' "$SWAP_DEF") \
    --argjson next "$SWAP_NEXT" --argjson old "$SWAP_OLD" --arg ended "$SWAP_ENDED" --arg at "$(swap_at "$SWAP_ENDED_S")" --rawfile why <(printf '%s' "$SWAP_WHY") --argjson lb "$lb" "$ONE_DOCUMENT_JQ"'
    def t: if . == "" then null else . end;
    def line($l; $a): if $l == "" then null else {at: ($a | t), line: $l} end;
    ($pods | one("the swap'"'"'s pods")) as $pods
    | {mode: $mode, asked_at: ($asked | t), scale_up_at: ($up | t), servers: $pods,
     index_back: (if $bs == "" then null else {started_at: $bs, ended_at: ($be | t), psql_times: $times, read: $read, ok: ($read == $main)} end),
     bound_s: $bound_s, bound_end: ($bound | t), build_start: line($sl; $sa), build_end: line($el; $ea), build_failure: line($fl; $fa),
     replay_stopped_at: ($stopped | t), search_items_search: ($def | t), search_items_search_next: $next, search_items_search_old: $old,
     ended: $ended, ended_at: ($at | t), why: $why, cut: ($mode == "swap" and $ended != "built"), build_lower_bound_s: $lb}' >"$dir/$SWAP_FILE" ||
    die "shape: writing $dir/$SWAP_FILE failed"
  runner_put "$dir/$SWAP_FILE" "$step/$SWAP_FILE"
  if [ -n "$SWAP_SCALE_UP_S" ] && [ -s "$dir/$KEPT_PERIODS_FILE" ] && ((SWAP_SERVERS_STOPPED_S > SWAP_SCALE_UP_S)); then
    # shellcheck disable=SC2016 # jq's variables
    jq --arg from "$(hold_at "$SWAP_SCALE_UP_S")" --arg to "$(hold_at "$SWAP_SERVERS_STOPPED_S")" --slurpfile pods <(printf '%s' "$SWAP_PODS_SEEN") \
      --arg killed "$REPLAY_KILLED_POD" --arg kat "$REPLAY_KILLED_AT" \
      "$ONE_DOCUMENT_JQ"'($pods | one("the swap'"'"'s pods")) as $pods
      | . + [{name: "swap_index", from: $from, to: $to, logs: "swap-", ends: "planned_stop", gap_after_s: 0,
        pods: [$pods[] | {pod, started_at, restarts} + (if .pod == $killed then {stopped_at: $kat} else {} end)]}]' \
      "$dir/$KEPT_PERIODS_FILE" >"$dir/$KEPT_PERIODS_FILE.new" && mv -- "$dir/$KEPT_PERIODS_FILE.new" "$dir/$KEPT_PERIODS_FILE" ||
      die "shape: adding the swap to $dir/$KEPT_PERIODS_FILE failed"
  fi
  step_job_files shape "$SWAP_FILE"
  note "shape: the index swap ended ($SWAP_ENDED): $SWAP_WHY; $SWAP_FILE: $(jq -c '{index_back, bound_end, build_start, build_end, build_failure, replay_stopped_at, search_items_search, search_items_search_next, search_items_search_old, cut, build_lower_bound_s}' "$dir/$SWAP_FILE")"
}

swap_run() {
  rm -f -- "$RUN_DIR/$HUB_STORE_RESERVE"
  printf '%s\n' "$SWAP_STEP" >"$RUN_DIR/$HUB_STORE_CUT_STEP" || die "shape: writing $RUN_DIR/$HUB_STORE_CUT_STEP failed"
  AFTER_HOUR_SEEN=" " AFTER_HOUR_STREAM_PIDS=() SWAP_PODS_SEEN='[]' REPLAY_KILLED_POD="" REPLAY_KILLED_AT=""
  note "shape: the index swap ($SWAP_MODE): the head's servers start again with no load, and it goes on once each is ready and has logged no build"
  isolated swap_stand_ins
  if ((ISOLATED_RC != 0)); then
    swap_end servers_failed "the stub embedder or the Legion daemons' stand-in, which the servers' background work calls, did not start (exit $ISOLATED_RC, above)"
  else
    SWAP_SCALE_UP_S=$(now)
    isolated after_hour_servers_up
    ((ISOLATED_RC == 0)) || swap_end servers_failed "the head's servers' start failed (exit $ISOLATED_RC, above)"
  fi
  [ -n "$SWAP_ENDED" ] || swap_servers_ready
  [ -n "$SWAP_ENDED" ] || swap_cut_seen || swap_index_back
  [ -n "$SWAP_ENDED" ] || swap_cut_seen || :
  runner_stop stub-embed-swap TERM || note "shape: stopping the index swap's stub embedder returned non-zero"
  runner_stop stub-legion-swap TERM || note "shape: stopping the index swap's Legion daemons' stand-in returned non-zero"
  if [ -z "$SWAP_ENDED" ] && [ "$SWAP_MODE" = swap ]; then
    swap_replay
  else
    [ -n "$SWAP_ENDED" ] || swap_end first_commands "the dry run's host runs the swap's first commands alone, with no replay"
    isolated dispatch_stop
    ((ISOLATED_RC == 0)) || note "shape: stopping the index swap's servers did not complete (exit $ISOLATED_RC)"
  fi
  SWAP_SERVERS_STOPPED_S=$(now)
  after_hour_streams_stop
  rm -f -- "$RUN_DIR/$HUB_STORE_CUT_STEP"
  swap_reads
  swap_post
}

# shape_reading FILE SAYS LOGIN TOOL [ARG...]: what loadgen TOOL measures on the run's instance from the runner while that
# sends no load, as FILE in the shape's step. SAYS is the jq text that the log gives of it. LOGIN holds the sh lines that
# point the runner's login elsewhere than at the instance's own address, or nothing.
shape_reading() {
  local file=$1 says=$2 login=$3 tool=$4 out script said rc=0
  shift 4
  out=/work/steps/shape/$file
  # shellcheck disable=SC2016 # expanded by the runner's sh
  script=$(printf '# %s\nDSN_DBNAME=postgres\n%s%s\n/work/loadgen %s -dsn-file "$f"%s >%s.tmp && mv -- %s.tmp %s && cat -- %s\n' \
    "$tool" "$login" "$COPY_DSN_ENV_PREFIX" "$tool" "${*:+ $*}" "$out" "$out" "$out" "$out")
  said=$(runner_exec -t "$SHAPE_NETWORK_SECONDS" sh -c "$script" sh 2>&1) || rc=$?
  if ((rc != 0)); then
    note "shape: loadgen $tool ended with $rc, so the run ships no $file: $said"
    return 0
  fi
  note "shape: $(jq -r "$says" <<<"$said" 2>/dev/null || printf '%s' "$said") ($file)"
  SHAPE_READ_FILES+=("$file")
}

shape_readings_ship() {
  ((${#SHAPE_READ_FILES[@]} == 0)) || step_job_files shape "${SHAPE_READ_FILES[@]}"
  SHAPE_READ_FILES=()
}

# Each statement of a server waits for one round trip, so this goes the way that the servers' connections go.
shape_round_trip() {
  local file=$1 when=$2 route=direct login=""
  [ "$SQL_PROXY" = null ] || route=proxy login=${SQL_PROXY_DSN[*]}$'\n'
  # shellcheck disable=SC2016 # jq's interpolation
  shape_reading "$file" '"\(.times) calls of SELECT 1 on one open connection (\(.route)) '"$when"' took \(.median_ms * 1000 | round / 1000) ms at the median and \(.p95_ms * 1000 | round / 1000) ms at p95"' \
    "$login" server-round-trip -route "$route"
}

# shape_load_hold leaves the copy's servers without load for a reading whose result decides on the campaign's other runs.
# It ends by itself, since the Job has to carry the run through when nobody answers.
shape_load_hold() {
  kube_read exec "$RUNNER_POD" -c runner -- test -e /work/steps/hold-load 2>/dev/null || return 0
  local start ended_by="$LOAD_HOLD_SECONDS s are over" left=$LOAD_HOLD_SECONDS ended
  start=$(now)
  note "shape: the load waits, for at most $LOAD_HOLD_SECONDS s, until the runner holds /work/steps/start-load: kubectl -n $NS exec $RUNNER_POD -c runner -- touch /work/steps/start-load"
  while ((left > 0)); do
    if kube_read exec "$RUNNER_POD" -c runner -- test -e /work/steps/start-load 2>/dev/null; then
      ended_by="/work/steps/start-load is there"
      break
    fi
    if ended=$(runner_ended); then die "shape: the runner pod $RUNNER_POD ended ($ended) while the load waited"; fi
    sleep "$((left < LOAD_HOLD_POLL_SECONDS ? left : LOAD_HOLD_POLL_SECONDS))"
    left=$((LOAD_HOLD_SECONDS - ($(now) - start)))
  done
  note "shape: the load waited for $(($(now) - start)) s and goes on: $ended_by"
}

shape_keyword_parts() {
  # shellcheck disable=SC2016 # jq's interpolation
  shape_reading "$1" '"parts of the keyword indexes '"$2"': \([.indexes[] | "\(.index) \(.levels | add) in \(.file_bytes / 1048576 | ceil) MB"] + [.unread | select(. != null)] | join("; "))"' \
    $'DSN_DBNAME=dispatch\n' keyword-parts
}

# The servers do the overdue work once they start, so a large count must reach the Job's log while the run can still be
# stopped. An index's file shows the size of the part that its build made only until a server writes to the index.
shape_clone_readings() {
  runner_exec mkdir -p /work/steps/shape || die "shape: mkdir /work/steps/shape in the runner failed"
  # shellcheck disable=SC2016 # jq's interpolation
  shape_reading "$LATE_JOBS_BEFORE_FILE" '"overdue background work on the clone before its servers start: \([.jobs[] | select(.due > 0) | "\(.job) \(.due)"] | join("; ") | if . == "" then "none" else . end); left out: \((.left_out // {}) | keys | join(", ") | if . == "" then "none" else . end)"' \
    $'DSN_DBNAME=dispatch\n' late-jobs
  shape_keyword_parts "$KEYWORD_PARTS_BEFORE_FILE" "on the clone before its servers start"
  shape_readings_ship
}

# Google publishes no most bytes that an instance sends, so the run measures it.
shape_idle_readings() {
  shape_keyword_parts "$KEYWORD_PARTS_AFTER_FILE" "at the end of the run"
  # shellcheck disable=SC2016 # jq's interpolation
  shape_reading server-speed.json '"one fixed computation on one connection took \(.seconds | map(. * 1000 | round / 1000 | tostring) | join(", ")) s on the idle instance"' "" server-speed
  shape_round_trip "$ROUND_TRIP_AFTER_FILE" "on the idle instance"
  # shellcheck disable=SC2016 # jq's interpolation
  shape_reading network-limit.json '"the instance sent this pod at most \(.bytes_per_s * 8 / 1e9 * 10 | round / 10) Gbit/s on \(.conns) connections"' "" server-network
  shape_readings_ship
}

shape_warmup_plan() {
  SHAPE_CACHE_ON=""
  if [ "$(jq -r '.dataCacheEnabled == true' "$RUN_DIR/instance.json")" = true ]; then
    [ -n "$SHAPE_CACHE_PLANNED" ] ||
      die "shape: the clone $(state .cloudsql.instance) has its data cache on (instance.json's dataCacheEnabled), which no --data-cache of the shape turned on"
    SHAPE_CACHE_ON=1
  fi
  note "shape: the measured replay and its neighbour load warm up for at least $SHAPE_WARMUP_S s and at most $SHAPE_CACHE_WARMUP_SECONDS s, until $SHAPE_WARMUP_END_FILE is in runner pod $RUNNER_POD. The campaign touches it when the last 10 minutes' mean disk reads are under 5% of the highest minute since load began and their mean CPU is within 5 points of the preceding 10 minutes. Missing minutes are waited for, never zero. At 2 hours the record says not settled"
}

# Cloud SQL's agent, a superuser whose sessions no login of ours may end, opens sessions on every
# database each 30 s, so a drop is tried again while one holds the database.
DATABASE_FREE_SECONDS=600 DATABASE_FREE_POLL=2

drop_when_free() {
  local db=$1 log=$2 out rc until
  until=$(($(now) + DATABASE_FREE_SECONDS))
  while :; do
    rc=0
    out=$(sql_pod_psql 600 dispatch -c "drop database \"$db\" with (force)" 2>&1) || rc=$?
    printf '%s\n' "$out" >>"$log"
    [ "$rc" != 0 ] || return 0
    [[ $out == *"is being accessed by other users"* || $out == *"permission denied to terminate process"* ]] && (($(now) < until)) || return "$rc"
    sleep "$DATABASE_FREE_POLL"
  done
}

shape_drop_neighbours() {
  local log=$RUN_DIR/logs/shape-drop-neighbours.log dbs db rc=0
  sql_pod_up "shape --drop-neighbours"
  dbs=$(sql_pod_psql 600 dispatch -c "select datname from pg_database where datname like 'loadtest\_neighbour\_%' order by 1" 2>>"$log") || rc=$?
  ((rc == 0)) || {
    restore_delete
    die "shape: listing the clone's neighbour databases ended with $rc; $log says why"
  }
  for db in $dbs; do
    [[ $db =~ ^loadtest_neighbour_[a-z0-9_]+$ ]] || {
      restore_delete
      die "shape: the clone lists '$db' as a neighbour database, which is no name neighbour-seed makes; nothing was dropped after it"
    }
    note "shape: dropping the neighbour database $db (--drop-neighbours, an alone run)"
    drop_when_free "$db" "$log" || rc=$?
    ((rc == 0)) || {
      restore_delete
      die "shape: dropping $db ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
    }
  done
  restore_delete
  [ -n "$dbs" ] || note "shape: the clone holds no neighbour database (--drop-neighbours)"
}

shape_prewarm_gate() {
  local p95 skipped=false asked id steps=()
  asked=${OPT[prewarm]}
  for id in "${PREWARM_LIST[@]}"; do steps+=("${PREWARM_ITEM[$id]}"); done
  p95=$(kube_read exec "$RUNNER_POD" -c runner -- cat /work/steps/shape/judge-input.json | jq -er '.request_line_p95.search | numbers') || p95=""
  if [ -z "$p95" ]; then
    note "shape: the measured replay's judge-input.json holds no search p95 of its request lines, so the prewarm steps ($asked) run"
  elif [ -n "${OPT[prewarm-past-search-limit]:-}" ]; then
    note "shape: the measured replay's search p95 of its request lines is $p95 s, and the prewarm steps ($asked) run whatever it is (--prewarm-past-search-limit)"
  elif awk -v v="$p95" -v m="$SHAPE_SEARCH_P95_MAX_S" 'BEGIN { exit !(v > m) }'; then
    skipped=true
    note "shape: the measured replay's search p95 of its request lines is $p95 s, above $SHAPE_SEARCH_P95_MAX_S s: this shape already misses the search limit, so its prewarm steps ($asked) are skipped"
  fi
  # shellcheck disable=SC2016
  SHAPE_GATE=$(jq -cn --argjson v "${p95:-null}" --argjson s "$skipped" \
    '{prewarm: $ARGS.positional, search_request_line_p95_s: $v, prewarm_skipped: $s}' --args "${steps[@]}") ||
    die "shape: recording the prewarm steps' gate failed"
  if [ "$skipped" = true ]; then PREWARM_LIST=(); fi
}

shape_untimed() {
  local f
  for f in kill-at kill rollout-at to-commit to-image drain-at drain rollback-after-ddl; do unset "OPT[$f]"; done
}

scaled() {
  awk -v a="$1" -v b="$2" 'BEGIN { s = sprintf("%.4f", a * b); sub(/0+$/, "", s); sub(/\.$/, "", s); print s }'
}

# A step of another hour comes after the restarts, so that a run that somebody ends then loses such steps alone. Only
# --prewarm-last's step comes behind them.
shape_later_steps() {
  local f same=() other=() restarts=() last=() graphs=$REPLAY_GRAPHS_WARM
  for f in ${HEADROOM_LIST[@]+"${HEADROOM_LIST[@]}"}; do
    if [[ $f == *-* ]]; then other+=("$f"); else same+=("$f"); fi
  done
  if [ -z "$REPLAY_VOID$REPLAY_LATE" ]; then
    ((${#PREWARM_LIST[@]} == 0)) || shape_prewarm_gate
    ((${#HEADROOM_LIST[@]} == 0 && ${#PREWARM_LIST[@]} == 0)) && [ -z "${OPT[connection-memory-split]:-}" ] || shape_untimed
    ((${#same[@]} == 0)) || shape_headroom "${same[@]}"
  fi
  for f in ${PREWARM_LIST[@]+"${PREWARM_LIST[@]}"}; do
    if [ "$f" = "${OPT[prewarm-last]:-}" ]; then last+=("$f"); else restarts+=("$f"); fi
  done
  REPLAY_GRAPHS_WARM=""
  # With no graph wait, so that a cold graph in this step voids no later one.
  [ -z "${OPT[connection-memory-split]:-}" ] || [ -n "$REPLAY_VOID$REPLAY_LATE" ] || shape_connection_memory
  if [ -z "$REPLAY_VOID$REPLAY_LATE" ] && ((${#restarts[@]} > 0)); then shape_prewarm "${restarts[@]}"; fi
  if ((${#other[@]} > 0)) && [ -z "$REPLAY_VOID$REPLAY_LATE${PREWARM_CUT_WHY:-}" ]; then
    REPLAY_GRAPHS_WARM=$graphs
    shape_run_setting
    shape_headroom "${other[@]}"
    REPLAY_GRAPHS_WARM=""
  fi
  ((${#last[@]} == 0)) || [ -n "$REPLAY_VOID$REPLAY_LATE" ] || shape_prewarm "${last[@]}"
}

# headroom_left_out STEP is whether the runner holds /work/steps/leave-out-STEP, whose text is the reason. The Job's
# arguments name its steps before its clone is asked for, and what the day costs shows only in the run.
headroom_left_out() {
  local file=/work/steps/leave-out-$1 why
  kube_read exec "$RUNNER_POD" -c runner -- test -e "$file" 2>/dev/null || return 1
  why=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$file") && [ -n "$why" ] || why="$file gives no reason"
  # shellcheck disable=SC2016
  SHAPE_LEFT_OUT=$(jq -c --arg s "$1" --arg why "$why" '. + [{step: $s, skip_reason: $why}]' <<<"$SHAPE_LEFT_OUT") || die "shape: recording that $1 is left out failed"
  note "shape: the step $1 is left out: $why"
}

shape_headroom() {
  local f rate=${OPT[rate-multiple]} sess=${OPT[session-multiple]} duration=${OPT[duration]} mix=${OPT[mix]} merges=${OPT[merges-per-day]:-} edits=${OPT[edit-documents]:-} items=${OPT[mix-items]:-}
  OPT[duration]=$SHAPE_HEADROOM_DURATION
  for f in "$@"; do
    ! headroom_left_out "headroom-$f" || continue
    if [ -n "${HEADROOM_MIX[$f]:-}" ]; then
      headroom_mix_take "$f" "$edits" "$items"
    else
      OPT[rate-multiple]=$(scaled "$rate" "$f") OPT[session-multiple]=$(scaled "$sess" "$f")
    fi
    # No load file holds the merges: loadgen run publishes them beside the mix, at a rate of their own.
    [ -z "$merges" ] || OPT[merges-per-day]=$(scaled "$merges" "${f%-*}")
    dispatch_start
    replay_mix_run "headroom-$f" "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "$SHAPE_HEADROOM_DURATION" "${OPT[probe]:-}"
    [ -z "$REPLAY_VOID$REPLAY_LATE" ] || break
  done
  OPT[rate-multiple]=$rate OPT[session-multiple]=$sess OPT[duration]=$duration OPT[mix]=$mix OPT[edit-documents]=$edits OPT[mix-items]=$items EDIT_ANY_HOUR=""
  [ -z "$merges" ] || OPT[merges-per-day]=$merges
}

shape_connection_memory() {
  local duration=${OPT[duration]}
  OPT[duration]=$SHAPE_HEADROOM_DURATION CONNECTION_MEMORY_SPLIT_STEP=memory CONNECTION_MEMORY_LOST=""
  dispatch_start
  replay_mix_run "$CONNECTION_MEMORY_SPLIT_STEP" "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "$SHAPE_HEADROOM_DURATION" "${OPT[probe]:-}"
  OPT[duration]=$duration CONNECTION_MEMORY_SPLIT_STEP=""
}

connection_memory_count() {
  local name=$1 dir=$2 script rc=0
  CONNECTION_MEMORY_DRAIN_AT=""
  # shellcheck disable=SC2016 # expanded by the runner's sh
  script=$(printf '# connection-memory-states\n%s\n/work/loadgen connection-memory-states -pg-file "$f" -state drain\n' "$COPY_DSN_ENV_PREFIX")
  runner_exec -t "$CONNECTION_MEMORY_COUNT_SECONDS" sh -c "$script" sh >"$dir/dispatch-sessions.json" || rc=$?
  if ((rc != 0)) || ! jq -e '.states[0].counts[0].pools | objects' "$dir/dispatch-sessions.json" >/dev/null 2>&1; then
    note "replay-mix $name: counting Dispatch's sessions as the drain starts (loadgen connection-memory-states) ended with $rc, so the run ships no $CONNECTION_MEMORY_STATES_FILE"
    return 0
  fi
  CONNECTION_MEMORY_DRAIN_AT=$(utc_ms)
}

# Written as the copy's vectors are counted again, the first read of the instance after the servers' stop.
connection_memory_record() {
  local name=$1 dir=$2
  [ -n "$CONNECTION_MEMORY_DRAIN_AT" ] || return 0
  # shellcheck disable=SC2016 # jq's variables
  jq --arg from "$CONNECTION_MEMORY_DRAIN_AT" --arg stopping "$REPLAY_DRAINED_AT" --arg stopped "$REPLAY_STOPPED_AT" --arg next "$(utc_ms)" \
    '.states[0] += {from: $from, to: $stopping} | .states += [{name: "stopped", from: $stopped, to: $next, counts: []}]' \
    "$dir/dispatch-sessions.json" >"$dir/$CONNECTION_MEMORY_STATES_FILE" || {
    note "replay-mix $name: writing $dir/$CONNECTION_MEMORY_STATES_FILE failed, so the run ships none"
    return 0
  }
  runner_put "$dir/$CONNECTION_MEMORY_STATES_FILE" "/work/steps/$name/$CONNECTION_MEMORY_STATES_FILE"
}

connection_memory_split() {
  local name=$1 dir=$2 state job rc out
  shift 2
  out=/work/steps/$name/$(step_file "$name" "$CONNECTION_MEMORY_STATES_FILE")
  for state; do
    [ -z "$CONNECTION_MEMORY_LOST" ] || return 0
    job=connection-memory-$state
    endpoints "$job"
    note "replay-mix $name: the sessions' memory: holding the state $state for three whole clock minutes (loadgen connection-memory-states)"
    runner_start -C "$JOB_SECRETS" "$job" /work/loadgen connection-memory-states -pg-file "$JOB_SECRETS/pg-url" -state "$state" -states "$out"
    rc=$(runner_wait "$job" "$CONNECTION_MEMORY_STATE_SECONDS" "$dir") || rc="no exit status"
    [ "$rc" = 0 ] || {
      CONNECTION_MEMORY_LOST=$state
      note "replay-mix $name: the state $state ended with $rc (see $dir/$job.log), so the split of the sessions' memory stops there"
    }
  done
}

connection_memory_ship() {
  local file
  file=$(step_file "$1" "$CONNECTION_MEMORY_STATES_FILE")
  ! kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$1/$file" 2>/dev/null || step_job_files "$1" "$file"
}

shape_prewarm() {
  local id duration skip=$PREWARM_SKIP_WHY
  for id in "$@"; do
    [ -n "$skip" ] || [ "$id" = "$SHAPE_PAST_60" ] || skip=$(shape_store_short "$id") || skip=""
    if [ -n "$skip" ]; then
      note "shape: the prewarm step $id does not run: $skip"
      # shellcheck disable=SC2016
      PREWARM_STEPS_JSON=$(jq -c --arg st "prewarm-$id" --arg why "$skip" 'map(if .step == $st then . + {skipped: true, skip_reason: $why} else . end)' <<<"$PREWARM_STEPS_JSON") ||
        die "shape: recording the skipped prewarm step $id failed"
      continue
    fi
    shape_prewarm_setting "$id"
    dispatch_start
    PREWARM_STEP=$id PREWARM_REQUESTED_AT="" PREWARM_YIELD_AT="" PREWARM_FIX_ROOM_AT="" duration=$SHAPE_PREWARM_DURATION OPT[duration]=$SHAPE_PREWARM_DURATION
    if [ "$id" = "$SHAPE_PAST_60" ]; then
      shape_past_60_plan "prewarm-$id"
      duration=$SHAPE_PAST_60_DURATION OPT[duration]=${SHAPE_PAST_60_SIZE_SECONDS}s
    else
      prewarm_window_end "prewarm-$id"
    fi
    replay_mix_run "prewarm-$id" "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "$duration" "${OPT[probe]:-}"
    PREWARM_STEP="" REPLAY_WINDOW_END_FILE=""
    if [ -n "$PREWARM_REQUESTED_AT" ]; then
      shape_prewarm_report "$id"
    else
      note "shape: the prewarm step $id had no restart, since its yield or fix-room file came first or its replay had no load or no window for it, so it has no prewarm report"
    fi
    isolated run_files_save "prewarm-$id"
    prewarm_cut_record "$id"
    [ -z "$PREWARM_CUT_WHY" ] || skip=$PREWARM_CUT_WHY
    [ "$id" = "$SHAPE_PAST_60" ] || continue
    [ "$SHAPE_PAST_60_ENDED" != instance_life ] ||
      skip="the step prewarm-$id past 60 minutes ended at the instance's life, --delete-after $SHAPE_DELETE_AFTER less $SHAPE_PAST_60_LIFE_MARGIN_SECONDS s"
    if [ -e "$RUN_DIR/$HUB_STORE_CUT" ]; then
      skip=$(<"$RUN_DIR/$HUB_STORE_CUT")
    else
      rm -f -- "$RUN_DIR/$HUB_STORE_CUT_STEP"
    fi
  done
  PREWARM_SKIP_WHY=$skip
  OPT[duration]=$SHAPE_PREWARM_DURATION
}

shape_store_short() {
  local readings=$RUN_DIR/$HUB_STORE_READINGS seconds
  [ -s "$readings" ] || return 1
  seconds=$(($(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}") + SHAPE_PREWARM_SECONDS))
  # shellcheck disable=SC2016
  jq -rs -e --argjson pct "$HUB_STORE_STOP_PCT" --argjson s "$seconds" --arg id "$1" --argjson reserve "$(cat -- "$RUN_DIR/$HUB_STORE_RESERVE" 2>/dev/null || echo 0)" '
    [group_by(.pod)[] | map(select(has("error") | not)) | sort_by(.at) | select(length >= 2) | first as $f | last as $l
      | (($l.at | fromdateiso8601) - ($f.at | fromdateiso8601)) as $dt | select($dt > 0)
      | {pod: $l.pod, room: ($l.size_bytes * $pct / 100 - $l.used_bytes - $reserve), need: (($l.used_bytes - $f.used_bytes) * $s / $dt | ceil)}
      | select(.need > .room)] | first // empty
    | "the hub'"'"'s store left cannot hold the step prewarm-\($id): \(.pod)'"'"'s growth so far writes \(.need) bytes over its \($s) s, and \(.room | floor) bytes are left below the store watch'"'"'s \($pct)% stop line"' \
    "$readings" 2>/dev/null
}

# The hours after the restart steps are measured with the run's own settings. A setting that only the steps give, such as
# their prewarm sessions, stays, since the run's --dispatch-env holds no value to go back to.
shape_run_setting() {
  local pairs=() kept=() pair
  [ -n "$PREWARM_SET" ] || return 0
  IFS=, read -r -a pairs <<<"$PREWARM_SET"
  for pair in "${pairs[@]}"; do
    state_is ".dispatch_env // {} | has(\"${pair%%=*}\")" || kept+=("$pair")
  done
  ((${#kept[@]} < ${#pairs[@]})) || return 0
  note "shape: the hours after the restart steps take the run's own settings again"
  PREWARM_SETTING[run]=$(IFS=,; printf '%s' "${kept[*]-}")
  shape_prewarm_setting run
}

shape_prewarm_setting() {
  local setting=${PREWARM_SETTING[$1]} pairs=() earlier=() own=() pair restore d
  [ -z "$PREWARM_SET" ] || IFS=, read -r -a earlier <<<"$PREWARM_SET"
  for pair in ${earlier[@]+"${earlier[@]}"}; do
    [[ ,$setting != *",${pair%%=*}="* ]] || continue
    # shellcheck disable=SC2016
    restore=$(jq -r --arg k "${pair%%=*}" '.dispatch_env // {} | if has($k) then "\($k)=\(.[$k])" else "\($k)-" end' "$STATE") ||
      die "shape: reading the run's --dispatch-env from $STATE failed"
    pairs+=("$restore")
  done
  [ -z "$setting" ] || IFS=, read -r -a own <<<"$setting"
  pairs+=(${own[@]+"${own[@]}"})
  dispatch_env_compatible "$(jq -c --argjson s "$(prewarm_settings_json "$setting")" '.dispatch_env + $s' "$STATE")" "shape --prewarm $1"
  PREWARM_SET=$setting
  ((${#pairs[@]} > 0)) || return 0
  for d in $(dispatch_replicas | cut -d' ' -f1); do
    copy_is_ours "deployment $d" || die "shape: the lock does not give this run the Dispatch deployment $d, so the prewarm step $1's settings are not set"
    note "shape: the prewarm step $1's server settings on deployment/$d before Dispatch starts again (${pairs[*]})"
    kube set env "deployment/$d" "${pairs[@]}" >/dev/null || die "shape: setting the prewarm step $1's server settings on $d failed"
  done
}

shape_prewarm_report() {
  local id=$1 step=/work/steps/prewarm-$1 rate=() line read=() report
  local files=("prewarm-$1.json" "prewarm-arm-$1.json" "graphs-warm-$1.json" "$(prewarm_log_file "prewarm-$1")")
  if prewarm_rate_written "prewarm-$id"; then
    files+=("$(prewarm_rate_file "prewarm-$id")")
    rate=(-prewarm-rate "$step/$(prewarm_rate_file "prewarm-$id")")
  fi
  [ "$id" != "$SHAPE_PAST_60" ] || files+=("prewarm-end-$id.json")
  line=$(search_read_line)
  [ -z "$line" ] || read=(-search-read-line "$line" -search-read-before "$step/$SEARCH_READ_FILE")
  note "shape: the prewarm step $id's report (loadgen prewarm-report)"
  runner_exec -t "$STEP_FILES_SECONDS" /work/loadgen prewarm-report -step "$step" -name "$id" -restart-at "$PREWARM_REQUESTED_AT" -accepting-at "$PREWARM_ACCEPTING_AT" -first-accepting-at "$PREWARM_FIRST_ACCEPTING_AT" -database-starts "$PREWARM_STARTS" -ready-at "$PREWARM_READY_AT" \
    -walkable "$step/graphs-warm-$id.json" ${rate[@]+"${rate[@]}"} ${read[@]+"${read[@]}"} -out "$step/prewarm-$id.json" ||
    die "shape: loadgen prewarm-report of the prewarm step $id failed (above)"
  if [ -n "$line" ]; then
    report=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$step/prewarm-$id.json") &&
      report=$(jq -c '.search_read | if .read_at == null then empty else . end' <<<"$report") ||
      die "shape: reading the prewarm step $id's report of the read of search_items failed"
    [ -z "$report" ] || printf '%s\n' "$report" >"$RUN_DIR/$SEARCH_READ_FILE" || die "shape: writing $RUN_DIR/$SEARCH_READ_FILE failed"
  fi
  step_job_files "prewarm-$id" "${files[@]}"
}

shape_past_60_plan() {
  local warmup_s seconds
  warmup_s=$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")
  SHAPE_PAST_60_LIFE_END=$(($(date -u -d "$SHAPE_DELETE_AFTER" +%s) - SHAPE_PAST_60_LIFE_MARGIN_SECONDS))
  seconds=$((SHAPE_PAST_60_LIFE_END - $(now) - warmup_s))
  ((seconds >= SHAPE_PREWARM_SECONDS)) || seconds=$SHAPE_PREWARM_SECONDS
  SHAPE_PAST_60_DURATION=${seconds}s SHAPE_PAST_60_ENDED=""
  prewarm_window_end "$1"
  printf '%s\n' "$1" >"$RUN_DIR/$HUB_STORE_CUT_STEP" || die "shape: writing $RUN_DIR/$HUB_STORE_CUT_STEP failed"
  note "shape: the step $1 runs past --prewarm-duration until the prewarm's end, its yield file, the hub's store watch's cut or the instance's life at $(hold_at "$SHAPE_PAST_60_LIFE_END") (--delete-after $SHAPE_DELETE_AFTER less $SHAPE_PAST_60_LIFE_MARGIN_SECONDS s), its window at most $seconds s; the campaign ends it sooner with: kubectl -n $NS exec $RUNNER_POD -c runner -- touch /work/steps/$1/yield"
}

shape_past_60_watch() {
  local name=$1 id=$PREWARM_STEP job=graphs-warm-$1 step=/work/steps/$1 dir=$RUN_DIR/steps/$1 floor got walked="" ended="" dead
  floor=$((REPLAY_WINDOW_START_S + SHAPE_PREWARM_SECONDS))
  SHAPE_PAST_60_WRC=null
  runner_start "$job" sh -c "$(graph_walkable_script "$step/graphs-warm-$id.json" -stall-log "$step/$(prewarm_log_file "$name")" -stall-after "$SHAPE_GRAPH_STALL_AFTER")" sh
  while :; do
    if [ -z "$walked" ] && got=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $got =~ ^[0-9]+$ ]]; then
      walked=$(runner_wait "$job" "$RUNNER_STOP_GRACE_SECONDS" "$dir") || walked="no exit status"
      case $walked in
        0) note "replay-mix $name: the meaning graphs are walkable again, so the prewarm has ended; the step's window runs $SHAPE_PREWARM_SECONDS s at least" ;;
        1) note "replay-mix $name: the prewarm log did not grow for $SHAPE_GRAPH_STALL_AFTER, so the prewarm has ended at its last pass line with the meaning graphs not walkable; the step's window runs $SHAPE_PREWARM_SECONDS s at least" ;;
        5) note "replay-mix $name: the meaning graphs are not measured: this server keeps no such record; the step records no warm time" ;;
        4) die "replay-mix $name: loadgen graph-walkable refused its wait (exit 4): it cannot read its stall log $step/$(prewarm_log_file "$name"), the catalog holds copies of a kind no --graph-bound gives a bound of, or an HNSW graph matches no kind of --graph-kinds; see $dir/$job.log" ;;
        *) die "replay-mix $name: loadgen graph-walkable after the $id step's restart ended with '$walked'; see $dir/$job.log" ;;
      esac
      SHAPE_PAST_60_WRC=$walked
    fi
    if prewarm_yielded "$name"; then
      ended=yield
      [ -z "$PREWARM_FIX_ROOM_AT" ] || ended=fix_room
    elif [ -e "$RUN_DIR/$HUB_STORE_CUT" ]; then
      ended=hub_store
    elif (($(now) >= SHAPE_PAST_60_LIFE_END)); then
      ended=instance_life
    elif [ -n "$walked" ] && (($(now) >= floor)); then
      ended=prewarm_end
    fi
    if [ -n "$ended" ]; then
      [ -z "$walked" ] || ended=prewarm_end
      break
    fi
    if dead=$(runner_ended); then die "replay-mix $name: the runner pod $RUNNER_POD ended ($dead) while the prewarm step ran past its window"; fi
    sleep "$SHAPE_PREWARM_POLL_SECONDS"
  done
  SHAPE_PAST_60_ENDED=$ended SHAPE_PAST_60_AT=$(hold_at "$(now)")
  runner_exec touch "$step/window-end" || die "replay-mix $name: touching $step/window-end in the runner failed, so the step's window would run on to the instance's life"
  note "replay-mix $name: the step past 60 minutes ends ($ended) at $SHAPE_PAST_60_AT: its loadgen run ends its window at $step/window-end"
  [ -z "$walked" ] || return 0
  runner_stop "$job" TERM || note "replay-mix $name: the graph wait $job could not be sent its SIGTERM; the wait below stops it"
  got=$(runner_wait "$job" "$RUNNER_STOP_GRACE_SECONDS" "$dir") || got=""
  if [[ $got =~ ^[0-9]+$ ]]; then SHAPE_PAST_60_WRC=$got; else note "replay-mix $name: the graph wait $job gave no exit status after its SIGTERM"; fi
}

prewarm_window_end() {
  REPLAY_WINDOW_END_FILE=/work/steps/$1/window-end
  runner_exec rm -f -- "$REPLAY_WINDOW_END_FILE" || die "shape: removing a stale $REPLAY_WINDOW_END_FILE from the runner failed"
}

prewarm_yielded() {
  local why
  [ -z "$PREWARM_YIELD_AT$PREWARM_FIX_ROOM_AT" ] || return 0
  if kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$1/yield" 2>/dev/null; then
    PREWARM_YIELD_AT=$(hold_at "$(now)") why="its yield file is there at $PREWARM_YIELD_AT (a run waits for this run's place)"
  elif kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$1/fix-room" 2>/dev/null; then
    PREWARM_FIX_ROOM_AT=$(hold_at "$(now)") why="its fix-room file is there at $PREWARM_FIX_ROOM_AT (a named fix would no longer fit after step 5)"
  else
    return 1
  fi
  runner_exec touch "/work/steps/$1/window-end" ||
    die "replay-mix $1: touching /work/steps/$1/window-end in the runner failed, so the step's window would run on after its cut"
  note "replay-mix $1: the step's $why, so the step ends: its loadgen run ends its window at /work/steps/$1/window-end"
}

prewarm_cut_record() {
  local st=prewarm-$1 key at
  PREWARM_CUT_WHY=""
  if [ -z "$PREWARM_YIELD_AT$PREWARM_FIX_ROOM_AT" ]; then
    if kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$st/yield" 2>/dev/null; then
      PREWARM_YIELD_AT=$(hold_at "$(now)")
    elif kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$st/fix-room" 2>/dev/null; then
      PREWARM_FIX_ROOM_AT=$(hold_at "$(now)")
    fi
  fi
  if [ -n "$PREWARM_YIELD_AT" ]; then
    key=yield_at at=$PREWARM_YIELD_AT PREWARM_CUT_WHY="the step $st ended at its yield file: a run waits for this run's place"
  elif [ -n "$PREWARM_FIX_ROOM_AT" ]; then
    key=fix_room_at at=$PREWARM_FIX_ROOM_AT
    PREWARM_CUT_WHY="the step $st ended at its fix-room file: a named fix to the recall check would no longer fit after step 5"
  else
    return 0
  fi
  # shellcheck disable=SC2016
  PREWARM_STEPS_JSON=$(jq -c --arg st "$st" --arg k "$key" --arg at "$at" 'map(if .step == $st then . + {($k): $at} else . end)' <<<"$PREWARM_STEPS_JSON") ||
    die "shape: recording the prewarm step $1's cut failed"
}

prewarm_watch() {
  local name=$1 job=$2 end=$3 got left
  until prewarm_yielded "$name"; do
    if [ -n "$job" ] && got=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $got =~ ^[0-9]+$ ]]; then
      return 0
    fi
    left=$((end - $(now)))
    ((left > 0)) || return 0
    sleep $((left < 2 * SHAPE_PREWARM_POLL_SECONDS ? left : SHAPE_PREWARM_POLL_SECONDS))
    (($(now) < end)) || return 0
  done
  return 1
}

prewarm_graph_wait() {
  local name=$1 rest=$2 id=$PREWARM_STEP job=graphs-warm-$1 dir=$RUN_DIR/steps/$1
  note "replay-mix $name: waiting up to $rest s, the rest of the step's window, until the meaning graphs are walkable again (loadgen graph-walkable), or until the step's yield file"
  runner_start "$job" sh -c "$(graph_walkable_script "/work/steps/$name/graphs-warm-$id.json" -stall-log "/work/steps/$name/$(prewarm_log_file "$name")" \
    -stall-after "$SHAPE_GRAPH_STALL_AFTER" -timeout "${rest}s")" sh
  if ! prewarm_watch "$name" "$job" $(($(now) + rest + 120)); then
    runner_stop "$job" TERM || note "replay-mix $name: the graph wait $job could not be sent its SIGTERM; the wait below stops it"
  fi
  PREWARM_WRC=$(runner_wait "$job" "$RUNNER_STOP_GRACE_SECONDS" "$dir") || PREWARM_WRC="no exit status"
  case $PREWARM_WRC in
    0) ;;
    1) note "replay-mix $name: the meaning graphs were not walkable again within the $rest s left of the step's window, or before its yield; the step's report says they did not return" ;;
    5) note "replay-mix $name: the meaning graphs are not measured: this server keeps no such record; the step records no warm time" ;;
    4) die "replay-mix $name: loadgen graph-walkable refused its wait (exit 4): it cannot read its stall log /work/steps/$name/$(prewarm_log_file "$name"), the catalog holds copies of a kind no --graph-bound gives a bound of, or an HNSW graph matches no kind of --graph-kinds; see $dir/$job.log" ;;
    *) die "replay-mix $name: loadgen graph-walkable after the $id step's ${PREWARM_KIND[$id]} ended with '$PREWARM_WRC'; see $dir/$job.log" ;;
  esac
}

shape_past_60_end() {
  local name=$1 id=$PREWARM_STEP rate record said missing="" file=$RUN_DIR/steps/$1/prewarm-end-$PREWARM_STEP.json
  rate=$(prewarm_rate_file "$name")
  record=$RUN_DIR/steps/$name/$rate
  if ! said=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/steps/$name/$rate" 2>&1 >"$record"); then
    missing="reading $rate in the runner failed: ${said:0:1000}"
    rm -f -- "$record"
  elif ! jq -e '.totals.read_bytes // .session_totals.read_bytes | numbers' "$record" >/dev/null 2>&1; then
    missing="$rate is no record with a total of the bytes read"
  fi
  [ -z "$missing" ] || {
    note "replay-mix $name: the bytes that the prewarm read are missing: $missing"
    record=/dev/null
  }
  # shellcheck disable=SC2016
  jq -n --slurpfile r "$record" --arg e "$SHAPE_PAST_60_ENDED" --arg at "$SHAPE_PAST_60_AT" --argjson scope "$SHAPE_SCOPE_BYTES" --arg why "$missing" '
    $r[0] as $r | ($r.totals.read_bytes // $r.session_totals.read_bytes) as $read | (if $read == null then null else [$scope - $read, 0] | max end) as $left
    | {ended: $e, at: $at, bytes_read: $read, bytes_left: $left,
       projected_end: (if $e == "prewarm_end" or $left == null or ($r.rate_bytes_per_s // 0) <= 0 then null
         else ($at | fromdateiso8601) + ($left / $r.rate_bytes_per_s | ceil) | todateiso8601 end)}
      + (if $why == "" then {} else {bytes_missing: $why} end)' >"$file" ||
    die "replay-mix $name: writing $file failed"
  runner_put "$file" "/work/steps/$name/prewarm-end-$id.json"
  # shellcheck disable=SC2016
  PREWARM_STEPS_JSON=$(jq -c --arg st "$name" --arg e "$SHAPE_PAST_60_ENDED" --arg at "$SHAPE_PAST_60_AT" \
    'map(if .step == $st then . + {past_60: {ended: $e, at: $at}} else . end)' <<<"$PREWARM_STEPS_JSON") ||
    die "replay-mix $name: recording how the step past 60 minutes ended failed"
  note "replay-mix $name: prewarm-end-$id.json: $(jq -c . "$file")"
}

graph_walkable_script() {
  local out=$1 bounds="" bound kinds=${1%/*}/graph-kinds.json copy=""
  shift
  for bound in ${GRAPH_BOUNDS[@]+"${GRAPH_BOUNDS[@]}"}; do bounds+=" -bound '$bound'"; done
  if state_is '.copy_image_migrated // false'; then copy=" -copy-meta $COPY_DIR/copy.json"; fi
  # shellcheck disable=SC2016
  printf '# graph-walkable\nDSN_DBNAME=dispatch\n%s\n/work/loadgen graph-walkable -pg-file "$f" -wait %s%s -out %s -graph-kinds %s%s\n' \
    "$COPY_DSN_ENV_PREFIX" "$*" "$bounds" "$out" "$kinds" "$copy"
}

replay_graphs_warm() {
  local name=$1 out log deadline="" deadline_s why until="" started output rc=0 staged
  local files=("$(step_file "$1" graphs-warm.json)" "$(prewarm_log_file "$1")") bound=$SHAPE_GRAPH_NO_DEADLINE_SECONDS
  out=/work/steps/$1/${files[0]}
  log=/work/steps/$1/${files[1]}
  local args=(-interval "$SHAPE_GRAPH_INTERVAL" -stall-log "$log" -stall-after "$SHAPE_GRAPH_STALL_AFTER")
  if [ "$REPLAY_GRAPHS_WARM" = deadline ]; then
    deadline_s=$SHAPE_DUMP_DEADLINE_S why="the dump's snapshot plus 24 hours"
    [ -z "$SHAPE_START_BY" ] || deadline_s=$SHAPE_START_BY_S why="--start-by"
    deadline=$(hold_at "$deadline_s")
    bound=$((deadline_s - $(now)))
    ((bound > 0)) || bound=0
    args+=(-deadline "$deadline")
    until="at most until $deadline, $why, or "
  fi
  replay_prewarm_stream_start "$name"
  note "replay-mix $name: waiting until the meaning graphs are walkable (loadgen graph-walkable), ${until}until the prewarm log stalls for $SHAPE_GRAPH_STALL_AFTER"
  started=$(utc_ms)
  output=$(runner_exec -t $((bound + SHAPE_GRAPH_EXEC_MARGIN)) sh -c "$(graph_walkable_script "$out" "${args[@]}")" sh 2>&1) || rc=$?
  replay_prewarm_stream_stop
  [ -z "$output" ] || note "$output"
  scratch_step "graphs-warm-$name" "$started"
  case $rc in
    0 | 1 | 5) ;;
    3) [ -n "$deadline" ] || die "replay-mix $name: loadgen graph-walkable ended late (exit 3), though its wait had no -deadline: $output" ;;
    4) die "replay-mix $name: loadgen graph-walkable refused its wait (exit 4): it cannot read its stall log $log, the catalog holds copies of a kind no --graph-bound gives a bound of, or an HNSW graph matches no kind of --graph-kinds: $output" ;;
    *) die "replay-mix $name: loadgen graph-walkable ended with exit $rc (above), so whether the meaning graphs are walkable is unknown and no replay ran" ;;
  esac
  replay_prewarm_rate "$name"
  if [ -n "$deadline" ] && [ -n "$SHAPE_START_BY" ] && { ((rc == 3)) || { ((rc == 0)) && shape_start_passed; }; }; then
    shape_own_late
  elif ((rc == 0)); then
    return 0
  elif ((rc == 3)); then
    REPLAY_LATE=$name
    # shellcheck disable=SC2016
    SHAPE_LATE=$(jq -cn --arg s "$name" --arg snap "$SHAPE_DUMP_SNAPSHOT" --arg d "$deadline" --arg why "$SHAPE_LATE_NOTE" \
      '{late: true, late_step: $s, late_times: {dump_snapshot: $snap, replay_start_deadline: $d}, late_note: $why}') ||
      die "shape: recording the late step $name failed"
  else
    REPLAY_VOID=$name
  fi
  ! prewarm_rate_written "$name" || files+=("$(prewarm_rate_file "$name")")
  for staged in ${REPLAY_STEP_FILES[@]+"${REPLAY_STEP_FILES[@]}"}; do files+=("${staged##*/}"); done
  step_job_files "$name" "${files[@]}"
  if ((rc == 3)) && [ -z "$SHAPE_OWN_LATE" ]; then
    note "shape: LATE: the step $name's graph wait reached $deadline, the dump's snapshot $SHAPE_DUMP_SNAPSHOT plus 24 hours, so its replay would start after the dump turned 24 hours old: $SHAPE_LATE_NOTE. Tell the architect"
  elif ((rc == 1)); then
    note "replay-mix $name: loadgen graph-walkable gave up before the meaning graphs were walkable ($out), so the step is void for a cold graph: neither its replay nor any later step's runs, and the run ends with its record, down and the clone's delete"
  elif ((rc == 5)); then
    note "replay-mix $name: the meaning graphs are not measured: this server keeps no such record; no replay ran and no graph is recorded warm"
  fi
}

step_file() {
  if [ "$CMD" != shape ] || [ "$1" = shape ]; then
    echo "$2"
  else
    echo "${2%.*}-${1#prewarm-}.${2##*.}"
  fi
}

prewarm_log_file() { step_file "$1" prewarm-log.txt; }
prewarm_rate_file() { step_file "$1" prewarm-rate.json; }

# shellcheck disable=SC2016
prewarm_rate_written() { jq -e --arg s "$1" '.[$s] == 0' <<<"$SHAPE_PREWARM_RATES" >/dev/null; }

replay_prewarm_rate() {
  local name=$1 output rc=0 log rate since=() wait pods
  if [ -n "${2:-}" ]; then
    wait=$((REPLAY_WINDOW_END_S - $(now)))
    ((wait < PREWARM_LINE_SECONDS)) || wait=$PREWARM_LINE_SECONDS
    ((wait > 0)) || wait=0
    pods=$(replay_worker_pods) || die "replay-mix $name: listing the pods that read the meaning vectors ahead failed"
    since=(-since "$2")
    [ -z "$pods" ] || since+=(-pods "$pods" -wait "${wait}s")
  fi
  log=$(prewarm_log_file "$1") rate=$(prewarm_rate_file "$1")
  output=$(runner_exec -t "$STEP_FILES_SECONDS" /work/loadgen prewarm-rate -log "/work/steps/$name/$log" ${since[@]+"${since[@]}"} -out "/work/steps/$name/$rate" 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  case $rc in
    0) ;;
    1) note "replay-mix $name: loadgen prewarm-rate found no ended prewarm pass in $log (exit 1) and wrote no $rate; shape.json keeps the exit" ;;
    *) die "replay-mix $name: loadgen prewarm-rate of $log ended with exit $rc (above)" ;;
  esac
  # shellcheck disable=SC2016
  SHAPE_PREWARM_RATES=$(jq -c --arg s "$name" --argjson x "$rc" '. + {($s): $x}' <<<"$SHAPE_PREWARM_RATES") ||
    die "replay-mix $name: recording loadgen prewarm-rate's exit failed"
}

replay_worker_pods() {
  local workers pods
  workers=$(deployments_jq '[deployments[] | select(.roles | index("worker") != null or . == ["all"]) | .name] | join("|")') && pods=$(dispatch_pods_started) &&
    awk -F'|' -v workers="|$workers|" 'index(workers, "|" $2 "|") { printf "%s%s", comma, $1; comma = "," }' <<<"$pods"
}

replay_prewarm_stream_start() {
  local name=$1 since=${2:-} file pods pod
  file=/work/steps/$1/$(prewarm_log_file "$1")
  local -
  set -m
  PREWARM_STREAM_PIDS=()
  runner_exec mkdir -p "/work/steps/$name" || die "replay-mix $name: mkdir /work/steps/$name in the runner failed"
  runner_exec touch "$file" || die "replay-mix $name: creating $file in the runner failed"
  pods=$(replay_dispatch_pods) || die "replay-mix $name: listing the Dispatch pods to stream their lines of the meaning-vector prewarm failed"
  for pod in $pods; do
    (set +m; replay_log_lines "$pod" "" "$RUN_DIR/tmp/prewarm-$name-$pod" "$since" |
      awk -W interactive -v p="$SHAPE_PREWARM_LOG_PATTERN" -v pod="$pod" 'index($0, p) { print pod ": " $0; fflush() }' |
      kubectl -n "$NS" exec -i "$RUNNER_POD" -c runner -- sh -c "cat >>$file") </dev/null &
    PREWARM_STREAM_PIDS+=("$!")
  done
  note "replay-mix $name: streaming the Dispatch pods' lines holding '$SHAPE_PREWARM_LOG_PATTERN' into $file in the runner"
}

replay_prewarm_stream_stop() {
  local pid
  log_streams_end ${PREWARM_STREAM_PIDS[@]+"${PREWARM_STREAM_PIDS[@]}"}
  PREWARM_STREAM_PIDS=()
  ! pid=$(server_log_stopped) || die "shape: the log of $pid"
}

prewarm_accepting_script() {
  # shellcheck disable=SC2016 # expanded by the runner's sh
  printf '# prewarm-accepting\nDSN_DBNAME=dispatch\n%s\nend=$(($(date +%%s) + %s)) seen="" last=""\nwhile :; do\n  [ ! -e "$1" ] || last=1\n  if started=$(timeout 10 /work/loadgen start-tables -dsn-file "$f" -database-start 2>/dev/null); then\n    [ "$started" = "$seen" ] || echo "$(date -u +%%Y-%%m-%%dT%%H:%%M:%%S.%%3NZ) $started"\n    seen=$started\n    [ -z "$last" ] || exit 0\n  fi\n  [ "$(date +%%s)" -lt "$end" ] || exit 1\n  sleep 1\ndone\n' \
    "$COPY_DSN_ENV_PREFIX" "$PREWARM_READY_SECONDS"
}

replay_arm_prewarm() {
  local name=$1 at=$2 id=$PREWARM_STEP kind=${PREWARM_KIND[$PREWARM_STEP]} setting=${PREWARM_SETTING[$PREWARM_STEP]} inst returned script out rc=0 rest wrc=0
  local accepting_out accepting_pid arc=0 took late starts tool_returned
  inst=$(state .cloudsql.instance)
  note "replay-mix $name: the prewarm step $id at its offset: the tool's $([ "$kind" = stop ] && echo 'stop and start' || echo restart) of instance $inst${setting:+, Dispatch serving with ${setting//,/ }}"
  copy_load_state
  accepting_out=$(mktemp "${TMPDIR:-/tmp}/cluster-accepting.XXXXXX") || die "replay-mix $name: cannot make a file for the prewarm step $id's poll"
  PREWARM_REQUESTED_AT=$(utc_ms)
  tool_returned=/work/tool-returned-$PREWARM_REQUESTED_AT
  runner_exec -t $((PREWARM_READY_SECONDS + 120)) sh -c "$(prewarm_accepting_script)" sh "$tool_returned" >"$accepting_out" 2>&1 &
  accepting_pid=$!
  if [ "$kind" = stop ]; then
    scratch_sql_run stop "$inst"
    scratch_sql_run start "$inst"
  else
    scratch_sql_run restart "$inst"
  fi
  returned=$(utc_ms)
  late=$(awk -v q="$(date -u -d "$PREWARM_REQUESTED_AT" +%s%3N)" -v at="$at" 'BEGIN { printf "%.3f", q / 1000 - at }')
  # shellcheck disable=SC2016
  script=$(printf '# prewarm-ready\nDSN_DBNAME=dispatch\n%s\n: >"$1"\nend=$(($(date +%%s) + %s))\nuntil timeout 10 /work/loadgen copy -check-target %s >/dev/null 2>&1; do\n  [ "$(date +%%s)" -lt "$end" ] || exit 1\n  sleep 1\ndone\ndate -u +%%Y-%%m-%%dT%%H:%%M:%%S.%%3NZ\n' \
    "$COPY_DSN_ENV_PREFIX" "$PREWARM_READY_SECONDS" "$COPY_TARGET")
  out=$(runner_exec -t $((PREWARM_READY_SECONDS + 120)) sh -c "$script" sh "$tool_returned" 2>&1) || rc=$?
  PREWARM_READY_AT=$(tail -n1 <<<"$out")
  ((rc == 0)) && valid rfc3339 "$PREWARM_READY_AT" ||
    die "replay-mix $name: no fresh connection to instance $inst was accepted within $PREWARM_READY_SECONDS s of the tool's return (exit $rc): $out"
  wait "$accepting_pid" || arc=$?
  out=$(cat -- "$accepting_out")
  rm -f -- "$accepting_out"
  starts=$(awk -v q="$PREWARM_REQUESTED_AT" 'NF == 2 && $1 ~ /^[0-9][0-9][0-9][0-9]-/ && $2 > q' <<<"$out")
  read -r PREWARM_ACCEPTING_AT PREWARM_DATABASE_START <<<"${starts##*$'\n'}"
  PREWARM_FIRST_ACCEPTING_AT=${starts%% *} PREWARM_STARTS=$(grep -c . <<<"$starts") || true
  ((arc == 0)) && valid rfc3339 "$PREWARM_FIRST_ACCEPTING_AT" && valid rfc3339 "$PREWARM_ACCEPTING_AT" && valid rfc3339 "$PREWARM_DATABASE_START" ||
    die "replay-mix $name: instance $inst accepted no fresh connection to a database started after the restart's request within $PREWARM_READY_SECONDS s of it (exit $arc): $out"
  ((PREWARM_STARTS == 1)) ||
    note "replay-mix $name: the database came up $PREWARM_STARTS times before the tool's return, first accepting a connection at $PREWARM_FIRST_ACCEPTING_AT and after its last start at $PREWARM_ACCEPTING_AT, from which the step counts"
  took=$(awk -v a="$(date -u -d "$PREWARM_ACCEPTING_AT" +%s%3N)" -v q="$(date -u -d "$PREWARM_REQUESTED_AT" +%s%3N)" 'BEGIN { printf "%.3f", (a - q) / 1000 }')
  # shellcheck disable=SC2016
  PREWARM_STEPS_JSON=$(jq -c --arg st "prewarm-$id" --arg q "$PREWARM_REQUESTED_AT" --arg a "$PREWARM_ACCEPTING_AT" --arg f "$PREWARM_FIRST_ACCEPTING_AT" --argjson n "$PREWARM_STARTS" --arg s "$PREWARM_DATABASE_START" --argjson t "$took" \
    'map(if .step == $st then . + {restart_at: $q, accepting_at: $a, first_accepting_at: $f, database_starts: $n, database_started_at: $s, restart_to_accepting_s: $t} else . end)' <<<"$PREWARM_STEPS_JSON") ||
    die "replay-mix $name: recording the prewarm step $id's restart and acceptance failed"
  replay_window_read "$name" || true
  rest=$((REPLAY_WINDOW_END_S - $(now)))
  ((rest > 0)) || rest=1
  replay_prewarm_stream_start "$name" "$PREWARM_REQUESTED_AT"
  if [ "$id" = "$SHAPE_PAST_60" ]; then
    shape_past_60_watch "$name"
    wrc=$SHAPE_PAST_60_WRC
  else
    prewarm_graph_wait "$name" "$rest"
    wrc=$PREWARM_WRC
  fi
  replay_prewarm_rate "$name" "$PREWARM_DATABASE_START"
  replay_prewarm_stream_stop
  [ "$id" != "$SHAPE_PAST_60" ] || shape_past_60_end "$name"
  # shellcheck disable=SC2016
  jq -n --arg id "$id" --arg k "$kind" --argjson s "$(prewarm_settings_json "$setting")" --arg i "$inst" --arg q "$PREWARM_REQUESTED_AT" --arg r "$returned" --arg d "$PREWARM_READY_AT" \
    --arg a "$PREWARM_ACCEPTING_AT" --arg f "$PREWARM_FIRST_ACCEPTING_AT" --argjson n "$PREWARM_STARTS" --arg started "$PREWARM_DATABASE_START" --argjson t "$took" --argjson w "$rest" --argjson x "$wrc" --arg due "$(hold_at "$at")" --argjson late "$late" \
    '{step: $id, kind: $k, settings: $s,
      instance: $i, action: (if $k == "stop" then "stop and start" else "restart" end), due_at: $due, late_s: $late, requested_at: $q, returned_at: $r,
      restart_at: $q, accepting_at: $a, first_accepting_at: $f, database_starts: $n, database_started_at: $started, restart_to_accepting_s: $t,
      ready_at: $d, ready_source: "first accepted connection", graphs_walkable_wait_s: $w, graphs_walkable_exit: $x}' >"$RUN_DIR/steps/$name/prewarm-arm-$id.json" ||
    die "replay-mix $name: writing prewarm-arm-$id.json failed"
  runner_put "$RUN_DIR/steps/$name/prewarm-arm-$id.json" "/work/steps/$name/prewarm-arm-$id.json"
}

job_log_keep() { tee -a -- "$RUN_DIR/$JOB_LOG_FRAMES"; }

job_log_held() { grep -E '^loadtest-file [^ ]+ [^ ]+ (begin|end)( |$)' -- "$RUN_DIR/$JOB_LOG_FRAMES" 2>/dev/null || true; }

run_files_save() {
  local step=${1:-} file bounds=(-run "${RUN_NAME:-$RUN}" -max-bytes "$FILES_SAVE_BYTES" -max-time "$((FILES_SAVE_SECONDS / 2))s")
  if [ -n "$step" ]; then
    files_save "the runner pod's files of the step $step" runner_exec -i -t "$FILES_SAVE_SECONDS" \
      /work/loadgen job-files -tree "/work/steps/$step" -prefix "steps/$step" "${bounds[@]}" -held -
    return 0
  fi
  [ -d "$RUN_DIR/steps" ] || return 0
  files_save "the runner pod's files of the steps" runner_exec -i -t "$FILES_SAVE_SECONDS" \
    /work/loadgen job-files -tree /work/steps -prefix steps "${bounds[@]}" -held -
  mkdir -p -- "$RUN_DIR/steps/shape"
  for file in verbs.json instance.json run.json shape.json; do
    [ ! -f "$RUN_DIR/$file" ] || cp -f -- "$RUN_DIR/$file" "$RUN_DIR/steps/shape/$file" || note "shape: $file could not be put beside the Job's own files of the steps"
  done
  for file in cgroup.jsonl "$HUB_STORE_READINGS"; do
    [ ! -f "$RUN_DIR/$file" ] ||
      jq -c 'if (.error // "") == "" then . else .error = "the reading failed" end' "$RUN_DIR/$file" | gzip >"$RUN_DIR/steps/shape/${file%.jsonl}-readings.jsonl.gz" ||
      note "shape: $file could not be read to its end, so ${file%.jsonl}-readings.jsonl.gz holds the readings before the line that failed"
  done
  files_save "the Job's own files of the steps" loadgen_local job-files -tree "$RUN_DIR/steps" -prefix steps-job "${bounds[@]}" -held -
}

files_save() {
  local what=$1 dir pid rc=0 deadline=$((EPOCHSECONDS + FILES_SAVE_SECONDS))
  shift
  dir=$(mktemp -d "${TMPDIR:-/tmp}/cluster-save.XXXXXX") || {
    note "shape: $what were not handed over: no directory could be made for them"
    return 0
  }
  job_log_held >"$dir/held"
  local -
  set -m
  (set +m; "$@") <"$dir/held" >"$dir/out" 2>"$dir/err" &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    if ((EPOCHSECONDS >= deadline)); then
      kill -KILL -- "-$pid" 2>/dev/null || true
      note "shape: the handover of $what did not end within $FILES_SAVE_SECONDS s and was stopped"
      break
    fi
    sleep 0.2
  done
  wait "$pid" 2>/dev/null || rc=$?
  [ ! -s "$dir/err" ] || cat -- "$dir/err" >&2
  if ((rc == 0)); then
    job_log_keep <"$dir/out" || note "shape: $JOB_LOG_FRAMES does not hold $what, though the Job's log does"
  else
    note "shape: $what were not handed over (exit $rc, above)"
  fi
  rm -rf -- "$dir"
}
