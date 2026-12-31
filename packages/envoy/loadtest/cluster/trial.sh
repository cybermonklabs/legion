# shellcheck shell=bash
# The Jobs of the campaign c0a03 make no instance and hand made-up results to a real campaign, so that
# its start, its words and its way back through the log are seen before a copy is paid for.

TRIAL_CAMPAIGN=c0a03
# Over the 30 minutes that the trial's leading Job may run, so that a second start finds this run waiting.
TRIAL_HOLD_SECONDS=1800
TRIAL_WORD_SECONDS=10800 TRIAL_POLL_SECONDS=60
# The campaign knows a copy's instance by the six characters after its --instance-part.
# shellcheck disable=SC2016
TRIAL_JQ='
  def has_flag($flag): $ARGS.positional | index($flag) != null;
  def arg($flag): $ARGS.positional as $a | ($a | index($flag)) as $i | if $i == null then error("no " + $flag) else $a[$i + 1] end;
  def settings($flag): $ARGS.positional as $a | [$a | indices($flag)[] | $a[. + 1] | capture("^(?<key>[^=]*)=(?<value>.*)$"; "s")] | from_entries;
  def instance: arg("--instance-prefix") + arg("--instance-part") + "-madeup";
  def instance_file: {name: instance, tier: arg("--tier"), edition: arg("--edition"), dataDiskType: "PD_SSD", dataDiskSizeGb: arg("--storage-gb"),
    dataCacheEnabled: has_flag("--data-cache"), zone: "made-up", address: "192.0.2.1"};'

# trial_alone CMD: refuses a Job of the trial's campaign any command that can make an instance.
trial_alone() {
  [[ $RUN_NAME != "$TRIAL_CAMPAIGN"-* ]] || [ "$1" = trial ] ||
    die "$1: the Job $RUN_NAME is the campaign $TRIAL_CAMPAIGN's, whose Jobs run trial alone and make no instance"
}

cmd_trial() {
  local kind=${1:-} dir names
  [ $# -eq 0 ] || shift
  if [ "$kind" = files ]; then
    (($# >= 2)) || die "trial: files takes prepare or shape, a directory, and the arguments of that command"
    trial_files "$@"
    return
  fi
  [[ $RUN_NAME == "$TRIAL_CAMPAIGN"-* ]] || die "trial: LOADTEST_RUN_NAME '$RUN_NAME' is no Job of the campaign $TRIAL_CAMPAIGN, the only one whose results may be made up"
  [ -n "$IN_CLUSTER" ] || die "trial: it runs in a Job of run-job alone"
  NS=$(trial_arg --namespace "$@") && dir=$(mktemp -d) || die "trial: no --namespace, or no scratch directory"
  exit_on_signal
  case $kind in
    prepare)
      kube_read get configmap "$CAMPAIGN_SQL_CONFIGMAP" -o json >"$dir/sql.json" || die "trial: reading the ConfigMap $CAMPAIGN_SQL_CONFIGMAP failed"
      trial_sql --mark-sql "$dir" "$@"
      trial_sql --guard-sql "$dir" "$@"
      ;;
    shape) [ "$RUN_NAME" != "$TRIAL_CAMPAIGN-d1-w1-r1" ] || trial_held_run "$dir" "$@" ;;
    *) die "trial: '$kind' is not prepare or shape" ;;
  esac
  names=$(trial_files "$kind" "$dir" "$@") || exit 1
  # shellcheck disable=SC2086
  "${LOADTEST_CLUSTER_LOADGEN:-$INCLUSTER_LOADGEN}" job-files -step "$dir" -run "$RUN_NAME" $names || die "trial: writing the result files to the Job's log failed"
}

trial_arg() { jq -nr "$TRIAL_JQ"'arg($flag)' --arg flag "$1" --args -- "${@:2}"; }

trial_sql() {
  local flag=$1 dir=$2 name
  name=$(trial_arg "$flag" "${@:3}") && jq -ej --arg name "$name" '.data[$name]' "$dir/sql.json" >"$dir/$name" ||
    die "trial: the ConfigMap $CAMPAIGN_SQL_CONFIGMAP holds no file of the name that $flag gives"
}

# trial_held_run DIR ARGS: the campaign sends yield only to a run whose runner Job stands and whose step
# is one of the prewarm's, while another run waits for the place.
trial_held_run() {
  local waited
  RUN_DIR=$1 STATE=$1/state.json
  shift
  jq -n "$TRIAL_JQ"'{cloudsql: {instance: instance}}' --args -- "$@" >"$STATE" || die "trial: no --instance-part or --instance-prefix"
  begin_step shape || die "trial: the step shape did not reach the Job $RUN_NAME"
  trap 'kube delete job "$RUN_NAME-runner" --ignore-not-found --wait=false >/dev/null' EXIT
  trial_runner | kube create -f - >/dev/null || die "trial: creating the Job $RUN_NAME-runner failed"
  for ((waited = 0; waited < TRIAL_HOLD_SECONDS; waited += TRIAL_POLL_SECONDS)); do end_run_nap "$TRIAL_POLL_SECONDS"; done
  begin_step prewarm-stop || die "trial: the step prewarm-stop did not reach the Job $RUN_NAME"
  note "trial: $RUN_NAME waits for the campaign's word yield"
  for ((waited = 0; waited < TRIAL_WORD_SECONDS; waited += TRIAL_POLL_SECONDS)); do
    if run_word yield >/dev/null; then
      note "trial: the campaign's word yield is there"
      return 0
    fi
    end_run_nap "$TRIAL_POLL_SECONDS"
  done
  die "trial: no word yield came in $TRIAL_WORD_SECONDS s"
}

# Its run label is a run id, since end-run deletes what a dead run left by that id and refuses any other.
trial_runner() {
  # shellcheck disable=SC2016
  jq -n --arg name "$RUN_NAME-runner" --arg ns "$NS" --arg image "$LOADTEST_IMAGE" --arg account "$RUNJOB_SERVICE_ACCOUNT" \
    --argjson life $((TRIAL_HOLD_SECONDS + TRIAL_WORD_SECONDS)) --arg run "lt-$(date -u +%Y%m%dt%H%M%S)-0a03" --arg runlabel "$RUN_LABEL" --arg rolelabel "$ROLE_LABEL" '
    {($runlabel): $run, ($rolelabel): "runner"} as $labels
    | {apiVersion: "batch/v1", kind: "Job", metadata: {name: $name, namespace: $ns, labels: $labels},
       spec: {backoffLimit: 0, activeDeadlineSeconds: $life, template: {metadata: {labels: $labels},
         spec: {serviceAccountName: $account, automountServiceAccountToken: false, restartPolicy: "Never", terminationGracePeriodSeconds: 5,
           containers: [{name: "runner", image: $image, command: ["sleep", ($life | tostring)],
             resources: {requests: {cpu: "100m", memory: "64Mi", "ephemeral-storage": "64Mi"}, limits: {cpu: "100m", memory: "64Mi", "ephemeral-storage": "64Mi"}}}]}}}}'
}

# trial_files KIND DIR ARGS: makes the result files of the Job LOADTEST_RUN_NAME in DIR and prints their
# names in the order of the log, the file by which the campaign knows a whole result last. DIR holds a
# preparation's mark and guard SQL.
trial_files() {
  local kind=$1 dir=$2 at
  shift 2
  [ -n "$RUN_NAME" ] || die "trial: LOADTEST_RUN_NAME is not set: the name of the Job whose files these are"
  at=$(hold_at "$(now)")
  case $kind in
    prepare) trial_copy_files "$dir" "$at" "$@" ;;
    shape) trial_run_files "$dir" "$at" "$@" ;;
    *) die "trial: files of '$kind': prepare or shape" ;;
  esac
}

trial_file() {
  # shellcheck disable=SC2016
  jq -n "$TRIAL_JQ$3" --arg run "$RUN_NAME" --arg at "$2" "${@:4}" >"$1" || die "trial: making ${1##*/} from the Job's arguments failed"
  printf '%s\n' "${1##*/}"
}

# shellcheck disable=SC2016
trial_copy_files() {
  local dir=$1 at=$2 mark guard manifest
  shift 2
  mark=$(trial_arg --mark-sql "$@") && guard=$(trial_arg --guard-sql "$@") && manifest=$(trial_arg --seed-manifest "$@") ||
    die "trial: a copy takes --mark-sql, --guard-sql and --seed-manifest"
  [ -f "$dir/$mark" ] && [ -f "$dir/$guard" ] || die "trial: $dir holds no $mark or no $guard"
  trial_file "$dir/instance.json" "$at" 'instance_file' --args -- "$@"
  trial_file "$dir/copy.json" "$at" '$seed[0] as $m
    | {schema: 1, copy_id: $run, multiple: 1, started_at: $at, finished_at: $at, ready_at: $at, private_projects: [], project_spans: [{project: "ACME"}, {project: "BETA"}],
       source: {kind: "seed", snapshot_time: $m.window.to, build_started_at: $at, seed_dump_sha256: $m.seed.dump_sha256, seed_issue: arg("--seed-issue")}}' \
    --slurpfile seed "$manifest" --args -- "$@"
  trial_file "$dir/prepare.json" "$at" '$seed[0] as $m
    | {snapshot: $m.window.to, instance: {name: instance}, seed: {dump_sha256: $m.seed.dump_sha256, issue: arg("--seed-issue")},
       guard_before: "refused", mark: {sha256: $mark, instance: instance}, guard_after: "passed", guard_sha256: $guard,
       search_items_search: ("made up " + $index), search_items_search_next: false, search_items_search_old: false, search_index_build: {outcome: "built", line: "made up"},
       steps: [{step: "trial", started_at: $at, ended_at: $at}], frozen_at: $at, finished_at: $at}' \
    --slurpfile seed "$manifest" --arg mark "$(sha256_of "$dir/$mark")" --arg guard "$(sha256_of "$dir/$guard")" --arg index "$SEARCH_INDEX_HEAD_DEFINITION" --args -- "$@"
}

# trial_run_files: the run counts, and fails on its CPU line alone. A void run would be made again, and
# one that passes ends a dry run as failed, since only the judge's own input gives the hub's growth.
# shellcheck disable=SC2016
trial_run_files() {
  local dir=$1 at=$2 copy step steps
  shift 2
  ! jq -en "$TRIAL_JQ"'has_flag("--schedule")' --args -- "$@" >/dev/null || die "trial: a run with --schedule is void without a real replay, so the campaign makes it again: leave out -schedule"
  copy=$(trial_arg --reuse-copy "$@") || die "trial: a run takes --reuse-copy"
  trial_file "$dir/instance.json" "$at" 'instance_file' --args -- "$@"
  trial_file "$dir/graphs-warm.json" "$at" '{walkable_at: $at, graphs: []}'
  trial_file "$dir/report.json" "$at" '
    def line($id; $gated; $value): {id: $id, value: $value, unit: "made up", limit: 1, gated: $gated, state: (if $value > 1 then "fail" else "pass" end)};
    {schema: 1, run: {server_commit: arg("--dispatch-commit"), harness_identity_unread: "made up"},
     measures: [line("load.rate_multiple"; true; 1), line("db.cpu.p95_1m"; true; 2), line("db.cpu.max_1m"; true; 1), line("family.search.read.p95"; true; 1),
       line("void.embed.query.p95"; false; 1)]}' --args -- "$@"
  if jq -en "$TRIAL_JQ"'has_flag("--neighbour-profile")' --args -- "$@" >/dev/null; then
    trial_file "$dir/neighbour.json" "$at" '{schedule_sent_share: 1, schedule_lowest_minute_share: 1}'
  fi
  steps=$(jq -nr "$TRIAL_JQ"'if has_flag("--prewarm") then arg("--prewarm") else "" end
    | [splits(",") | split(":")[0] | select(. == "stop" or . == "restart")] | group_by(.)[] | to_entries[] | .value + (if .key == 0 then "" else "-\(.key + 1)" end)' --args -- "$@") ||
    die "trial: reading --prewarm failed"
  for step in $steps; do
    trial_file "$dir/prewarm-$step.json" "$at" '{restart_to_ready_s: 1, ready_to_back_within_limit_s: 1, graphs_still_cold: []}'
  done
  trial_file "$dir/shape.json" "$at" '$copy[0] as $c
    | {dispatch_env: (settings("--dispatch-env") + settings("--production-env")), production_env: (settings("--production-env") | map_values({value: ., set: true})),
       copy_build_started_at: $c.source.build_started_at, copy_ready_at: $c.ready_at, copy_source_kind: $c.source.kind, run_started_at: $at}' \
    --slurpfile copy "$copy" --args -- "$@"
  trial_file "$dir/run.json" "$at" '
    {dump_snapshot: $copy[0].source.snapshot_time, copy: arg("--prepared"), wave: (arg("--wave") | tonumber), kind: arg("--run-kind"), replay_start: $at, sql_proxy: null}' \
    --slurpfile copy "$copy" --args -- "$@"
}
