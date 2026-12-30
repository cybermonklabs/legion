# shellcheck shell=bash
# shellcheck disable=SC2154

part_recall_prepared() {
  local root=$tmp/prepared-recall tools=$tmp/prepared-tools
  local source_dir=$tmp/prepared-source stage=$tmp/prepared-stage instance_file=$tmp/prepared-instance.json
  local run=lt-prepared-rc1 claim=lt-prepared-rc1-evidence name version file_version binary_sha got
  local head main image scenario before calls private_dir
  local -a args inputs=() limit_args=()
  mkdir -p "$root" "$tools" "$source_dir" "$stage/packages/envoy/internal/dispatch/api/core"
  cat >"$tools/kubectl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf . >>"$FAKE_DIR/kubectl-count"
printf '%s\n' "$*" >>"$FAKE_DIR/kubectl.log"
if [ "${1:-}" != -n ] || [ "${2:-}" != "$FAKE_NS" ]; then
  printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"
  exit 2
fi
shift 2
case $1 in
  create)
    doc=$(python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))')
    kind=$(jq -r .kind <<<"$doc") name=$(jq -r .metadata.name <<<"$doc")
    [ ! -e "$RECALL_FAKE_ROOT/$kind.$name" ] || exit 1
    printf '%s\n' "$doc" >"$RECALL_FAKE_ROOT/$kind.$name"
    printf 'create %s %s\n' "$kind" "$name" >>"$RECALL_FAKE_ROOT/events"
    if [ "$kind" = Job ]; then
      jq -e '.spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 60
        and .spec.template.spec.automountServiceAccountToken == false
        and .spec.template.spec.containers[0].resources.limits == {cpu:"1", memory:"2Gi", "ephemeral-storage":"1Gi"}' <<<"$doc" >/dev/null
      printf '%s\n' "$doc" >"$RECALL_FAKE_ROOT/writer.json"
      printf '%s\n' "$name" >"$RECALL_FAKE_ROOT/writer"
    fi
    ;;
  get)
    case $2 in
      pvc) cat "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$3" ;;
      job)
        [ ! -e "$RECALL_FAKE_ROOT/api-fail" ] || { echo 'Error from server (Forbidden)' >&2; exit 1; }
        [ -f "$RECALL_FAKE_ROOT/Job.$3" ] || exit 0
        condition='{}'
        if [ -e "$RECALL_FAKE_ROOT/ready" ]; then
          state=Complete reason=''
          if [ "${RECALL_FAKE_EXIT:-0}" != 0 ]; then state=Failed reason=BackoffLimitExceeded; fi
          condition=$(jq -n --arg state "$state" --arg reason "$reason" '{conditions:[{type:$state,status:"True",reason:$reason}]}')
        fi
        jq -n --arg name "$3" --argjson status "$condition" '{metadata:{name:$name,uid:"writer-uid"},status:$status}'
        ;;
      pods)
        writer=$(cat "$RECALL_FAKE_ROOT/writer")
        if [ ! -e "$RECALL_FAKE_ROOT/Job.$writer" ]; then echo '{"items":[]}'; exit; fi
        if [ ! -e "$RECALL_FAKE_ROOT/ready" ]; then
          jq -n --arg pod "$writer-pod" '{items:[{metadata:{name:$pod,uid:"pod-uid"},status:{phase:"Running"}}]}'
        elif [ "${RECALL_FAKE_NO_EXIT:-}" = yes ]; then
          echo '{"items":[]}'
        else
          jq -n --arg pod "$writer-pod" --argjson code "${RECALL_FAKE_EXIT:-0}" '{items:[{metadata:{name:$pod,uid:"pod-uid"},status:{phase:"Succeeded",containerStatuses:[{name:"recall",state:{terminated:{exitCode:$code,reason:"Completed",startedAt:"2026-12-26T01:00:00Z",finishedAt:"2026-12-26T01:00:07Z"}}}]}}]}'
        fi
        ;;
      *) [[ " $* " == *"dispatch-loadtest/role!=recall-evidence"* ]] || exit 2 ;;
    esac
    ;;
  exec)
    case " $* " in
      *" -- tar "*) cat >"$RECALL_FAKE_ROOT/transferred.tar" ;;
      *" -- touch /work/check/ready ") touch "$RECALL_FAKE_ROOT/ready" ;;
      *) exit 2 ;;
    esac
    ;;
  logs)
    [ "${RECALL_FAKE_LOG_FAIL:-}" != yes ] || exit 1
    cat "$RECALL_FAKE_ROOT/protocol"
    printf 'PRIVATE_CANARY_STDOUT\nPRIVATE_CANARY_STDERR\n'
    ;;
  annotate)
    [ ! -e "$RECALL_FAKE_ROOT/annotate-fail" ] || exit 1
    value=${4#dispatch-loadtest/recall-terminal=}
    jq --arg value "$value" '.metadata.annotations["dispatch-loadtest/recall-terminal"]=$value' "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$3" >"$RECALL_FAKE_ROOT/updated"
    mv "$RECALL_FAKE_ROOT/updated" "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$3"
    printf 'retained terminal\n' >>"$RECALL_FAKE_ROOT/events"
    ;;
  delete)
    if [ "$2" = job ]; then
      [ -z "$(find "$RECALL_FAKE_ROOT" -name 'Job.*' -print)" ] || jq -e '.metadata.annotations["dispatch-loadtest/recall-terminal"] | fromjson | .job_uid == "writer-uid"' "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$RECALL_FAKE_CLAIM" >/dev/null
      rm -f -- "$RECALL_FAKE_ROOT/Job.$3"
    elif [ "$2" != configmap ]; then
      [[ " $* " == *",dispatch-loadtest/role!=recall-evidence "* || "$2" = jobs ]] || exit 2
      [[ " $* " != *"persistentvolumeclaims"* || " $* " == *"dispatch-loadtest/role!=recall-evidence"* ]] || exit 2
    fi
    printf 'delete %s\n' "$2" >>"$RECALL_FAKE_ROOT/events"
    ;;
  *) exit 2 ;;
esac
EOF
  cat >"$tools/loadgen" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "$1" = job-files ] && [ "$2" = -step ] && [ "$4" = -run ] && [ "$6" = recall.json ] && [ "$7" = recall.log ] && [ "$#" = 7 ]
cat "$3/recall.json" "$3/recall.log"
EOF
  chmod +x "$tools/kubectl" "$tools/loadgen"
  for name in meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
    printf 'synthetic original %s\n' "$name" >"$source_dir/$name"
    [ "$name" = meaning-recall-check.sh ] || inputs+=(--check-input "$source_dir/$name")
  done
  head -c 140000 /dev/zero | tr '\0' x >>"$source_dir/meaning-recall-check.md"
  cp "$source_dir/api__meaning_recall_check_test.go" "$stage/packages/envoy/internal/dispatch/api/core/meaning_recall_check_test.go"
  cp "$source_dir/meaning_recall_contract_test.go.txt" "$stage/packages/envoy/internal/dispatch/api/core/meaning_recall_contract_test.go"
  version=$(cat "$source_dir/meaning-recall-check.md" "$source_dir/meaning-recall-check.sh" "$source_dir/api__meaning_recall_check_test.go" "$source_dir/meaning_recall_contract_test.go.txt" | sha256sum | cut -d' ' -f1)
  file_version=$(
    for name in meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
      printf '%s %s\n' "$name" "$(sha256sum <"$source_dir/$name" | cut -d' ' -f1)"
    done | LC_ALL=C sort | sha256sum | cut -d' ' -f1
  )
  head=$(printf 'a%.0s' {1..40}) main=$(printf 'b%.0s' {1..40})
  image=example.invalid/loadtest@sha256:$(printf 'd%.0s' {1..64})
  printf 'synthetic executable\n' >"$stage/meaning-recall.test"
  sha256sum "$stage/meaning-recall.test" >"$stage/recall-binary.sha256"
  binary_sha=$(sha256sum <"$stage/meaning-recall.test" | cut -d' ' -f1)
  printf '%s\n' "$head" >"$stage/recall-head.txt"
  printf '%s\n' "$main" >"$stage/recall-main.txt"
  printf '%s  -\n' "$version" >"$stage/recall-version.txt"
  printf '{"name":"prepared-instance","address":"192.0.2.1","secret":"prepared-login"}\n' >"$instance_file"
  export RECALL_FAKE_CLAIM=$claim FAKE_FAST_SLEEP=5 DISPATCH_SESSION_ID=$session_id LOADTEST_BILLING_LABEL_KEY=$billing_label_key
  export PATH="$tools:$PATH" LOADTEST_CLUSTER_LOADGEN=$tools/loadgen LOADTEST_RUN_NAME=$run
  args=(recall --namespace "$ns" --name "$run" --image "$image" --deadline 60s --dry-run
    --instance prepared-instance --instance-file "$instance_file" --command-file "$source_dir/meaning-recall-check.sh"
    --check-stage "$stage" --check-commit "$head" --check-dsn-env CB_RECALL_COPY_DSN --check-claim "$claim" --check-claim-bytes 32212254720
    --check-version "$version" --check-file-version "$file_version" --check-binary-sha "$binary_sha" "${inputs[@]}"
    --check-env "CB_RECALL_MAIN_SHA=$main" --check-env "CB_RECALL_HEAD_SHA=$head" --check-env CB_RECALL_COPY_MULTIPLE=1
    --check-env CB_RECALL_OUT=/work/recall-private/output --check-env "CB_RECALL_FILES=$source_dir" --check-env "CB_RECALL_BINARY_SHA256=$binary_sha"
    --check-env CB_RECALL_PROD_ADDRESS=192.0.2.9 --check-env CB_RECALL_INSTANCE_PREFIX=prepared- --check-env CB_RECALL_NEIGHBOUR_PREFIX=nbr_ --check-sessions 5m)
  for scenario in success nonzero no-exit logs-failed annotation-failed m-version e-version e-exit large-protocol limit limit-below; do
    export RECALL_FAKE_ROOT=$root/$scenario LOADTEST_CLUSTER_ROOT=$tmp/prepared-local-$scenario
    export RECALL_FAKE_EXIT=0 RECALL_FAKE_NO_EXIT= RECALL_FAKE_LOG_FAIL=
    limit_args=()
    mkdir -p "$RECALL_FAKE_ROOT"
    printf 'M|head|%s|main|%s|multiple|1|version|%s\nV|pass\nE|wall_seconds|7|exit|0|version|%s\n' "$head" "$main" "$version" "$version" >"$RECALL_FAKE_ROOT/protocol"
    case $scenario in
      success)
        printf 'M|head|%s|main|%s|multiple|1|version|%s\n%s\nV|pass\nE|wall_seconds|7|exit|0|version|%s\n' "$head" "$main" "$version" \
          'K|document|author_t|one|1700|1700|1000|5000|12|3|0|0|12|0|18|17|0.9950|0.9600|halving_2|850|850|850|0.9600|0.8800|pass|9617|6488|at_or_below_t||0.9931|2' \
          "$version" >"$RECALL_FAKE_ROOT/protocol"
        ;;
      nonzero) export RECALL_FAKE_EXIT=3 ;;
      no-exit) export RECALL_FAKE_NO_EXIT=yes ;;
      logs-failed) export RECALL_FAKE_LOG_FAIL=yes ;;
      annotation-failed) touch "$RECALL_FAKE_ROOT/annotate-fail" ;;
      m-version) printf 'M|head|%s|main|%s|multiple|1|version|%s\nV|pass\nE|wall_seconds|7|exit|0|version|%s\n' "$head" "$main" "$(printf 'c%.0s' {1..64})" "$version" >"$RECALL_FAKE_ROOT/protocol" ;;
      e-version) printf 'M|head|%s|main|%s|multiple|1|version|%s\nV|pass\nE|wall_seconds|7|exit|0|version|%s\n' "$head" "$main" "$version" "$(printf 'c%.0s' {1..64})" >"$RECALL_FAKE_ROOT/protocol" ;;
      e-exit) printf 'M|head|%s|main|%s|multiple|1|version|%s\nV|pass\nE|wall_seconds|7|exit|3|version|%s\n' "$head" "$main" "$version" "$version" >"$RECALL_FAKE_ROOT/protocol" ;;
      large-protocol)
        {
          printf 'M|head|%s|main|%s|multiple|1|version|%s\n' "$head" "$main" "$version"
          for ((before = 0; before < 1040; before++)); do
            printf 'R|issue|none|every|%d|64|400|100|5000|12|3|0|0|12|0|20|20|0.9950|0.9600|halving_2|32|200|100|0.9600|0.8800|pass\n' "$before"
          done
          printf 'V|pass\nE|wall_seconds|7|exit|0|version|%s\n' "$version"
        } >"$RECALL_FAKE_ROOT/protocol"
        (($(wc -c <"$RECALL_FAKE_ROOT/protocol") > 65536)) || fail 'large protocol fixture did not exceed the former annotation limit'
        ;;
      limit | limit-below)
        export RECALL_FAKE_EXIT=5
        limit_args=(--check-limit 4h --check-stop 60s)
        {
          printf 'M|head|%s|main|%s|multiple|1|version|%s\nU|issue|case_1|every|1.0|0.5|0.0\nU|issue|case_2|every|1.0|0.5|0.0\nP|issue|none|every|40|0.9950|0.9700|0\nP|document|author_t|one|0|||\n' "$head" "$main" "$version"
          [ "$scenario" = limit ] || printf 'P|ask|project|one|40|0.9612|0.8800|1\n'
          printf 'E|wall_seconds|14412|exit|5|version|%s\nLIMIT|seconds|14400|elapsed|14412|stop_seconds|60|stop_elapsed|12|stopped|1|units|2\n' "$version"
        } >"$RECALL_FAKE_ROOT/protocol"
        ;;
    esac
    run_cluster "${args[@]}" ${limit_args[@]+"${limit_args[@]}"}
    jq -e '.spec.template.spec.terminationGracePeriodSeconds >= 90' "$RECALL_FAKE_ROOT/writer.json" >/dev/null ||
      fail "the prepared writer's pod gives the check $(jq -r '.spec.template.spec.terminationGracePeriodSeconds' "$RECALL_FAKE_ROOT/writer.json") s after its SIGTERM, under the 90 s it needs before SIGKILL"
    jq -e --arg k "$billing_label_key" --arg s "$session_id" '.spec.template.metadata.labels[$k] == $s' "$RECALL_FAKE_ROOT/writer.json" >/dev/null ||
      fail "the prepared writer's pod does not carry the caller's session: $(jq -c .spec.template.metadata.labels "$RECALL_FAKE_ROOT/writer.json")"
    if [[ $scenario == limit* ]]; then
      jq -e '.data["recall.limit"] == "14400 60\n"' "$RECALL_FAKE_ROOT/ConfigMap.$run-recall-command" >/dev/null ||
        fail 'prepared recall did not carry --check-limit and --check-stop to the writer in seconds'
      jq -e '.data["recall.env"] | contains("14400") | not' "$RECALL_FAKE_ROOT/ConfigMap.$run-recall-command" >/dev/null ||
        fail "the writer's limit entered the check's own environment"
    else
      jq -e '.data | has("recall.limit") | not' "$RECALL_FAKE_ROOT/ConfigMap.$run-recall-command" >/dev/null ||
        fail 'prepared recall gave a limit to a writer given none'
    fi
    jq -e --arg app "a56-run:$(printf '%s' "$run" | sha256sum | cut -c1-16)" '.data["recall.sessions"] | fromjson
      == {schema: "recall-sessions-request-v1", attempt: "lt-prepared-rc1", application: $app, seconds: 300,
        target: {instance: "prepared-instance", address: "192.0.2.1", production_address: "192.0.2.9", instance_prefix: "prepared-", neighbour_prefix: "nbr_"}}' \
      "$RECALL_FAKE_ROOT/ConfigMap.$run-recall-command" >/dev/null ||
      fail "prepared recall did not give its writer the attempt's session tag, scratch target and session bound: $(jq -c '.data["recall.sessions"]' "$RECALL_FAKE_ROOT/ConfigMap.$run-recall-command")"
    if [ "$scenario" = annotation-failed ]; then
      ((RC != 0)) && [ -f "$RECALL_FAKE_ROOT/Job.$run-recall" ] || fail 'failed receipt retention deleted its only terminal writer receipt'
      rm "$RECALL_FAKE_ROOT/annotate-fail"
      touch "$RECALL_FAKE_ROOT/api-fail"
      run_cluster "${args[@]}" --recover
      ((RC != 0)) && [ -f "$RECALL_FAKE_ROOT/Job.$run-recall" ] || fail 'an API refusal was treated as a missing writer and deleted its receipt'
      rm "$RECALL_FAKE_ROOT/api-fail"
      run_cluster "${args[@]}" --recover
    fi
    ((RC == 0)) || fail "prepared $scenario did not preserve its actual outcome: $(cat "$tmp/out")"
    got=$LOADTEST_CLUSTER_ROOT/recall/$run
    jq -e '.outcome == "no_result" and .collection_pending == true and .verdict == null' "$got/recall.json" >/dev/null ||
      fail "prepared $scenario published a verdict before private collection"
    jq -e '.metadata.annotations["dispatch-loadtest/recall-terminal"] | length < 8192 and (fromjson | has("protocol") | not)' "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$claim" >/dev/null ||
      fail "prepared $scenario stored full protocol in the metadata receipt"
    cp "$got/recall.json" "$RECALL_FAKE_ROOT/provisional.json"
    cp "$got/recall.log" "$RECALL_FAKE_ROOT/provisional.log"
    private_dir=$RECALL_FAKE_ROOT/private
    mkdir -m 700 -p "$private_dir/outcome"
    grep -v '^LIMIT|' "$RECALL_FAKE_ROOT/protocol" >"$private_dir/outcome/stdout"
    printf 'PRIVATE_CANARY_STDOUT\n' >>"$private_dir/outcome/stdout"
    printf 'PRIVATE_CANARY_STDERR\n' >"$private_dir/outcome/stderr"
    chmod 600 "$private_dir/outcome/stdout" "$private_dir/outcome/stderr"
    if [[ $scenario == limit* ]]; then
      {
        printf 'TERM\n'
        grep '^LIMIT|' "$RECALL_FAKE_ROOT/protocol"
      } >"$private_dir/outcome/signal"
      chmod 600 "$private_dir/outcome/signal"
    fi
    calls=$(wc -c <"$fake/kubectl-count")
    run_cluster "${args[@]}" ${limit_args[@]+"${limit_args[@]}"} --reconstruct-from "$private_dir" --reconstruct-out "$got"
    ((RC == 0)) && [ "$(wc -c <"$fake/kubectl-count")" = "$calls" ] || fail "prepared $scenario reconstruction made a kubectl call or failed"
    jq -e '.collection_pending == false' "$got/recall.json" >/dev/null || fail 'reconstruction left a provisional record'
    cmp -s "$got/recall.log" "$RECALL_FAKE_ROOT/protocol" || fail "prepared $scenario dropped collected public protocol lines"
    if [ "$scenario" = success ] || [ "$scenario" = annotation-failed ] || [ "$scenario" = large-protocol ]; then
      jq -e '.outcome == "pass" and .verdict == "pass" and .exit_status == 0 and .took_s == 7 and .terminal.job_uid == "writer-uid" and .terminal.pod_uid == "pod-uid"' "$got/recall.json" >/dev/null || fail "prepared $scenario lost actual terminal identity or protocol"
      [ "$scenario" != success ] ||
        jq -e '.unparsed == [] and (.readings | length) == 1 and (.readings[0] | .mean == 0.995 and .t == 9617 and .cap == 6488 and .t_class == "at_or_below_t"
          and .reason == null and .mean_walked == 0.9931 and .queries_marked == 2)' "$got/recall.json" >/dev/null ||
        fail "prepared recall did not record the marked answers of the check's reading: $(jq -c '{unparsed, readings}' "$got/recall.json")"
    elif [[ $scenario == limit* ]]; then
      jq -e --arg outcome "$([ "$scenario" = limit ] && echo incomplete_at_limit || echo miss)" --argjson below "$([ "$scenario" = limit ] && echo '[]' || echo '[{"kind":"ask","case":"project","form":"one","queries":40,"mean":0.9612,"lowest":0.88,"below_floor":true}]')" '
        .outcome == $outcome and .verdict == null and .exit_status == 5 and .job_condition == "Failed" and .unparsed == []
        and .read_forms == [{kind: "issue", case: "none", form: "every", queries: 40, mean: 0.995, lowest: 0.97, below_floor: false},
          {kind: "document", case: "author_t", form: "one", queries: 0, mean: null, lowest: null, below_floor: null}] + $below
        and (.reason | contains("undecided") and contains("document author_t one (every answer marked)"))
        and .limit == {seconds: 14400, elapsed: 14412, stop_seconds: 60, stop_elapsed: 12, stopped: true, units: 2}' "$got/recall.json" >/dev/null ||
        fail "prepared recall did not record the $scenario check stopped at its limit from the collected limit record and forms: $(jq -c '{outcome, reason, limit, read_forms, unparsed}' "$got/recall.json")"
    else
      jq -e '.outcome == "no_result"' "$got/recall.json" >/dev/null || fail "prepared $scenario fabricated a qualifying result"
    fi
    ! grep -q 'PRIVATE_CANARY' "$tmp/out" "$got/recall.log" "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$claim" || fail 'raw output entered the retained/public protocol'
    cp "$got/recall.json" "$RECALL_FAKE_ROOT/expected.json"
    cp "$got/recall.log" "$RECALL_FAKE_ROOT/expected.log"
    rm -rf -- "$LOADTEST_CLUSTER_ROOT"
    before=$(grep -c '^create Job ' "$RECALL_FAKE_ROOT/events")
    mv "$source_dir" "$source_dir.saved"
    mv "$stage" "$stage.saved"
    mv "$instance_file" "$instance_file.saved"
    run_cluster "${args[@]}" ${limit_args[@]+"${limit_args[@]}"} --recover
    ((RC == 0)) && cmp -s "$got/recall.json" "$RECALL_FAKE_ROOT/provisional.json" && cmp -s "$got/recall.log" "$RECALL_FAKE_ROOT/provisional.log" || fail "prepared $scenario could not recover the same metadata after staging/Job deletion"
    calls=$(wc -c <"$fake/kubectl-count")
    run_cluster "${args[@]}" ${limit_args[@]+"${limit_args[@]}"} --reconstruct-from "$private_dir" --reconstruct-out "$got"
    ((RC == 0)) && [ "$(wc -c <"$fake/kubectl-count")" = "$calls" ] &&
      cmp -s "$got/recall.json" "$RECALL_FAKE_ROOT/expected.json" && cmp -s "$got/recall.log" "$RECALL_FAKE_ROOT/expected.log" ||
      fail "prepared $scenario could not reconstruct the full collected outcome after issue-pod replacement"
    [ "$(grep -c '^create Job ' "$RECALL_FAKE_ROOT/events")" = "$before" ] || fail 'recovery created a second writer'
    mv "$source_dir.saved" "$source_dir"
    mv "$stage.saved" "$stage"
    mv "$instance_file.saved" "$instance_file"
  done
  before=$(grep -c '^create ' "$RECALL_FAKE_ROOT/events")
  run_cluster "${args[@]}" --check-limit 4h
  ((RC != 0)) && grep -q -- '--check-stop' "$tmp/out" && [ "$(grep -c '^create ' "$RECALL_FAKE_ROOT/events")" = "$before" ] ||
    fail "a --check-limit without --check-stop was taken or made an object: $(cat "$tmp/out")"
  run_cluster "${args[@]}" --check-limit 4h --check-stop 59s
  ((RC != 0)) && grep -q -- 'SIGKILL' "$tmp/out" && [ "$(grep -c '^create ' "$RECALL_FAKE_ROOT/events")" = "$before" ] ||
    fail "a SIGKILL bound of 59 s after the check's SIGTERM was taken or made an object: $(cat "$tmp/out")"
  local i
  local -a unbounded=()
  for ((i = 0; i < ${#args[@]}; i++)); do
    if [ "${args[i]}" = --check-sessions ]; then i=$((i + 1)); else unbounded+=("${args[i]}"); fi
  done
  run_cluster "${unbounded[@]}"
  ((RC != 0)) && grep -q -- '--check-sessions' "$tmp/out" && [ "$(grep -c '^create ' "$RECALL_FAKE_ROOT/events")" = "$before" ] ||
    fail "a prepared writer with no session bound was taken or made an object: $(cat "$tmp/out")"
  got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
    source "$cluster"
    CMD=recall
    if valid abs_path /tmp/recall/../other; then exit 1; fi
    if valid goarch unknown; then exit 1; fi
    valid abs_path /tmp/recall/stage && valid goarch arm64 && valid goarch amd64 || exit 1
    NS=$ns RUN=$run RUN_DIR=$tmp/no-private-run
    down_disturbed_pods() { :; }
    down_run
  ) || fail "ordinary teardown failed around its retained claim: $got"
  [ -f "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$claim" ] || fail 'ordinary teardown deleted the private claim'
  before=$(grep -c '^create Job ' "$RECALL_FAKE_ROOT/events")
  rm -rf -- "$LOADTEST_CLUSTER_ROOT"
  run_cluster "${args[@]}" --recover
  ((RC == 0)) && [ "$(grep -c '^create Job ' "$RECALL_FAKE_ROOT/events")" = "$before" ] || fail 'recovery after ordinary teardown created another writer'
  jq '.metadata.annotations["dispatch-loadtest/binary-sha256"]="wrong"' "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$claim" >"$RECALL_FAKE_ROOT/changed-claim"
  mv "$RECALL_FAKE_ROOT/changed-claim" "$RECALL_FAKE_ROOT/PersistentVolumeClaim.$claim"
  rm -rf -- "$LOADTEST_CLUSTER_ROOT"
  run_cluster "${args[@]}" --recover
  ((RC != 0)) && [ "$(grep -c '^create Job ' "$RECALL_FAKE_ROOT/events")" = "$before" ] || fail 'recovery accepted a different executable identity or created another writer'
  pass 'prepared recall retains bounded metadata before writer deletion; recovery and local reconstruction preserve the full collected protocol without another writer or collector'
}

part_recall_observe() {
  local root=$tmp/observe-recall tools=$tmp/observe-tools
  local source_dir=$tmp/observe-source stage=$tmp/observe-stage
  local observed=$tmp/observation-public full=$tmp/full-public request=$tmp/observe-request.json
  local run=lt-observe-rc1 claim=lt-observe-rc1-evidence uid=11111111-2222-3333-4444-555555555555
  local name version file_version binary_sha head main image goarch approved op
  local -a args inputs=()
  mkdir -p "$root" "$tools" "$source_dir" "$stage/packages/envoy/internal/dispatch/api/core"
  cat >"$tools/kubectl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf . >>"$FAKE_DIR/kubectl-count"
printf '%s\n' "$*" >>"$FAKE_DIR/kubectl.log"
if [ "${1:-}" != -n ] || [ "${2:-}" != "$FAKE_NS" ]; then
  printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"
  exit 2
fi
shift 2
case $1 in
  create)
    doc=$(python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))')
    kind=$(jq -r .kind <<<"$doc") name=$(jq -r .metadata.name <<<"$doc")
    [ ! -e "$OBS_FAKE_ROOT/$kind.$name" ] || exit 1
    jq --arg uid "$OBS_FAKE_UID" '.metadata.uid=$uid | .metadata.resourceVersion="1"' <<<"$doc" >"$OBS_FAKE_ROOT/$kind.$name"
    printf 'create %s %s\n' "$kind" "$name" >>"$OBS_FAKE_ROOT/events"
    ;;
  get)
    case $2 in
      pvc) cat "$OBS_FAKE_ROOT/PersistentVolumeClaim.$3" ;;
      job)
        if [ -e "$OBS_FAKE_ROOT/done.$3" ]; then
          jq --arg state "$(cat "$OBS_FAKE_ROOT/done.$3")" '.status.conditions=[{type:$state,status:"True"}]' "$OBS_FAKE_ROOT/Job.$3"
        else
          cat "$OBS_FAKE_ROOT/Job.$3"
        fi
        ;;
      pods)
        job=${4#job-name=}
        jq -n --arg name "$job-pod" '{items:[{metadata:{name:$name},status:{phase:"Running"}}]}'
        ;;
      *) exit 2 ;;
    esac
    ;;
  exec)
    shift
    [ "$1" != -i ] || shift
    pod=$1 job=${pod%-pod}
    shift
    [ "$1" = -c ] || exit 2
    container=$2
    shift 2
    [ "$1" = -- ] || exit 2
    shift
    work=$OBS_FAKE_ROOT/$job
    mkdir -p "$work/stage" "$work/source" "$work/check"
    case $1 in
      tar) tar -C "$work/stage" -xf - ;;
      touch)
        touch "$work/check/ready"
        if [ "$container" = contract ]; then
          cm=$(jq -r '.spec.template.spec.volumes[] | select(.name == "originals") | .configMap.name' "$OBS_FAKE_ROOT/Job.$job")
          for item in meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
            jq -j --arg item "$item" '.data[$item]' "$OBS_FAKE_ROOT/ConfigMap.$cm" >"$work/source/$item"
          done
          script=$(jq -r '.spec.template.spec.containers[0].command[2]' "$OBS_FAKE_ROOT/Job.$job")
          script=${script//"$OBS_FAKE_STAGE"/"$work/stage"}
          script=${script//"$OBS_FAKE_SOURCE"/"$work/source"}
          script=${script//\/work\/check/"$work/check"}
          if sh -c "$script"; then printf Complete >"$OBS_FAKE_ROOT/done.$job"; else printf Failed >"$OBS_FAKE_ROOT/done.$job"; fi
        else
          [ "$container" = observation ] || exit 2
          touch "$work/check/observation-ready"
        fi
        ;;
      test) [ "$container" = observation ] && [ -e "$work/check/observation-ready" ] ;;
      *) exit 2 ;;
    esac
    ;;
  delete)
    [ "$2" = job ] || [ "$2" = configmap ] || exit 2
    printf 'delete %s %s\n' "$2" "$3" >>"$OBS_FAKE_ROOT/events"
    ;;
  *) exit 2 ;;
esac
EOF
  chmod +x "$tools/kubectl"
  cat >"$source_dir/meaning-recall-check.sh" <<'EOF'
#!/usr/bin/env bash
case $1 in contract | observe-contract) printf '%s\n' "$1" >>"$OBS_FAKE_CONTRACTS" ;; *) exit 76 ;; esac
[ -f "$2/meaning-recall.test" ] && [ -f "$2/packages/envoy/internal/dispatch/api/core/meaning_recall_check_test.go" ] || exit 77
EOF
  for name in meaning-recall-check.md api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
    printf 'synthetic original %s\n' "$name" >"$source_dir/$name"
    inputs+=(--check-input "$source_dir/$name")
  done
  head -c 140000 /dev/zero | tr '\0' x >>"$source_dir/meaning-recall-check.md"
  cp "$source_dir/api__meaning_recall_check_test.go" "$stage/packages/envoy/internal/dispatch/api/core/meaning_recall_check_test.go"
  cp "$source_dir/meaning_recall_contract_test.go.txt" "$stage/packages/envoy/internal/dispatch/api/core/meaning_recall_contract_test.go"
  version=$(cat "$source_dir/meaning-recall-check.md" "$source_dir/meaning-recall-check.sh" "$source_dir/api__meaning_recall_check_test.go" "$source_dir/meaning_recall_contract_test.go.txt" | sha256sum | cut -d' ' -f1)
  file_version=$(
    for name in meaning-recall-check.md meaning-recall-check.sh api__meaning_recall_check_test.go meaning_recall_contract_test.go.txt; do
      printf '%s %s\n' "$name" "$(sha256sum <"$source_dir/$name" | cut -d' ' -f1)"
    done | LC_ALL=C sort | sha256sum | cut -d' ' -f1
  )
  head=$(printf 'a%.0s' {1..40}) main=$(printf 'b%.0s' {1..40})
  image=example.invalid/loadtest@sha256:$(printf 'd%.0s' {1..64})
  case $(uname -m) in x86_64) goarch=amd64 ;; aarch64 | arm64) goarch=arm64 ;; *) fail "unsupported test arch" ;; esac
  printf 'synthetic executable\n' >"$stage/meaning-recall.test"
  binary_sha=$(sha256sum <"$stage/meaning-recall.test" | cut -d' ' -f1)
  printf '%s  meaning-recall.test\n' "$binary_sha" >"$stage/recall-binary.sha256"
  printf '%s\n' "$head" >"$stage/recall-head.txt"
  printf '%s\n' "$main" >"$stage/recall-main.txt"
  printf '%s  -\n' "$version" >"$stage/recall-version.txt"
  approved=$(date -u -d '+6 hours' +%Y-%m-%dT%H:%M:%SZ)
  jq -n --arg attempt "$run" --arg uid "$uid" --arg head "$head" --arg main "$main" --arg version "$version" --arg fv "$file_version" \
    --arg binary "$binary_sha" --arg stage "$stage" --arg approved "$approved" '
    {schema:"recall-observe-request-v1",attempt:$attempt,claim_uid:$uid,head:$head,main:$main,content_version:$version,
     file_version:$fv,binary_sha256:$binary,stage:$stage,approved_until:$approved,frozen_at:"2026-12-26T00:00:00Z",
     production_address:"192.0.2.2",instance_prefix:"scratch-",neighbour_prefix:"nbr_",cache:"unknown",values:{},
     instance:{name:"scratch-observe",address:"192.0.2.1",secret:"scratch-login"},
     seconds:{staging_build:60,transfer:60,readiness:60,observation_work:60,cooperative_stop:30,escalation:30,
       backend_confirmation:60,terminal_persistence:30,collection:60,cleanup:30}}' >"$request"
  export OBS_FAKE_ROOT=$root OBS_FAKE_UID=$uid OBS_FAKE_STAGE=$stage OBS_FAKE_SOURCE=$source_dir OBS_FAKE_CONTRACTS=$root/contracts
  export PATH="$tools:$PATH" LOADTEST_CLUSTER_ROOT=$tmp/observe-local LOADTEST_RUN_NAME=$run RECALL_POLL_SECONDS=0.01
  args=(recall --observe --namespace "$ns" --name "$run" --image "$image" --check-stage "$stage"
    --command-file "$source_dir/meaning-recall-check.sh" --check-version "$version" --check-file-version "$file_version"
    --check-binary-sha "$binary_sha" --check-commit "$head" --check-goarch "$goarch" --check-claim "$claim"
    --check-claim-bytes 32212254720 --check-storage-class standard-rwo --observe-request "$request" "${inputs[@]}")
  for op in contract create_claim submit transfer readiness; do
    run_cluster "${args[@]}" --observe-operation "$op"
    ((RC == 0)) || fail "observe $op failed"
  done
  [ "$(cat "$OBS_FAKE_CONTRACTS")" = $'contract\nobserve-contract' ] || fail "observe contract did not run both full and observation contracts"
  jq -e --arg uid "$uid" --arg image "$image" --arg claim "$claim" '
    .metadata.annotations["dispatch-loadtest/claim-uid"] == $uid
    and .spec.backoffLimit == 0
    and .spec.template.spec.automountServiceAccountToken == false
    and .spec.template.spec.containers[0].image == $image
    and ([.spec.template.spec.containers[0].env[] | select(.name == "DSN_USER" or .name == "DSN_PASSWORD") | .valueFrom.secretKeyRef.name] == ["scratch-login", "scratch-login"])
    and ([.spec.template.spec.volumes[] | select(.name == "evidence") | .persistentVolumeClaim.claimName] == [$claim])' "$OBS_FAKE_ROOT/Job.$run-observe" >/dev/null ||
    fail "rendered observation writer lost tokenless/image/login/claim boundaries"
  cmp -s "$source_dir/api__meaning_recall_check_test.go" "$OBS_FAKE_ROOT/$run-observe/stage/packages/envoy/internal/dispatch/api/core/meaning_recall_check_test.go" ||
    fail "stage transfer changed staged Go source bytes"
  run_cluster "${args[@]}" --observe-operation submit
  ((RC != 0)) || fail "duplicate observation writer submission succeeded"
  (
    source "$cluster"
    printf 'O|unit|connections|setup|rank|0|state|incomplete|seconds|1|reason|deadline\nO|count|connections|rows|unknown\nO|unit|private_row_canary|setup|rank|0|state|completed|seconds|0|reason|\nO|summary|incomplete|measurement_only|version|%s\nO|end|wall_seconds|1|exit|5|version|%s\nPRIVATE_CANARY\nV|pass\nE|wall_seconds|1|exit|0|version|%s\n' "$version" "$version" "$version" |
      recall_observe_protocol >"$observed"
    recall_prepared_protocol "$observed" >"$full"
  ) || fail "observation protocol filter failed"
  [ "$(wc -l <"$observed")" = 4 ] || fail "observation transport dropped units or admitted private/other-mode lines"
  [ ! -s "$full" ] || fail "full-check public filter accepted observation protocol"
  ! grep -q 'PRIVATE_CANARY\|private_row_canary\|^V|\|^E|' "$observed" || fail "observation transport leaked private or qualifying output"
  pass "observation shell transport runs both contracts, renders bounded tokenless writer objects, transfers exact staged bytes and filters strict O protocol"
}
