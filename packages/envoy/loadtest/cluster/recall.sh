# shellcheck shell=bash

# shellcheck disable=SC2016
read -r -d '' RECALL_PREPARED_SH <<'SH' || true
umask 077
set -m
private=${RECALL_PRIVATE:-/work/recall-private}
control=${RECALL_CONTROL:-/etc/recall}
check=${RECALL_CHECK:-/work/check}
stage=${RECALL_STAGE:?} source=${RECALL_SOURCE:?}
stamp() { date -u +%Y-%m-%dT%H:%M:%SZ; }
show() { LC_ALL=C awk 'length($0) <= 4096 && /^([MNHFBRCDKALPQZUSTVE]\||WAIT\||LIMIT\||REFUSED\|input\||STOPPED\|not_ready\||ERROR\|)[A-Za-z0-9_|:. ,()=-]*$/' "$@"; }
inventory() {
  local file
  for file in source/meaning-recall-check.md source/meaning-recall-check.sh source/api__meaning_recall_check_test.go source/meaning_recall_contract_test.go.txt executable/meaning-recall.test executable/recall-head.txt executable/recall-main.txt executable/recall-version.txt executable/recall-binary.sha256 outcome/stdout outcome/stderr outcome/exit outcome/started outcome/ended outcome/ready.log outcome/signal outcome/free_bytes output/evidence.jsonl outcome/monitor.json; do
    if [ -f "$private/$file" ]; then
      printf 'present %s\n' "$file"
    else
      printf 'absent %s\n' "$file"
    fi
  done >"$private/outcome/artifacts.tmp" && mv "$private/outcome/artifacts.tmp" "$private/outcome/artifacts"
}
identities() {
  local name missing=0 changed=""
  for name in meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
    if [ -f "$source/$name" ]; then
      if [ -n "${1:-}" ] || [ ! -f "$private/source/$name" ]; then
        cp "$source/$name" "$private/source/$name" && chmod 600 "$private/source/$name" || return 1
        changed=yes
      fi
    else
      missing=1
    fi
  done
  for name in meaning-recall.test recall-head.txt recall-main.txt recall-version.txt recall-binary.sha256; do
    if [ -f "$stage/$name" ]; then
      if [ -n "${1:-}" ] || [ ! -f "$private/executable/$name" ]; then
        cp "$stage/$name" "$private/executable/$name" && chmod 600 "$private/executable/$name" || return 1
        changed=yes
      fi
    else
      missing=1
    fi
  done
  if [ -n "$changed" ] || [ ! -f "$private/outcome/artifacts" ]; then inventory || return 1; fi
  return "$missing"
}
finish() {
  printf '%s\n' "$1" >"$private/outcome/exit"
  stamp >"$private/outcome/ended"
  df -Pk "$private" | awk 'NR == 2 { printf "%.0f\n", $4 * 1024 }' >"$private/outcome/free_bytes"
  inventory
}
cancel() {
  cancelled=$1 cancelled_code=$2
  printf '%s\n' "$1" >>"$private/outcome/signal"
  if [ -n "${pid:-}" ]; then kill "-$1" "$pid" 2>/dev/null || true; fi
}
cancelled_exit() {
  if [ -n "${cancelled:-}" ]; then
    identities || true
    finish "$cancelled_code"
    exit "$cancelled_code"
  fi
}
reach_limit() {
  kill -0 "$pid" 2>/dev/null || return 0
  reached=$SECONDS
  printf 'TERM\n' >>"$private/outcome/signal"
  kill -TERM "$pid" 2>/dev/null || true
}
mkdir -p "$private/source" "$private/executable" "$private/outcome" || exit 125
chmod 700 "$private/source" "$private/executable" "$private/outcome" || exit 125
trap 'cancel TERM 143' TERM
trap 'cancel INT 130' INT
trap 'cancel HUP 129' HUP
identities || true
stamp >"$private/outcome/started"
application=$(jq -er '.application | select(test("^a56-run:[0-9a-f]{16}$"))' "$control/recall.sessions") &&
  sessions=$(jq -er '.seconds | select(type == "number" and . >= 1 and . <= 3600 and . == floor)' "$control/recall.sessions") ||
  { finish 125; exit 125; }
esc=$DSN_HOST esc=${esc//\\/\\\\} dsn_host=${esc//\'/\\\'}
esc=$DSN_PORT esc=${esc//\\/\\\\} dsn_port=${esc//\'/\\\'}
esc=$DSN_USER esc=${esc//\\/\\\\} dsn_user=${esc//\'/\\\'}
esc=$DSN_PASSWORD esc=${esc//\\/\\\\} dsn_password=${esc//\'/\\\'}
dsn="host='$dsn_host' port='$dsn_port' user='$dsn_user' password='$dsn_password' dbname=dispatch sslmode=require application_name='$application'"
cancelled_exit
waited=0
while [ ! -e "$check/ready" ] && [ "$waited" -lt "${RECALL_COPY_WAIT:-900}" ]; do
  identities || true
  cancelled_exit
  sleep 1
  waited=$((waited + 1))
done
cancelled_exit
if [ ! -e "$check/ready" ]; then finish 125; exit 125; fi
identities yes || { finish 125; exit 125; }
cancelled_exit
if [ -s "$control/recall.ready" ]; then
  PGHOST=$DSN_HOST PGPORT=$DSN_PORT PGUSER=$DSN_USER PGPASSWORD=$DSN_PASSWORD PGDATABASE=dispatch PGSSLMODE=require \
    sh "$control/recall.ready" >"$private/outcome/ready.log" 2>&1
  ready=$?
  cancelled_exit
  show "$private/outcome/ready.log"
  if [ "$ready" != 0 ]; then finish "$ready"; exit "$ready"; fi
fi
pg_host=$DSN_HOST pg_port=$DSN_PORT pg_user=$DSN_USER pg_password=$DSN_PASSWORD
unset DSN_HOST DSN_PORT DSN_USER DSN_PASSWORD
limit="" stop=""
[ ! -f "$control/recall.limit" ] || read -r limit stop <"$control/recall.limit"
cp "$control/recall.sessions" "$private/outcome/monitor.json" || { finish 125; exit 125; }
started=$SECONDS
(
  while IFS= read -r kv; do export "$kv"; done <"$control/recall.env"
  export CB_RECALL_COPY_DSN=$dsn
  unset DISPATCH_TEST_DATABASE_URL DISPATCH_TEST_DATABASE_URL_FROM LEGION_TEST_PG_DSN DISPATCH_BENCH_DATABASE_URL DATABASE_URL
  exec bash "$source/meaning-recall-check.sh" run "$stage"
) >"$private/outcome/stdout" 2>"$private/outcome/stderr" &
pid=$!
if [ -n "$limit" ]; then
  trap reach_limit ALRM
  (sleep "$limit" && kill -ALRM "$$") >/dev/null 2>&1 &
  timer=$!
fi
killed=0
while kill -0 "$pid" 2>/dev/null; do
  if [ -z "${reached:-}" ]; then
    wait "$pid"
  elif ((SECONDS - reached > stop)); then
    printf 'KILL\n' >>"$private/outcome/signal"
    kill -KILL -- "-$pid" 2>/dev/null || true
    killed=1
    break
  else
    sleep 0.1
  fi
done
[ -z "${timer:-}" ] || kill -- "-$timer" 2>/dev/null
wait "$pid"
code=$?
if [ -n "${reached:-}" ]; then
  printf 'LIMIT|seconds|%s|elapsed|%s|stop_seconds|%s|stop_elapsed|%s|stopped|%s|units|%s\n' "$limit" "$((SECONDS - started))" "$stop" "$((SECONDS - reached))" "$((1 - killed))" \
    "$(grep -c '^O|unit|[^|]*|[^|]*|rank|[0-9]*|state|completed|' "$private/outcome/stdout")" >>"$private/outcome/signal"
fi
finish "$code"
PGHOST=$pg_host PGPORT=$pg_port PGUSER=$pg_user PGPASSWORD=$pg_password PGDATABASE=dispatch PGSSLMODE=require PGCONNECT_TIMEOUT=5 \
  timeout "$((sessions + 5))" "${RECALL_LOADGEN:-/usr/local/bin/loadgen}" recall-sessions -request "$control/recall.sessions" -private "$private" \
  >/dev/null 2>>"$private/outcome/stderr"
show "$private/outcome/stdout"
show "$private/outcome/stderr" >&2
[ -z "${reached:-}" ] || show "$private/outcome/signal"
exit "$code"
SH

recall_prepared_job_end() {
  # shellcheck disable=SC2034 # the caller reads these
  RECALL_JOB_CONDITION="" RECALL_JOB_POD="" RECALL_JOB_JSON=""
  local job=$1 container=$2 stage=$3 transfer=$4 recover=$5 seconds=$6 wait_end json
  wait_end=$(($(now) + seconds + 60))
  while :; do
    json=$(kube_read get job "$job" --ignore-not-found -o json) || return 1
    if [ -z "$json" ]; then
      [ -z "$recover" ] || { RECALL_JOB_CONDITION=Lost; return 0; }
    else
      RECALL_JOB_JSON=$json
      RECALL_JOB_CONDITION=$(jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // empty' <<<"$json") || return 1
      [ -z "$RECALL_JOB_CONDITION" ] || return 0
    fi
    if [ "$transfer" = yes ] && [ -z "$RECALL_JOB_POD" ]; then
      RECALL_JOB_POD=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null |
        jq -r '[.items[] | select(.status.phase == "Running") | .metadata.name][0] // empty') || RECALL_JOB_POD=""
      if [ -n "$RECALL_JOB_POD" ]; then
        local transfer_rc=0
        (cd -- "$stage" && find . -mindepth 1 -maxdepth 1 -print0 | tar --null -T - -cf -) | kube_for 1800 exec -i "$RECALL_JOB_POD" -c "$container" -- tar -C "$stage" -xf - || transfer_rc=$?
        if ((transfer_rc == 0)) && kube exec "$RECALL_JOB_POD" -c "$container" -- touch /work/check/ready >/dev/null; then
          :
        else
          RECALL_JOB_CONDITION=TransferFailed
          return 0
        fi
      fi
    fi
    (($(now) < wait_end)) || { RECALL_JOB_CONDITION=Deadline; return 0; }
    sleep "$RECALL_POLL_SECONDS"
  done
}

recall_prepared_protocol() {
  LC_ALL=C awk 'length($0) <= 4096 && /^([MNHFBRCDKALPQZUSTVE]\||WAIT\||LIMIT\||REFUSED\|input\||STOPPED\|not_ready\||ERROR\|)[A-Za-z0-9_|:. ,()=-]*$/' "$@"
}

recall_prepared_claim() {
  local json
  json=$(kube_read get pvc "$claim" -o json) || die "recall: cannot read the retained attempt claim"
  jq -e --arg run "$run" --arg claim "$claim" --arg v "$version" --arg fv "$file_version" --arg binary "$binary_sha" --arg head "$head" --arg main "$main" '
    .metadata.name == $claim and .metadata.labels["app.kubernetes.io/part-of"] == "dispatch-loadtest"
    and .metadata.labels["dispatch-loadtest/role"] == "recall-evidence"
    and .metadata.labels["dispatch-loadtest/run"] == $run and .metadata.labels["dispatch-loadtest/recall-attempt"] == $run
    and .metadata.annotations["dispatch-loadtest/content-version"] == $v and .metadata.annotations["dispatch-loadtest/file-version"] == $fv
    and .metadata.annotations["dispatch-loadtest/binary-sha256"] == $binary
    and .metadata.annotations["dispatch-loadtest/head-commit"] == $head and .metadata.annotations["dispatch-loadtest/main-commit"] == $main
    and ((.metadata.ownerReferences // []) | length) == 0' <<<"$json" >/dev/null ||
    die "recall: the retained claim does not bind this attempt's identities"
  retained=$(jq -r '.metadata.annotations["dispatch-loadtest/recall-terminal"] // empty' <<<"$json") ||
    die "recall: the retained terminal receipt cannot be read"
  [ -z "$retained" ] || recall_prepared_receipt_valid "$retained" ||
    die "recall: the retained terminal receipt is invalid or belongs to another attempt"
}

recall_prepared_receipt_valid() {
  ((${#1} <= 8192)) || return 1
  jq -e --arg run "$run" --arg claim "$claim" --arg job "$job" '
    .schema == "recall-terminal-v1" and .attempt == $run and .claim == $claim and .job == $job and .container == "recall"
    and (keys == ["attempt","claim","condition","container","container_reason","ended_at","exit_status","job","job_reason","job_uid","logs","pod","pod_uid","schema","started_at"])
    and (.condition | IN("Complete", "Failed", "Lost"))
    and (.logs | IN("ok", "failed"))
    and (.exit_status == null or (.exit_status | type == "number" and floor == . and . >= 0 and . <= 255))
    and ([.started_at, .ended_at | . == "" or test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$")] | all)
    and ([.job_uid, .pod, .pod_uid, .job_reason, .container_reason | type == "string" and length <= 253 and test("^[A-Za-z0-9_.:-]*$")] | all)' <<<"$1" >/dev/null
}

recall_prepared_publish() {
  recall_prepared_receipt_valid "$retained" || die "recall: cannot publish an invalid terminal receipt"
  if [ "$collection_pending" = yes ]; then
    : >"$dir/recall.log"
  fi
  code=$(jq -r '.exit_status // "null"' <<<"$retained")
  recall_outcome "$dir/recall.log" "$code" "" "$env_text" "${OPT[dry-run]:-}" "${OPT[ready-max]:-}" "$version" |
    jq --arg instance "$instance" --arg claim "$claim" --arg stage "$stage" --arg source "$source_dir" --arg version "$version" --arg fv "$file_version" --arg binary "$binary_sha" \
      --arg pending "$collection_pending" --argjson terminal "$retained" '
      . + {instance: $instance, exit_status: $terminal.exit_status, started_at: $terminal.started_at, ended_at: $terminal.ended_at,
        took_s: (if $terminal.started_at == "" or $terminal.ended_at == "" then null else ($terminal.ended_at | fromdateiso8601) - ($terminal.started_at | fromdateiso8601) end),
        claim: $claim, stage: $stage, source_directory: $source, content_version: $version, file_version: $fv, binary_sha256: $binary,
        job_condition: $terminal.condition, logs: $terminal.logs, terminal: $terminal, collection_pending: ($pending == "yes")}
      + (if $pending == "yes" then {outcome: "no_result", reason: "private collection and local protocol reconstruction are pending"}
         elif ($terminal.condition != "Complete" and .limit == null and (.outcome == "pass" or .outcome == "miss" or .outcome == "invalid" or .outcome == "control_never_falls")) or $terminal.logs != "ok" or $terminal.exit_status == null or $terminal.started_at == "" or $terminal.ended_at == "" or $terminal.job_uid == "" or $terminal.pod_uid == ""
         then {outcome: "no_result", reason: "the retained terminal Job/container and logs receipt is incomplete or not Complete"} else {} end)' >"$dir/recall.json.tmp" &&
    mv "$dir/recall.json.tmp" "$dir/recall.json" || die "recall: cannot reconstruct the attempt's actual outcome"
}

recall_prepared_reconstruct() {
  local artifact
  valid abs_path "$reconstruct_from" && valid abs_path "$reconstruct_out" &&
    [ -d "$reconstruct_from" ] && [ -d "$reconstruct_out" ] ||
    die "recall: reconstruction requires existing absolute private and public directories"
  dir=$reconstruct_out
  retained=$(jq -ce --arg claim "$claim" --arg version "$version" --arg fv "$file_version" --arg binary "$binary_sha" --arg stage "$stage" --arg source "$source_dir" '
    select(.claim == $claim and .content_version == $version and .file_version == $fv and .binary_sha256 == $binary and .stage == $stage and .source_directory == $source) | .terminal' "$dir/recall.json") ||
    die "recall: reconstruction has no matching terminal metadata"
  recall_prepared_receipt_valid "$retained" || die "recall: reconstruction has invalid terminal metadata"
  (
    umask 077
    : >"$dir/recall.log.tmp"
    for artifact in ready.log stdout stderr signal; do
      if [ -e "$reconstruct_from/outcome/$artifact" ]; then
        [ -f "$reconstruct_from/outcome/$artifact" ] && [ ! -L "$reconstruct_from/outcome/$artifact" ] || exit 1
        recall_prepared_protocol "$reconstruct_from/outcome/$artifact" >>"$dir/recall.log.tmp" || exit 1
      fi
    done
    mv "$dir/recall.log.tmp" "$dir/recall.log"
  ) || die "recall: reconstructing the collected public protocol failed"
  collection_pending=no
  recall_prepared_publish
}

recall_prepared_source() {
  local name f source_bytes=0 actual="" digest
  local -n out=$1
  sources[meaning-recall-check.sh]=$command
  for f in "${inputs[@]}"; do
    name=${f##*/}
    [ -z "${sources[$name]:-}" ] && [ -f "$f" ] || die "recall: a prepared source file is duplicated or absent"
    [ "$(realpath "$(dirname -- "$f")")" = "$source_dir" ] || die "recall: all four original files must be beside the launcher"
    sources[$name]=$f
  done
  ((${#sources[@]} == 4)) || die "recall: the prepared source must hold exactly its four original files"
  for name in meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
    [ -n "${sources[$name]:-}" ] || die "recall: the original prepared file $name is missing"
    source_bytes=$((source_bytes + $(wc -c <"${sources[$name]}")))
    actual+="$name $(sha256sum <"${sources[$name]}" | cut -d' ' -f1)"$'\n'
  done
  digest=$(printf '%s' "$actual" | LC_ALL=C sort | sha256sum | cut -d' ' -f1)
  [ "$digest" = "$file_version" ] || die "recall: the actual campaign filename-map version differs from the intended source"
  digest=$(cat "${sources[meaning-recall-check.md]}" "${sources[meaning-recall-check.sh]}" "${sources[api__meaning_recall_check_test.go]}" "${sources[meaning_recall_contract_test.go.txt]}" | sha256sum | cut -d' ' -f1)
  [ "$digest" = "$version" ] || die "recall: the original ordered content version differs from the intended source"
  out=$source_bytes
}

cmd_recall_prepared() {
  if [[ " $* " == *" --observe "* ]]; then cmd_recall_observe "$@"; return; fi
  local -a argv=("$@") rest=() inputs=() envs=()
  local -A sources=()
  local i kv name stage command instance file run image deadline ready_s=0 ready_text="" limit_text="" sessions_text="" dir cm source_cm job claim bytes class goarch
  local address secret version file_version binary_sha manifest data total=0 code=null logs=ok
  local env_text="" recover="" contract="" source_dir="" loadgen=${LOADTEST_CLUSTER_LOADGEN:-} head main seen=" " seconds retained="" pods end expected_receipt
  local reconstruct_from="" reconstruct_out="" collection_pending=yes
  for ((i = 0; i < ${#argv[@]}; i++)); do
    case ${argv[i]} in
      --check-input | --check-env)
        ((i + 1 < ${#argv[@]})) || die "recall: ${argv[i]} needs a value"
        if [ "${argv[i]}" = --check-input ]; then inputs+=("${argv[i + 1]}"); else envs+=("${argv[i + 1]}"); fi
        i=$((i + 1))
        ;;
      *) rest+=("${argv[i]}") ;;
    esac
  done
  parse "namespace instance instance-file command-file check-stage check-commit check-dsn-env name image deadline ready-max check-limit check-stop check-sessions check-claim check-claim-bytes check-storage-class check-version check-file-version check-binary-sha check-evidence-bytes check-goarch reconstruct-from reconstruct-out" "dry-run recover contract" "${rest[@]}"
  positional 0 "no positional arguments"
  session_opts
  stage=${OPT[check-stage]:-} command=${OPT[command-file]:-} instance=${OPT[instance]:-} file=${OPT[instance-file]:-}
  run=${OPT[name]:-$RUN_NAME} image=${OPT[image]:-${LOADTEST_IMAGE:-}} deadline=${OPT[deadline]:-} goarch=${OPT[check-goarch]:-}
  claim=${OPT[check-claim]:-} bytes=${OPT[check-claim-bytes]:-} class=${OPT[check-storage-class]:-} head=${OPT[check-commit]:-}
  version=${OPT[check-version]:-} file_version=${OPT[check-file-version]:-} binary_sha=${OPT[check-binary-sha]:-}
  recover=${OPT[recover]:-} contract=${OPT[contract]:-}
  reconstruct_from=${OPT[reconstruct-from]:-} reconstruct_out=${OPT[reconstruct-out]:-}
  [ -z "$reconstruct_from$reconstruct_out" ] || { [ -n "$reconstruct_from" ] && [ -n "$reconstruct_out" ] && [ -z "$contract$recover" ]; } ||
    die "recall: reconstruction needs both paths and takes no contract or recover operation"
  valid abs_path "$stage" && valid pod "$run" && valid image "$image" && valid duration "$deadline" || die "recall: invalid stage directory, attempt name, image or deadline"
  for kv in "${envs[@]}"; do
    name=${kv%%=*}
    [[ $kv == *=* && $kv != *$'\n'* && $seen != *" $name "* ]] && valid env_name "$name" || die "recall: a prepared environment input is invalid or duplicated"
    [ "$name" != CB_RECALL_COPY_DSN ] || die "recall: only the instance login supplies CB_RECALL_COPY_DSN"
    seen+="$name " env_text+="$kv"$'\n'
    [ "$name" != CB_RECALL_FILES ] || source_dir=${kv#*=}
  done
  main=$(sed -n 's/^CB_RECALL_MAIN_SHA=//p' <<<"$env_text")
  [ -z "$recover" ] || [ -z "$contract" ] || die "recall: contract cannot recover a private attempt"
  if [ -z "$recover$reconstruct_from" ]; then
    [ -d "$stage" ] || die "recall: --check-stage must name the built absolute stage directory"
    [ -f "$command" ] && [ "${command##*/}" = meaning-recall-check.sh ] || die "recall: --command-file must name the original prepared launcher"
    source_dir=$(realpath "${command%/*}") || die "recall: the original source directory cannot be resolved"
  fi
  valid abs_path "$source_dir" || die "recall: the recorded source directory must be absolute"
  [[ $version =~ ^[0-9a-f]{64}$ && $file_version =~ ^[0-9a-f]{64}$ ]] || die "recall: both source identities are required"
  if [ -z "$recover$reconstruct_from" ]; then
    [ "$(sha256sum "$stage/meaning-recall.test")" = "$(cat "$stage/recall-binary.sha256")" ] || die "recall: the staged binary or its recorded absolute stage path differs"
    binary_sha=${binary_sha:-$(sha256sum <"$stage/meaning-recall.test" | cut -d' ' -f1)}
    [ "$(sha256sum <"$stage/meaning-recall.test" | cut -d' ' -f1)" = "$binary_sha" ] || die "recall: the staged executable differs from its recorded identity"
    [ "$(cat "$stage/recall-version.txt")" = "$version  -" ] || die "recall: the staged ordered content version differs"
    recall_prepared_source total
    cmp -s "${sources[api__meaning_recall_check_test.go]}" "$stage/packages/envoy/internal/dispatch/api/core/meaning_recall_check_test.go" &&
      cmp -s "${sources[meaning_recall_contract_test.go.txt]}" "$stage/packages/envoy/internal/dispatch/api/core/meaning_recall_contract_test.go" || die "recall: the staged runtime Go files differ from the original bytes"
  fi
  if [ -z "$reconstruct_from" ]; then
    [ -n "$loadgen" ] && [ -x "$loadgen" ] || die "recall: LOADTEST_CLUSTER_LOADGEN must name an executable loadgen"
  fi
  job=$run-recall cm=$run-recall-command source_cm=$run-recall-source dir=$CLUSTER_ROOT/recall/$run
  if [ -z "$reconstruct_from" ]; then
    (umask 077 && mkdir -p "$dir" && chmod 700 "$dir") || die "recall: cannot create the attempt's state directory"
  fi
  seconds=$(duration_seconds "$deadline")
  if [ -n "$contract" ]; then
    valid goarch "$goarch" || die "recall: --check-goarch must be amd64 or arm64"
    data=$(jq -n '{}')
    for name in "${!sources[@]}"; do data=$(jq --arg n "$name" --rawfile b "${sources[$name]}" '. + {($n): $b}' <<<"$data") || die "recall: cannot read an original source file"; done
    jq --arg n "$source_cm" --arg ns "$NS" --arg run "$run" '{apiVersion: "v1", kind: "ConfigMap", metadata: {name: $n, namespace: $ns,
      labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "recall", "dispatch-loadtest/run": $run}}, data: .}' <<<"$data" |
      kube create -f - >/dev/null || die "recall: cannot create the contract's source ConfigMap"
    manifest=$(render_manifest "$MANIFESTS/recall-contract.yaml" "NAMESPACE=$NS" "RECALL_JOB=$job" "RECALL_RUN=$run" "RECALL_IMAGE=$image" "RECALL_DEADLINE=$seconds" \
      "RECALL_STAGE=$stage" "RECALL_SOURCE=$source_dir" "RECALL_SOURCE_CONFIGMAP=$source_cm" "RECALL_COPY_WAIT=$RECALL_COPY_WAIT_SECONDS" "RECALL_GOARCH=$goarch" \
      "BILLING_LABEL_KEY=$RUN_BILLING_LABEL_KEY" "OMP_SESSION=$RUN_SESSION") || die "recall: rendering the contract Job failed"
    kube create -f - <<<"$manifest" >/dev/null || { kube delete configmap "$source_cm" --ignore-not-found --wait=false >/dev/null 2>&1 || true; die "recall: creating the contract Job failed"; }
    recall_prepared_job_end "$job" contract "$stage" yes "" "$seconds" || die "recall: reading the contract Job failed"
    kube_read logs "job/$job" -c contract >"$dir/contract.log" 2>"$dir/logs.err" || logs=failed
    code=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null | jq -r '[.items[].status.containerStatuses[]? | select(.name == "contract") | .state.terminated.exitCode | select(. != null)] | last // "null"') || code=null
    kube delete job "$job" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the contract Job $job failed; kubectl -n $NS delete job $job removes it"
    kube delete configmap "$source_cm" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the ConfigMap $source_cm failed"
    jq -n --arg image "$image" --arg goarch "$goarch" --arg binary "$binary_sha" --arg condition "$RECALL_JOB_CONDITION" --arg logs "$logs" --argjson exit "$code" --rawfile log "$dir/contract.log" \
      '{image: $image, goarch: $goarch, binary_sha256: $binary, job_condition: $condition, exit_status: $exit, logs: $logs, passed: ($exit == 0 and $condition == "Complete"), output_tail: ($log | split("\n") | .[-50:])}' |
      tee "$dir/recall-contract.json"
    [ "$code" = 0 ] && [ "$RECALL_JOB_CONDITION" = Complete ] || die "recall: the non-database contract did not pass on the target image: job $RECALL_JOB_CONDITION, exit $code"
    return 0
  fi
  valid pod "$claim" && valid gcpname "$instance" || die "recall: invalid claim or instance name"
  [[ $bytes =~ ^[1-9][0-9]{0,11}$ ]] || die "recall: --check-claim-bytes is required"
  [ -z "$class" ] || valid storage_class "$class" || die "recall: invalid evidence storage class"
  valid commit "$head" || die "recall: --check-commit must name the head's full commit"
  [ "${OPT[check-dsn-env]:-}" = CB_RECALL_COPY_DSN ] || die "recall: the prepared launcher requires CB_RECALL_COPY_DSN"
  [[ $binary_sha =~ ^[0-9a-f]{64}$ ]] && valid commit "$main" || die "recall: executable identity and main commit are required"
  [[ $env_text == *"CB_RECALL_OUT=/work/recall-private/output"$'\n'* && $env_text == *"CB_RECALL_FILES=$source_dir"$'\n'* && $env_text == *"CB_RECALL_BINARY_SHA256=$binary_sha"$'\n'* && $env_text == *"CB_RECALL_HEAD_SHA=$head"$'\n'* ]] ||
    die "recall: the output directory, original source directory, head and executable identity must be bound"
  if [ -z "$recover$reconstruct_from" ]; then
    [ -f "$file" ] && jq -e --arg n "$instance" '.name == $n' "$file" >/dev/null || die "recall: --instance-file does not name the intended instance"
    address=$(jq -er '.address | strings' "$file") && secret=$(jq -er '.secret | strings' "$file") || die "recall: the instance has no address or login Secret"
    valid ip "$address" && valid pod "$secret" || die "recall: invalid instance address or login Secret"
    [ "$(cat "$stage/recall-head.txt")" = "$head" ] && [ "$(cat "$stage/recall-main.txt")" = "$main" ] || die "recall: the staged head or main differs from the attempt's"
    valid duration "${OPT[check-sessions]:-}" && (($(duration_seconds "${OPT[check-sessions]}") <= 3600)) ||
      die "recall: a prepared writer requires --check-sessions, a whole number of s, m or h up to 1h: the bound within which it confirms that the check's database sessions ended"
    sessions_text=$(jq -cn --arg run "$run" --arg app "a56-run:$(printf '%s' "$run" | sha256sum | cut -c1-16)" --arg instance "$instance" --arg address "$address" \
      --arg prod "$(sed -n 's/^CB_RECALL_PROD_ADDRESS=//p' <<<"$env_text")" --arg instance_prefix "$(sed -n 's/^CB_RECALL_INSTANCE_PREFIX=//p' <<<"$env_text")" \
      --arg neighbour_prefix "$(sed -n 's/^CB_RECALL_NEIGHBOUR_PREFIX=//p' <<<"$env_text")" --argjson seconds "$(duration_seconds "${OPT[check-sessions]}")" '
      {schema: "recall-sessions-request-v1", attempt: $run, application: $app, seconds: $seconds,
        target: {instance: $instance, address: $address, production_address: $prod, instance_prefix: $instance_prefix, neighbour_prefix: $neighbour_prefix}}') ||
      die "recall: cannot encode the session request"
    jq -e '.target | .instance_prefix as $prefix | $prefix != "" and (.instance | startswith($prefix)) and .neighbour_prefix != "" and .production_address != .address' \
      <<<"$sessions_text" >/dev/null && valid ip "$(jq -r .target.production_address <<<"$sessions_text")" ||
      die "recall: the session confirmation needs CB_RECALL_PROD_ADDRESS, CB_RECALL_INSTANCE_PREFIX of the instance and CB_RECALL_NEIGHBOUR_PREFIX, the guard's target"
  fi
  if [ -z "${OPT[dry-run]:-}" ]; then
    valid duration "${OPT[ready-max]:-$RECALL_READY_MAX_DEFAULT}" || die "recall: invalid readiness bound"
    ready_s=$(duration_seconds "${OPT[ready-max]:-$RECALL_READY_MAX_DEFAULT}")
    ready_text="max=$ready_s"$'\n'"$RECALL_READY_SH"$'\n'
  else
    [ -z "${OPT[ready-max]:-}" ] || die "recall: a --dry-run takes no readiness wait"
  fi
  if [ -n "${OPT[check-limit]:-}${OPT[check-stop]:-}" ]; then
    if ! valid duration "${OPT[check-limit]:-}" || ! valid duration "${OPT[check-stop]:-}"; then
      die "recall: --check-limit and --check-stop go together, each a whole number of s, m or h: the check's limit from its start and how long after its SIGTERM the writer sends SIGKILL"
    fi
    (($(duration_seconds "${OPT[check-stop]}") >= 60)) ||
      die "recall: --check-stop must be at least 60s: the check takes up to 25 s and its records to stop, so SIGKILL comes no sooner than 60 s after its SIGTERM"
    limit_text="$(duration_seconds "${OPT[check-limit]}") $(duration_seconds "${OPT[check-stop]}")"$'\n'
  fi
  if [ -n "$reconstruct_from" ]; then
    recall_prepared_reconstruct
    return 0
  fi
  total=$((total + ${#env_text} + ${#ready_text} + ${#limit_text} + ${#sessions_text} + ${#RECALL_PREPARED_SH}))
  ((total <= 1048576)) || die "recall: the prepared ConfigMaps exceed 1 MiB"
  printf '%s\n' "$claim" >"$dir/claim"
  if [ -z "$recover" ]; then
    local claim_gi=$(((bytes + 1073741823) / 1073741824))
    manifest=$(render_manifest "$MANIFESTS/recall-claim.yaml" "NAMESPACE=$NS" "RECALL_CLAIM=$claim" "RECALL_RUN=$run" "RECALL_CLAIM_SIZE=${claim_gi}Gi" "RECALL_STORAGE_CLASS=$class" \
      "RECALL_CONTENT_VERSION=$version" "RECALL_FILE_VERSION=$file_version" "RECALL_BINARY_SHA=$binary_sha" "RECALL_HEAD=$head" "RECALL_MAIN=$main") ||
      die "recall: rendering the evidence claim failed"
    kube create -f - <<<"$manifest" >/dev/null || die "recall: the evidence claim exists or could not be created; it is retained and the check was not run"
    data=$(jq -n --rawfile e <(printf '%s' "$env_text") --arg r "$ready_text" --arg l "$limit_text" --arg s "$sessions_text" --arg p "$RECALL_PREPARED_SH" '{"recall.env": $e, "recall.ready": $r, "recall.sessions": $s, "recall.prepared": $p}
      + (if $l == "" then {} else {"recall.limit": $l} end)') || die "recall: cannot encode the prepared inputs"
    jq --arg n "$cm" --arg ns "$NS" --arg run "$run" '{apiVersion: "v1", kind: "ConfigMap", metadata: {name: $n, namespace: $ns,
      labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "recall", "dispatch-loadtest/run": $run}}, data: .}' <<<"$data" |
      kube create -f - >/dev/null || die "recall: cannot create the prepared ConfigMap; the evidence claim is retained"
    data=$(jq -n '{}')
    for name in "${!sources[@]}"; do data=$(jq --arg n "$name" --rawfile b "${sources[$name]}" '. + {($n): $b}' <<<"$data") || die "recall: cannot read an original source file"; done
    jq --arg n "$source_cm" --arg ns "$NS" --arg run "$run" '{apiVersion: "v1", kind: "ConfigMap", metadata: {name: $n, namespace: $ns,
      labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "recall", "dispatch-loadtest/run": $run}}, data: .}' <<<"$data" |
      kube create -f - >/dev/null || die "recall: cannot create the source ConfigMap; the evidence claim is retained"
    manifest=$(render_manifest "$MANIFESTS/recall-prepared.yaml" "NAMESPACE=$NS" "RECALL_JOB=$job" "RECALL_RUN=$run" "RECALL_IMAGE=$image" "RECALL_DEADLINE=$((seconds + ready_s))" \
      "RECALL_CONFIGMAP=$cm" "RECALL_SOURCE_CONFIGMAP=$source_cm" "RECALL_CLAIM=$claim" "RECALL_STAGE=$stage" "RECALL_SOURCE=$source_dir" "RECALL_COPY_WAIT=$RECALL_COPY_WAIT_SECONDS" \
      "DSN_HOST=$address" "DSN_PORT=5432" "DSN_LOGIN_SECRET=$secret" "BILLING_LABEL_KEY=$RUN_BILLING_LABEL_KEY" "OMP_SESSION=$RUN_SESSION") || die "recall: rendering the prepared Job failed; the evidence claim is retained"
    kube create -f - <<<"$manifest" >/dev/null || die "recall: creating the prepared Job failed; the evidence claim is retained"
    note "recall: running the prepared check ($version, files $file_version, binary $binary_sha, commit $head) on $instance in the Job $job; its private evidence is the claim $claim"
  fi
  recall_prepared_claim
  if [ -z "$retained" ]; then
    local transfer_mode=yes
    [ -z "$recover" ] || transfer_mode=no
    recall_prepared_job_end "$job" recall "$stage" "$transfer_mode" "$recover" "$((seconds + ready_s))" ||
      die "recall: reading the writer failed; no writer was deleted and the same attempt remains recoverable"
    case $RECALL_JOB_CONDITION in
      Complete | Failed | Lost) ;;
      *) die "recall: the writer has no terminal Job receipt ($RECALL_JOB_CONDITION); its existing deadline still holds and recovery must follow the same attempt" ;;
    esac
    pods=$(kube_read get pods -l "job-name=$job" -o json) ||
      die "recall: cannot read the writer's container receipt; no writer was deleted"
    end=$(jq -c '[.items[] | . as $pod | .status.containerStatuses[]? | select(.name == "recall" and .state.terminated != null)
      | {pod: $pod.metadata.name, pod_uid: $pod.metadata.uid, terminated: .state.terminated}] | if length == 0 then {} elif length == 1 then .[0] else error("multiple writer containers") end' <<<"$pods") ||
      die "recall: the writer has ambiguous container outcomes; no writer was deleted"
    kube_read logs "job/$job" -c recall >/dev/null 2>&1 || logs=failed
    retained=$(jq -cn --arg run "$run" --arg claim "$claim" --arg job "$job" --arg condition "$RECALL_JOB_CONDITION" --arg logs "$logs" \
      --argjson end "$end" --slurpfile writer <(printf '%s' "${RECALL_JOB_JSON:-null}") "$ONE_DOCUMENT_JQ"'($writer | one("the writer'"'"'s Job")) as $writer
      | {schema: "recall-terminal-v1", attempt: $run, claim: $claim, job: $job, container: "recall",
        job_uid: ($writer.metadata.uid // ""), pod: ($end.pod // ""), pod_uid: ($end.pod_uid // ""),
        condition: $condition, job_reason: ([$writer.status.conditions[]? | select(.status == "True" and .type == $condition) | .reason] | first // ""),
        container_reason: ($end.terminated.reason // ""), exit_status: ($end.terminated.exitCode // null),
        started_at: ($end.terminated.startedAt // ""), ended_at: ($end.terminated.finishedAt // ""), logs: $logs}') ||
      die "recall: cannot encode the terminal receipt; no writer was deleted"
    recall_prepared_receipt_valid "$retained" || die "recall: the actual terminal receipt is outside its safe bounds; no writer was deleted"
    expected_receipt=$retained
    kube annotate pvc "$claim" "dispatch-loadtest/recall-terminal=$retained" --overwrite >/dev/null ||
      die "recall: retaining the actual terminal receipt failed; no writer was deleted"
    recall_prepared_claim
    [ "$retained" = "$expected_receipt" ] || die "recall: the terminal receipt did not survive readback; no writer was deleted"
  fi
  recall_prepared_publish
  kube delete job "$job" --ignore-not-found --wait=true --timeout=120s >/dev/null || die "recall: the writer Job $job remains; private collection must not start"
  kube delete configmap "$cm" "$source_cm" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the ConfigMaps of $job failed; kubectl -n $NS delete configmap $cm $source_cm removes them"
  "$loadgen" job-files -step "$dir" -run "$run" recall.json recall.log || die "recall: framing the public receipt failed; the evidence claim is retained"
}

# shellcheck disable=SC2016
RECALL_OBSERVE_AWK='
function integer(s) { return s ~ /^[0-9]+$/ }
function seconds(s) { return s ~ /^[0-9]+([.][0-9]+)?$/ }
function version(s) { return length(s)==64 && s ~ /^[0-9a-f]+$/ }
function unit(s) {
  return s ~ /^(connections|readiness|owner_read|document_selection|document_author_sample|document_author_grouped_reference|document_author_(every|one)_(0[1-9]|1[0-9]|20))$/ ||
    s ~ /^(issue|ask|message|document|comment)_(catalog_slices|pick_queries|ordinary_filter_sample)$/ ||
    s ~ /^(issue|ask|message|document|comment)_slice_[0-9]+_(copies|distinct_(status|author|written)|selected_models)$/
}
function reason(s) {
  return s ~ /^(|deadline|canceled|read_failed|twenty_query_set_missing|eligible_document_slice_missing_or_unknown|ordinary_author_sample_missing|document_slice_author_sample_or_twenty_queries_missing|forty_prerequisites_unavailable|forty_complete_prerequisites_missing)$/ ||
    (length(s)==5 && s ~ /^[0-9A-Z]+$/) ||
    s ~ /^production_search_(deadline|canceled|read_failed|[0-9A-Z][0-9A-Z][0-9A-Z][0-9A-Z][0-9A-Z])$/
}
length($0)<=4096 && $1=="O" {
  ok=0
  if ($2=="unit") ok=NF==12 && unit($3) && $4 ~ /^(setup|inventory|search|reference)$/ && $5=="rank" && integer($6) && $7=="state" && $8 ~ /^(completed|incomplete|refused|unstarted|unavailable)$/ && $9=="seconds" && seconds($10) && $11=="reason" && reason($12)
  if ($2=="count") ok=NF==5 && unit($3) && $4 ~ /^(rows|passing|distinct_models|selected_query_models|logical_search_prerequisites|model_[0-9][0-9]_(queries|windows))$/ && ($5=="unknown" || integer($5))
  if ($2=="reach") ok=NF==9 && $3 ~ /^(issue|ask|message|document|comment)$/ && $4=="rank" && integer($5) && $6=="state" && integer($7) && $8=="catalog_estimate_or_capped_count" && integer($9)
  if ($2=="summary") ok=NF==6 && $3 ~ /^(manifest_finished|manifest_finished_with_unavailable_units|incomplete)$/ && $4=="measurement_only" && $5=="version" && version($6)
  if ($2=="end") ok=NF==8 && $3=="wall_seconds" && seconds($4) && $5=="exit" && $6 ~ /^(0|5)$/ && $7=="version" && version($8)
  if (ok) print
}'

recall_observe_protocol() {
  LC_ALL=C awk -F '|' "$RECALL_OBSERVE_AWK" "$@"
}

# shellcheck disable=SC2016
read -r -d '' RECALL_OBSERVE_SH <<'SH' || true
umask 077
set -m
private=${RECALL_PRIVATE:-/work/recall-private}
control=${RECALL_CONTROL:-/etc/recall}
check=${RECALL_CHECK:-/work/check}
stage=${RECALL_STAGE:?} source=${RECALL_SOURCE:?}
stamp() { date -u +%Y-%m-%dT%H:%M:%S.%NZ; }
mkdir -p "$private/source" "$private/executable" "$private/outcome" || exit 2
chmod 700 "$private/source" "$private/executable" "$private/outcome" || exit 2
while IFS= read -r kv || [ -n "$kv" ]; do export "$kv"; done <"$control/observe.env"
jq '{schema:"recall-observation-intervals-v1",attempt:.attempt,claim_uid:.claim_uid,intervals:(.bounds|with_entries(select(.key=="transfer" or .key=="readiness" or .key=="observation_work" or .key=="cooperative_stop" or .key=="escalation" or .key=="backend_confirmation" or .key=="terminal_persistence")|.value={limit:.value,started_at:null,ended_at:null,status:"unobserved",source:"writer"}))}' "$control/observe.request" >"$private/outcome/intervals.json" || exit 2
interval() {
  local name=$1 state=$2 stamp_value
  stamp_value=$(stamp)
  jq --arg n "$name" --arg state "$state" --arg time "$stamp_value" '
    if $state == "running" then .intervals[$n].started_at=$time | .intervals[$n].status=$state
    elif $state == "not_needed" then .intervals[$n].status=$state
    else .intervals[$n].ended_at=$time | .intervals[$n].status=$state end' \
    "$private/outcome/intervals.json" >"$private/outcome/intervals.tmp" &&
    mv "$private/outcome/intervals.tmp" "$private/outcome/intervals.json" && sync "$private/outcome/intervals.json" "$private/outcome"
}
finish() {
  local result=$1
  interval terminal_persistence running || exit 5
  stamp >"$private/outcome/ended"
  df -Pk "$private" | awk 'NR == 2 {printf "%.0f\n", $4 * 1024}' >"$private/outcome/free_bytes"
  for file in source/meaning-recall-check.md source/meaning-recall-check.sh source/api__meaning_recall_check_test.go source/meaning_recall_contract_test.go.txt executable/meaning-recall.test executable/recall-head.txt executable/recall-main.txt executable/recall-version.txt executable/recall-binary.sha256 outcome/stdout outcome/stderr outcome/exit outcome/started outcome/ended outcome/signal outcome/ready.log outcome/free_bytes outcome/monitor.json outcome/intervals.json outcome/setup-exit outcome/writer-identity.json output/evidence.jsonl; do
    if [ -f "$private/$file" ]; then printf 'present %s\n' "$file"; else printf 'absent %s\n' "$file"; fi
  done >"$private/outcome/artifacts" || exit 5
  interval terminal_persistence completed || exit 5
  find "$private" -xdev \( -type f -o -type d \) -exec sync {} + || exit 5
  if [ -f "$private/outcome/stdout" ]; then
    LC_ALL=C awk -F '|' -f "$control/observe.public" "$private/outcome/stdout"
  fi
  exit "$result"
}
interval transfer running || exit 2
started=$(date +%s)
while [ ! -e "$check/ready" ]; do
  if [ "$(date +%s)" -ge "$((started + OBS_TRANSFER_SECONDS))" ] || [ "$(date +%s)" -ge "$OBS_APPROVED_EPOCH" ]; then
    interval transfer bound_exceeded
    printf 'transfer\n' >"$private/outcome/setup-exit"
    finish 5
  fi
  sleep 0.1
done
for name in meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
  cp "$source/$name" "$private/source/$name" && chmod 600 "$private/source/$name" || { interval transfer failed; finish 2; }
done
for name in meaning-recall.test recall-head.txt recall-main.txt recall-version.txt recall-binary.sha256; do
  cp "$stage/$name" "$private/executable/$name" && chmod 600 "$private/executable/$name" || { interval transfer failed; finish 2; }
done
interval transfer completed || exit 5
interval readiness running || exit 5
esc=$DSN_HOST esc=${esc//\\/\\\\} dsn_host=${esc//\'/\\\'}
esc=$DSN_PORT esc=${esc//\\/\\\\} dsn_port=${esc//\'/\\\'}
esc=$DSN_USER esc=${esc//\\/\\\\} dsn_user=${esc//\'/\\\'}
esc=$DSN_PASSWORD esc=${esc//\\/\\\\} dsn_password=${esc//\'/\\\'}
dsn="host='$dsn_host' port='$dsn_port' user='$dsn_user' password='$dsn_password' dbname=dispatch sslmode=require"
remaining=$((OBS_APPROVED_EPOCH - $(date +%s)))
((remaining > 0)) || { interval readiness bound_exceeded; finish 5; }
((remaining >= OBS_READINESS_SECONDS)) || OBS_READINESS_SECONDS=$remaining
PGHOST=$DSN_HOST PGPORT=$DSN_PORT PGUSER=$DSN_USER PGPASSWORD=$DSN_PASSWORD PGDATABASE=dispatch PGSSLMODE=require \
  timeout "$OBS_READINESS_SECONDS" sh "$control/observe.ready" >"$private/outcome/ready.log" 2>&1
ready=$?
if [ "$ready" != 0 ]; then
  interval readiness failed
  printf 'readiness %s\n' "$ready" >"$private/outcome/setup-exit"
  finish 5
fi
interval readiness completed || exit 5
remaining=$((OBS_APPROVED_EPOCH - $(date +%s)))
reserved=$((OBS_WORK_SECONDS + OBS_STOP_SECONDS + OBS_ESCALATION_SECONDS + OBS_BACKEND_SECONDS + OBS_PERSISTENCE_SECONDS))
((remaining >= reserved)) || { printf 'lifetime\n' >"$private/outcome/setup-exit"; finish 5; }
touch "$check/observation-ready" || finish 2
sum=$(sha256sum "$control/observe.request") || finish 2
jq -n --arg attempt "$CB_RECALL_OBSERVATION_ATTEMPT" --arg uid "$OBS_CLAIM_UID" --arg pod "$OBS_POD_UID" --arg request "${sum%% *}" \
  '{schema:"recall-observation-writer-v1",attempt:$attempt,claim_uid:$uid,pod_uid:$pod,request_sha256:$request}' >"$private/outcome/writer-identity.json" || finish 2
interval observation_work running || finish 5
stamp >"$private/outcome/started"
(
  export CB_RECALL_COPY_DSN=$dsn
  unset DISPATCH_TEST_DATABASE_URL DISPATCH_TEST_DATABASE_URL_FROM LEGION_TEST_PG_DSN DISPATCH_BENCH_DATABASE_URL DATABASE_URL
  exec bash "$source/meaning-recall-check.sh" observe "$stage"
) >"$private/outcome/stdout" 2>"$private/outcome/stderr" &
pid=$!
trap 'printf "TERM\n" >"$private/outcome/signal"; kill -TERM -- "-$pid" 2>/dev/null || true' TERM INT HUP
work_start=$(date +%s)
work_at=$((work_start + OBS_WORK_SECONDS))
stop_at=$((work_at + OBS_STOP_SECONDS))
kill_at=$((stop_at + OBS_ESCALATION_SECONDS))
phase=observation_work
while kill -0 "$pid" 2>/dev/null; do
  current=$(date +%s)
  if [ "$current" -ge "$OBS_APPROVED_EPOCH" ]; then kill -KILL -- "-$pid" 2>/dev/null || true; interval "$phase" bound_exceeded; phase=""; break; fi
  if [ "$current" -ge "$work_at" ] && [ "$phase" = observation_work ]; then interval observation_work bound_exceeded; interval cooperative_stop running; phase=cooperative_stop; kill -INT -- "-$pid" 2>/dev/null || true; fi
  if [ "$current" -ge "$stop_at" ] && [ "$phase" = cooperative_stop ]; then interval cooperative_stop bound_exceeded; interval escalation running; phase=escalation; kill -TERM -- "-$pid" 2>/dev/null || true; fi
  if [ "$current" -ge "$kill_at" ] && [ "$phase" = escalation ]; then kill -KILL -- "-$pid" 2>/dev/null || true; break; fi
  sleep 0.1
done
wait "$pid"
code=$?
printf '%s\n' "$code" >"$private/outcome/exit"
if [ -n "$phase" ]; then
  state=completed
  [ "$code" = 0 ] || state=incomplete
  interval "$phase" "$state" || finish 5
fi
if [ "$phase" = observation_work ]; then interval cooperative_stop not_needed; interval escalation not_needed; elif [ "$phase" = cooperative_stop ]; then interval escalation not_needed; fi
interval backend_confirmation running || finish 5
remaining=$((OBS_APPROVED_EPOCH - $(date +%s)))
if ((remaining > 0)); then
  ((remaining >= OBS_BACKEND_SECONDS)) || OBS_BACKEND_SECONDS=$remaining
  PGHOST=$DSN_HOST PGPORT=$DSN_PORT PGUSER=$DSN_USER PGPASSWORD=$DSN_PASSWORD PGDATABASE=dispatch PGSSLMODE=require PGCONNECT_TIMEOUT=5 \
    timeout "$OBS_BACKEND_SECONDS" "${RECALL_LOADGEN:-/usr/local/bin/loadgen}" recall-observe -writer-backend \
      -request "$control/observe.request" -private "$private" >/dev/null 2>>"$private/outcome/stderr"
  backend_code=$?
else backend_code=5; fi
if [ "$backend_code" = 0 ]; then interval backend_confirmation completed; else interval backend_confirmation incomplete; [ "$code" != 0 ] || code=5; fi
finish "$code"
SH

cmd_recall_observe() {
  local -a argv=("$@") rest=() inputs=()
  local -A sources=()
  local i kv name stage command run image operation request version file_version binary_sha source_dir total=0
  local claim bytes class head main job cm source_cm data manifest pod end code
  local address secret env_text ready_text seconds transfer_s readiness_s work_s stop_s escalation_s backend_s persistence_s approved_epoch uid claim_json deadline_left reserved
  # shellcheck disable=SC2034
  PLACEHOLDER_KIND[RECALL_CLAIM_UID]=uid
  for ((i = 0; i < ${#argv[@]}; i++)); do
    case ${argv[i]} in
      --check-input)
        ((i + 1 < ${#argv[@]})) || die "recall-observe: input needs a value"
        inputs+=("${argv[i + 1]}"); i=$((i + 1)) ;;
      *) rest+=("${argv[i]}") ;;
    esac
  done
  parse "namespace name image check-stage command-file check-version check-file-version check-binary-sha check-commit check-goarch check-claim check-claim-bytes check-storage-class observe-operation observe-request" "observe" "${rest[@]}"
  positional 0 "no positional arguments"
  stage=${OPT[check-stage]:-} command=${OPT[command-file]:-} run=${OPT[name]:-}
  image=${OPT[image]:-} operation=${OPT[observe-operation]:-} request=${OPT[observe-request]:-}
  version=${OPT[check-version]:-} file_version=${OPT[check-file-version]:-} binary_sha=${OPT[check-binary-sha]:-}
  claim=${OPT[check-claim]:-} bytes=${OPT[check-claim-bytes]:-} class=${OPT[check-storage-class]:-} head=${OPT[check-commit]:-}
  valid abs_path "$stage" && valid pod "$run" && valid image "$image" && [ -f "$request" ] || die "recall-observe: invalid transport inputs"
  case $operation in contract | create_claim | submit | transfer | readiness) ;; *) die "recall-observe: invalid operation" ;; esac
  source_dir=$(realpath "${command%/*}") || die "recall-observe: source directory missing"
  recall_prepared_source total
  [ "$(sha256sum <"$stage/meaning-recall.test" | cut -d' ' -f1)" = "$binary_sha" ] &&
    [ "$(cat "$stage/recall-version.txt")" = "$version  -" ] || die "recall-observe: staged source or binary changed"
  jq -e --arg attempt "$run" --arg version "$version" --arg files "$file_version" --arg binary "$binary_sha" --arg stage "$stage" '
    .schema == "recall-observe-request-v1" and .attempt == $attempt and .content_version == $version
    and .file_version == $files and .binary_sha256 == $binary and .stage == $stage' "$request" >/dev/null ||
    die "recall-observe: request does not bind the transport"
  transfer_s=$(jq -er '.seconds.transfer | ceil | select(. > 0)' "$request") &&
    readiness_s=$(jq -er '.seconds.readiness | ceil | select(. > 0)' "$request") &&
    work_s=$(jq -er '.seconds.observation_work | ceil | select(. > 0)' "$request") &&
    stop_s=$(jq -er '.seconds.cooperative_stop | ceil | select(. > 0)' "$request") &&
    escalation_s=$(jq -er '.seconds.escalation | ceil | select(. > 0)' "$request") &&
    backend_s=$(jq -er '.seconds.backend_confirmation | ceil | select(. > 0)' "$request") &&
    persistence_s=$(jq -er '.seconds.terminal_persistence | ceil | select(. > 0)' "$request") ||
    die "recall-observe: finite transport intervals missing"
  address=$(jq -er '.instance.address' "$request") && secret=$(jq -er '.instance.secret' "$request") ||
    die "recall-observe: scratch login missing"
  valid ip "$address" && valid pod "$secret" || die "recall-observe: invalid scratch login"
  main=$(jq -er '.main' "$request") || die "recall-observe: main identity missing"
  job=$run-observe cm=$run-observe-control source_cm=$run-observe-source
  approved_epoch=$(jq -er '.approved_until | sub("\\.[0-9]+Z$";"Z") | fromdateiso8601 | floor' "$request") || die "recall-observe: approved lifetime missing"
  deadline_left=$((approved_epoch - $(now)))
  ((deadline_left > 0)) || die "recall-observe: approved host lifetime ended"
  if [ "$operation" = create_claim ]; then
    valid pod "$claim" && [[ $bytes =~ ^[1-9][0-9]{0,11}$ ]] || die "recall-observe: invalid retained claim"
    manifest=$(render_manifest "$MANIFESTS/recall-observe-claim.yaml" "NAMESPACE=$NS" "RECALL_CLAIM=$claim" "RECALL_RUN=$run" "RECALL_CLAIM_SIZE=$(((bytes + 1073741823)/1073741824))Gi" "RECALL_STORAGE_CLASS=$class" "RECALL_CONTENT_VERSION=$version" "RECALL_FILE_VERSION=$file_version" "RECALL_BINARY_SHA=$binary_sha" "RECALL_HEAD=$head" "RECALL_MAIN=$main") || die "recall-observe: claim render failed"
    kube create -f - <<<"$manifest" >/dev/null || die "recall-observe: claim create uncertain; never adopt or recreate"
    return
  fi
  if [ "$operation" != contract ]; then
    uid=$(jq -er '.claim_uid | select(length > 0)' "$request") || die "recall-observe: original claim UID is not pinned"
    claim_json=$(kube_read get pvc "$claim" -o json) || die "recall-observe: original claim unreadable"
    jq -e --arg uid "$uid" --arg attempt "$run" '.metadata.uid==$uid and .metadata.labels["dispatch-loadtest/recall-attempt"]==$attempt and .metadata.annotations["dispatch-loadtest/mode"]=="observation"' <<<"$claim_json" >/dev/null || die "recall-observe: original claim replaced"
  fi
  if [ "$operation" = transfer ]; then
    end=$(($(now) + transfer_s))
    ((end <= approved_epoch)) || end=$approved_epoch
    while :; do
      pod=$(kube_read get pods -l "job-name=$job" -o json | jq -er '[.items[] | select(.status.phase == "Running") | .metadata.name] | if length == 1 then .[0] else empty end') || pod=""
      [ -z "$pod" ] || break
      (($(now) < end)) || die "recall-observe: transfer pod did not become ready"
      sleep 1
    done
    deadline_left=$((end - $(now)))
    ((deadline_left > 0)) || die "recall-observe: transfer bound expired"
    (cd -- "$stage" && find . -mindepth 1 -maxdepth 1 -print0 | tar --null -T - -cf -) | kube_for "$deadline_left" exec -i "$pod" -c observation -- tar -C "$stage" -xf - || die "recall-observe: stage transfer failed"
    kube exec "$pod" -c observation -- touch /work/check/ready >/dev/null || die "recall-observe: transfer marker failed"
    return
  fi
  if [ "$operation" = readiness ]; then
    end=$(($(now) + readiness_s))
    ((end <= approved_epoch)) || end=$approved_epoch
    while :; do
      pod=$(kube_read get pods -l "job-name=$job" -o json | jq -er '[.items[] | select(.status.phase == "Running") | .metadata.name] | if length == 1 then .[0] else empty end') || pod=""
      if [ -n "$pod" ] && kube exec "$pod" -c observation -- test -e /work/check/observation-ready >/dev/null 2>&1; then return; fi
      code=$(kube_read get job "$job" -o json | jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed"))] | length') || die "recall-observe: readiness status unreadable"
      [ "$code" = 0 ] || return
      (($(now) < end)) || die "recall-observe: readiness bound expired"
      sleep 1
    done
  fi
  if [ "$operation" = contract ]; then source_cm=$run-observe-contract-source; fi
  data=$(jq -n '{}')
  for name in "${!sources[@]}"; do data=$(jq --arg n "$name" --rawfile b "${sources[$name]}" '. + {($n): $b}' <<<"$data") || die "recall-observe: source encoding failed"; done
  jq --arg n "$source_cm" --arg ns "$NS" --arg run "$run" '{apiVersion:"v1",kind:"ConfigMap",metadata:{name:$n,namespace:$ns,labels:{"app.kubernetes.io/part-of":"dispatch-loadtest","dispatch-loadtest/role":"recall","dispatch-loadtest/run":$run}},data:.}' <<<"$data" |
    kube create -f - >/dev/null || die "recall-observe: source ConfigMap already exists or failed"
  if [ "$operation" = contract ]; then
    seconds=$((transfer_s + 120))
    ((seconds <= deadline_left)) || seconds=$deadline_left
    manifest=$(render_manifest "$MANIFESTS/recall-observe-contract.yaml" "NAMESPACE=$NS" "RECALL_JOB=$job-contract" "RECALL_RUN=$run" "RECALL_IMAGE=$image" "RECALL_STAGE=$stage" "RECALL_SOURCE=$source_dir" "RECALL_SOURCE_CONFIGMAP=$source_cm" "RECALL_GOARCH=${OPT[check-goarch]}" "RECALL_COPY_WAIT=$transfer_s" "RECALL_DEADLINE=$seconds") ||
      die "recall-observe: contract render failed"
    kube create -f - <<<"$manifest" >/dev/null || die "recall-observe: contract create failed"
    recall_prepared_job_end "$job-contract" contract "$stage" yes "" "$seconds" || die "recall-observe: contract transport failed"
    [ "$RECALL_JOB_CONDITION" = Complete ] || die "recall-observe: full and observation target-image contracts did not both pass"
    kube delete job "$job-contract" --wait=true --timeout=60s >/dev/null || die "recall-observe: contract cleanup failed"
    kube delete configmap "$source_cm" --wait=false >/dev/null || die "recall-observe: source cleanup failed"
    return
  fi
  env_text=$(jq -r '
    [
      "CB_RECALL_HEAD_SHA="+.head, "CB_RECALL_MAIN_SHA="+.main, "CB_RECALL_COPY_MULTIPLE=10",
      "CB_RECALL_COPY_HOST="+.instance.address, "CB_RECALL_PROD_ADDRESS="+.production_address,
      "CB_RECALL_INSTANCE_PREFIX="+.instance_prefix, "CB_RECALL_NEIGHBOUR_PREFIX="+.neighbour_prefix,
      "CB_RECALL_FROZEN_AT="+.frozen_at, "CB_RECALL_OUT=/work/recall-private/output",
      "CB_RECALL_OBSERVATION_ATTEMPT="+.attempt, "CB_RECALL_OBSERVATION_CACHE="+.cache,
      "CB_RECALL_OBSERVE_DEADLINE="+(.seconds.observation_work|tostring),
      "OBS_TRANSFER_SECONDS="+(.seconds.transfer|ceil|tostring),
      "OBS_READINESS_SECONDS="+(.seconds.readiness|ceil|tostring),
      "OBS_WORK_SECONDS="+(.seconds.observation_work|ceil|tostring),
      "OBS_STOP_SECONDS="+(.seconds.cooperative_stop|ceil|tostring),
      "OBS_ESCALATION_SECONDS="+(.seconds.escalation|ceil|tostring),
      "OBS_BACKEND_SECONDS="+(.seconds.backend_confirmation|ceil|tostring),
      "OBS_PERSISTENCE_SECONDS="+(.seconds.terminal_persistence|ceil|tostring),
      "OBS_APPROVED_EPOCH="+(.approved_until|sub("\\.[0-9]+Z$";"Z")|fromdateiso8601|floor|tostring),
      "OBS_CLAIM_UID="+.claim_uid
    ] + [(.values | to_entries[]) | "CB_RECALL_"+(.key|ascii_upcase)+"="+.value] | .[]' "$request") ||
    die "recall-observe: environment encoding failed"
  ready_text="max=$readiness_s"$'\n'"$RECALL_READY_SH"$'\n'
  data=$(jq -n --rawfile env <(printf '%s' "$env_text") --arg writer "$RECALL_OBSERVE_SH" --arg ready "$ready_text" --arg public "$RECALL_OBSERVE_AWK" --rawfile request "$request" '{"observe.env":$env,"observe.writer":$writer,"observe.ready":$ready,"observe.public":$public,"observe.request":$request}')
  jq --arg n "$cm" --arg ns "$NS" --arg run "$run" '{apiVersion:"v1",kind:"ConfigMap",metadata:{name:$n,namespace:$ns,labels:{"app.kubernetes.io/part-of":"dispatch-loadtest","dispatch-loadtest/role":"recall","dispatch-loadtest/run":$run}},data:.}' <<<"$data" |
    kube create -f - >/dev/null || die "recall-observe: control encoding or creation failed; claim retained"
  seconds=$((transfer_s + readiness_s + work_s + stop_s + escalation_s + backend_s + persistence_s))
  deadline_left=$((approved_epoch - $(now)))
  ((deadline_left > 0)) || die "recall-observe: approved lifetime ended before submission"
  reserved=$(jq -er '(.seconds.collection|ceil)+(.seconds.cleanup|ceil)' "$request") || die "recall-observe: later interval reservation missing"
  ((seconds + reserved <= deadline_left)) || die "recall-observe: remaining host approval cannot contain writer and later intervals"
  manifest=$(render_manifest "$MANIFESTS/recall-observe.yaml" "NAMESPACE=$NS" "RECALL_JOB=$job" "RECALL_RUN=$run" "RECALL_IMAGE=$image" "RECALL_DEADLINE=$seconds" "RECALL_STAGE=$stage" "RECALL_SOURCE=$source_dir" "RECALL_CONFIGMAP=$cm" "RECALL_SOURCE_CONFIGMAP=$source_cm" "RECALL_CLAIM=$claim" "DSN_HOST=$address" "DSN_LOGIN_SECRET=$secret" "RECALL_CLAIM_UID=$uid") ||
    die "recall-observe: writer render failed; claim retained"
  kube create -f - <<<"$manifest" >/dev/null || die "recall-observe: writer submission uncertain; recover same attempt"
}
