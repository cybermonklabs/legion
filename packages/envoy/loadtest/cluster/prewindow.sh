# shellcheck shell=bash
# prewindow.sh: cluster.sh's background work and its pre-window phase, sourced by cluster.sh, not
# executable: the count of each background loop's owed work at the window's start and end, the
# webhook sender and the pull request subscribers the phase and the window share, and the phase's
# steps 0 to 7 that raise the owed work to --background-multiple before the window. cluster.sh's
# help says what each flag does; the functions here use its globals and its common.sh.

# Step 0's count holds the setup wait on the work the copy left owed, whose bounds are read from
# that work and its first minute's rate, so the runner job's wait is longer than the other counts'
# (BACKGROUND_SECONDS).
BACKGROUND_BEFORE_SECONDS=14400
# The pre-window phase's files in a step, as loadgen judge-input reads them (background_report.go):
# the counts of steps 0 and 2, and phase.json.
BACKGROUND_BEFORE_FILE=background-before.json
BACKGROUND_HELD_FILE=background-held.json
PREWINDOW_FILE=phase.json
# loadgen pr-subscribers' record in a step (replay_pr_subscribers_start), which each webhook sender
# reads, and how many 3 s polls the start waits for it: the job registers every session first.
PR_SUBSCRIBERS_FILE=pr-subscribers.json
PR_SUBSCRIBERS_TRIES=100
# The check states settler's failures in Dispatch's log, which a failed count of the pre-window
# phase prints (replay_settler_log): each line Dispatch's text handler writes at WARN or ERROR whose
# message names check states (internal/dispatch/api/check_states.go's), and among them the failed
# reads of a head's CI record, which leave the issue owed with one more failure; and when the
# phase began (replay_prewindow), the start of the logs it reads.
SETTLER_LOG_RE='level=(WARN|ERROR) msg="[^"]*check states'
SETTLER_CI_READ='msg="dispatch: read the CI record of a head whose check states are owed'
PREWINDOW_SINCE=""

# prewindow_check_opts CMD: the flags of the background work and the webhook sender of replay-mix
# or tenfold (CMD), each refused by name before anything is made.
prewindow_check_opts() {
  local cmd=$1 f
  # The background work (loadgen background): counted at the window's start and end, and with
  # --background-multiple raised by the pre-window phase (replay_prewindow). The pre-window phase's
  # own flags: M, T, step 0's pending target, and the base of a multiple above 1. Step 0's floor
  # (PHASE_EMBED_FLOOR, under the target) is 1,000 rows, or, beside a base, the larger of that and
  # four times P, the pending rows the base's phase added to the embedding queue at multiple 1 for
  # T, which the operator reads from the base measurement's step files (--phase-pending): the base
  # file, background-start.json, holds the queue after that phase and after its raise, never at its
  # step 2, so P cannot be read from it alone.
  PHASE_EMBED_FLOOR=1000
  if [ -n "${OPT[background-multiple]:-}" ]; then
    valid multiple "${OPT[background-multiple]}" || die "$cmd: --background-multiple '${OPT[background-multiple]}' is not a whole number from 1 to 100"
    [ -n "${OPT[phase-duration]:-}" ] ||
      die "$cmd: --background-multiple needs --phase-duration <d>: T, how long the pre-window phase replays the named day's writes"
    valid duration "${OPT[phase-duration]}" || die "$cmd: --phase-duration '${OPT[phase-duration]}' is not a whole number of s, m or h"
    [ -n "${OPT[embed-pending]:-}" ] ||
      die "$cmd: --background-multiple needs --embed-pending <n>: the pending rows step 0 brings the embedding queue down to before it reads each loop's count B"
  else
    for f in phase-duration embed-pending background-base; do
      [ -z "${OPT[$f]:-}" ] || die "$cmd: --$f belongs to --background-multiple: the pre-window phase reads it"
    done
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
    ((4 * OPT[phase-pending] <= PHASE_EMBED_FLOOR)) || PHASE_EMBED_FLOOR=$((4 * OPT[phase-pending]))
  else
    [ -z "${OPT[phase-pending]:-}" ] ||
      die "$cmd: --phase-pending belongs to --background-base: a run with no base keeps step 0's floor of 1,000 rows"
  fi
  if [ -n "${OPT[embed-pending]:-}" ] && { ! [[ ${OPT[embed-pending]} =~ ^[1-9][0-9]{3,8}$ ]] || ((OPT[embed-pending] <= PHASE_EMBED_FLOOR)); }; then
    die "$cmd: --embed-pending '${OPT[embed-pending]}' is not a whole number above $PHASE_EMBED_FLOOR, step 0's floor (1,000 rows, or beside --background-base the larger of that and four times --phase-pending): the raise of the embedding queue needs a standing backlog of that many rows, so that a long T cannot carry the raise, and step 0 reads the queue between that floor and this target"
  fi
  # The webhook sender's rates (loadgen webhook-rates' file), or the words that state the named day
  # holds no delivery; a run that stands for production's load takes one of them (webhook_rates_needed).
  if [ -n "${OPT[webhook-rates]:-}" ]; then
    [ -z "${OPT[webhook-no-record]:-}" ] ||
      die "$cmd: --webhook-rates and --webhook-no-record were both given: the words of --webhook-no-record state that the named day holds no delivery, and --webhook-rates holds its deliveries"
    [ -f "${OPT[webhook-rates]}" ] || die "$cmd: --webhook-rates '${OPT[webhook-rates]}' is not a file"
    jq -e '(.source | type) == "string" and (.deliveries | type) == "array" and (.deliveries | length) > 0' "${OPT[webhook-rates]}" >/dev/null 2>&1 ||
      die "$cmd: --webhook-rates '${OPT[webhook-rates]}' is not loadgen webhook-rates' file of a day's deliveries"
  fi
  [ -z "${OPT[webhook-no-record]:-}" ] || valid words "${OPT[webhook-no-record]}" ||
    die "$cmd: --webhook-no-record '${OPT[webhook-no-record]}' is blank, holds a quote, a backslash, |, & or a control character, or is over 200 characters"
}

# webhook_rates_needed CMD FAKE LOAD WHOSE: the webhook sender is the only producer of what CI verify
# and the intakes work on, so a run with the GitHub fake (FAKE, its latency, empty for none) that
# stands for production's load (LOAD true: tenfold of production's data, and every run of the
# pre-window phase) takes --webhook-rates FILE, the named day's deliveries, or --webhook-no-record
# WHY, the words that state the day holds none; a control or a reduced run may leave both out.
# Either flag beside no fake, whose heads a delivery names, is refused; WHOSE names the run.
webhook_rates_needed() {
  local cmd=$1 fake=$2 load=$3 whose=$4 flag
  if [ -z "$fake" ]; then
    for flag in webhook-rates webhook-no-record; do
      [ -z "${OPT[$flag]:-}" ] ||
        die "$cmd: --$flag is for the deliveries naming the open heads the GitHub fake's run seeded (seeded-heads.json), and $whose names no --github-fake"
    done
    return 0
  fi
  [ "$load" = true ] && [ -z "${OPT[webhook-rates]:-}${OPT[webhook-no-record]:-}" ] || return 0
  die "$cmd: a run with --github-fake that stands for production's load (tenfold of production's data, or the pre-window phase of --background-multiple) needs --webhook-rates FILE, the named day's deliveries to production's listener, or --webhook-no-record WHY, the words that state the day holds none: the webhook sender is the only producer of what CI verify and the intakes work on"
}

# background_multiple_fits CMD COPY WHERE: --background-multiple M is at most COPY, the multiple of
# the copy WHERE names, since the pre-window phase writes each of its items to M replicas of the copy;
# else CMD dies naming both.
background_multiple_fits() {
  [ -z "${OPT[background-multiple]:-}" ] || ((OPT[background-multiple] <= $2)) ||
    die "$1: --background-multiple ${OPT[background-multiple]} is above the copy's multiple $2 ($3): the pre-window phase writes each of its items to that many replicas, and the copy holds $2 of each; nothing was started"
}

# replay_background NAME PHASE: loadgen background -phase PHASE (start or end) -multiple M (the
# run's --background-multiple, else 1) in the runner on the copy's DSN (runner_start -C) and its
# NATS, into <step>/background-PHASE.json: the count of every loop the load test covers, and each
# loop it leaves out, with its reason. At the start it raises nothing: a run of a multiple counts its
# start in the pre-window phase (replay_prewindow). A count that fails is said, and the report finds
# that count missing.
replay_background() {
  local name=$1 phase=$2 job=background-$2-$1 m=${OPT[background-multiple]:-1} rc
  endpoints "$job"
  note "replay-mix $name: counting each background loop's owed work at the window's $phase (loadgen background -phase $phase -multiple $m)"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen background -phase "$phase" -multiple "$m" \
    -out "/work/steps/$name/background-$phase.json" -pg-file "$JOB_SECRETS/pg-url" -nats "nats://${P}nats.$NS.svc:4222"
  rc=$(runner_wait "$job" "$BACKGROUND_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" != 0 ] || return 0
  note "replay-mix $name: loadgen background -phase $phase ended with $rc, so the report has no $phase count; see $RUN_DIR/steps/$name/$job.log"
}

# replay_phase_count NAME PHASE: one count of the pre-window phase of replay-mix NAME, loadgen
# background -phase PHASE -multiple M in the runner on the copy's DSN (runner_start -C, which also
# gives the copy's Dispatch token) and its NATS, into <step>/background-PHASE.json: before (step 0:
# the setup wait that drains the work the copy left owed, through the copy's Dispatch, its api pods
# recorded, then once the embedding queue has come down to --embed-pending, above step 0's floor,
# PHASE_EMBED_FLOOR; it reads the copy's copy.json, since loadgen refuses a multiple above the
# copy's), drain (step 1, through the copy's Dispatch), held (step 2) or start (steps 5 and 6, the
# raise from the before and held files, with phase.json, the phase's T, last write and pods'
# stops). Any exit but 0 stops the run, naming the phase and its log's last lines, which name each
# loop at fault (a refused raise logs what the loop's count counted first), after the check states
# settler's failures in the Dispatch pods' logs (replay_settler_log).
replay_phase_count() {
  local name=$1 phase=$2 job=background-$2-$1 step=/work/steps/$1 rc args=() wait=$BACKGROUND_SECONDS pods=0 d n replicas
  endpoints "$job"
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
    -out "$step/background-$phase.json" -pg-file "$JOB_SECRETS/pg-url" -nats "nats://${P}nats.$NS.svc:4222"
  rc=$(runner_wait "$job" "$wait" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] || {
    replay_settler_log "$name"
    die "replay-mix $name: the pre-window phase stopped at its count at $phase: loadgen background -phase $phase ended with $rc: $(tail -n 5 "$RUN_DIR/steps/$name/$job.log" 2>/dev/null | tr '\n' ' ')(see $RUN_DIR/steps/$name/$job.log)"
  }
}

# replay_settler_log NAME: on standard error, the check states settler's failures (SETTLER_LOG_RE)
# in the logs of replay-mix NAME's live Dispatch pods since its pre-window phase began
# (PREWINDOW_SINCE), each line after kubectl's timestamp and its pod: every Dispatch process runs
# the settler (api.Background.RunCheckStates), the api and rooms pods as the worker's. It prints
# how many of them are failed reads of a head's CI record (SETTLER_CI_READ) and how many are
# others, those reads counted by the first 120 characters of their error (the 10 most common), the
# last 20 of those reads and the last 6 of the others, 40 lines at most; and names each pod whose
# log kubectl could not read.
replay_settler_log() {
  local name=$1 pods pod got lines="" reads others n_reads n_others n err
  pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json "$LIVE_PODS" |
    jq -r '.items[] | select(.metadata.deletionTimestamp == null) | .metadata.name') || {
    note "replay-mix $name: kubectl could not list the Dispatch pods, so their check states settler's failures are not printed"
    return 0
  }
  for pod in $pods; do
    if got=$(kube_read logs "$pod" -c envoy-dispatch --timestamps --since-time="$PREWINDOW_SINCE" | { grep -E -- "$SETTLER_LOG_RE" || true; }); then
      [ -z "$got" ] || lines+=$(awk -v pod="$pod" '{ i = index($0, " "); print substr($0, 1, i) pod substr($0, i) }' <<<"$got")$'\n'
    else
      note "replay-mix $name: kubectl could not read $pod's log, so its check states settler's failures are not printed"
    fi
  done
  reads=$(grep -F -- "$SETTLER_CI_READ" <<<"$lines" | sort -s -k1,1) || true
  others=$(grep -vF -- "$SETTLER_CI_READ" <<<"$lines" | grep . | sort -s -k1,1) || true
  n_reads=$(grep -c . <<<"$reads") || true
  n_others=$(grep -c . <<<"$others") || true
  note "replay-mix $name: the check states settler's failures in the Dispatch pods' logs since the pre-window phase began at $PREWINDOW_SINCE: $n_reads failed reads of a head's CI record and $n_others other lines"
  if ((n_reads > 0)); then
    note "replay-mix $name: those failed reads by the first 120 characters of their error, the 10 most common:"
    while read -r n err; do
      note "replay-mix $name:   $n: $err"
    done < <(awk '{ i = index($0, " error="); if (i) print substr($0, i + 7) }' <<<"$reads" | sed 's/^"//; s/"$//' | cut -c1-120 | sort | uniq -c | sort -rn | awk 'NR <= 10')
    note "replay-mix $name: the last 20 of those failed reads:"
    tail -n 20 <<<"$reads" >&2
  fi
  if ((n_others > 0)); then
    note "replay-mix $name: the last 6 of the other lines:"
    tail -n 6 <<<"$others" >&2
  fi
}

# replay_webhooks_start NAME JOB OUT HOUR DURATION FLAG...: loadgen webhooks as runner job JOB, its
# deliveries signed with the listener's GitHub webhook secret (runner_start -w), posted to the
# listener's GitHub route at the rates of --webhook-rates (in the runner as <step>/webhook-rates.json)
# for HOUR, for DURATION, each naming a head of the copy's seeded-heads.json placed on its replica by
# copy.json, those that owe a merge-state read at the named day's shares of the pull requests
# loadgen pr-subscribers holds (-subscribed, its record in the step; --webhook-rates needs
# --github-fake, under which replay_pr_subscribers_start runs), with FLAG... (-phase-copies M or
# -rate-multiple R), its record at OUT.
replay_webhooks_start() {
  local name=$1 job=$2 out=$3 hour=$4 duration=$5 secrets
  shift 5
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  note "replay-mix $name: starting the webhook sender (loadgen webhooks $*) for $duration at the hour $hour of the named day's deliveries"
  runner_start -w "$secrets" "$job" /work/loadgen webhooks -listener "http://${P}listener.$NS.svc:9020/webhook/github" \
    -secret-file "$secrets/github-webhook-secret" -rates "/work/steps/$name/webhook-rates.json" -heads "$COPY_DIR/seeded-heads.json" \
    -copy "$COPY_DIR/copy.json" -mix "/work/steps/$name/${OPT[mix]##*/}" -subscribed "/work/steps/$name/$PR_SUBSCRIBERS_FILE" -hour "$hour" -duration "$duration" "$@" -out "$out"
}

# replay_pr_subscribers_start NAME: the copy's sessions subscribed to pull request topics for
# replay-mix NAME: loadgen pr-subscribers in the runner pod as the job pr-subscribers-NAME, on the
# listener's token by file (runner_start -C), holding the binary's reading of production's peak of
# subscribed pull requests times --background-multiple (else the copy's multiple) on the seeded
# heads until replay-mix stops it. It waits for the job's record <step>/pr-subscribers.json, which
# the job writes once the listener has taken every session; a job that ends first, or writes none
# within PR_SUBSCRIBERS_TRIES polls, stops the run, naming its log.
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

# replay_phase_stop_pods NAME: step 4 of the pre-window phase: every Dispatch Deployment but
# dispatch-worker (the api and rooms pods) scaled to 0 at once, each of their pods recorded with the
# time its Deployment was scaled and the first poll (each second, for at most 180 s) that found it
# gone, then each scaled back to its replicas and waited on. It prints the pods as a JSON array.
replay_phase_stop_pods() {
  local name=$1 d n now listed pod deadline left=0 pods="" names=()
  local -A replicas=() scaled_at=() gone_at=() owner=()
  while read -r d n; do
    [ "$d" != "$DISPATCH_WORKER" ] || continue
    replicas[$d]=$n
    # shellcheck disable=SC2016 # $l and $d are jq's variables
    listed=$(kube get pods -l "$RUN_LABEL=$RUN,$DEPLOYMENT_LABEL=$d" -o json "$LIVE_PODS" |
      jq -r --arg l "$DEPLOYMENT_LABEL" --arg d "$d" '.items[] | select(.metadata.labels[$l] == $d) | .metadata.name') ||
      die "replay-mix $name: kubectl could not list the pods of deployment $d before step 4"
    for pod in $listed; do names+=("$pod") owner[$pod]=$d; done
  done < <(dispatch_replicas)
  ((${#replicas[@]} > 0)) || die "replay-mix $name: step 4 found no api or rooms Deployment to stop"
  for d in "${!replicas[@]}"; do
    copy_is_ours "deployment $d" ||
      die "replay-mix $name: refusing to stop deployment $d at step 4: the lock does not give this run that deployment (above)"
  done
  note "replay-mix $name: step 4: stopping every api and rooms pod at once (${names[*]})"
  for d in "${!replicas[@]}"; do
    kube scale deployment "$d" --replicas 0 >/dev/null || die "kubectl could not scale deployment $d to 0"
    scaled_at[$d]=$(utc_now)
  done
  deadline=$((EPOCHSECONDS + 180))
  while :; do
    listed=" "
    for d in "${!replicas[@]}"; do
      listed+="$(kube get pods -l "$RUN_LABEL=$RUN,$DEPLOYMENT_LABEL=$d" -o name "$LIVE_PODS" | tr '\n' ' ') " ||
        die "replay-mix $name: kubectl could not list the pods of deployment $d at step 4"
    done
    now=$(utc_now) left=0
    for pod in "${names[@]}"; do
      [ -z "${gone_at[$pod]:-}" ] || continue
      if [[ $listed == *" pod/$pod "* ]]; then left=$((left + 1)); else gone_at[$pod]=$now; fi
    done
    ((left > 0)) || break
    ((EPOCHSECONDS < deadline)) || die "replay-mix $name: step 4: $left api or rooms pods were still there 180 s after their Deployments were scaled to 0"
    sleep 1
  done
  for d in "${!replicas[@]}"; do scale_to "$d" "${replicas[$d]}" "" "$DEPLOYMENT_LABEL=$d"; done
  for pod in "${names[@]}"; do
    pods+=$(jq -nc --arg p "$pod" --arg d "${owner[$pod]}" --arg s "${scaled_at[${owner[$pod]}]}" --arg g "${gone_at[$pod]}" \
      '{pod: $p, deployment: $d, scaled_at: $s, gone_at: $g}')$'\n'
  done
  printf '%s' "$pods" | jq -sc .
}

# replay_prewindow NAME MIXBASE HOUR: the pre-window phase of replay-mix NAME (--background-multiple
# M), the header's steps 0 to 7, before the window. Step 3 replays the mix's writes (the runner's
# <step>/MIXBASE) at HOUR for --phase-duration, M copies of each, and with --webhook-rates sends each
# delivery M times, into <step>/phase/. The Legion daemons' stand-in publishes nothing from step 2,
# the day at multiple 1 with each message M times through step 3, and the run's multiple from step 7
# (stub_legion_publishing). <step>/phase.json keeps M, T, step 0's target, state.json's record of
# the stub embedder's answer time (stub_embed, null where state.json holds none) and each pod step
# 4 stopped. Each step that fails stops the run, naming it.
replay_prewindow() {
  local name=$1 base=$2 hour=$3 m=${OPT[background-multiple]} t=${OPT[phase-duration]}
  local dir=$RUN_DIR/steps/$name step=/work/steps/$name rc seconds worker pods merges=()
  PREWINDOW_SINCE=$(utc_now)
  worker=$(dispatch_replicas | awk -v w="$DISPATCH_WORKER" '$1 == w { print $2 }')
  [ -n "$worker" ] || die "replay-mix $name: the pre-window phase stops $DISPATCH_WORKER, which run $RUN does not have"
  note "replay-mix $name: the pre-window phase at multiple $m, T $t, step 0's target ${OPT[embed-pending]} pending embeddings above its floor of $PHASE_EMBED_FLOOR"
  replay_phase_count "$name" before
  replay_phase_count "$name" drain
  note "replay-mix $name: step 2: holding the Legion daemons' stand-in's publishing and scaling $DISPATCH_WORKER to 0, then counting each loop's R"
  stub_legion_publishing "$name" hold
  scale_to "$DISPATCH_WORKER" 0 "" "$DEPLOYMENT_LABEL=$DISPATCH_WORKER"
  replay_phase_count "$name" held

  # Step 3: the mix's writes, M copies of each at its offset, with the merges driver, the sender and
  # the Legion daemons' stand-in each sending each of its messages M times.
  endpoints "phase-$name"
  [ -z "${OPT[merges-per-day]:-}" ] ||
    merges=(-merges-per-day "${OPT[merges-per-day]}" -merge-heads "$COPY_DIR/seeded-heads.json" -merge-settings "$COPY_DIR/delivery-settings.json" -github-fake "http://${P}github-fake.$NS.svc:9022")
  note "replay-mix $name: step 3: replaying the mix's writes for $t, each $m times (loadgen run -source mix -phase-copies $m)"
  stub_legion_publishing "$name" "phase&copies=$m&for=$t"
  runner_start -C "$JOB_SECRETS" "phase-$name" \
    /work/loadgen run -source mix -allow-foreign -name "$name-phase" -out "$step/phase" -events 0 -requests 0 \
    -mix "$step/$base" -copy "$COPY_DIR/copy.json" -mix-hour "$hour" -rate-multiple 1 -session-multiple 1 \
    "${REPLAY_CREDENTIAL_FLAGS[@]}" \
    -duration "$t" -warmup 0s -grace 20s -rng-seed 1 -phase-copies "$m" -build-commit "$(state .dispatch_commit)" \
    ${merges[@]+"${merges[@]}"} "${ENDPOINTS[@]}"
  [ -z "${OPT[webhook-rates]:-}" ] || replay_webhooks_start "$name" "webhooks-phase-$name" "$step/phase/$WEBHOOKS_FILE" "$hour" "$t" -phase-copies "$m"
  seconds=$(($(duration_seconds "$t") + 20 + RUNNER_RUN_SLACK_SECONDS))
  rc=$(runner_wait "phase-$name" "$seconds" "$dir")
  [ "$rc" = 0 ] || die "replay-mix $name: the pre-window phase stopped at step 3: its loadgen run ended with $rc (see $dir/phase-$name.log)"
  if [ -n "${OPT[webhook-rates]:-}" ]; then
    rc=$(runner_wait "webhooks-phase-$name" "$seconds" "$dir")
    [ "$rc" = 0 ] || die "replay-mix $name: the pre-window phase stopped at step 3: its webhook sender ended with $rc (see $dir/webhooks-phase-$name.log)"
  fi

  pods=$(replay_phase_stop_pods "$name") || exit 1
  # shellcheck disable=SC2016 # $m, $t, $n and $p are jq's variables
  jq --argjson m "$m" --arg t "$t" --argjson n "${OPT[embed-pending]}" --argjson p "$pods" \
    '{multiple: $m, duration: $t, embed_pending: $n, stub_embed: (.stub_embed // null), pods: $p}' "$STATE" >"$dir/$PREWINDOW_FILE" ||
    die "replay-mix $name: could not write $dir/$PREWINDOW_FILE"
  runner_put "$dir/$PREWINDOW_FILE" "$step/$PREWINDOW_FILE"

  replay_phase_count "$name" start
  note "replay-mix $name: step 7: scaling $DISPATCH_WORKER back to $worker and the Legion daemons' stand-in's publishing to the run's multiple, then the window"
  scale_to "$DISPATCH_WORKER" "$worker" "" "$DEPLOYMENT_LABEL=$DISPATCH_WORKER"
  stub_legion_publishing "$name" window
}
