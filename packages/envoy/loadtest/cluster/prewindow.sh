# shellcheck shell=bash

BACKGROUND_BEFORE_SECONDS=14400
BACKGROUND_BEFORE_FILE=background-before.json
BACKGROUND_HELD_FILE=background-held.json
PREWINDOW_FILE=phase.json
PREWINDOW_ROOMS_DIR='phase-rooms'
PREWINDOW_ROOMS_FILE='phase-rooms.json'
PR_SUBSCRIBERS_FILE=pr-subscribers.json
PR_SUBSCRIBERS_TRIES=100
WEBHOOKS_END_SECONDS=120
REPLAY_SENDER_JOB=""
REPLAY_PHASE_JOB=""
SETTLER_LOG_RE='level=(WARN|ERROR) msg="[^"]*check states'
SETTLER_CI_READ='msg="dispatch: read the CI record of a head whose check states are owed'
PREWINDOW_SINCE=""
BACKGROUND_CANCELS=()
PREWINDOW_PROBES_DIR=""
declare -A PREWINDOW_PROBE_PIDS=()
PREWINDOW_CLOCK_QUANTUM_NS=10000000
PREWINDOW_PROBE_SECONDS=1

prewindow_check_opts() {
  local cmd=$1 f schema flag
  PHASE_EMBED_FLOOR=1000 PHASE_EMBED_FLOOR_WHY="a copy of a restored dump, whose raise needs a standing backlog of 1,000 rows"
  if [ -n "${OPT[background-multiple]:-}" ]; then
    valid multiple "${OPT[background-multiple]}" || die "$cmd: --background-multiple '${OPT[background-multiple]}' is not a whole number from 1 to 100"
    [ -n "${OPT[phase-duration]:-}" ] ||
      die "$cmd: --background-multiple needs --phase-duration <d>: T, how long the pre-window phase replays the named day's writes"
    valid duration "${OPT[phase-duration]}" || die "$cmd: --phase-duration '${OPT[phase-duration]}' is not a whole number of s, m or h"
    [ -n "${OPT[embed-pending]:-}" ] ||
      die "$cmd: --background-multiple needs --embed-pending <n>: the pending rows step 0 brings the embedding queue down to before it reads each loop's count B"
  else
    for f in phase-duration embed-pending background-base phase-mix; do
      [ -z "${OPT[$f]:-}" ] || die "$cmd: --$f belongs to --background-multiple: the pre-window phase reads it"
    done
  fi
  if [ -n "${OPT[phase-mix]:-}" ]; then
    [ -f "${OPT[phase-mix]}" ] || die "$cmd: --phase-mix '${OPT[phase-mix]}' is not a file"
    schema=$(mix_schema "${OPT[phase-mix]}")
    [ "$schema" = 1 ] || die "$cmd: --phase-mix '${OPT[phase-mix]}' has schema $schema, not 1: the pre-window phase replays a day's capture"
  elif [ -n "${OPT[background-multiple]:-}" ] && [ "$(mix_schema "${OPT[mix]}")" = 2 ]; then
    die "$cmd: --phase-mix <file> is required beside --background-multiple: --mix '${OPT[mix]}' is a load by agents (schema 2), and the pre-window phase replays a day's capture (schema 1)"
  fi
  if [ -n "${OPT[background-base]:-}" ]; then
    [ "${OPT[background-multiple]}" != 1 ] ||
      die "$cmd: --background-base belongs to a multiple above 1: a run at multiple 1 is its own base"
    [ -f "${OPT[background-base]}" ] || die "$cmd: --background-base '${OPT[background-base]}' is not a file"
    jq -e '.phase == "start" and .multiple == 1 and (.loops | type) == "array"' "${OPT[background-base]}" >/dev/null 2>&1 ||
      die "$cmd: --background-base '${OPT[background-base]}' is not the start counts of a run at multiple 1 (its step's background-start.json)"
    [ -n "${OPT[phase-pending]:-}" ] ||
      die "$cmd: --background-base needs --phase-pending <p>: P, the pending rows the base's phase added to the embedding queue at multiple 1 for T (its background-start.json's embedding_at_raise.pending less its background-held.json's embedding.pending), four times which is step 0's floor; the base file holds the first count and not the second"
    [[ ${OPT[phase-pending]} =~ ^(0|[1-9][0-9]{0,7})$ ]] || die "$cmd: --phase-pending '${OPT[phase-pending]}' is not a whole number of pending rows"
    ((4 * OPT[phase-pending] <= PHASE_EMBED_FLOOR)) ||
      PHASE_EMBED_FLOOR=$((4 * OPT[phase-pending])) PHASE_EMBED_FLOOR_WHY="a copy of a restored dump, whose raise needs a standing backlog of four times --phase-pending ${OPT[phase-pending]}"
  else
    [ -z "${OPT[phase-pending]:-}" ] ||
      die "$cmd: --phase-pending belongs to --background-base: a run with no base keeps step 0's floor of 1,000 rows"
  fi
  if [ -n "${OPT[embed-pending]:-}" ] && { ! [[ ${OPT[embed-pending]} =~ ^[1-9][0-9]{3,8}$ ]] || ((OPT[embed-pending] <= PHASE_EMBED_FLOOR)); }; then
    die "$cmd: --embed-pending '${OPT[embed-pending]}' is not a whole number above $PHASE_EMBED_FLOOR, step 0's floor (1,000 rows, or beside --background-base the larger of that and four times --phase-pending): the raise of the embedding queue needs a standing backlog of that many rows, so that a long T cannot carry the raise, and step 0 reads the queue between that floor and this target"
  fi
  if [ -n "${OPT[webhook-rates]:-}" ]; then
    [ -z "${OPT[webhook-no-record]:-}" ] ||
      die "$cmd: --webhook-rates and --webhook-no-record were both given: the words of --webhook-no-record state why the run sends no delivery, and --webhook-rates holds the deliveries it sends"
    [ -f "${OPT[webhook-rates]}" ] || die "$cmd: --webhook-rates '${OPT[webhook-rates]}' is not a file"
    jq -e '(.source | type) == "string" and (.deliveries | type) == "array" and (.deliveries | length) > 0' "${OPT[webhook-rates]}" >/dev/null 2>&1 ||
      die "$cmd: --webhook-rates '${OPT[webhook-rates]}' is not loadgen webhook-rates' file of a day's deliveries"
  fi
  for flag in webhook-hour webhook-rate-multiple; do
    [ -z "${OPT[$flag]+set}" ] || [ -n "${OPT[webhook-rates]:-}" ] ||
      die "$cmd: --$flag belongs to --webhook-rates, which holds the deliveries it is for"
  done
  [[ -z ${OPT[webhook-hour]+set} || ${OPT[webhook-hour]} =~ ^(peak|[01][0-9]|2[0-3])$ ]] ||
    die "$cmd: --webhook-hour '${OPT[webhook-hour]}' is not peak or a UTC hour (00 to 23)"
  [ -z "${OPT[webhook-rate-multiple]+set}" ] || positive_number "${OPT[webhook-rate-multiple]}" ||
    die "$cmd: --webhook-rate-multiple '${OPT[webhook-rate-multiple]}' is not a number above 0"
  [ -z "${OPT[webhook-no-record]:-}" ] || valid words "${OPT[webhook-no-record]}" ||
    die "$cmd: --webhook-no-record '${OPT[webhook-no-record]}' is blank, holds a quote, a backslash, |, & or a control character, or is over 200 characters"
}

webhook_rates_needed() {
  local cmd=$1 fake=$2 load=$3 whose=$4 flag
  if [ -z "$fake" ]; then
    for flag in webhook-rates webhook-no-record; do
      [ -z "${OPT[$flag]:-}" ] ||
        die "$cmd: --$flag is for the deliveries naming the open heads the GitHub fake's run seeded (seeded-heads.json), and $whose names no --github-fake"
    done
    [ -z "${OPT[background-multiple]:-}" ] ||
      die "$cmd: --background-multiple runs the pre-window phase, which counts and drains the delivery intakes through the durables Dispatch binds for them, and $whose names no --github-fake: with no GitHub App Dispatch binds none of them (delivery.StartIntakes), so steps 0 and 1 could not count them; bring the copy up with --github-fake. Nothing was started"
    return 0
  fi
  [ "$load" = true ] && [ -z "${OPT[webhook-rates]:-}${OPT[webhook-no-record]:-}" ] || return 0
  die "$cmd: a run with --github-fake that stands for production's load (tenfold of production's data, or the pre-window phase of --background-multiple) needs --webhook-rates FILE, the named day's deliveries to production's listener, or --webhook-no-record WHY, the words that state why the run sends none: the webhook sender is the only producer of what CI verify and the intakes work on"
}

background_multiple_fits() {
  [ -z "${OPT[background-multiple]:-}" ] || ((OPT[background-multiple] <= $2)) ||
    die "$1: --background-multiple ${OPT[background-multiple]} is above the copy's multiple $2 ($3): the pre-window phase writes each of its items to that many replicas, and the copy holds $2 of each; nothing was started"
}

background_cancels() {
  local cancels
  cancels=$(state '.github_fake.merge_group_cancels // ""') || die "reading the copy's merge-group cancels from state.json failed"
  BACKGROUND_CANCELS=()
  [ -z "$cancels" ] || BACKGROUND_CANCELS=(-merge-group-cancels "$cancels")
}

replay_background() {
  local name=$1 phase=$2 job=background-$2-$1 m=${OPT[background-multiple]:-1} rc
  endpoints "$job"
  background_cancels
  note "replay-mix $name: counting each background loop's owed work at the window's $phase (loadgen background -phase $phase -multiple $m)"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen background -phase "$phase" -multiple "$m" \
    -out "/work/steps/$name/background-$phase.json" -pg-file "$JOB_SECRETS/pg-url" -nats "nats://${P}nats.$NS.svc:4222" ${BACKGROUND_CANCELS[@]+"${BACKGROUND_CANCELS[@]}"}
  rc=$(runner_wait "$job" "$BACKGROUND_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" != 0 ] || return 0
  note "replay-mix $name: loadgen background -phase $phase ended with $rc, so the report has no $phase count; see $RUN_DIR/steps/$name/$job.log"
}

replay_phase_count() {
  local name=$1 phase=$2 job=background-$2-$1 step=/work/steps/$1 rc args=() wait=$BACKGROUND_SECONDS pods=0 d n replicas
  endpoints "$job"
  background_cancels
  case $phase in
    before)
      replicas=$(dispatch_replicas) || die "replay-mix $name: reading the run's Dispatch Deployments from state.json for step 0 failed"
      while read -r d n; do [ "$d" = "$DISPATCH_WORKER" ] || pods=$((pods + n)); done <<<"$replicas"
      args=(-url "http://${P}dispatch.$NS.svc:8766" -token-file "$JOB_SECRETS/dispatch-token" -copy "$COPY_DIR/copy.json" -api-pods "$pods"
        -embed-pending "${OPT[embed-pending]}" -embed-floor "$PHASE_EMBED_FLOOR")
      wait=$BACKGROUND_BEFORE_SECONDS
      ;;
    drain) args=(-url "http://${P}dispatch.$NS.svc:8766" -token-file "$JOB_SECRETS/dispatch-token") ;;
    start) args=(-before "$step/$BACKGROUND_BEFORE_FILE" -held "$step/$BACKGROUND_HELD_FILE" -phase-record "$step/$PREWINDOW_FILE") ;;
  esac
  note "replay-mix $name: the pre-window phase's count at $phase (loadgen background -phase $phase -multiple ${OPT[background-multiple]})"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen background -phase "$phase" -multiple "${OPT[background-multiple]}" ${args[@]+"${args[@]}"} \
    -out "$step/background-$phase.json" -pg-file "$JOB_SECRETS/pg-url" -nats "nats://${P}nats.$NS.svc:4222" ${BACKGROUND_CANCELS[@]+"${BACKGROUND_CANCELS[@]}"}
  rc=$(runner_wait "$job" "$wait" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] || {
    replay_settler_log "$name"
    die "replay-mix $name: the pre-window phase stopped at its count at $phase: loadgen background -phase $phase ended with $rc: $(log_said 5 "$RUN_DIR/steps/$name/$job.log")(see $RUN_DIR/steps/$name/$job.log)"
  }
}

replay_settler_log() {
  local name=$1 pods pod got lines="" log=$RUN_DIR/logs/settler-$1.log n_reads n_others
  pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json "$LIVE_PODS" |
    jq -r '.items[] | select(.metadata.deletionTimestamp == null) | .metadata.name') || {
    note "replay-mix $name: kubectl could not list the Dispatch pods, so their check states settler's failures are not printed"
    return 0
  }
  for pod in $pods; do
    if got=$(kube_read exec "$pod" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" -timestamps -since-time="$PREWINDOW_SINCE" | { grep -E -- "$SETTLER_LOG_RE" || true; }); then
      [ -z "$got" ] || lines+=$(awk -v pod="$pod" '{ i = index($0, " "); print substr($0, 1, i) pod substr($0, i) }' <<<"$got")$'\n'
    else
      note "replay-mix $name: kubectl could not read $pod's log, so its check states settler's failures are not printed"
    fi
  done
  n_reads=$(grep -cF -- "$SETTLER_CI_READ" <<<"$lines") || true
  n_others=$(grep -vF -- "$SETTLER_CI_READ" <<<"$lines" | grep -c .) || true
  note "replay-mix $name: the check states settler's failures in the Dispatch pods' logs since the pre-window phase began at $PREWINDOW_SINCE: $n_reads failed reads of a head's CI record and $n_others other lines"
  ((n_reads + n_others > 0)) || return 0
  sort -s -k1,1 <<<"$lines" | grep . >"$log" || die "replay-mix $name: writing $log failed"
  note "replay-mix $name: those lines stand in $log of the pod $HOSTNAME; the SQLSTATE codes in them: $(server_log_typed <"$log" | grep -o 'SQLSTATE .*' | sort | uniq -c | awk '{ printf "%s%s %s in %d", (NR > 1 ? ", " : ""), $2, $3, $1 } END { if (!NR) printf "none" }')"
}

replay_webhooks_start() {
  local name=$1 job=$2 out=$3 mix=$4 hour=$5 duration=$6 secrets
  shift 6
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  note "replay-mix $name: starting the webhook sender (loadgen webhooks $*) for at most $duration at the hour $hour of the named day's deliveries"
  REPLAY_SENDER_JOB=$job
  runner_start -w "$secrets" "$job" /work/loadgen webhooks -listener "http://${P}listener.$NS.svc:9020/webhook/github" \
    -secret-file "$secrets/github-webhook-secret" -rates "/work/steps/$name/webhook-rates.json" -heads "$COPY_DIR/seeded-heads.json" \
    -copy "$COPY_DIR/copy.json" -mix "$mix" -subscribed "/work/steps/$name/$PR_SUBSCRIBERS_FILE" -hour "$hour" -duration "$duration" "$@" -out "$out"
}

replay_webhooks_stop() {
  local name=$1 dir=$2 job=webhooks-$1 rc
  if rc=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $rc =~ ^[0-9]+$ ]]; then
    note "replay-mix $name: the webhook sender had ended by itself, with exit $rc, before loadgen run did, so it was sent no SIGTERM and part of the run had no webhooks"
  else
    note "replay-mix $name: loadgen run has ended, so the webhook sender is sent its SIGTERM; it ends once its deliveries in flight have their answers"
    runner_stop "$job" TERM || note "replay-mix $name: stopping the webhook sender returned non-zero; the wait for its end stops it after $WEBHOOKS_END_SECONDS s"
  fi
  rc=$(runner_wait "$job" "$WEBHOOKS_END_SECONDS" "$dir")
  REPLAY_SENDER_JOB=""
  [ "$rc" = 0 ] || note "replay-mix $name: the webhook sender ended with exit $rc, and its record, if it wrote one, says what it sent (see $dir/$job.log)"
}

# What still writes to the copy as the run ends early, whichever of its exits it takes.
replay_writers_cancel() {
  local job=$REPLAY_PHASE_JOB since
  if [ -n "$job" ]; then
    REPLAY_PHASE_JOB=""
    note "the run ends before the replay of its pre-window phase's writes, the runner job $job, which is sent its SIGTERM"
    runner_stop "$job" TERM || note "stopping the phase's replay $job returned non-zero; it ends with the runner pod, or once its phase is over"
    since=$(state ".phase_writes[\"${job#phase-}\"] // empty") || since=""
    [ -z "$since" ] || note "the copy holds the writes that $job has sent since $since (state.json phase_writes), and a step repeated on this copy comes on top of them"
  fi
  job=$REPLAY_SENDER_JOB
  [ -n "$job" ] || return 0
  REPLAY_SENDER_JOB=""
  note "the run ends before its webhook sender, the runner job $job, which is sent its SIGTERM"
  runner_stop "$job" TERM || note "stopping the webhook sender $job returned non-zero; it ends with the runner pod, or once its longest time is over"
}

replay_pr_subscribers_start() {
  local name=$1 job=pr-subscribers-$1 try rc="" multiple_flag=()
  [ -z "${OPT[background-multiple]:-}" ] || multiple_flag=(-multiple "${OPT[background-multiple]}")
  endpoints "$job"
  note "replay-mix $name: subscribing the copy's sessions to production's peak of subscribed pull requests on the seeded heads (loadgen pr-subscribers${multiple_flag[*]:+ ${multiple_flag[*]}})"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen pr-subscribers -listener "http://${P}listener.$NS.svc:9020" \
    -listener-token-file "$JOB_SECRETS/listener-token" -nats "nats://${P}nats.$NS.svc:4222" -heads "$COPY_DIR/seeded-heads.json" \
    -copy "$COPY_DIR/copy.json" ${multiple_flag[@]+"${multiple_flag[@]}"} -out "/work/steps/$name/$PR_SUBSCRIBERS_FILE"
  for ((try = 0; try < PR_SUBSCRIBERS_TRIES; try++)); do
    if kube_read exec "$RUNNER_POD" -c runner -- test -s "/work/steps/$name/$PR_SUBSCRIBERS_FILE" >/dev/null 2>&1; then
      note "replay-mix $name: loadgen pr-subscribers holds its sessions ($RUN_DIR/steps/$name/$PR_SUBSCRIBERS_FILE once collected)"
      return 0
    fi
    if rc=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $rc =~ ^[0-9]+$ ]]; then
      break
    fi
    rc=""
    sleep 3
  done
  die "replay-mix $name: loadgen pr-subscribers wrote no record of its sessions${rc:+ and ended with $rc}, so no pull request is subscribed; its log is /work/logs/$job.log in the runner pod"
}

prewindow_uptime_ns() {
  [[ $1 =~ ^([0-9]+)\.([0-9]{2})$ ]] || return 1
  printf '%s\n' "$(((946684800 + 10#${BASH_REMATCH[1]}) * 1000000000 + 10#${BASH_REMATCH[2]} * PREWINDOW_CLOCK_QUANTUM_NS))"
}

prewindow_clock_ns() {
  local uptime rest
  read -r uptime rest </proc/uptime || return 1
  prewindow_uptime_ns "$uptime"
}

prewindow_clock_at() {
  local ns
  ns=$(prewindow_clock_ns) || return 1
  printf '%(%Y-%m-%dT%H:%M:%S)T.%09dZ\n' "$((ns / 1000000000))" "$((ns % 1000000000))"
}

prewindow_probe_loop() (
  local domain=$1 pod=$2 container=$3 socket=$4 parent=$5 dir=$PREWINDOW_PROBES_DIR
  local probe_pid="" read_fd="" write_fd="" control_fd="" before after answer err events json broken final="" probe_flag=-socket
  trap - EXIT
  trap 'exit 143' HUP INT TERM
  trap '' PIPE
  [[ $socket != http://* && $socket != https://* ]] || probe_flag=-url
  # shellcheck disable=SC2016 # expanded when the sampler exits
  trap '[ -z "$write_fd" ] || exec {write_fd}>&-; [ -z "$read_fd" ] || exec {read_fd}<&-; if [ -n "$probe_pid" ]; then kill -KILL "$probe_pid" 2>/dev/null || true; wait "$probe_pid" 2>/dev/null || true; fi' EXIT
  exec {control_fd}<>"$dir/$domain.control"
  coproc PREWINDOW_PROBE {
    IFS= read -r -u "$control_fd" || exit 1
    exec kubectl -n "$NS" exec -i "$pod" -c "$container" -- /work/loadgen phase-probe "$probe_flag" "$socket"
  }
  probe_pid=$!
  exec {read_fd}<&"${PREWINDOW_PROBE[0]}" {write_fd}>&"${PREWINDOW_PROBE[1]}"
  printf '\n' >&"$control_fd"
  while kill -0 "$parent" 2>/dev/null; do
    [ ! -f "$dir/$domain.stop" ] || final=1
    before=$(prewindow_clock_ns) || before=""
    answer="" err="" events=0 broken=""
    # shellcheck disable=SC2071 # uint64 values can exceed Bash's signed integer range.
    if ! { printf '\n' >&"$write_fd"; } 2>/dev/null; then
      err="probe request stream closed" broken=1
    elif ! IFS= read -r -t 5 -u "$read_fd" answer; then
      err="probe answer not received" broken=1
    elif [[ $answer =~ ^(0|[1-9][0-9]*)$ ]] &&
      { ((${#answer} < 20)) || { ((${#answer} == 20)) && [[ $answer < 18446744073709551615 || $answer == 18446744073709551615 ]]; }; }; then
      events=$answer
    else
      err=${answer:-empty probe answer}
    fi
    after=$(prewindow_clock_ns) || after=""
    if [ -z "$before" ] || [ -z "$after" ]; then err="${err:+$err; }coordinator clock unavailable"; fi
    # shellcheck disable=SC2016 # jq expands these variables
    json=$(jq -nc --arg b "$before" --arg a "$after" --rawfile e <(printf '%s' "$err") '{before_ns: $b, after_ns: $a} + (if $e == "" then {} else {error: $e} end)')
    printf '%s,"events":%s}\n' "${json%\}}" "$events" >>"$dir/$domain.samples"
    if [ -n "$final" ] || [ -n "$broken" ]; then break; fi
    IFS= read -r -t "$PREWINDOW_PROBE_SECONDS" -u "$control_fd" answer || true
  done
)

prewindow_probe_start() {
  local domain=$1 pod=$2 container=$3 socket=$4 dir=$PREWINDOW_PROBES_DIR
  mkdir -p -- "$dir"
  if [[ $socket != http://* && $socket != https://* ]]; then
    copy_exec "$pod" "$container" "the phase receipt probe's pod $pod" rm -f -- "$socket" "$socket.final" ||
      die "could not remove a stale phase receipt probe in pod $pod"
  fi
  rm -f -- "$dir/$domain.control" "$dir/$domain.stop" "$dir/$domain.ended"
  mkfifo -- "$dir/$domain.control"
  : >"$dir/$domain.samples"
  # shellcheck disable=SC2016 # jq expands this variable
  jq -nc --arg s "coordinator probes of pod $pod container $container socket $socket" '$s' >"$dir/$domain.source"
  prewindow_probe_loop "$domain" "$pod" "$container" "$socket" "$$" </dev/null >/dev/null 2>"$dir/$domain.log" &
  PREWINDOW_PROBE_PIDS[$domain]=$!
}

prewindow_probe_ended() {
  local domain=$1
  [ -n "${PREWINDOW_PROBE_PIDS[$domain]:-}" ] || return 0
  prewindow_clock_ns >"$PREWINDOW_PROBES_DIR/$domain.ended"
}

prewindow_probe_finish() {
  local domain=$1 pid=${PREWINDOW_PROBE_PIDS[$1]:-} control_fd
  [ -n "$pid" ] || return 0
  : >"$PREWINDOW_PROBES_DIR/$domain.stop"
  exec {control_fd}<>"$PREWINDOW_PROBES_DIR/$domain.control"
  printf '\n' >&"$control_fd"
  exec {control_fd}>&-
  wait "$pid" || note "the phase receipt sampler $domain exited without a terminal sample"
  unset 'PREWINDOW_PROBE_PIDS[$domain]'
}

prewindow_probe_drive_ended() {
  [ -n "${PREWINDOW_PROBE_PIDS[rooms]:-}" ] || return 0
  prewindow_probe_ended rooms
  prewindow_probe_finish rooms
}

prewindow_probe_abort() {
  local domain pid
  for domain in "${!PREWINDOW_PROBE_PIDS[@]}"; do
    pid=${PREWINDOW_PROBE_PIDS[$domain]}
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    unset 'PREWINDOW_PROBE_PIDS[$domain]'
  done
}

prewindow_probe_records() {
  local domain comma="" sample sep ended source
  printf '{'
  for domain in run webhooks rooms legion; do
    [ -f "$PREWINDOW_PROBES_DIR/$domain.samples" ] || continue
    source=$(<"$PREWINDOW_PROBES_DIR/$domain.source")
    printf '%s"%s":{"source":%s,"samples":[' "$comma" "$domain" "$source"
    sep=""
    while IFS= read -r sample; do
      printf '%s%s' "$sep" "$sample"
      sep=,
    done <"$PREWINDOW_PROBES_DIR/$domain.samples"
    printf ']'
    if [ -s "$PREWINDOW_PROBES_DIR/$domain.ended" ]; then
      ended=$(<"$PREWINDOW_PROBES_DIR/$domain.ended")
      printf ',"ended_after_ns":"%s"' "$ended"
    fi
    printf '}'
    comma=,
  done
  printf '}\n'
}

replay_phase_stop_pods() {
  local name=$1 d n now listed pod uid deadline read_started cutoff="" left=0 pods="" names=() uids=()
  local -A replicas=() scaled_at=() last_present_at=() gone_at=() owner=() pod_name=()
  while read -r d n; do
    [ "$d" != "$DISPATCH_WORKER" ] || continue
    replicas[$d]=$n
    read_started=$(prewindow_clock_at) || die "replay-mix $name: could not stamp the pre-scale pod API read"
    # shellcheck disable=SC2016 # $l and $d are jq's variables
    listed=$(kube get pods -l "$RUN_LABEL=$RUN,$DEPLOYMENT_LABEL=$d" -o json |
      jq -r --arg l "$DEPLOYMENT_LABEL" --arg d "$d" '.items[] | select(.metadata.labels[$l] == $d) | [.metadata.name, .metadata.uid] | @tsv') ||
      die "replay-mix $name: kubectl could not list the pods of deployment $d before step 4"
    while IFS=$'\t' read -r pod uid; do
      [ -n "$pod" ] || continue
      if ! valid pod "$pod" || ! valid uid "$uid"; then
        die "replay-mix $name: deployment $d listed pod '$pod' without a valid pod name and UID before step 4; nothing was scaled"
      fi
      names+=("$pod") uids+=("$uid") owner[$uid]=$d pod_name[$uid]=$pod last_present_at[$uid]=$read_started
    done <<<"$listed"
  done < <(dispatch_replicas)
  ((${#replicas[@]} > 0)) || die "replay-mix $name: step 4 found no api or rooms Deployment to stop"
  for d in "${!replicas[@]}"; do
    copy_is_ours "deployment $d" ||
      die "replay-mix $name: refusing to stop deployment $d at step 4: the lock does not give this run that deployment (above)"
  done
  note "replay-mix $name: step 4: stopping every api and rooms pod at once (${names[*]})"
  for d in "${!replicas[@]}"; do
    scaled_at[$d]=$(prewindow_clock_at)
    [ -n "$cutoff" ] || cutoff=${scaled_at[$d]}
    kube scale deployment "$d" --replicas 0 >/dev/null || die "kubectl could not scale deployment $d to 0"
  done
  deadline=$((EPOCHSECONDS + 180))
  while :; do
    read_started=$(prewindow_clock_at) || die "replay-mix $name: could not stamp step 4's pod API read"
    listed=" "
    for d in "${!replicas[@]}"; do
      uid=$(kube get pods -l "$RUN_LABEL=$RUN,$DEPLOYMENT_LABEL=$d" -o json |
        jq -r '.items[].metadata.uid | if type == "string" and length > 0 then . else error("pod holds no UID") end') ||
        die "replay-mix $name: kubectl could not list the pod UIDs of deployment $d at step 4"
      listed+="${uid//$'\n'/ } "
    done
    now=$(prewindow_clock_at) left=0
    for uid in "${uids[@]}"; do
      [ -z "${gone_at[$uid]:-}" ] || continue
      if [[ $listed == *" $uid "* ]]; then
        last_present_at[$uid]=$read_started
        left=$((left + 1))
      else
        gone_at[$uid]=$now
      fi
    done
    ((left > 0)) || break
    ((EPOCHSECONDS < deadline)) || die "replay-mix $name: step 4: $left api or rooms pods were still there 180 s after their Deployments were scaled to 0"
    sleep 1
  done
  for d in "${!replicas[@]}"; do scale_to "$d" "${replicas[$d]}" "" "$DEPLOYMENT_LABEL=$d"; done
  for uid in "${uids[@]}"; do
    # shellcheck disable=SC2016 # jq expands these variables
    pods+=$(jq -nc --arg p "${pod_name[$uid]}" --arg u "$uid" --arg d "${owner[$uid]}" \
      --arg s "${scaled_at[${owner[$uid]}]}" --arg p_at "${last_present_at[$uid]}" --arg g "${gone_at[$uid]}" \
      '{pod: $p, uid: $u, deployment: $d, scaled_at: $s, last_present_at: $p_at, gone_at: $g}')$'\n'
  done
  # shellcheck disable=SC2016 # jq expands these variables
  printf '%s' "$pods" | jq -sc --arg cutoff "$cutoff" '{cutoff: $cutoff, pods: .}'
}

prewindow_rooms_lists() {
  local name=$1 m=$2 dir=$3 job=phase-rooms-$1 step=/work/steps/$1 rc list
  endpoints "$job"
  note "replay-mix $name: listing the copy's documents the open-documents drive holds (loadgen open-docs-lists -multiple $m)"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen open-docs-lists -multiple "$m" -pg-file "$JOB_SECRETS/pg-url" -out "$step/$PREWINDOW_ROOMS_DIR"
  rc=$(runner_wait "$job" "$BACKGROUND_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] || {
    note "replay-mix $name: loadgen open-docs-lists ended with $rc (see $RUN_DIR/steps/$name/$job.log)"
    return 1
  }
  for list in docs fallback; do
    kube_read exec "$RUNNER_POD" -c runner -- cat "$step/$PREWINDOW_ROOMS_DIR/$list.txt" >"$dir/$list.txt" || {
      note "replay-mix $name: copying $step/$PREWINDOW_ROOMS_DIR/$list.txt back from the runner failed"
      return 1
    }
  done
  note "replay-mix $name: the copy holds $(wc -l <"$dir/docs.txt") documents near the reading's sizes and lists $(wc -l <"$dir/fallback.txt") that hold a mention or an ask block"
}

prewindow_rooms_start() {
  local name=$1 m=$2 t=$3 dir=$RUN_DIR/steps/$1/$PREWINDOW_ROOMS_DIR warmup duration token secrets
  PREWINDOW_EXIT=$(trap -p EXIT)
  # shellcheck disable=SC2016 # expanded as the trap runs
  trap 'drive_at_exit; prewindow_probe_abort; [ -z "$PREWINDOW_EXIT" ] || { eval "set -- $PREWINDOW_EXIT"; eval "$3"; }' EXIT
  mkdir -p -- "$dir" && prewindow_rooms_lists "$name" "$m" "$dir" || return 1
  warmup=$(duration_seconds "$DRIVE_BESIDE_WARMUP")
  duration=$((REPLAY_LISTS_SECONDS + $(duration_seconds "$t") + 20 + RUNNER_RUN_SLACK_SECONDS + DRIVE_BESIDE_EXTRA_SECONDS))
  drive_create "$dir" $((warmup + duration + DRIVE_DEADLINE_SLACK_SECONDS)) || return 1
  drive_put "$LOADGEN" /work/loadgen && drive_exec chmod 755 /work/loadgen &&
    drive_put "$dir/docs.txt" /work/phase-rooms-docs.txt && drive_put "$dir/fallback.txt" /work/phase-rooms-fallback.txt || return 1
  secrets=$RUNNER_SECRETS/drive.$(random_hex 8)
  token=$(state .secrets.dispatch_token) || token=""
  valid hex "$token" || {
    note "$STATE holds no Dispatch agent token of the copy's shape"
    return 1
  }
  prewindow_probe_start rooms "$DRIVE_POD" drive /work/phase-rooms.sock
  drive_exec -i sh -c "$DRIVE_START" sh "$secrets" /work/loadgen open-docs -url "http://${P}dispatch.$NS.svc:8766" \
    -multiple "$m" -docs /work/phase-rooms-docs.txt -fallback /work/phase-rooms-fallback.txt \
    -token-file "$secrets/dispatch-token" -warmup "$DRIVE_BESIDE_WARMUP" -duration "${duration}s" -updates-per-minute 1 -out /work/out -phase-probe /work/phase-rooms.sock <<<"$token" || {
    note "replay-mix $name: the open-documents drive was not started in its pod $DRIVE_POD"
    return 1
  }
  note "replay-mix $name: step 3: loadgen open-docs holds $m × the documents of the reading it carries open on the copy's documents, by the reading's sizes where the copy holds them and else from those that hold a mention or an ask block, each socket typing an update a minute, until step 4 has stopped the api and rooms pods; the writes wait until every socket has synced"
  drive_wait_holding "$name" $((warmup + DRIVE_HOLD_MARGIN_SECONDS))
}

prewindow_rooms_end() {
  local name=$1 step=$2 dir=$DRIVE_DIR pod=$DRIVE_POD held
  held=$(drive_state)
  drive_finish "$name" 0 term
  case $held in
    holding) ;;
    gone)
      note "replay-mix $name: the open-documents drive's pod $pod was gone as step 4 ended"
      return 1
      ;;
    "ended "*)
      note "replay-mix $name: the open-documents drive had ended with exit status ${held#ended } as step 4 ended, before its SIGTERM"
      return 1
      ;;
    *)
      note "replay-mix $name: the open-documents drive's status did not confirm it was holding as step 4 ended (pod $pod, status '${held:-unknown}')"
      return 1
      ;;
  esac
  [ "$DRIVE_RC" = 0 ] || {
    note "replay-mix $name: the open-documents drive ended with exit status $DRIVE_RC after its SIGTERM"
    return 1
  }
  [ -f "$dir/open-docs.json" ] || {
    note "replay-mix $name: the open-documents drive left no report, $dir/open-docs.json"
    return 1
  }
  runner_put "$dir/open-docs.json" "$step/$PREWINDOW_ROOMS_FILE"
}

replay_prewindow() {
  local name=$1 mix=$2 hour=$3 source=$4 m=${OPT[background-multiple]} t=${OPT[phase-duration]}
  local dir=$RUN_DIR/steps/$name step=/work/steps/$name rc seconds worker phase phase_mix merges=() phase_parts=()
  PREWINDOW_SINCE=$(utc_now)
  [ "$source" != seed ] || PHASE_EMBED_FLOOR=0 PHASE_EMBED_FLOOR_WHY="a seed copy, embedded before the copy"
  worker=$(dispatch_replicas | awk -v w="$DISPATCH_WORKER" '$1 == w { print $2 }')
  [ -n "$worker" ] || die "replay-mix $name: the pre-window phase stops $DISPATCH_WORKER, which run $RUN does not have"
  note "replay-mix $name: the pre-window phase at multiple $m, T $t, step 0's target ${OPT[embed-pending]} pending embeddings above its floor of $PHASE_EMBED_FLOOR: $PHASE_EMBED_FLOOR_WHY"
  replay_phase_count "$name" before
  replay_phase_count "$name" drain
  note "replay-mix $name: step 2: holding the Legion daemons' stand-in's publishing and scaling $DISPATCH_WORKER to 0, then counting each loop's R"
  stub_legion_publishing "$name" hold
  scale_to "$DISPATCH_WORKER" 0 "" "$DEPLOYMENT_LABEL=$DISPATCH_WORKER"
  replay_phase_count "$name" held

  endpoints "phase-$name"
  [ -z "${OPT[merges-per-day]:-}" ] ||
    merges=(-merges-per-day "${OPT[merges-per-day]}" -merge-heads "$COPY_DIR/seeded-heads.json" -merge-settings "$COPY_DIR/delivery-settings.json" -github-fake "http://${P}github-fake.$NS.svc:9022")
  [ -z "${OPT[webhook-rates]:-}" ] || phase_parts=(-step-parts webhooks)
  note "replay-mix $name: step 3: replaying the mix's writes for $t, each $m times (loadgen run -source mix -phase-copies $m)"
  REPLAY_PHASE_JOB=phase-$name
  runner_start -C "$JOB_SECRETS" "phase-$name" \
    /work/loadgen run -source mix -allow-foreign -name "$name-phase" -out "$step/phase" -events 0 -requests 0 \
    -mix "$mix" -copy "$COPY_DIR/copy.json" -mix-hour "$hour" -rate-multiple 1 \
    "${REPLAY_PHASE_SESSION_FLAGS[@]}" "${REPLAY_CREDENTIAL_FLAGS[@]}" \
    -duration "$t" -warmup 0s -grace 20s -rng-seed 1 -phase-copies "$m" -build-commit "$(state .dispatch_commit)" -harness-commit "${LOADTEST_CLUSTER_COMMIT:-}" \
    ${phase_parts[@]+"${phase_parts[@]}"} ${merges[@]+"${merges[@]}"} "${ENDPOINTS[@]}"
  replay_lists_wait "$name" "$dir" "$name/phase" "phase-$name" || {
    rc=$(runner_wait "phase-$name" 0 "$dir") || rc="no exit status"
    REPLAY_PHASE_JOB=""
    die "replay-mix $name: the pre-window phase stopped at step 3: its loadgen run ended with $rc before its load began (see $dir/phase-$name.log)"
  }
  # shellcheck disable=SC2016 # $n and $t are jq's variables
  state_set '.phase_writes[$n] = $t' --arg n "$name" --arg t "$(hold_at "$REPLAY_LOAD_S")"
  stub_legion_publishing "$name" "phase&copies=$m&for=$t"
  [ -z "${OPT[webhook-rates]:-}" ] ||
    replay_webhooks_start "$name" "webhooks-phase-$name" "$step/phase/$WEBHOOKS_FILE" "$mix" "${OPT[webhook-hour]:-$hour}" "$t" -phase-copies "$m"
  seconds=$(($(duration_seconds "$t") + 20 + RUNNER_RUN_SLACK_SECONDS))
  rc=$(runner_wait "phase-$name" "$seconds" "$dir") || rc=""
  [ -z "$rc" ] || REPLAY_PHASE_JOB=""
  [ "$rc" = 0 ] || die "replay-mix $name: the pre-window phase stopped at step 3: its loadgen run ended with ${rc:-no exit status} (see $dir/phase-$name.log)"
  if [ -n "${OPT[webhook-rates]:-}" ]; then
    rc=$(runner_wait "webhooks-phase-$name" "$seconds" "$dir")
    REPLAY_SENDER_JOB=""
    [ "$rc" = 0 ] || die "replay-mix $name: the pre-window phase stopped at step 3: its webhook sender ended with $rc (see $dir/webhooks-phase-$name.log)"
  fi
  stub_legion_publishing "$name" hold

  note "replay-mix $name: the pre-window phase runs no step 4: no open-documents drive holds the copy's documents, no api or rooms pod is stopped and no sender is probed for receipts"
  phase_mix=${OPT[phase-mix]:-${OPT[mix]}}
  # shellcheck disable=SC2016 # jq expands these variables
  phase=$(jq -c --argjson m "$m" --arg t "$t" --arg mix "${phase_mix##*/}" --arg mix_sha "$(sha256_of "$phase_mix")" --argjson n "${OPT[embed-pending]}" --argjson f "$PHASE_EMBED_FLOOR" --arg w "$PHASE_EMBED_FLOOR_WHY" \
    '{multiple: $m, duration: $t, embed_pending: $n, embed_floor: $f, embed_floor_why: $w, stub_embed: (.stub_embed // null), pods: [],
      mix: {file: $mix, sha256: $mix_sha}}' "$STATE") ||
    die "replay-mix $name: could not assemble $dir/$PREWINDOW_FILE"
  printf '%s\n' "$phase" >"$dir/$PREWINDOW_FILE" || die "replay-mix $name: could not write $dir/$PREWINDOW_FILE"
  runner_put "$dir/$PREWINDOW_FILE" "$step/$PREWINDOW_FILE"

  replay_phase_count "$name" start
  note "replay-mix $name: step 7: scaling $DISPATCH_WORKER back to $worker and the Legion daemons' stand-in's publishing to the run's multiple, then the window"
  scale_to "$DISPATCH_WORKER" "$worker" "" "$DEPLOYMENT_LABEL=$DISPATCH_WORKER"
  stub_legion_publishing "$name" window
}
