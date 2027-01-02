# shellcheck shell=bash

FAILOVER_STEP=failover FAILOVER_ASK_SECONDS=2
FAILOVER_LEAD_DEFAULT=3m FAILOVER_TAIL_DEFAULT=2m FAILOVER_WAIT_DEFAULT=15m
FAILOVER_REGIONAL_SECONDS=3600
FAILOVER_MATCH_SECONDS=7200
FAILOVER_EXIT_FAILED=3 FAILOVER_EXIT_NOT_JUDGED=4
FAILOVER_WORKERS=2
FAILOVER_FILES=(failover.json failover.md failover.log operation.txt acknowledged.jsonl.gz unacknowledged.jsonl.gz people.jsonl.gz failover-run.log.gz)

cmd_failover() {
  local inst part control delete_after reuse f total mean
  scratch_shape_split "$@"
  dispatch_env_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  graph_bound_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  flag_differs_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  parse "$UP_VALUE_FLAGS instance earlier-part earlier-instance delete-after tool-configmap tool-key scratch-sql-image reuse-copy private-projects failover-lead failover-tail failover-wait harness-commit intake-merge intake-requirement production-flags $SQL_PROXY_FLAGS $REPLAY_MIX_VALUE_FLAGS" \
    "$UP_BOOLEAN_FLAGS make-regional drop-neighbours keep-earlier" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  inst=${OPT[instance]:-} part=${OPT[earlier-part]:-} control=${OPT[earlier-instance]:-} delete_after=${OPT[delete-after]:-} reuse=${OPT[reuse-copy]:-}
  scratch_target_opts failover
  scratch_tool_opts failover
  production_flags_opts failover optional
  for f in ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"}; do
    [[ $f != --* || $f == --flag ]] || die "failover: takes no $f: of the instance it sets the database flags of --flag alone; cluster.sh instance sets the rest before the run"
  done
  if ((${#SHAPE_ARGS[@]} > 0)); then
    [ -n "$PRODUCTION_FLAGS_FILE" ] || die "failover: --flag needs --production-flags FILE: with it the run reads each flag back from the server before the load"
    scratch_shape_check failover set "${SHAPE_ARGS[@]}"
  fi
  sql_proxy_opts failover
  [ "$SQL_PROXY" != null ] ||
    die "failover: --sql-proxy-image, --sql-proxy-service-account and --sql-proxy-admin-address are required: the servers and the load reach the instance through the Auth Proxy, as production's servers do"
  [ -n "$inst" ] || die "failover: --instance NAME is required: the full name of the scratch instance that holds the copy, which fails over"
  [ -n "$part$control" ] ||
    die "failover: --earlier-part PART or --earlier-instance NAME is required: the part of the name of the clone made before the load, or the standing instance that --instance was cloned from, where the control must find no later write"
  [ -z "$control" ] || for f in earlier-part delete-after keep-earlier; do
    [ -z "${OPT[$f]:-}" ] || die "failover: takes no --$f beside --earlier-instance: no clone is made, and $control is never deleted"
  done
  [ "$control" != "$inst" ] || die "failover: --earlier-instance $control is the instance that fails over, which will hold the run's writes"
  [ -n "$control$delete_after" ] ||
    die "failover: --delete-after <time> is required: when the deployment's sweeper deletes that clone (UTC YYYY-MM-DDTHH:MM:SSZ, at most $SCRATCH_DELETE_AFTER_MAX_HOURS hours ahead)"
  if [ -z "$control" ]; then
    scratch_sql_check failover clone "$inst" "$part" "$delete_after"
  else
    for f in "$inst" "$control"; do scratch_sql_check failover start "$f"; done
  fi
  [ -f "$reuse" ] || die "failover: --reuse-copy '$reuse' is not a file: the copy.json of the copy that the instance holds"
  private_projects_check failover
  public_projects_check failover "${OPT[public-projects]:-}" "$reuse" "$inst"
  file_search_fits failover "$(given_settings)" "$reuse"
  [ -n "${OPT[legion-sample]:-}" ] ||
    die "failover: --legion-sample FILE is required: its replay of production's day runs the Legion daemons' stand-in on that day's whole read lines"
  valid commit "${OPT[harness-commit]:-}" ||
    die "failover: --harness-commit '${OPT[harness-commit]:-}' is not a full 40-hex commit sha: the commit of this harness, which the result names"
  [ "${OPT[intake-merge]:-}" = none ] || valid commit "${OPT[intake-merge]:-}" ||
    die "failover: --intake-merge '${OPT[intake-merge]:-}' is neither none nor a full 40-hex commit sha: the merge that gives the servers the requirement of --intake-requirement, or none where they do not hold it"
  [ -n "${OPT[intake-requirement]:-}" ] ||
    die "failover: --intake-requirement TEXT is required: the requirement that no GitHub event of the delivery intake is lost in a failover, in the words that the result names it with"
  [[ "${OPT[layout]:-} ${OPT[api-replicas]:-} ${OPT[worker-replicas]:-}" =~ ^split\ [1-9]\ $FAILOVER_WORKERS$ ]] ||
    die "failover: --layout split --api-replicas 1 to 9 --worker-replicas $FAILOVER_WORKERS is required: the run measures the return of each of its web servers, beside $FAILOVER_WORKERS workers"
  replay_mix_check_opts failover
  webhook_rates_needed failover "${OPT[github-fake]:-}" true "the run"
  for f in kill-at rollout-at drain-at fleet rollback-after-ddl; do
    [ -z "${OPT[$f]:-}" ] || die "failover: takes no --$f: the failover is the run's one disturbance"
  done
  if [ -n "${OPT[schedule]:-}" ]; then
    mean=$(jq '.factors | add / length' "${OPT[schedule]}") && jq -en --argjson mean "$mean" '$mean - 1 | fabs < 1e-9' >/dev/null ||
      die "failover: the factors of --schedule '${OPT[schedule]}' have the mean ${mean:-unknown} and not 1, so its hour would not hold --rate-multiple's load"
    [ "$(duration_seconds "${OPT[duration]}")" = 3600 ] ||
      die "failover: --schedule takes a --duration of 60m, the whole hour of its factors, and not ${OPT[duration]}"
  fi
  [ -z "${OPT[probe]:-}" ] || die "failover: takes no --probe: the access probe's writes are not in the journal"
  : "${OPT[failover-lead]:=$FAILOVER_LEAD_DEFAULT}" "${OPT[failover-tail]:=$FAILOVER_TAIL_DEFAULT}" "${OPT[failover-wait]:=$FAILOVER_WAIT_DEFAULT}"
  total=0
  for f in lead tail wait; do
    valid duration "${OPT[failover-$f]}" || die "failover: --failover-$f '${OPT[failover-$f]}' is not a whole number of s, m or h"
    total=$((total + $(duration_seconds "${OPT[failover-$f]}")))
  done
  (($(duration_seconds "${OPT[duration]}") >= total)) ||
    die "failover: --duration ${OPT[duration]} is under --failover-lead, --failover-wait and --failover-tail together ($total s), so the load could end before the servers serve again"
  hub_claim_inputs
  hub_claim_size
  HUB_CLAIM_GI=$HUB_NEED_GI HUB_CLAIM_WHY="; $HUB_NEED_WORDS"
  scratch_free failover
  scratch_up_check
  RUN="" RUN_TAKEN="" SCRATCH_DELETE="" SCRATCH_DELETE_WHAT="the clone made before the load" SCRATCH_DELETE_AFTER=$delete_after
  OPT[keep-instance]=${OPT[keep-earlier]:-}
  trap scratch_delete_exit EXIT
  exit_on_signal
  failover_run "$inst" "$part" "$control" "$delete_after" "$reuse"
}

failover_run() {
  local inst=$1 part=$2 control=$3 delete_after=$4 reuse=$5 file verdict=""
  if [ -n "${OPT[make-regional]:-}" ]; then
    note "failover: making $inst regional (--make-regional), for at most $FAILOVER_REGIONAL_SECONDS s: Cloud SQL copies the whole disk to the standby's zone"
    SCRATCH_SQL_WAIT_SECONDS=$FAILOVER_REGIONAL_SECONDS scratch_sql_run set "$inst" --regional ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"} --insights
  else
    scratch_sql_run start "$inst"
  fi
  file=$SCRATCH_SQL_DIR/instance-$inst.json
  [ "$(jq -r .availabilityType "$file")" = REGIONAL ] ||
    die "failover: the tool answers that $inst is $(jq -r .availabilityType "$file"), so it has no standby to fail over to; give --make-regional to make it regional first"
  scratch_log_flags "$inst"
  if [ -z "${OPT[make-regional]:-}" ]; then
    scratch_sql_run set "$inst" ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"} --insights
    scratch_log_flags "$inst"
  fi
  scratch_insights "$inst" on
  if [ -n "$control" ]; then
    scratch_sql_run start "$control"
  else
    scratch_clone "$inst" "$part" "$delete_after"
    control=$SCRATCH_SQL_NAME SCRATCH_DELETE=$SCRATCH_SQL_NAME
  fi
  FAILOVER_EARLIER=$control
  scratch_log_flags "$control"
  scratch_insights "$control" off
  FAILOVER_EARLIER_ADDRESS=$(jq -er .address "$SCRATCH_SQL_DIR/instance-$control.json") && valid ip "$FAILOVER_EARLIER_ADDRESS" ||
    die "failover: the tool names no address of the control $control"
  scratch_up "$inst"
  [ -z "$(scratch_workers_named)" ] || scratch_workers_check "$inst"
  reuse_copy_run "$reuse"
  [ -z "${OPT[drop-neighbours]:-}" ] || shape_drop_neighbours
  [ -z "$PRODUCTION_FLAGS_FILE" ] || scratch_settings
  REPLAY_STEP_FILES=("$RUN_DIR/instance.json")
  FAILOVER_INSTANCE=$inst FAILOVER_SECRETS=$RUNNER_SECRETS/failover.$(random_hex 8)
  go_on "failover: the replay around the failover, whose own result is read below," \
    replay_mix_run "$FAILOVER_STEP" "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "${OPT[duration]}" ""
  file=$RUN_DIR/steps/$FAILOVER_STEP/failover
  failover_evidence "$file"
  runner_exec rm -rf -- "$FAILOVER_SECRETS" || note "failover: removing the database logins $FAILOVER_SECRETS from the runner failed; they go with the runner pod"
  verdict=$(jq -er '.verdict | select(. != "")' "$file/failover.json" 2>/dev/null) || verdict=""
  [ -z "$verdict" ] || note "failover: $verdict; $file holds the result to post (failover.md), its record (failover.json), the journal of every write and the logs"
  [ ! -s "$file/failover.md" ] || cat -- "$file/failover.md"
  down_run
  RUN_TAKEN=""
  case $verdict in
    PASSED) [ -n "$FAILOVER_SHIPPED" ] || die "failover: the run passed and not every file that supports it reached the Job's log (above); $file holds them on this machine" ;;
    FAILED) exit "$FAILOVER_EXIT_FAILED" ;;
    "NOT JUDGED") exit "$FAILOVER_EXIT_NOT_JUDGED" ;;
    *) die "failover: loadgen failover left no verdict in $file/failover.json; $RUN_DIR/logs/replay-mix-$FAILOVER_STEP.log says why" ;;
  esac
}

# shellcheck disable=SC2016 # expanded by the runner's sh
read -r -d '' FAILOVER_PACK_SH <<'SH' || true
mkdir -p -- "$1" && cd "$1" || exit 1
cp -- "$2" failover-run.log
cp -- "$3" operation.txt
shift 3
for f in "$@"; do
  case $f in *.gz) [ ! -e "${f%.gz}" ] || gzip -c -- "${f%.gz}" >"$f" || rm -f -- "$f" ;; esac
  [ ! -s "$f" ] || printf '%s\n' "$f"
done
SH

failover_evidence() {
  local dir=$1 step=/work/steps/$FAILOVER_STEP names=() listing="" f missing=()
  FAILOVER_SHIPPED=""
  listing=$(runner_exec sh -c "$FAILOVER_PACK_SH" sh "$step/failover" "/work/logs/replay-mix-$FAILOVER_STEP.log" "$step/failover.answer.operation" "${FAILOVER_FILES[@]}") ||
    note "failover: packing the run's files in the runner failed"
  [ -z "$listing" ] || mapfile -t names <<<"$listing"
  for f in "${FAILOVER_FILES[@]}"; do
    [[ " ${names[*]-} " == *" $f "* ]] || missing+=("$f")
  done
  ((${#missing[@]} == 0)) || note "failover: the runner holds no ${missing[*]}, so the Job's log lacks it"
  if ((${#names[@]} > 0)); then
    isolated step_job_files "$FAILOVER_STEP/failover" "${names[@]}"
    if ((ISOLATED_RC != 0)); then
      note "failover: writing ${names[*]} to the Job's log failed"
    else
      note "failover: ${names[*]} are in the Job's log"
      ((${#missing[@]} > 0)) || FAILOVER_SHIPPED=1
    fi
  fi
  mkdir -p -- "$dir" &&
    kube exec "$RUNNER_POD" -c runner -- tar -C "$step/failover" -czf - . | tar -C "$dir" -xzf - ||
    note "failover: copying the run's files back from the runner failed"
}

# shellcheck disable=SC2016 # expanded by the runner's sh
read -r -d '' FAILOVER_DSN_SH <<'SH' || true
umask 077
enc() { printf %s "$1" | od -An -tx1 -v | tr -d ' \n' | sed 's/../%&/g'; }
dsn() { printf 'postgres://%s:%s@%s:%s/dispatch?sslmode=%s\n' "$(enc "$DSN_USER")" "$(enc "$DSN_PASSWORD")" "$1" "$DSN_PORT" "$DSN_SSLMODE"; }
mkdir -p -- "$1" && dsn "$DSN_HOST" >"$1/direct" && dsn "$2" >"$1/earlier"
SH

failover_loadgen() {
  local name=$1 step=/work/steps/$1 webs=() workers pod ip
  while IFS=' ' read -r pod ip; do
    [ -z "$ip" ] || webs+=(-web "$pod=http://$ip:$REPLAY_METRICS_PORT")
  done < <(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch,$API_LABEL=true" -o json |
    jq -r '.items[] | select(.metadata.deletionTimestamp == null) | "\(.metadata.name) \(.status.podIP // "")"')
  ((${#webs[@]} == 2 * ${OPT[api-replicas]})) || die "failover: $((${#webs[@]} / 2)) web server pods have an address, and --api-replicas asks for ${OPT[api-replicas]}: each one's return is measured"
  workers=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch,$API_LABEL=false" -o json |
    jq '[.items[] | select(.metadata.deletionTimestamp == null and .status.phase == "Running")] | length') || die "failover: reading the run's workers failed"
  [ "$workers" = "$FAILOVER_WORKERS" ] || die "failover: ${workers:-0} worker pods run, and the run needs $FAILOVER_WORKERS"
  runner_exec sh -c "$FAILOVER_DSN_SH" sh "$FAILOVER_SECRETS" "$FAILOVER_EARLIER_ADDRESS" || die "failover: writing the two database logins in the runner failed"
  REPLAY_LOGIN=-P REPLAY_EXTRA_SECONDS=$FAILOVER_MATCH_SECONDS
  REPLAY_LOADGEN=(/work/loadgen failover -out "$step/failover" -instance "$FAILOVER_INSTANCE" -dsn-file "$FAILOVER_SECRETS/direct"
    -earlier-instance "$FAILOVER_EARLIER" -earlier-dsn-file "$FAILOVER_SECRETS/earlier" -instance-prefix "$SCRATCH_PREFIX"
    -prod-address "${OPT[prod-address]}" -proxy-address "$SQL_PROXY_ADDRESS" -instance-file "$step/instance.json" "${webs[@]}"
    -failover-command ": >$step/failover.asked; until [ -s $step/failover.answer ]; do sleep 0.2; done; cat $step/failover.answer.operation; exit \$(cat $step/failover.answer)"
    -workers "$workers" -proxy-image "${OPT[sql-proxy-image]}" -lead "${OPT[failover-lead]}" -tail "${OPT[failover-tail]}" -wait "${OPT[failover-wait]}"
    -harness-commit "${OPT[harness-commit]}" -intake-merge "${OPT[intake-merge]}" -intake-requirement "${OPT[intake-requirement]}" --)
}

failover_answer() {
  local name=$1 deadline=$(($(now) + $2)) step=/work/steps/$1 operation
  until kube_read exec "$RUNNER_POD" -c runner -- test -e "$step/failover.asked" 2>/dev/null; do
    if kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/replay-mix-$name.rc" >/dev/null 2>&1 || (($(now) >= deadline)); then
      note "failover: loadgen failover asked for no failover, so none is started; its log says why"
      return 0
    fi
    sleep "$FAILOVER_ASK_SECONDS"
  done
  isolated scratch_sql_run failover "$FAILOVER_INSTANCE"
  operation=$(sed -n '/^operation {/p' -- "$RUN_DIR/scratch-sql-failover-$FAILOVER_INSTANCE.log") || operation=""
  # shellcheck disable=SC2016 # expanded by the runner's sh
  runner_exec sh -c 'printf "%s\n" "$2" >"$3.operation" && printf "%s\n" "$1" >"$3.part" && mv -- "$3.part" "$3"' sh "$ISOLATED_RC" "$operation" "$step/failover.answer" ||
    note "failover: telling loadgen that the failover ended failed, so its operation's end is not known"
}
