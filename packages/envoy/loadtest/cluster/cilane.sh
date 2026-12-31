# shellcheck shell=bash

CI_LANE_FILE=ci-lane.json
CI_LANE_DISPATCH=/usr/local/bin/envoy-dispatch
CI_LANE_CONTROL_SECONDS=300
CI_BACKFILL_SECONDS=86400
CI_BACKFILL_POLL_SECONDS=30
CI_BACKFILL_SPACING=50ms
CI_BACKFILL_FAKE_CORE=250000
CI_BACKFILL_POD=ci-backfill
CI_BACKFILL_POD_SECONDS=600
CI_BACKFILL_POD_RESOURCES='{"requests":{"cpu":"1","memory":"2Gi","ephemeral-storage":"1Gi"},"limits":{"cpu":"1","memory":"2Gi","ephemeral-storage":"1Gi"}}'
CI_BACKFILL_PACE=packages/envoy/cmd/dispatch/ci_backfill_pace.go
CI_BACKFILL_SETTINGS=packages/envoy/cmd/dispatch/settings_ci_backfill.go
CI_BACKFILL_MAIN_REF=refs/remotes/origin/main
CI_BACKFILL_HOOK=(
  packages/envoy/cmd/dispatch/ci-backfill-job.jq
  packages/envoy/cmd/dispatch/ci_backfill.go
  packages/envoy/cmd/dispatch/ci_backfill_pace.go
  packages/envoy/cmd/dispatch/ci_backfill_spacing_test.go
  packages/envoy/cmd/dispatch/settings_ci_backfill.go
  packages/envoy/cmd/dispatch/test_hooks.go
)
CI_LANE_ID_PREFIX=loadtest-
CI_REPAIRS_DURABLE=listener-ci-repairs
CI_REPAIRS_READS=10
CI_LANE_JSON=null CI_LANE_BACKFILL=null
CI_LANE_SERVING="" CI_LANE_GENERATION=0 CI_LANE_OP=none CI_LANE_CHECK_RUNS="" CI_LANE_ID=""
CI_BACKFILL_COMMIT="" CI_BACKFILL_IMAGE="" CI_BACKFILL_CHECK=null CI_BACKFILL_CHECKED=""

ci_lane_check_opts() {
  local cmd=$1
  if [ -n "${OPT[ci-lane]+set}" ]; then
    [ "${OPT[ci-lane]}" = serve ] || die "$cmd: --ci-lane '${OPT[ci-lane]}' is not serve, the run's switch of the copy's CI lane to serving"
    [ "${OPT[database]:-incluster}" = incluster ] ||
      die "$cmd: --ci-lane serve reads the copy's CI lane in its Postgres pod, and --database ${OPT[database]} is a database outside the pod"
  fi
  CI_BACKFILL_COMMIT=${OPT[ci-backfill-commit]:-}
  if [ -z "$CI_BACKFILL_COMMIT" ]; then
    [ -z "${OPT[ci-backfill-image]:-}${OPT[ci-backfill-check]:-}" ] ||
      die "$cmd: --ci-backfill-image and --ci-backfill-check belong to --ci-backfill-commit"
    return 0
  fi
  [ "${OPT[database]:-incluster}" = incluster ] ||
    die "$cmd: --ci-backfill-commit runs the backfill of the run's switch of the copy's CI lane, which the run makes only in the copy's Postgres pod, and --database ${OPT[database]} is a database outside the pod"
  valid commit "$CI_BACKFILL_COMMIT" || die "$cmd: --ci-backfill-commit '$CI_BACKFILL_COMMIT' is not a full 40-hex commit sha"
  incluster_arm_image "$cmd" "$CI_BACKFILL_COMMIT" ci-backfill-image
  if [ -n "$IN_CLUSTER" ]; then
    [ -n "${OPT[ci-backfill-check]:-}" ] ||
      die "$cmd (in-cluster): --ci-backfill-check FILE is required with --ci-backfill-commit: in-cluster mode has no git to check the backfill commit against the checkout's head and the main commit it last merged, and no registry to read the commit's image, so run-job checks them and carries its record in that file"
    [ -f "${OPT[ci-backfill-check]}" ] || die "$cmd: --ci-backfill-check '${OPT[ci-backfill-check]}' is not a file"
    valid commit "${LOADTEST_CLUSTER_COMMIT:-}" ||
      die "$cmd (in-cluster): --ci-backfill-check is run-job's check made at its checkout's head, which must be this cluster.sh's own commit, and LOADTEST_CLUSTER_COMMIT ('${LOADTEST_CLUSTER_COMMIT:-}'), which the loadtest image sets from its build's LEGION_COMMIT, is no full 40-hex commit sha; run a loadtest image built with LEGION_COMMIT"
  else
    [ -z "${OPT[ci-backfill-check]:-}" ] ||
      die "$cmd: --ci-backfill-check is run-job's record for in-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1); outside it cluster.sh checks the backfill commit itself"
  fi
}

ci_backfill_hook_json() { jq -nc '$ARGS.positional' --args "${CI_BACKFILL_HOOK[@]}"; }

ci_backfill_hook_file() {
  local file
  for file in "${CI_BACKFILL_HOOK[@]}"; do [ "$1" != "$file" ] || return 0; done
  return 1
}

ci_backfill_blob() { git -C "$REPO_DIR" rev-parse -q --verify "$1:$2" 2>/dev/null || true; }

ci_backfill_hook_required() {
  local cmd=$1 main=$2 settings pace
  local declaration='const[[:space:]]+backfillSpacingSetting[[:space:]]*=[[:space:]]*"DISPATCH_TEST_CI_BACKFILL_SPACING"'
  local reader='testHookDuration\([[:space:]]*env[[:space:]]*,[[:space:]]*backfillSpacingSetting[[:space:]]*,[[:space:]]*testHooksOn\(env\)[[:space:]]*,[[:space:]]*&pace\.spacing[[:space:]]*\)'
  command -v git >/dev/null || die "$cmd: the CI lane's switch reads whether measured build $main's ci-backfill takes the spacing hook in this checkout's git store, and git is not on PATH"
  git -C "$REPO_DIR" cat-file -e "$main^{commit}" 2>/dev/null ||
    die "$cmd: the CI lane's switch reads whether measured build $main's ci-backfill takes the spacing hook, and $main is not a commit in this checkout's git store ($REPO_DIR); fetch it (jj git fetch); the run stops before load"
  settings=$(git -C "$REPO_DIR" cat-file -p "$main:$CI_BACKFILL_SETTINGS" 2>/dev/null) || settings=""
  pace=$(git -C "$REPO_DIR" cat-file -p "$main:$CI_BACKFILL_PACE" 2>/dev/null) || pace=""
  [[ $settings =~ $declaration && $pace =~ $reader ]] ||
    die "$cmd: the CI lane's switch runs the full backfill, and measured build $main does not declare DISPATCH_TEST_CI_BACKFILL_SPACING in $CI_BACKFILL_SETTINGS and read it for the pace in $CI_BACKFILL_PACE, so its calls would go 1 s apart, a ten-times copy's backfill ~55 h, past CI_BACKFILL_SECONDS; give --ci-backfill-commit, main plus the spacing hook, whose envoy-dispatch runs it in a pod of its own; the run stops before load"
}

ci_backfill_main() {
  local cmd=$1 head=$2 merge parents p rc main=""
  local -a list
  merge=$(git -C "$REPO_DIR" rev-list --first-parent --min-parents=2 -n 1 "$head") ||
    die "$cmd: reading the merges on this checkout's head $head's first-parent history failed; nothing was started"
  [ -n "$merge" ] ||
    die "$cmd: this checkout's head $head's first-parent history holds no merge, so it names no main commit it last merged; merge main into it; nothing was started"
  parents=$(git -C "$REPO_DIR" rev-list --parents -n 1 "$merge") || die "$cmd: reading the parents of $merge, this checkout's head $head's last merge, failed"
  read -r -a list <<<"$parents"
  list=("${list[@]:1}")
  ((${#list[@]} == 2)) ||
    die "$cmd: this checkout's head $head's last merge $merge has ${#list[@]} parents (${list[*]}), so which of them is the main commit it merged is ambiguous; nothing was started"
  for p in "${list[@]}"; do
    rc=0
    git -C "$REPO_DIR" merge-base --is-ancestor "$p" "$CI_BACKFILL_MAIN_REF" 2>/dev/null || rc=$?
    case $rc in
      0) main+="${main:+ }$p" ;;
      1) ;;
      *) die "$cmd: this checkout's git store ($REPO_DIR) could not say whether $p, a parent of its head $head's last merge $merge, is in $CI_BACKFILL_MAIN_REF's history, which names main; fetch main (jj git fetch); nothing was started" ;;
    esac
  done
  case $main in
    "") die "$cmd: neither parent of this checkout's head $head's last merge $merge (${list[*]}) is in $CI_BACKFILL_MAIN_REF's history, so that merge is not of main, or the ref is older than the main commit it merged; fetch main (jj git fetch); nothing was started" ;;
    *" "*) die "$cmd: both parents of this checkout's head $head's last merge $merge ($main) are in $CI_BACKFILL_MAIN_REF's history, so which main commit it merged is ambiguous; nothing was started" ;;
  esac
  printf '%s %s\n' "$main" "$merge"
}

ci_backfill_check() {
  local cmd=$1 main=$2 backfill=$3 head last merge parents changed file others="" image
  local -a hooked=()
  command -v git >/dev/null ||
    die "$cmd: --ci-backfill-commit is checked against this checkout's head and the main commit it last merged, in its git store, and git is not on PATH"
  head=$(git -C "$REPO_DIR" rev-parse -q --verify 'HEAD^{commit}') ||
    die "$cmd: this checkout ($REPO_DIR) has no head commit to check --ci-backfill-commit $backfill against; nothing was started"
  last=$(ci_backfill_main "$cmd" "$head") || exit 1
  read -r last merge <<<"$last"
  [ "$main" = "$last" ] ||
    die "$cmd: the measured build $main is not $last, the main commit this checkout's head $head last merged (the parent of its last merge $merge that $CI_BACKFILL_MAIN_REF holds); measure $last, or check out the head that last merged $main; nothing was started"
  git -C "$REPO_DIR" cat-file -e "$backfill^{commit}" 2>/dev/null ||
    die "$cmd: --ci-backfill-commit $backfill is not a commit in this checkout's git store ($REPO_DIR); fetch it (jj git fetch); nothing was started"
  parents=$(git -C "$REPO_DIR" rev-list --parents -n 1 "$backfill") ||
    die "$cmd: reading the parents of --ci-backfill-commit $backfill failed"
  parents=${parents#"$backfill"}
  parents=${parents# }
  [ "$parents" = "$main" ] ||
    die "$cmd: --ci-backfill-commit $backfill's parents are '$parents', not the measured build $main alone: the backfill commit is main plus the spacing hook's files; the run stops before load"
  changed=$(git -C "$REPO_DIR" diff --name-only --no-renames "$main" "$backfill") ||
    die "$cmd: git diff of --ci-backfill-commit $backfill against the measured build $main failed"
  while IFS= read -r file; do
    [ -n "$file" ] || continue
    if ci_backfill_hook_file "$file"; then hooked+=("$file"); else others+=" $file"; fi
  done <<<"$changed"
  [ -z "$others" ] ||
    die "$cmd: --ci-backfill-commit $backfill changes, beside the spacing hook's files, the measured build $main's$others, so its backfill could write what the measured build's would not; the run stops before load"
  for file in "${CI_BACKFILL_HOOK[@]}"; do
    [ "$(ci_backfill_blob "$backfill" "$file")" = "$(ci_backfill_blob "$head" "$file")" ] ||
      die "$cmd: --ci-backfill-commit $backfill's $file is not byte-equal to this checkout's head $head's, so its backfill is not main's with the head's spacing hook alone; the run stops before load"
  done
  image=$(commit_image "$backfill") || {
    [ $? -eq 3 ] || exit 1
    die "$cmd: no image $ENVOY_IMAGE_REPO:$backfill or $ENVOY_IMAGE_REPO:test-$backfill, which the backfill pod runs: publish the backfill commit's candidate image $ENVOY_IMAGE_REPO:test-$backfill (An image for a commit, above); the run stops before load"
  }
  jq -nc --arg h "$head" --arg m "$main" --arg b "$backfill" --arg i "$image" --arg at "$(utc_now)" --argjson hook "$(ci_backfill_hook_json)" \
    '{head: $h, main: $m, backfill: $b, image: $i, checked_at: $at, hook: $hook, files: $ARGS.positional}' --args "${hooked[@]}"
}

ci_lane_hook_check() {
  local cmd=$1 main=$2 head
  if [ -n "$IN_CLUSTER" ]; then
    if [ -n "$CI_BACKFILL_COMMIT" ]; then
      CI_BACKFILL_CHECK=$(jq -ce --arg m "$main" --arg b "$CI_BACKFILL_COMMIT" --arg i "${OPT[ci-backfill-image]}" --argjson hook "$(ci_backfill_hook_json)" '
        select(keys == ["backfill", "checked_at", "files", "head", "hook", "image", "main"]
          and .main == $m and .backfill == $b and .image == $i and .hook == $hook and (.head | type == "string" and test("^[0-9a-f]{40}$"))
          and (.checked_at | type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))
          and (.files | type == "array" and all(.[]; IN($hook[]))))' "${OPT[ci-backfill-check]}" 2>/dev/null) ||
        die "$cmd: --ci-backfill-check '${OPT[ci-backfill-check]}' is not run-job's record of backfill commit $CI_BACKFILL_COMMIT, its image ${OPT[ci-backfill-image]}, on measured build $main under this cluster.sh's hook files; nothing was started"
      head=$(jq -r .head <<<"$CI_BACKFILL_CHECK")
      [ "$head" = "$LOADTEST_CLUSTER_COMMIT" ] ||
        die "$cmd: --ci-backfill-check '${OPT[ci-backfill-check]}' is run-job's check at head $head, and this cluster.sh is commit $LOADTEST_CLUSTER_COMMIT's (LOADTEST_CLUSTER_COMMIT, its image's LEGION_COMMIT), so the hook files it held byte-equal are another build's; run run-job from a checkout at $LOADTEST_CLUSTER_COMMIT, or the loadtest image of $head; nothing was started"
    elif [ -z "${OPT[ci-lane]:-}" ]; then
      die "$cmd: the copy serves the CI lane as restored, so the run switches it, and in-cluster mode has no git to read whether measured build $main's ci-backfill takes the spacing hook; give --ci-lane serve, which run-job checks before it prints the Job, or --ci-backfill-commit with run-job's record; the run stops before load"
    fi
  elif [ -n "$CI_BACKFILL_COMMIT" ]; then
    CI_BACKFILL_CHECK=$(ci_backfill_check "$cmd" "$main" "$CI_BACKFILL_COMMIT") || exit 1
  else
    ci_backfill_hook_required "$cmd" "$main"
  fi
  CI_BACKFILL_CHECKED=1
  [ -n "$CI_BACKFILL_COMMIT" ] || return 0
  CI_BACKFILL_IMAGE=$(jq -r .image <<<"$CI_BACKFILL_CHECK")
  note "$cmd: the CI lane's backfill runs envoy-dispatch of backfill commit $CI_BACKFILL_COMMIT ($CI_BACKFILL_IMAGE), measured build $main with head $(jq -r .head <<<"$CI_BACKFILL_CHECK")'s spacing hook files alone, in a pod of its own"
}

ci_lane_builds_check() {
  local cmd=$1 main=$2
  { [ -n "$main" ] && [ -n "${OPT[ci-lane]:-}$CI_BACKFILL_COMMIT" ]; } || return 0
  ci_lane_hook_check "$cmd" "$main"
}

ci_lane_runjob() {
  local -a args=("$@")
  local -A given=()
  local i lane="" main="" backfill="" image="" record want
  for ((i = 0; i < ${#args[@]}; i++)); do
    case ${args[i]} in
      --ci-lane | --dispatch-commit | --ci-backfill-commit | --ci-backfill-image)
        [ -z "${given[${args[i]}]:-}" ] ||
          die "run-job: ${args[i]} appears twice in the cluster.sh args; cluster.sh takes one as the flag and another as a flag's value, or refuses it given twice, so run-job cannot tell which to check; give it once; no manifest was printed"
        given[${args[i]}]=1
        ;;&
      --ci-lane) lane=${args[i + 1]:-} ;;
      --dispatch-commit) main=${args[i + 1]:-} ;;
      --ci-backfill-commit) backfill=${args[i + 1]:-} ;;
      --ci-backfill-image) image=${args[i + 1]:-} ;;
      --ci-backfill-check) die "run-job: --ci-backfill-check is the record run-job writes itself from --dispatch-commit and --ci-backfill-commit; drop it" ;;
    esac
  done
  { [ "$lane" = serve ] || [ -n "$backfill" ]; } || return 0
  [ -n "$main" ] ||
    die "run-job: the CI lane's switch is checked against the measured build, --dispatch-commit, before the Job is printed, and the args name none (tenfold takes it)"
  valid commit "$main" || die "run-job: --dispatch-commit '$main' is not a full 40-hex commit sha"
  if [ -z "$backfill" ]; then
    ci_backfill_hook_required run-job "$main"
    return 0
  fi
  valid commit "$backfill" || die "run-job: --ci-backfill-commit '$backfill' is not a full 40-hex commit sha"
  record=$(ci_backfill_check run-job "$main" "$backfill") || exit 1
  want=$(jq -r .image <<<"$record")
  [ "$image" = "$want" ] ||
    die "run-job: --ci-backfill-image '$image' is not backfill commit $backfill's image $want (the digest of $ENVOY_IMAGE_REPO:$backfill, else of $ENVOY_IMAGE_REPO:test-$backfill), which the Job's backfill pod runs; no manifest was printed"
  printf '%s\n' "$record"
}

ci_lane_run_check() {
  [ -n "${OPT[ci-lane]:-}" ] || return 0
  [ "$(state '.database // "incluster"')" = incluster ] ||
    die "replay-mix: --ci-lane serve reads the copy's CI lane in its Postgres pod, and run $RUN's database is outside the pod; nothing was started"
  [ -n "$(state '.github_fake // empty | .latency')" ] ||
    die "replay-mix: --ci-lane serve runs the full CI backfill, whose reads the GitHub fake answers, and run $RUN names no --github-fake; nothing was started"
}

ci_lane_read() {
  local name=$1 script out err why fields
  local -a lane
  copy_load_state
  put_loadgen
  err=$(mktemp "${TMPDIR:-/tmp}/ci-lane-read.XXXXXX") || die "replay-mix $name: the CI lane: making a file for loadgen ci-lane's errors failed"
  script=$(printf 'DSN_DBNAME=dispatch\n%s\n/work/loadgen ci-lane %s\n' "$COPY_DSN_ENV_PREFIX" "$COPY_TARGET")
  if ! out=$(runner_exec -i sh -c "$script" sh </dev/null 2>"$err"); then
    why=$(tr '\n' ' ' <"$err")
    rm -f -- "$err"
    die "replay-mix $name: the CI lane: loadgen ci-lane read nothing of run $RUN's database through the copy target guard ($COPY_TARGET_NOTE): $why; the run stops before load"
  fi
  rm -f -- "$err"
  fields=$(jq -rs 'if length != 1 then error("not one reading") else .[0] end
    | if .view == false then empty
      elif .view == true and (.serving | type == "boolean") and (.generation | type == "number" and . >= 0 and . == floor)
        and (.op | IN("activate", "suspend", "none")) and (.id | type == "string" and (contains("\n") | not))
        and (.check_runs | type == "number" and . >= 0)
      then (if .serving then "t" else "f" end), .generation, .op, (if .check_runs > 0 then "t" else "f" end), .id
      else error("not a reading of the lane") end' <<<"$out" 2>/dev/null) ||
    die "replay-mix $name: the CI lane: loadgen ci-lane answered '$out', not its reading of the lane: serving, generation, op and id of the latest control, and check runs"
  if [ -z "$fields" ]; then
    CI_LANE_SERVING="" CI_LANE_GENERATION=0 CI_LANE_OP=none CI_LANE_CHECK_RUNS="" CI_LANE_ID=""
    return 0
  fi
  mapfile -t lane <<<"$fields"
  CI_LANE_SERVING=${lane[0]} CI_LANE_GENERATION=${lane[1]} CI_LANE_OP=${lane[2]} CI_LANE_CHECK_RUNS=${lane[3]} CI_LANE_ID=${lane[4]:-}
}

ci_lane_empty() {
  die "replay-mix $1: the copy serves the CI lane (ci_lane_serving true) and ci_check_runs holds no row $2, so its results routes would read an empty CI record; the run stops before load"
}

ci_lane_dispatch() {
  local pod=$1 seconds=$2
  shift 2
  copy_exec "$pod" envoy-dispatch "the Dispatch pod $pod" -i -t "$seconds" "$CI_LANE_DISPATCH" "$@"
}

ci_lane_control() {
  local name=$1 pod=$2 op=$3 gen=$4 id=${5:-} evidence=${6:-} args out rc
  args=(ci-lane "$op" --generation "$gen")
  [ -z "$id" ] || args+=(--id "$id")
  [ -z "$evidence" ] || args+=(--evidence -)
  out=$(ci_lane_dispatch "$pod" "$CI_LANE_CONTROL_SECONDS" "${args[@]}" <<<"$evidence" 2>&1) || {
    rc=$?
    die "replay-mix $name: the CI lane's step stopped the run before load: envoy-dispatch ${args[*]} exited $rc: $(tr '\n' ' ' <<<"$out")"
  }
  note "replay-mix $name: the CI lane: $out"
}

ci_lane_fake() {
  local name=$1 pod=$2 method=$3 path=$4 body=${5:-} args out rc
  args=(curl -fsS --max-time 30 -X "$method")
  [ -z "$body" ] || args+=(-H 'Content-Type: application/json' --data "$body")
  out=$(copy_exec "$pod" envoy-dispatch "the Dispatch pod $pod" "${args[@]}" "http://github-fake.$NS.svc:9022$path" </dev/null 2>&1) || {
    rc=$?
    die "replay-mix $name: the CI lane's step stopped the run before load: $method $path of the GitHub fake, sent from $pod, failed ($rc): $(tr '\n' ' ' <<<"$out")"
  }
  printf '%s\n' "$out"
}

ci_lane_streams() {
  local name=$1 claim
  claim=$(state ".hub_claim_gi // $HUB_CLAIM_DEFAULT_GI") && [[ $claim =~ ^[1-9][0-9]*$ ]] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading the hub's claim from $STATE failed (read '${claim:-}')"
  nats_provision "ci-lane-streams-$name" "the CI copy and receipt streams with their consumers, each stream's byte limit a hub pod's whole claim of ${claim}Gi" \
    -ci-evidence -ci-evidence-max-bytes "$((claim * 1073741824))"
}

ci_backfill_pod_start() {
  local name=$1 pod=$2 pods spec deadline found billing
  copy_is_ours "the pod $CI_BACKFILL_POD" ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the lock does not give this run the pod $CI_BACKFILL_POD (above)"
  kube_for 360 delete pod "$CI_BACKFILL_POD" --ignore-not-found --wait=true --timeout=300s >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: deleting a pod $CI_BACKFILL_POD left by an earlier step failed"
  pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: listing the Dispatch pods failed"
  billing=$(run_billing_label_key) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the run's billing label key could not be read (above)"
  # shellcheck disable=SC2016 # $p, $name, $image, $rl, $run, $role, $res, $billing and $s are jq's variables
  spec=$(jq -ce --arg p "$pod" --arg name "$CI_BACKFILL_POD" --arg image "$CI_BACKFILL_IMAGE" --arg rl "$RUN_LABEL" --arg run "$RUN" \
    --arg role "$ROLE_LABEL" --argjson res "$CI_BACKFILL_POD_RESOURCES" --arg billing "$billing" '
    [.items[] | select(.metadata.name == $p)][0] as $d | $d.spec as $s
    | {apiVersion: "v1", kind: "Pod",
        metadata: {name: $name,
          labels: (($d.metadata.labels // {}) | with_entries(select(.key == "app.kubernetes.io/part-of" or ($billing != "" and .key == $billing)))
            + {($rl): $run, ($role): $name}),
          annotations: {"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}},
        spec: ({restartPolicy: "Never", terminationGracePeriodSeconds: 5,
          automountServiceAccountToken: $s.automountServiceAccountToken, enableServiceLinks: $s.enableServiceLinks,
          serviceAccountName: $s.serviceAccountName, securityContext: $s.securityContext, hostAliases: $s.hostAliases,
          containers: [$s.containers[] | select(.name == "envoy-dispatch")
            | {name, image: $image, command: ["sleep", "infinity"], env, envFrom, volumeMounts, securityContext, resources: $res}
            | with_entries(select(.value != null))],
          volumes: $s.volumes} | with_entries(select(.value != null)))}
    | select(.spec.containers | length == 1)' <<<"$pods") ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the Dispatch pod $pod holds no container envoy-dispatch to make the pod $CI_BACKFILL_POD from"
  kube create -f - <<<"$spec" >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: kubectl could not create the pod $CI_BACKFILL_POD"
  deadline=$(($(now) + CI_BACKFILL_POD_SECONDS))
  until found=$(find_pod "$CI_BACKFILL_POD" "$CI_BACKFILL_POD" 2>/dev/null) && [ -n "$found" ]; do
    (($(now) < deadline)) ||
      die "replay-mix $name: the CI lane's step stopped the run before load: the pod $CI_BACKFILL_POD of $CI_BACKFILL_IMAGE was not running within $CI_BACKFILL_POD_SECONDS s (kubectl -n $NS describe pod $CI_BACKFILL_POD says why)"
    sleep 3
  done
  note "replay-mix $name: the CI lane: the pod $CI_BACKFILL_POD runs head $CI_BACKFILL_COMMIT's image $CI_BACKFILL_IMAGE with the Dispatch pod $pod's settings, the copy's database, NATS and GitHub fake"
  printf '%s\n' "$found"
}

ci_backfill_pod_delete() {
  local name=$1
  copy_is_ours "the pod $CI_BACKFILL_POD" || return 0
  kube_for 360 delete pod "$CI_BACKFILL_POD" --ignore-not-found --wait=true --timeout=300s >/dev/null ||
    note "replay-mix $name: the CI lane: deleting the pod $CI_BACKFILL_POD failed; down deletes it with the run's other objects"
}

ci_lane_backfill() {
  local name=$1 pod=$2 runner=$3 dir=$4 base=/home/envoy/ci-backfill-$1 args=() owner got="" deadline rc ended line stop="" answer made up back spacing
  local commit image said
  shift 4
  for owner in "$@"; do args+=(--steady-hour "$owner=0"); done
  said=${args[*]}
  [ -z "$SOURCE_DATA" ] || said="--steady-hour <owner>=0 for each of $# owners"
  commit=$(state .dispatch_commit) image=$(state .images.dispatch)
  [ "$runner" = "$pod" ] || commit=$CI_BACKFILL_COMMIT image=$CI_BACKFILL_IMAGE
  answer=$(ci_lane_fake "$name" "$pod" POST /_githubfake/ci-made) || exit 1
  made=$(jq -er '.made_at | select(type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))' <<<"$answer" 2>/dev/null) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: POST /_githubfake/ci-made of the GitHub fake answered '$answer', which names no made_at"
  answer=$(ci_lane_fake "$name" "$pod" PUT /_githubfake/limits "{\"core\":$CI_BACKFILL_FAKE_CORE}") || exit 1
  up=$(jq -e --argjson c "$CI_BACKFILL_FAKE_CORE" '.core | select(. == $c)' <<<"$answer" 2>/dev/null) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: PUT /_githubfake/limits {\"core\":$CI_BACKFILL_FAKE_CORE} of the GitHub fake answered '$answer', not that core limit"
  note "replay-mix $name: the CI lane: the GitHub fake stamps every head's check suites, check runs and workflow runs as made at $made, and answers a core rate limit of $up until the backfill ends"
  note "replay-mix $name: the CI lane: envoy-dispatch ci-backfill $said of commit $commit in $runner with DISPATCH_TEST_HOOKS=1 and DISPATCH_TEST_CI_BACKFILL_SPACING=$CI_BACKFILL_SPACING, its reads answered by the GitHub fake: each installation's reading is 0, since only the copy's own loops spend the fake's budget, its calls go $CI_BACKFILL_SPACING apart, and the backfill still waits while the fake's remaining count is at or under 60% of its limit"
  # shellcheck disable=SC2016 # expanded by the backfill pod's sh
  if ! copy_exec "$runner" envoy-dispatch "the pod $runner" sh -c 'b=$1; shift; rm -f "$b.rc"; ( "$@" >"$b.log" 2>&1; printf "%s %s\n" "$?" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$b.rc" ) </dev/null >/dev/null 2>&1 & echo "$!" >"$b.pid"' \
    sh "$base" env DISPATCH_TEST_HOOKS=1 "DISPATCH_TEST_CI_BACKFILL_SPACING=$CI_BACKFILL_SPACING" "$CI_LANE_DISPATCH" ci-backfill "${args[@]}" </dev/null >/dev/null; then
    stop="envoy-dispatch ci-backfill was not started in $runner"
  else
    deadline=$(($(now) + CI_BACKFILL_SECONDS))
    while :; do
      # shellcheck disable=SC2016 # expanded by the backfill pod's sh
      if got=$(kube_read exec "$runner" -c envoy-dispatch -- sh -c 'cat "$1.rc" 2>/dev/null || { kill -0 "$(cat "$1.pid")" 2>/dev/null && echo running; }' sh "$base" 2>/dev/null); then
        case $got in
          running) ;;
          [0-9]*) break ;;
          *)
            stop="envoy-dispatch ci-backfill's process in $runner is gone and left no exit status"
            break
            ;;
        esac
      else
        note "replay-mix $name: the CI lane: reading the backfill's exit status in $runner failed; it reads again in $CI_BACKFILL_POLL_SECONDS s"
      fi
      if (($(now) >= deadline)); then
        stop="envoy-dispatch ci-backfill did not end within $CI_BACKFILL_SECONDS s"
        break
      fi
      sleep "$CI_BACKFILL_POLL_SECONDS"
    done
  fi
  answer=$(ci_lane_fake "$name" "$pod" DELETE /_githubfake/limits) || exit 1
  back=$(jq -e '.core | select(type == "number")' <<<"$answer" 2>/dev/null) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: DELETE /_githubfake/limits of the GitHub fake answered '$answer', which names no core limit"
  note "replay-mix $name: the CI lane: the GitHub fake answers production's core rate limit of $back again"
  [ -z "$stop" ] || die "replay-mix $name: the CI lane's step stopped the run before load: $stop"
  read -r rc ended <<<"$got"
  kube_read exec "$runner" -c envoy-dispatch -- cat "$base.log" >"$dir/ci-backfill.log" 2>/dev/null ||
    note "replay-mix $name: the CI lane: reading the backfill's log $base.log from $runner failed"
  ((rc == 0)) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: envoy-dispatch ci-backfill exited $rc: $(log_said 5 "$dir/ci-backfill.log")"
  line=$(grep '^ci-backfill: started ' "$dir/ci-backfill.log" 2>/dev/null | tail -n 1) || line=""
  [[ $line =~ ^ci-backfill:\ started\ ([^,]+),\ last\ call\ [^,]+,\ ([0-9]+)\ heads\ listed,\ ([0-9]+)\ heads\ read,.*\ ([0-9]+)\ objects\ published, ]] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: envoy-dispatch ci-backfill exited 0 and its log holds no last line (ci-backfill: started ...)"
  [ -z "$SOURCE_DATA" ] || line=$(sed -E 's/; [^;:]+: reading /; an owner: reading /g' <<<"$line")
  spacing=$(grep -m 1 "^ci-backfill: DISPATCH_TEST_CI_BACKFILL_SPACING: each installation's calls go at least [^ ]* apart" "$dir/ci-backfill.log") || spacing=""
  spacing=${spacing#*at least }
  spacing=${spacing%% apart*}
  if [ -z "$spacing" ]; then
    spacing=1s
    note "replay-mix $name: the CI lane: the backfill's log names no spacing, so the build's ci-backfill reads no DISPATCH_TEST_CI_BACKFILL_SPACING and kept 1 s between each installation's calls"
  fi
  CI_LANE_BACKFILL=$(jq -nc --arg s "${BASH_REMATCH[1]}" --arg e "$ended" --argjson l "${BASH_REMATCH[2]}" --argjson n "${BASH_REMATCH[3]}" \
    --argjson m "${BASH_REMATCH[4]}" --arg line "$line" --arg sp "$spacing" --argjson up "$up" --argjson back "$back" --arg made "$made" \
    --arg commit "$commit" --arg image "$image" --arg pod "$runner" --arg measured "$(state .dispatch_commit)" --argjson check "$CI_BACKFILL_CHECK" \
    '{started_at: $s, ended_at: $e, heads_listed: $l, heads_written: $n, objects_published: $m, last_line: $line,
      spacing: $sp, fake_core_limit: $up, fake_core_limit_after: $back, fake_ci_made_at: $made,
      commit: $commit, image: $image, pod: $pod, measured_commit: $measured}
      + (if $check == null then {} else {head: $check.head, check: $check} end)')
  note "replay-mix $name: the CI lane: $line"
}

ci_lane_setup() {
  local name=$1 dir=$2 why="" copied before
  local -a restore=()
  CI_LANE_JSON=null CI_LANE_BACKFILL=null
  ci_lane_read "$name"
  if [ -z "$CI_LANE_SERVING" ]; then
    [ -z "${OPT[ci-lane]:-}" ] ||
      die "replay-mix $name: --ci-lane serve: the copy holds no view ci_lane_serving, so its build has no CI lane to serve; the run stops before load"
    CI_LANE_JSON='{"copied":null,"switched":false}'
    note "replay-mix $name: the CI lane: the copy's build holds no view ci_lane_serving, so its results routes read GitHub, here the GitHub fake"
    return 0
  fi
  copied=$(jq -nc --argjson g "$CI_LANE_GENERATION" --arg o "$CI_LANE_OP" --arg s "$CI_LANE_SERVING" '{generation: $g, op: $o, serving: ($s == "t")}')
  if [ "$CI_LANE_SERVING" = t ]; then
    why="the copy serves the CI lane as restored, from its latest control, generation $CI_LANE_GENERATION"
    [ "$(state '.database // "incluster"')" = incluster ] ||
      die "replay-mix $name: the CI lane: $why, on run $RUN's database outside the pod, where the run cannot switch it (its switch reads the copy's heads and the activation's time in the copy's Postgres pod); the run stops before load"
    note "replay-mix $name: the CI lane: $why; the run records its own activation, backfill and serve all the same, so it serves from a record its own backfill wrote"
  elif [[ $CI_LANE_ID == "$CI_LANE_ID_PREFIX"* ]]; then
    why="the copy's latest CI lane control, generation $CI_LANE_GENERATION, is $CI_LANE_OP $CI_LANE_ID, a load test's switch that did not reach serving, so the lane is not as restored"
    [ -n "${OPT[ci-lane]:-}" ] ||
      die "replay-mix $name: the CI lane: $why, and its legacy mode is not production's; give --ci-lane serve to switch it again; the run stops before load"
  fi
  [ -z "${OPT[ci-lane]:-}" ] || why="--ci-lane serve${why:+, and $why}"
  if [ -z "$why" ]; then
    CI_LANE_JSON=$(jq -nc --argjson c "$copied" '{copied: $c, switched: false}')
    note "replay-mix $name: the CI lane: the copy does not serve it (its latest control as restored: generation $CI_LANE_GENERATION, $CI_LANE_OP), and the run does not switch it, so its results routes read GitHub, here the GitHub fake${CI_BACKFILL_COMMIT:+, and no backfill runs from --ci-backfill-commit $CI_BACKFILL_COMMIT}"
    return 0
  fi
  [ -n "$(state '.github_fake // empty | .latency')" ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: $why, and its full backfill reads GitHub, and run $RUN names no --github-fake to answer it"
  [ -n "$CI_BACKFILL_CHECKED" ] || ci_lane_hook_check "replay-mix $name" "$(state .dispatch_commit)"
  ci_lane_measured "$name"
  before=$(ci_lane_listener_settings "$name") || exit 1
  mapfile -t restore <<<"$before"
  isolated ci_lane_switch "$name" "$dir" "$why" "$copied"
  if ((ISOLATED_RC != 0)); then
    ci_lane_listener "$name" "${restore[@]}"
    die "replay-mix $name: the CI lane's switch stopped the run before load (above), and deployment listener is back to ${restore[*]}, its settings before the switch"
  fi
  CI_LANE_JSON=$(jq -ce . "$dir/$CI_LANE_FILE") || die "replay-mix $name: reading the CI lane's switch record $dir/$CI_LANE_FILE failed"
}

ci_lane_measured() {
  local name=$1 main pod body commit
  main=$(state .dispatch_commit)
  pod=$(find_pod dispatch) && [ -n "$pod" ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: no running Dispatch pod to read the measured build's /healthz in"
  body=$(kube_read exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 http://127.0.0.1:8766/healthz) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading /healthz of the Dispatch pod $pod, whose build the switch records as the measured build $main, failed"
  commit=$(jq -r '.commit // empty | strings' <<<"$body" 2>/dev/null) || commit=""
  [ "$commit" = "$main" ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the Dispatch pod $pod's /healthz names commit ${commit:-none}, not the measured build $main, so its image $(state .images.dispatch) is another build's, whose ci-lane activate, backfill and serve the run would record as $main's; give --dispatch-image of $main; the lane was not switched"
  note "replay-mix $name: the CI lane: the Dispatch pod $pod's /healthz names commit $commit, the measured build"
}

ci_lane_repairs() {
  local name=$1 folded=$2 try info=""
  for ((try = 1; try <= CI_REPAIRS_READS; try++)); do
    ((try == 1)) || sleep "$CI_BACKFILL_POLL_SECONDS"
    if info=$(nats_box consumer info ENVOY_NOTIFICATIONS "$CI_REPAIRS_DURABLE" --json 2>/dev/null) &&
      jq -e --arg d "$CI_REPAIRS_DURABLE" --arg f "$folded" '.name == $d and ($f == "" or (.num_pending == 0 and .num_ack_pending == 0))' <<<"$info" >/dev/null 2>&1; then
      note "replay-mix $name: the CI lane: the listener's durable $CI_REPAIRS_DURABLE is bound${folded:+ and has folded the answers of the backfill, none pending or unacknowledged}"
      return 0
    fi
  done
  [ -n "$folded" ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the copy's NATS holds no durable $CI_REPAIRS_DURABLE on ENVOY_NOTIFICATIONS after $CI_REPAIRS_READS reads $CI_BACKFILL_POLL_SECONDS s apart, so no listener has bound it, and a durable made after the backfill publishes starts past its answers (runbook step 5); last read: ${info:-none}"
  die "replay-mix $name: the CI lane's step stopped the run before load: the durable $CI_REPAIRS_DURABLE has not folded the backfill's answers after $CI_REPAIRS_READS reads $CI_BACKFILL_POLL_SECONDS s apart, and runbook step 5 holds ci-lane serve until it has; last read: ${info:-none}"
}

ci_lane_switch() {
  local name=$1 dir=$2 why=$3 copied=$4 pod runner text owners=() gen suspended=null evidence pause
  pod=$(find_pod dispatch) && [ -n "$pod" ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: no running Dispatch pod to run envoy-dispatch ci-lane in"
  text=$(psql_at dispatch "select coalesce(string_agg(distinct lower(split_part(repo, '/', 1)), ' '), '') from pull_request_heads where state in ('open', 'merged')") ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading the owners of the copy's open and merged pull request heads failed"
  read -r -a owners <<<"$text"
  ((${#owners[@]} > 0)) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the copy holds no open or merged pull request head, so a full backfill lists none and ci-lane serve has no backfill to serve from"
  note "replay-mix $name: the CI lane: switching it to serving ($why): ci-lane activate, the full ci-backfill and ci-lane serve, each envoy-dispatch of the build in $pod${CI_BACKFILL_COMMIT:+, but the backfill that of backfill commit $CI_BACKFILL_COMMIT in a pod of its own}"
  gen=$((CI_LANE_GENERATION + 1))
  if [ "$CI_LANE_OP" = activate ]; then
    note "replay-mix $name: the CI lane: the copy's latest control, generation $CI_LANE_GENERATION, is an activation, and an activation follows only a suspension: ci-lane suspend --generation $gen first"
    ci_lane_control "$name" "$pod" suspend "$gen" "$CI_LANE_ID_PREFIX$RUN-$name-suspend"
    suspended=$gen
    gen=$((gen + 1))
  fi
  ci_lane_streams "$name"
  runner=$pod
  [ -z "$CI_BACKFILL_COMMIT" ] || runner=$(ci_backfill_pod_start "$name" "$pod") || exit 1
  ci_lane_listener "$name" ENVOY_GITHUB_CI_COPIES=on
  ci_lane_repairs "$name" ""
  evidence=$(ci_lane_evidence "$name") || exit 1
  ci_lane_control "$name" "$pod" activate "$gen" "$CI_LANE_ID_PREFIX$RUN-$name-activate" "$evidence"
  pause=$(psql_at dispatch "select greatest(0, ceil(extract(epoch from recorded_at + interval '10 minutes' - clock_timestamp()))::int + 1) from ci_lane_controls where generation = $gen and op = 'activate'") &&
    [[ $pause =~ ^[0-9]+$ ]] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading activation $gen's time from ci_lane_controls failed (read '${pause:-}')"
  note "replay-mix $name: the CI lane: waiting $pause s, until the database's clock is 10 minutes past activation $gen, before which ci-backfill refuses to start"
  ((pause == 0)) || sleep "$pause"
  ci_lane_backfill "$name" "$pod" "$runner" "$dir" "${owners[@]}"
  [ "$runner" = "$pod" ] || ci_backfill_pod_delete "$name"
  ci_lane_listener "$name" ENVOY_CI_VERIFY=off
  ci_lane_repairs "$name" folded
  ci_lane_control "$name" "$pod" serve "$gen"
  ci_lane_read "$name"
  [ "$CI_LANE_SERVING" = t ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: ci_lane_serving reads '${CI_LANE_SERVING:-absent}' after envoy-dispatch ci-lane serve --generation $gen"
  [ "$CI_LANE_CHECK_RUNS" = t ] || ci_lane_empty "$name" "after its backfill"
  jq -nc --argjson c "$copied" --arg why "$why" --argjson s "$suspended" --argjson a "$gen" --argjson b "$CI_LANE_BACKFILL" --argjson e "$evidence" \
    '{copied: $c, switched: true, why: $why} + (if $s == null then {} else {suspended: $s} end)
      + {activated: $a, evidence: $e, listener: {ENVOY_GITHUB_CI_COPIES: "on", ENVOY_CI_VERIFY: "off"}, backfill: $b}' >"$dir/$CI_LANE_FILE" ||
    die "replay-mix $name: writing the CI lane's switch record $dir/$CI_LANE_FILE failed"
  note "replay-mix $name: the CI lane: ci_lane_serving reads true; the copy serves activation $gen's record, which its own backfill wrote"
}

ci_lane_listener_settings() {
  local name=$1 env
  env=$(kube_read get deployment listener -o 'jsonpath={.spec.template.spec.containers[?(@.name=="envoy-listener")].env}') ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading deployment listener's settings before the switch failed"
  jq -r '(. // []) as $e | ("ENVOY_GITHUB_CI_COPIES", "ENVOY_CI_VERIFY") as $n | ([$e[] | select(.name == $n)][0]) as $v
    | if $v == null then "\($n)-" else "\($n)=\($v.value // "")" end' <<<"${env:-null}" 2>/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: deployment listener's settings '$env' are not the list kubectl gives"
}

ci_lane_listener() {
  local name=$1
  shift
  copy_is_ours "deployment listener" ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the lock does not give this run deployment listener to set $* on"
  kube set env deployment/listener "$@" >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: kubectl could not set $* on deployment listener"
  kube_for 960 rollout status deployment/listener --timeout=900s >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: deployment listener did not finish rolling to $* within 900 s"
  note "replay-mix $name: the CI lane: the copy's listener rolled to $*"
}

ci_lane_evidence() {
  local name=$1 slices pod copying="" evidence
  slices=$(kube_read get endpointslices.discovery.k8s.io -l kubernetes.io/service-name=listener -o json) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading Service listener's EndpointSlices failed"
  for pod in $(jq -r '[.items[].endpoints[]? | .targetRef.name // empty] | unique[]' <<<"$slices"); do
    ! kube_read logs "$pod" -c envoy-listener --limit-bytes=4194304 2>/dev/null |
      grep -qF 'ENVOY_GITHUB_CI_COPIES=on: each CI delivery is also published whole' || copying+="$pod "
  done
  evidence=$(jq -c --arg at "$(utc_now)" --arg receiver "Service listener of the load test's own copy, run $RUN" --arg ns "namespace $NS" --arg copying "$copying" '
    ($copying | split(" ") | map(select(. != ""))) as $c
    | ([.items[].endpoints[]? | select(.targetRef.name != null)
        | {id: .targetRef.name, ready: (.conditions.ready != false), terminating: (.conditions.terminating == true)}] | unique_by(.id)) as $e
    | {observed_at: $at, receivers: [{name: $receiver, platform: $ns, endpoints: [$e[] | select(.ready and (.terminating | not)) | .id],
        replicas: [$e[] | {id, copies: (.id as $i | $c | index($i) != null), terminating}]}]}' <<<"$slices") ||
    die "replay-mix $name: the CI lane's step stopped the run before load: Service listener's EndpointSlices are not a list kubectl gives"
  jq -e '.receivers[0] | (.endpoints | length > 0) and (.replicas | length > 0) and all(.replicas[]; .copies and (.terminating | not))' <<<"$evidence" >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: Service listener's replicas are not each copying CI deliveries and live (their start lines lack ENVOY_GITHUB_CI_COPIES=on, or one is terminating), so no true evidence record exists: $evidence"
  printf '%s\n' "$evidence"
}

ci_lane_window() {
  local name=$1 dir=$2 mode=legacy runs=null chose=legacy
  [ "$(jq -r .switched <<<"$CI_LANE_JSON")" != true ] || chose=serving
  ci_lane_read "$name"
  if [ "$CI_LANE_SERVING" = t ]; then
    [ "$CI_LANE_CHECK_RUNS" = t ] || ci_lane_empty "$name" "as its window would open"
    mode=serving runs=true
  elif [ -n "$CI_LANE_SERVING" ]; then
    runs=false
    [ "$CI_LANE_CHECK_RUNS" != t ] || runs=true
  fi
  [ "$mode" = "$chose" ] ||
    die "replay-mix $name: the CI lane reads $mode as the window would open, and the run's setup left it $chose; the run stops before load"
  CI_LANE_JSON=$(jq -c --arg at "$(utc_now)" --arg m "$mode" --argjson r "$runs" '. + {window: {at: $at, mode: $m, check_runs: $r}}' <<<"$CI_LANE_JSON")
  note "replay-mix $name: the CI lane is $mode as the window opens"
  printf '%s\n' "$CI_LANE_JSON" >"$dir/$CI_LANE_FILE" || die "replay-mix $name: writing $dir/$CI_LANE_FILE failed"
  runner_put "$dir/$CI_LANE_FILE" "/work/steps/$name/$CI_LANE_FILE"
}
