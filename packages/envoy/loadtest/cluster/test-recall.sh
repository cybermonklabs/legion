# shellcheck shell=bash
# shellcheck disable=SC2154

part_recall_prepared() {
  local root=$tmp/prepared-recall tools=$tmp/prepared-tools
  local source_dir=$tmp/prepared-source stage=$tmp/prepared-stage instance_file=$tmp/prepared-instance.json
  local run=lt-prepared-rc1 claim=lt-prepared-rc1-evidence name version file_version binary_sha got
  local head main image scenario before calls private_dir
  local -a args inputs=()
  mkdir -p "$root" "$tools" "$source_dir" "$stage/packages/envoy/internal/dispatch/api"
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
  cp "$source_dir/api__meaning_recall_check_test.go" "$stage/packages/envoy/internal/dispatch/api/meaning_recall_check_test.go"
  cp "$source_dir/meaning_recall_contract_test.go.txt" "$stage/packages/envoy/internal/dispatch/api/meaning_recall_contract_test.go"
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
  export RECALL_FAKE_CLAIM=$claim FAKE_FAST_SLEEP=5
  export PATH="$tools:$PATH" LOADTEST_CLUSTER_LOADGEN=$tools/loadgen LOADTEST_RUN_NAME=$run
  args=(recall --namespace "$ns" --name "$run" --image "$image" --deadline 60s --dry-run
    --instance prepared-instance --instance-file "$instance_file" --command-file "$source_dir/meaning-recall-check.sh"
    --check-stage "$stage" --check-commit "$head" --check-dsn-env CB_RECALL_COPY_DSN --check-claim "$claim" --check-claim-bytes 32212254720
    --check-version "$version" --check-file-version "$file_version" --check-binary-sha "$binary_sha" "${inputs[@]}"
    --check-env "CB_RECALL_MAIN_SHA=$main" --check-env "CB_RECALL_HEAD_SHA=$head" --check-env CB_RECALL_COPY_MULTIPLE=1
    --check-env CB_RECALL_OUT=/work/recall-private/output --check-env "CB_RECALL_FILES=$source_dir" --check-env "CB_RECALL_BINARY_SHA256=$binary_sha")
  for scenario in success nonzero no-exit logs-failed annotation-failed m-version e-version e-exit large-protocol; do
    export RECALL_FAKE_ROOT=$root/$scenario LOADTEST_CLUSTER_ROOT=$tmp/prepared-local-$scenario
    export RECALL_FAKE_EXIT=0 RECALL_FAKE_NO_EXIT= RECALL_FAKE_LOG_FAIL=
    mkdir -p "$RECALL_FAKE_ROOT"
    printf 'M|head|%s|main|%s|multiple|1|version|%s\nV|pass\nE|wall_seconds|7|exit|0|version|%s\n' "$head" "$main" "$version" "$version" >"$RECALL_FAKE_ROOT/protocol"
    case $scenario in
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
    esac
    run_cluster "${args[@]}"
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
    {
      cat "$RECALL_FAKE_ROOT/protocol"
      printf 'PRIVATE_CANARY_STDOUT\n'
    } >"$private_dir/outcome/stdout"
    printf 'PRIVATE_CANARY_STDERR\n' >"$private_dir/outcome/stderr"
    chmod 600 "$private_dir/outcome/stdout" "$private_dir/outcome/stderr"
    calls=$(wc -c <"$fake/kubectl-count")
    run_cluster "${args[@]}" --reconstruct-from "$private_dir" --reconstruct-out "$got"
    ((RC == 0)) && [ "$(wc -c <"$fake/kubectl-count")" = "$calls" ] || fail "prepared $scenario reconstruction made a kubectl call or failed"
    jq -e '.collection_pending == false' "$got/recall.json" >/dev/null || fail 'reconstruction left a provisional record'
    cmp -s "$got/recall.log" "$RECALL_FAKE_ROOT/protocol" || fail "prepared $scenario dropped collected public protocol lines"
    if [ "$scenario" = success ] || [ "$scenario" = annotation-failed ] || [ "$scenario" = large-protocol ]; then
      jq -e '.outcome == "pass" and .verdict == "pass" and .exit_status == 0 and .took_s == 7 and .terminal.job_uid == "writer-uid" and .terminal.pod_uid == "pod-uid"' "$got/recall.json" >/dev/null || fail "prepared $scenario lost actual terminal identity or protocol"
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
    run_cluster "${args[@]}" --recover
    ((RC == 0)) && cmp -s "$got/recall.json" "$RECALL_FAKE_ROOT/provisional.json" && cmp -s "$got/recall.log" "$RECALL_FAKE_ROOT/provisional.log" || fail "prepared $scenario could not recover the same metadata after staging/Job deletion"
    calls=$(wc -c <"$fake/kubectl-count")
    run_cluster "${args[@]}" --reconstruct-from "$private_dir" --reconstruct-out "$got"
    ((RC == 0)) && [ "$(wc -c <"$fake/kubectl-count")" = "$calls" ] &&
      cmp -s "$got/recall.json" "$RECALL_FAKE_ROOT/expected.json" && cmp -s "$got/recall.log" "$RECALL_FAKE_ROOT/expected.log" ||
      fail "prepared $scenario could not reconstruct the full collected outcome after issue-pod replacement"
    [ "$(grep -c '^create Job ' "$RECALL_FAKE_ROOT/events")" = "$before" ] || fail 'recovery created a second writer'
    mv "$source_dir.saved" "$source_dir"
    mv "$stage.saved" "$stage"
    mv "$instance_file.saved" "$instance_file"
  done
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
