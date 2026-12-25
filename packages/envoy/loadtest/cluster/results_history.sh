# shellcheck shell=bash

RESULTS_HISTORY_PLAN_FILE=results-history-plan.json
RESULTS_HISTORY_FEED_FILE=results-history-feed.json
RESULTS_HISTORY_FILL_FILE=results-history-fill.json
RESULTS_HISTORY_WINDOW_FILE=results-history-window.json
RESULTS_HISTORY_WRITTEN_FILE=results-history-written.json
RESULTS_HISTORY_LISTENER_FILE=results-history-listener.json
RESULTS_HISTORY_BODIES=ENVOY_GITHUB_BODIES
RESULTS_HISTORY_ANSWERS_PREFIX=results-history-answers-
RESULTS_HISTORY_JOB_SECONDS=7200
RESULTS_HISTORY_WRITTEN_SECONDS=600
RESULTS_HISTORY_WARMUP_SECONDS=30
RESULTS_HISTORY_CAPTURE_CONCURRENCY=8
RESULTS_FILL_PROGRAM=/usr/local/bin/envoy-dispatch
RESULTS_FILL_SUBCOMMAND=results-fill
RESULTS_FILL_LOG=results-history-fill.log
RESULTS_FILL_SECONDS=86400
RESULTS_FILL_POLL_SECONDS=30
RESULTS_FILL_READ_TRIES=10
RESULTS_FILL_PLACEMENT=off RESULTS_FILL_AT="" RESULTS_FILL_RECORD="" RESULTS_HISTORY_MAIN_IMAGE=""
RESULTS_FILL_POD="" RESULTS_FILL_BASE="" RESULTS_FILL_STARTED="" RESULTS_FILL_FROM=0 RESULTS_FILL_STOP=""
RESULTS_FILL_EXIT="" RESULTS_FILL_ENDED="" RESULTS_FILL_ABSENT=""
RESULTS_HISTORY_BODIES_BEFORE="" RESULTS_HISTORY_LISTENER_STEP="" RESULTS_HISTORY_LISTENER_DIR=""

results_history_check_opts() {
  local cmd=$1 fill=${OPT[results-fill]:-} main=${OPT[results-history-main-commit]:-} m f
  RESULTS_FILL_AT="" RESULTS_FILL_RECORD="" RESULTS_HISTORY_MAIN_IMAGE=""
  if [ -n "${OPT[results-history]:-}" ]; then
    [ -z "${OPT[merges-per-day]:-}" ] ||
      die "$cmd: --results-history feeds the one history the GitHub fake answers, and each merge of --merges-per-day moves the fake's history with no push event the copy reads; give one"
    fill=${fill:-before-window}
    RESULTS_FILL_RECORD=1
  else
    for f in results-history-main-commit results-history-main-image; do
      [ -z "${OPT[$f]:-}" ] || die "$cmd: --$f belongs to --results-history: the main capture reads the history's issues on main's build"
    done
    [ -z "$fill" ] || RESULTS_FILL_RECORD=1
    fill=${fill:-off}
  fi
  case $fill in
    before-window | off) ;;
    at-minute:*)
      m=${fill#at-minute:}
      if ! [[ $m =~ ^(0|[1-9][0-9]{0,3})$ ]] || ((m * 60 >= $(duration_seconds "${OPT[duration]}"))); then
        die "$cmd: --results-fill '$fill' names no whole minute of the --duration ${OPT[duration]} window: at-minute:<m> starts the fill at minute m of the judged window, from 0 to one under its length in minutes"
      fi
      RESULTS_FILL_AT=$((RESULTS_HISTORY_WARMUP_SECONDS + m * 60))
      ;;
    *) die "$cmd: --results-fill '$fill' is not before-window, at-minute:<m> or off" ;;
  esac
  RESULTS_FILL_PLACEMENT=$fill
  [ "$fill" = off ] || [ "${OPT[database]:-incluster}" = incluster ] ||
    die "$cmd: --results-fill $fill runs envoy-dispatch $RESULTS_FILL_SUBCOMMAND in a Dispatch pod, whose settings name the copy's database only on the copy's Postgres pod, and --database ${OPT[database]} is a database outside the pod; give --results-fill off"
  if [ -z "$main" ]; then
    [ -z "${OPT[results-history-main-image]:-}" ] ||
      die "$cmd: --results-history-main-image belongs to --results-history-main-commit: it is that commit's image"
    return 0
  fi
  valid commit "$main" || die "$cmd: --results-history-main-commit '$main' is not a full 40-hex commit sha"
  incluster_arm_image "$cmd" "$main" results-history-main-image
  RESULTS_HISTORY_MAIN_IMAGE=$(image_for_commit "$main") || exit 1
}

results_history_run_check() {
  if [ -z "$(state '.github_fake // empty | .latency')" ]; then
    [ -z "${OPT[results-history]:-}" ] ||
      die "replay-mix: --results-history feeds and reads the one history the GitHub fake answers, and run $RUN names no --github-fake; nothing was started"
    [ "$RESULTS_FILL_PLACEMENT" = off ] ||
      die "replay-mix: --results-fill $RESULTS_FILL_PLACEMENT runs envoy-dispatch $RESULTS_FILL_SUBCOMMAND, whose GitHub reads the GitHub fake answers, and run $RUN names no --github-fake; nothing was started"
  fi
  [ "$RESULTS_FILL_PLACEMENT" = off ] || [ "$(state '.database // "incluster"')" = incluster ] ||
    die "replay-mix: --results-fill $RESULTS_FILL_PLACEMENT runs envoy-dispatch $RESULTS_FILL_SUBCOMMAND in a Dispatch pod, whose settings name the copy's database only on the copy's Postgres pod, and run $RUN's database is outside the pod; give --results-fill off; nothing was started"
}

results_history_runjob() {
  local -a args=("$@")
  local -A given=()
  local i main="" image="" want
  for ((i = 0; i < ${#args[@]}; i++)); do
    case ${args[i]} in
      --results-history-main-commit | --results-history-main-image)
        [ -z "${given[${args[i]}]:-}" ] ||
          die "run-job: ${args[i]} appears twice in the cluster.sh args; cluster.sh refuses it given twice, so run-job cannot tell which to check; give it once; no manifest was printed"
        given[${args[i]}]=1
        ;;&
      --results-history-main-commit) main=${args[i + 1]:-} ;;
      --results-history-main-image) image=${args[i + 1]:-} ;;
    esac
  done
  [ -n "$main$image" ] || return 0
  [ -n "$main" ] || die "run-job: --results-history-main-image belongs to --results-history-main-commit: it is that commit's image; no manifest was printed"
  valid commit "$main" || die "run-job: --results-history-main-commit '$main' is not a full 40-hex commit sha"
  [ -n "$image" ] ||
    die "run-job: the Job runs cluster.sh in-cluster, which has no GitHub credential to walk to main commit $main's image, so --results-history-main-commit needs --results-history-main-image REF@sha256; no manifest was printed"
  want=$(image_for_commit "$main") || exit 1
  [ "$image" = "$want" ] ||
    die "run-job: --results-history-main-image '$image' is not main commit $main's image $want, which the main capture runs; no manifest was printed"
}

results_history_prewindow() {
  local name=$1 dir=$2
  if [ -z "${OPT[results-history]:-}" ]; then
    results_fill_prewindow "$name" "$dir"
    return 0
  fi
  note "replay-mix $name: the results history: one history that the fed events and the GitHub fake both describe, fed before the window and moved in it (results_history.sh)"
  results_history_plan "$name"
  results_history_feed "$name"
  results_fill_prewindow "$name" "$dir"
  results_history_feed "$name" -results
  results_history_capture "$name" before ||
    die "replay-mix $name: the results history stopped the run before load: the before capture failed (above)"
}

results_history_listener() {
  local name=$1 dir=$2 env at
  [ -n "${OPT[results-history]:-}" ] || return 0
  copy_is_ours "deployment listener" ||
    die "replay-mix $name: the results history stopped the run before load: the lock does not give this run deployment listener to set $RESULTS_HISTORY_BODIES=on on"
  env=$(kube_read get deployment listener -o 'jsonpath={.spec.template.spec.containers[?(@.name=="envoy-listener")].env}') ||
    die "replay-mix $name: the results history stopped the run before load: reading deployment listener's $RESULTS_HISTORY_BODIES before setting it failed"
  # shellcheck disable=SC2016 # $n is jq's variable
  RESULTS_HISTORY_BODIES_BEFORE=$(jq -r --arg n "$RESULTS_HISTORY_BODIES" '([(. // [])[] | select(.name == $n)][0]) as $v
    | if $v == null then "\($n)-" else "\($n)=\($v.value // "")" end' <<<"${env:-null}" 2>/dev/null) ||
    die "replay-mix $name: the results history stopped the run before load: deployment listener's settings '$env' are not the list kubectl gives"
  RESULTS_HISTORY_LISTENER_STEP=$name RESULTS_HISTORY_LISTENER_DIR=$dir
  at=$(utc_now)
  # shellcheck disable=SC2016 # $n, $b, $s and $a are jq's variables
  jq -n --arg n "$RESULTS_HISTORY_BODIES" --arg b "$RESULTS_HISTORY_BODIES_BEFORE" --arg a "$at" \
    '{setting: $n, before: (if $b == "\($n)-" then null else ($b | ltrimstr("\($n)=")) end), set: "on", set_at: $a}' >"$dir/$RESULTS_HISTORY_LISTENER_FILE" ||
    die "replay-mix $name: writing the listener's record $dir/$RESULTS_HISTORY_LISTENER_FILE failed"
  kube set env deployment/listener "$RESULTS_HISTORY_BODIES=on" >/dev/null ||
    die "replay-mix $name: the results history stopped the run before load: kubectl could not set $RESULTS_HISTORY_BODIES=on on deployment listener"
  kube_for 960 rollout status deployment/listener --timeout=900s >/dev/null ||
    die "replay-mix $name: the results history stopped the run before load: deployment listener did not finish rolling to $RESULTS_HISTORY_BODIES=on within 900 s"
  note "replay-mix $name: the results history: the copy's listener runs with $RESULTS_HISTORY_BODIES=on, so each pull request, review and push envelope it publishes carries GitHub's body; $RESULTS_HISTORY_LISTENER_FILE records its setting before ($(jq -r '.before // "unset"' "$dir/$RESULTS_HISTORY_LISTENER_FILE")), which the run puts back when it ends"
}

results_history_listener_restore() {
  local ship=${1:-} name=$RESULTS_HISTORY_LISTENER_STEP dir=$RESULTS_HISTORY_LISTENER_DIR before=$RESULTS_HISTORY_BODIES_BEFORE why=""
  [ -n "$before" ] || return 0
  RESULTS_HISTORY_BODIES_BEFORE=""
  if ! copy_is_ours "deployment listener"; then
    why="the lock does not give this run deployment listener"
  elif ! kube set env deployment/listener "$before" >/dev/null; then
    why="kubectl could not set $before on deployment listener"
  elif ! kube_for 960 rollout status deployment/listener --timeout=900s >/dev/null; then
    why="deployment listener did not finish rolling to $before within 900 s"
  fi
  # shellcheck disable=SC2016 # $b, $a and $w are jq's variables
  jq --arg b "$before" --arg a "$(utc_now)" --arg w "$why" \
    'if $w == "" then . + {restored: $b, restored_at: $a} else . + {restore_failed: $w, restore_failed_at: $a} end' \
    "$dir/$RESULTS_HISTORY_LISTENER_FILE" >"$dir/$RESULTS_HISTORY_LISTENER_FILE.new" &&
    mv -- "$dir/$RESULTS_HISTORY_LISTENER_FILE.new" "$dir/$RESULTS_HISTORY_LISTENER_FILE" ||
    note "replay-mix $name: the results history: recording the listener's restore in $dir/$RESULTS_HISTORY_LISTENER_FILE failed"
  if [ -z "$why" ]; then
    note "replay-mix $name: the results history: deployment listener is back to $before, its setting before the run"
  else
    note "replay-mix $name: the results history: putting deployment listener back to $before failed: $why; it still runs with $RESULTS_HISTORY_BODIES=on: kubectl -n $NS set env deployment/listener $before"
  fi
  [ -z "$ship" ] || runner_put "$dir/$RESULTS_HISTORY_LISTENER_FILE" "/work/steps/$name/$RESULTS_HISTORY_LISTENER_FILE"
}

# The bring-up's check of --results-history: the heads the written issue's history is placed among
# are the ones the GitHub fake answers, so a copy with no fake has no run to write it for.
results_history_copy_check() {
  [ -n "${OPT[results-history]:-}" ] || return 0
  [ -z "$(state '.github_fake // empty | .latency')" ] || return 0
  die "$1: --results-history writes this run's left-out issue into the copy, for a replay-mix --results-history that feeds and reads the one history the GitHub fake answers, and run $RUN names no --github-fake; bring the copy up with up --github-fake, or leave --results-history out; nothing was changed"
}

# The left-out issue Verification v29 asks the harness to write for the run, written where the
# copy's own Dispatch is still at 0 replicas and its database already holds the copy: between
# loadgen pr-heads, which writes the heads it reads, and the start of the copy's Dispatch.
results_history_write_issue() {
  local cmd=$1 job=results-history-written secrets rc
  [ -n "${OPT[results-history]:-}" ] || return 0
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  note "$cmd: the results history: writing this run's left-out issue into the copy's database, before the copy's Dispatch starts (loadgen results-history-written)"
  runner_start -C "$secrets" "$job" /work/loadgen results-history-written -pg-file "$secrets/pg-url" -heads "$COPY_DIR/seeded-heads.json" \
    -out "$COPY_DIR/$RESULTS_HISTORY_WRITTEN_FILE"
  rc=$(runner_wait "$job" "$RESULTS_HISTORY_WRITTEN_SECONDS" "$RUN_DIR/logs")
  if [ "$rc" = 0 ]; then
    note "$cmd: the results history's written issue: $(tr '\n' ' ' <"$RUN_DIR/logs/$job.log" 2>/dev/null)"
  else
    note "$cmd: the results history: loadgen results-history-written ended with $rc, so the copy holds no written left-out issue of its own and results.withheld fails naming why: $(tail -n 5 "$RUN_DIR/logs/$job.log" 2>/dev/null | tr '\n' ' ')(see $RUN_DIR/logs/$job.log)"
  fi
}

results_history_written() {
  local name=$1
  [ -n "${OPT[results-history]:-}" ] || return 0
  runner_exec test -s "$COPY_DIR/$RESULTS_HISTORY_WRITTEN_FILE" ||
    die "replay-mix $name: the results history stopped the run before load: the copy holds no $COPY_DIR/$RESULTS_HISTORY_WRITTEN_FILE. Verification v29 asks for a left-out issue written fresh for the run before its server starts, and the copy's Dispatch has served since its own bring-up, so only that bring-up can write it: bring the copy up with cluster.sh copy --results-history (or tenfold --results-history, or start --reuse-copy --results-history), which writes it between loadgen pr-heads and the copy's Dispatch; nothing was started"
  runner_exec cp "$COPY_DIR/$RESULTS_HISTORY_WRITTEN_FILE" "/work/steps/$name/$RESULTS_HISTORY_WRITTEN_FILE" ||
    die "replay-mix $name: the results history stopped the run before load: copying the copy's $RESULTS_HISTORY_WRITTEN_FILE into the step failed"
  note "replay-mix $name: the results history: the left-out issue the copy's bring-up wrote, before its Dispatch started, is the step's $RESULTS_HISTORY_WRITTEN_FILE, which the plan reads"
}

results_history_plan() {
  local name=$1 job=results-history-plan-$1 rc
  note "replay-mix $name: the results history: planning one history of the seeded heads (loadgen results-history-plan)"
  runner_start "$job" /work/loadgen results-history-plan -heads "$COPY_DIR/seeded-heads.json" -written "/work/steps/$name/$RESULTS_HISTORY_WRITTEN_FILE" \
    -out "/work/steps/$name/$RESULTS_HISTORY_PLAN_FILE"
  rc=$(runner_wait "$job" "$RESULTS_HISTORY_JOB_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] ||
    die "replay-mix $name: the results history stopped the run before load: loadgen results-history-plan ended with $rc: $(tail -n 5 "$RUN_DIR/steps/$name/$job.log" 2>/dev/null | tr '\n' ' ')(see $RUN_DIR/steps/$name/$job.log)"
  note "replay-mix $name: the results history's plan: $(tr '\n' ' ' <"$RUN_DIR/steps/$name/$job.log" 2>/dev/null)"
}

results_history_feed() {
  local name=$1 job=results-history-feed-$1 what="each whole head's CI, the fed heads' events and the Verification documents" secrets rc
  shift
  if [ $# -gt 0 ]; then
    job=results-history-results-$name what="the results written before the window"
  fi
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  note "replay-mix $name: the results history: feeding $what (loadgen results-history-feed${*:+ $*})"
  runner_start -H "$secrets" "$job" /work/loadgen results-history-feed -plan "/work/steps/$name/$RESULTS_HISTORY_PLAN_FILE" \
    -fake "http://github-fake.$NS.svc:9022" -listener "http://listener.$NS.svc:9020/webhook/github" -secret-file "$secrets/github-webhook-secret" \
    -url "http://dispatch.$NS.svc:8766" -token-file "$secrets/dispatch-token" "$@" -out "/work/steps/$name/$RESULTS_HISTORY_FEED_FILE"
  rc=$(runner_wait "$job" "$RESULTS_HISTORY_JOB_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] ||
    die "replay-mix $name: the results history stopped the run before load: loadgen results-history-feed${*:+ $*} ended with $rc: $(tail -n 5 "$RUN_DIR/steps/$name/$job.log" 2>/dev/null | tr '\n' ' ')(see $RUN_DIR/steps/$name/$job.log)"
}

results_history_capture() {
  local name=$1 label=$2 job=results-history-capture-$2-$1 secrets rc
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  note "replay-mix $name: the results history: the $label capture of the history's issues (loadgen results-history-capture -label $label)"
  runner_start -C "$secrets" "$job" /work/loadgen results-history-capture -plan "/work/steps/$name/$RESULTS_HISTORY_PLAN_FILE" \
    -url "http://dispatch.$NS.svc:8766" -token-file "$secrets/dispatch-token" -pg-file "$secrets/pg-url" -label "$label" \
    -fake "http://github-fake.$NS.svc:9022" -concurrency "$RESULTS_HISTORY_CAPTURE_CONCURRENCY" -out "/work/steps/$name/$RESULTS_HISTORY_ANSWERS_PREFIX$label.json"
  rc=$(runner_wait "$job" "$RESULTS_HISTORY_JOB_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" != 0 ] || return 0
  note "replay-mix $name: the results history: loadgen results-history-capture -label $label ended with $rc (see $RUN_DIR/steps/$name/$job.log)"
  return 1
}

results_history_window_start() {
  local name=$1 duration=$2 job=results-history-window-$1 secrets
  [ -n "${OPT[results-history]:-}" ] || return 0
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  note "replay-mix $name: the results history: the window's moves, result writes and reads beside the replay (loadgen results-history-window)"
  runner_start -H "$secrets" "$job" /work/loadgen results-history-window -plan "/work/steps/$name/$RESULTS_HISTORY_PLAN_FILE" \
    -fake "http://github-fake.$NS.svc:9022" -listener "http://listener.$NS.svc:9020/webhook/github" -secret-file "$secrets/github-webhook-secret" \
    -url "http://dispatch.$NS.svc:8766" -token-file "$secrets/dispatch-token" -pg-file "$secrets/pg-url" \
    -warmup "${RESULTS_HISTORY_WARMUP_SECONDS}s" -duration "$duration" -out "/work/steps/$name/$RESULTS_HISTORY_WINDOW_FILE"
}

results_history_window_wait() {
  local name=$1 seconds=$2 rc
  [ -n "${OPT[results-history]:-}" ] || return 0
  rc=$(runner_wait "results-history-window-$name" "$seconds" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] ||
    note "replay-mix $name: the results history: loadgen results-history-window ended with $rc, and its record says what it ran (see $RUN_DIR/steps/$name/results-history-window-$name.log)"
}

results_history_head() {
  [ -z "${OPT[results-history]:-}" ] || results_history_capture "$1" head || true
}

results_history_main() {
  local name=$1 commit=${OPT[results-history-main-commit]:-} head head_image
  [ -n "$commit" ] || return 0
  head=$(state .dispatch_commit) head_image=$(state .images.dispatch)
  note "replay-mix $name: the results history: main's capture: Dispatch of main commit $commit ($RESULTS_HISTORY_MAIN_IMAGE) on the copy's store after the window, against the same GitHub fake"
  isolated results_history_main_capture "$name" "$commit"
  ((ISOLATED_RC == 0)) ||
    note "replay-mix $name: the results history: main's capture did not finish (above), so the step holds no ${RESULTS_HISTORY_ANSWERS_PREFIX}main.json"
  dispatch_stop
  redeploy_apply "$head" "$head_image"
  note "replay-mix $name: the results history: the run's Dispatch Deployments are the head's build $head ($head_image) again, at 0 replicas"
}

results_history_main_capture() {
  local name=$1 commit=$2
  redeploy_apply "$commit" "$RESULTS_HISTORY_MAIN_IMAGE"
  dispatch_start
  results_history_capture "$name" main
}

results_fill_prewindow() {
  local name=$1 dir=$2
  case $RESULTS_FILL_PLACEMENT in
    before-window)
      results_fill_start "$name" && results_fill_wait
      results_fill_record "$name" "$dir"
      results_fill_say "$name" "$dir" stop
      ;;
    off)
      [ -z "$RESULTS_FILL_RECORD" ] || {
        results_fill_record "$name" "$dir"
        note "replay-mix $name: the history fill is off (--results-fill off): no envoy-dispatch $RESULTS_FILL_SUBCOMMAND runs, so the heads left to it stay unfilled"
      }
      ;;
    *) note "replay-mix $name: the history fill runs at ${RESULTS_FILL_PLACEMENT#at-minute:} minutes into the judged window (--results-fill $RESULTS_FILL_PLACEMENT)" ;;
  esac
}

results_fill_start() {
  local name=$1 pod
  RESULTS_FILL_STOP="" RESULTS_FILL_EXIT="" RESULTS_FILL_ENDED="" RESULTS_FILL_ABSENT="" RESULTS_FILL_STARTED="" RESULTS_FILL_BASE=/home/envoy/results-fill-$name
  if ! pod=$(find_pod dispatch) || [ -z "$pod" ]; then
    RESULTS_FILL_POD="" RESULTS_FILL_STOP="was not started: no Dispatch pod was running to run it in"
    return 1
  fi
  RESULTS_FILL_POD=$pod RESULTS_FILL_STARTED=$(utc_now) RESULTS_FILL_FROM=$(now)
  note "replay-mix $name: the history fill ($RESULTS_FILL_PLACEMENT): envoy-dispatch $RESULTS_FILL_SUBCOMMAND of the build under test in the Dispatch pod $pod, on the copy's database, its GitHub reads answered by the GitHub fake"
  # shellcheck disable=SC2016 # expanded by the Dispatch pod's sh
  copy_exec "$pod" envoy-dispatch "the Dispatch pod $pod" sh -c 'f=$1; shift; rm -f "$f.rc" "$f.pid"; ( "$@" >"$f.log" 2>&1; printf "%s %s\n" "$?" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$f.rc" ) </dev/null >/dev/null 2>&1 & echo "$!" >"$f.pid"' \
    sh "$RESULTS_FILL_BASE" "$RESULTS_FILL_PROGRAM" "$RESULTS_FILL_SUBCOMMAND" </dev/null >/dev/null && return 0
  RESULTS_FILL_STOP="was not started in the Dispatch pod $pod"
  return 1
}

results_fill_wait() {
  local got reads=0 deadline=$((RESULTS_FILL_FROM + RESULTS_FILL_SECONDS))
  while :; do
    # shellcheck disable=SC2016 # expanded by the Dispatch pod's sh
    if got=$(kube_read exec "$RESULTS_FILL_POD" -c envoy-dispatch -- sh -c 'if test -e "$1.rc"; then cat "$1.rc"; elif kill -0 "$(cat "$1.pid" 2>/dev/null)" 2>/dev/null; then echo running; else echo gone; fi' sh "$RESULTS_FILL_BASE" 2>/dev/null); then
      reads=0
      case $got in
        running) ;;
        [0-9]*)
          read -r RESULTS_FILL_EXIT RESULTS_FILL_ENDED <<<"$got"
          return 0
          ;;
        *)
          RESULTS_FILL_STOP="left no exit status: its process in $RESULTS_FILL_POD is gone"
          return 0
          ;;
      esac
    else
      reads=$((reads + 1))
      if ((reads >= RESULTS_FILL_READ_TRIES)); then
        RESULTS_FILL_STOP="left no exit status the run could read: $reads reads in a row of its status in $RESULTS_FILL_POD failed"
        return 0
      fi
    fi
    if (($(now) >= deadline)); then
      RESULTS_FILL_STOP="did not end within $RESULTS_FILL_SECONDS s and was stopped"
      # shellcheck disable=SC2016 # expanded by the Dispatch pod's sh
      kube_read exec "$RESULTS_FILL_POD" -c envoy-dispatch -- sh -c 'kill "$(cat "$1.pid")"' sh "$RESULTS_FILL_BASE" >/dev/null 2>&1 ||
        note "the history fill: stopping envoy-dispatch $RESULTS_FILL_SUBCOMMAND in $RESULTS_FILL_POD failed"
      return 0
    fi
    sleep "$RESULTS_FILL_POLL_SECONDS"
  done
}

results_fill_record() {
  local name=$1 dir=$2 log=$2/$RESULTS_FILL_LOG why="" last=""
  RESULTS_FILL_ABSENT=""
  if [ "$RESULTS_FILL_PLACEMENT" != off ] && [ -n "$RESULTS_FILL_POD" ]; then
    kube_read exec "$RESULTS_FILL_POD" -c envoy-dispatch -- cat "$RESULTS_FILL_BASE.log" >"$log" 2>/dev/null ||
      note "replay-mix $name: the history fill: reading its log $RESULTS_FILL_BASE.log from $RESULTS_FILL_POD failed"
    last=$(grep . "$log" 2>/dev/null | tail -n 1) || last=""
  fi
  if [ -n "$RESULTS_FILL_STOP" ]; then
    why=$RESULTS_FILL_STOP
  elif [ "$RESULTS_FILL_EXIT" = 2 ] && why=$(grep -m 1 -F "unknown subcommand \"$RESULTS_FILL_SUBCOMMAND\"" "$log" 2>/dev/null); then
    RESULTS_FILL_ABSENT=1
  else
    why=""
  fi
  # shellcheck disable=SC2016 # $c, $p, $a, $w, $s, $e, $x and $l are jq's variables
  jq -n --arg c "$RESULTS_FILL_PROGRAM $RESULTS_FILL_SUBCOMMAND" --arg p "$RESULTS_FILL_PLACEMENT" --arg a "$RESULTS_FILL_ABSENT" --arg w "$why" \
    --arg s "$RESULTS_FILL_STARTED" --arg e "$RESULTS_FILL_ENDED" --arg x "$RESULTS_FILL_EXIT" --arg l "$last" '
    {command: $c, placement: $p}
    + (if $p == "off" then {} else
        (if $a == "" then {} else {absent: true} end)
        + (if $w == "" then {} else {why: $w} end)
        + (if $s == "" then {} else {started: $s} end)
        + (if $e == "" then {} else {ended: $e} end)
        + (if $x == "" then {} else {exit: ($x | tonumber)} end)
        + (if $l == "" then {} else {last_line: $l} end)
      end)' >"$dir/$RESULTS_HISTORY_FILL_FILE" ||
    die "replay-mix $name: writing the history fill's record $dir/$RESULTS_HISTORY_FILL_FILE failed"
  runner_put "$dir/$RESULTS_HISTORY_FILL_FILE" "/work/steps/$name/$RESULTS_HISTORY_FILL_FILE"
}

results_fill_say() {
  local name=$1 dir=$2 stop=${3:-} why
  if [ -n "$RESULTS_FILL_ABSENT" ]; then
    note "replay-mix $name: the history fill: the build under test has no envoy-dispatch $RESULTS_FILL_SUBCOMMAND, and $RESULTS_HISTORY_FILL_FILE records it absent with its words: $(jq -r .why "$dir/$RESULTS_HISTORY_FILL_FILE")"
    return 0
  fi
  if [ -z "$RESULTS_FILL_STOP" ] && [ "$RESULTS_FILL_EXIT" = 0 ]; then
    note "replay-mix $name: the history fill: envoy-dispatch $RESULTS_FILL_SUBCOMMAND exited 0 at $RESULTS_FILL_ENDED: $(jq -r '.last_line // "its log holds no line"' "$dir/$RESULTS_HISTORY_FILL_FILE")"
    return 0
  fi
  why=$RESULTS_FILL_STOP
  [ -n "$why" ] || why="exited $RESULTS_FILL_EXIT: $(tail -n 5 "$dir/$RESULTS_FILL_LOG" 2>/dev/null | tr '\n' ' ')"
  [ -z "$stop" ] ||
    die "replay-mix $name: the history fill stopped the run before load: envoy-dispatch $RESULTS_FILL_SUBCOMMAND $why (see $dir/$RESULTS_FILL_LOG and $dir/$RESULTS_HISTORY_FILL_FILE)"
  note "replay-mix $name: the history fill: envoy-dispatch $RESULTS_FILL_SUBCOMMAND $why; $RESULTS_HISTORY_FILL_FILE records it (see $dir/$RESULTS_FILL_LOG)"
}

results_fill_window_start() {
  results_fill_start "$1" || note "replay-mix $1: the history fill: envoy-dispatch $RESULTS_FILL_SUBCOMMAND $RESULTS_FILL_STOP"
}

results_fill_window_end() {
  local name=$1 dir=$2
  [ -n "$RESULTS_FILL_AT" ] || return 0
  [ -n "$RESULTS_FILL_STOP" ] || results_fill_wait
  results_fill_record "$name" "$dir"
  results_fill_say "$name" "$dir"
}
