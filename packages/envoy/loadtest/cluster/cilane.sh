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
CI_BACKFILL_MIGRATIONS=packages/envoy/internal/dispatch/store/migrations/
CI_BACKFILL_PACE=packages/envoy/cmd/dispatch/ci_backfill_pace.go
CI_BACKFILL_HOOK=(
  packages/envoy/cmd/dispatch/ci-backfill-job.jq=e752228a96a5cba987f5b3762a4b291d65f69db0350c81a53bfbe455d1b6881e
  packages/envoy/cmd/dispatch/ci_backfill.go=accba4127593b3ed7d3decb83033f656cd342ae2b33c4b326380f69e5a691ff4
  packages/envoy/cmd/dispatch/ci_backfill_pace.go=27611dbe935b1772d50151ee0c8b8d5399ec2b762bd811055cc94f3569ba9948
  packages/envoy/cmd/dispatch/ci_backfill_spacing_test.go=d5db10a7a9ae03838ac72ee7824103f29f785680948bae4cc3c9ce3b02015c95
)
CI_LANE_JSON=null CI_LANE_BACKFILL=null
CI_LANE_SERVING="" CI_LANE_GENERATION=0 CI_LANE_OP=none CI_LANE_CHECK_RUNS=""
CI_BACKFILL_COMMIT="" CI_BACKFILL_IMAGE="" CI_BACKFILL_CHECK=null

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
  [ -n "${OPT[ci-lane]:-}" ] ||
    die "$cmd: --ci-backfill-commit runs the switch's backfill beside the measured build, and only --ci-lane serve switches the lane"
  valid commit "$CI_BACKFILL_COMMIT" || die "$cmd: --ci-backfill-commit '$CI_BACKFILL_COMMIT' is not a full 40-hex commit sha"
  incluster_arm_image "$cmd" "$CI_BACKFILL_COMMIT" ci-backfill-image
  if [ -n "$IN_CLUSTER" ]; then
    [ -n "${OPT[ci-backfill-check]:-}" ] ||
      die "$cmd (in-cluster): --ci-backfill-check FILE is required with --ci-backfill-commit: in-cluster mode has no git to compare the head with the measured build, so run-job compares them and carries its record in that file"
    [ -f "${OPT[ci-backfill-check]}" ] || die "$cmd: --ci-backfill-check '${OPT[ci-backfill-check]}' is not a file"
  else
    [ -z "${OPT[ci-backfill-check]:-}" ] ||
      die "$cmd: --ci-backfill-check is run-job's record for in-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1); outside it cluster.sh compares the commits itself"
  fi
}

ci_backfill_hook_json() {
  local entry
  for entry in "${CI_BACKFILL_HOOK[@]}"; do printf '%s\n' "$entry"; done |
    jq -Rsc 'split("\n") | map(select(. != "") | capture("^(?<k>[^=]+)=(?<v>.*)$") | {key: .k, value: .v}) | from_entries'
}

ci_backfill_digest() {
  awk -v f="$1" '/^diff --git / { on = ($0 == "diff --git a/" f " b/" f) }
    on && !/^index / { sub(/^@@ -[0-9,]+ \+[0-9,]+ @@/, "@@"); print }' | sha256sum | cut -d' ' -f1
}

ci_backfill_hook_required() {
  local cmd=$1 main=$2 text
  command -v git >/dev/null || die "$cmd: --ci-lane serve reads whether measured build $main's ci-backfill takes the spacing hook in this checkout's git store, and git is not on PATH"
  git -C "$REPO_DIR" cat-file -e "$main^{commit}" 2>/dev/null ||
    die "$cmd: --ci-lane serve reads whether measured build $main's ci-backfill takes the spacing hook, and $main is not a commit in this checkout's git store ($REPO_DIR); fetch it (jj git fetch); nothing was started"
  text=$(git -C "$REPO_DIR" cat-file -p "$main:$CI_BACKFILL_PACE" 2>/dev/null) || text=""
  [[ $text == *DISPATCH_TEST_CI_BACKFILL_SPACING* ]] ||
    die "$cmd: --ci-lane serve runs the full backfill, and measured build $main's $CI_BACKFILL_PACE reads no DISPATCH_TEST_CI_BACKFILL_SPACING, so its calls would go 1 s apart, a ten-times copy's backfill ~55 h, past CI_BACKFILL_SECONDS; give --ci-backfill-commit <head>, whose envoy-dispatch runs it in a pod of its own; nothing was started"
}

ci_backfill_check() {
  local cmd=$1 main=$2 head=$3 c changed patch entry file got files='{}'
  command -v git >/dev/null || die "$cmd: --ci-backfill-commit compares the head with the measured build in this checkout's git store, and git is not on PATH"
  for c in "$main" "$head"; do
    git -C "$REPO_DIR" cat-file -e "$c^{commit}" 2>/dev/null ||
      die "$cmd: $c is not a commit in this checkout's git store ($REPO_DIR); fetch it (jj git fetch); nothing was started"
  done
  [ "$main" != "$head" ] ||
    die "$cmd: --ci-backfill-commit $head is the measured build itself, whose own envoy-dispatch runs the backfill in its pod; drop it"
  changed=$(git -C "$REPO_DIR" diff --name-only "$main" "$head" -- "$CI_BACKFILL_MIGRATIONS") ||
    die "$cmd: git diff of $CI_BACKFILL_MIGRATIONS between $main and $head failed"
  [ -z "$changed" ] ||
    die "$cmd: head $head changes the measured build $main's migrations ($(paste -sd' ' <<<"$changed")), so its backfill would write to another schema than the measured build serves; the run stops before load"
  patch=$(git -C "$REPO_DIR" diff --no-color --no-ext-diff --no-renames "$main" "$head" -- "${CI_BACKFILL_HOOK[@]%%=*}") ||
    die "$cmd: git diff of the backfill's files between $main and $head failed"
  for entry in "${CI_BACKFILL_HOOK[@]}"; do
    file=${entry%%=*}
    got=$(ci_backfill_digest "$file" <<<"$patch")
    [ "$got" = "${entry#*=}" ] ||
      die "$cmd: head $head's diff from the measured build $main on $file is not the spacing hook alone (its digest $got, the hook's ${entry#*=}), so its backfill could write what the measured build's would not; the run stops before load"
    files=$(jq -c --arg f "$file" --arg d "$got" '. + {($f): $d}' <<<"$files")
  done
  jq -nc --arg m "$main" --arg h "$head" --arg at "$(utc_now)" --arg mig "$CI_BACKFILL_MIGRATIONS" --argjson f "$files" \
    '{main: $m, head: $h, checked_at: $at, migrations: $mig, files: $f}'
}

ci_lane_builds_check() {
  local cmd=$1 main=$2
  { [ -n "${OPT[ci-lane]:-}" ] && [ -n "$main" ]; } || return 0
  if [ -n "$IN_CLUSTER" ]; then
    [ -n "$CI_BACKFILL_COMMIT" ] || return 0
    CI_BACKFILL_CHECK=$(jq -ce --arg m "$main" --arg h "$CI_BACKFILL_COMMIT" --argjson f "$(ci_backfill_hook_json)" \
      'select(.main == $m and .head == $h and .files == $f)' "${OPT[ci-backfill-check]}" 2>/dev/null) ||
      die "$cmd: --ci-backfill-check '${OPT[ci-backfill-check]}' is not run-job's record of measured build $main against head $CI_BACKFILL_COMMIT under this cluster.sh's hook; nothing was started"
  elif [ -n "$CI_BACKFILL_COMMIT" ]; then
    CI_BACKFILL_CHECK=$(ci_backfill_check "$cmd" "$main" "$CI_BACKFILL_COMMIT") || exit 1
  else
    ci_backfill_hook_required "$cmd" "$main"
    return 0
  fi
  CI_BACKFILL_IMAGE=$(image_for_commit "$CI_BACKFILL_COMMIT")
  note "$cmd: the CI lane's backfill runs envoy-dispatch of head $CI_BACKFILL_COMMIT ($CI_BACKFILL_IMAGE) in a pod of its own beside measured build $main: the head changes no migration and the backfill's files by the spacing hook alone"
}

# shellcheck disable=SC2034 # cluster.sh's cmd_run_job reads RUNJOB_CI_CHECK
ci_lane_runjob() {
  local -a args=("$@")
  local i lane="" main="" head=""
  RUNJOB_CI_CHECK=""
  for ((i = 0; i < ${#args[@]}; i++)); do
    case ${args[i]} in
      --ci-lane) lane=${args[i + 1]:-} ;;
      --dispatch-commit) main=${args[i + 1]:-} ;;
      --ci-backfill-commit) head=${args[i + 1]:-} ;;
      --ci-backfill-check) die "run-job: --ci-backfill-check is the record run-job writes itself from --dispatch-commit and --ci-backfill-commit; drop it" ;;
    esac
  done
  [ "$lane" = serve ] || return 0
  [ -n "$main" ] ||
    die "run-job: --ci-lane serve's backfill is checked against the measured build, --dispatch-commit, before the Job is printed, and the args name none (tenfold takes it)"
  valid commit "$main" || die "run-job: --dispatch-commit '$main' is not a full 40-hex commit sha"
  if [ -z "$head" ]; then
    ci_backfill_hook_required run-job "$main"
    return 0
  fi
  valid commit "$head" || die "run-job: --ci-backfill-commit '$head' is not a full 40-hex commit sha"
  RUNJOB_CI_CHECK=$(ci_backfill_check run-job "$main" "$head") || exit 1
}

ci_lane_run_check() {
  [ -n "${OPT[ci-lane]:-}" ] || return 0
  [ "$(state '.database // "incluster"')" = incluster ] ||
    die "replay-mix: --ci-lane serve reads the copy's CI lane in its Postgres pod, and run $RUN's database is outside the pod; nothing was started"
  [ -n "$(state '.github_fake // empty | .latency')" ] ||
    die "replay-mix: --ci-lane serve runs the full CI backfill, whose reads the GitHub fake answers, and run $RUN names no --github-fake; nothing was started"
}

ci_lane_read() {
  local name=$1 has line
  if [ "$(state '.database // "incluster"')" != incluster ]; then
    line=$(ci_lane_read_guarded "$name") || exit 1
  else
    has=$(psql_at dispatch "select to_regclass('public.ci_lane_serving') is not null") ||
      die "replay-mix $name: the CI lane: reading whether the copy holds the view ci_lane_serving failed in its Postgres pod"
    line=""
    if [ "$has" = t ]; then
      line=$(psql_at dispatch "select s.serving, coalesce(c.generation, 0), coalesce(c.op, 'none'), exists (select from ci_check_runs) from ci_lane_serving s left join lateral (select generation, op from ci_lane_controls order by generation desc limit 1) c on true") ||
        die "replay-mix $name: the CI lane: reading ci_lane_serving, the latest row of ci_lane_controls and whether ci_check_runs holds a row failed in the copy's Postgres pod"
    fi
  fi
  if [ -z "$line" ]; then
    CI_LANE_SERVING="" CI_LANE_GENERATION=0 CI_LANE_OP=none CI_LANE_CHECK_RUNS=""
    return 0
  fi
  IFS='|' read -r CI_LANE_SERVING CI_LANE_GENERATION CI_LANE_OP CI_LANE_CHECK_RUNS <<<"$line"
  [[ $CI_LANE_SERVING =~ ^[tf]$ && $CI_LANE_GENERATION =~ ^[0-9]+$ && $CI_LANE_OP =~ ^(activate|suspend|none)$ && $CI_LANE_CHECK_RUNS =~ ^[tf]$ ]] ||
    die "replay-mix $name: the CI lane: the copy answered '$line', not serving|generation|op|check runs"
}

ci_lane_read_guarded() {
  local name=$1 script out err why
  copy_load_state
  put_loadgen
  err=$(mktemp "${TMPDIR:-/tmp}/ci-lane-read.XXXXXX") || die "replay-mix $name: the CI lane: making a file for loadgen ci-lane's errors failed"
  script=$(printf 'DSN_DBNAME=dispatch\n%s\n/work/loadgen ci-lane %s\n' "$COPY_DSN_ENV_PREFIX" "$COPY_TARGET")
  if ! out=$(runner_exec -i sh -c "$script" sh </dev/null 2>"$err"); then
    why=$(tr '\n' ' ' <"$err")
    rm -f -- "$err"
    die "replay-mix $name: the CI lane: loadgen ci-lane read nothing of run $RUN's database outside the pod through the copy target guard ($COPY_TARGET_NOTE): $why; the run stops before load"
  fi
  rm -f -- "$err"
  jq -er 'if .view then "\(if .serving then "t" else "f" end)|\(.generation)|\(.op)|\(if .check_runs > 0 then "t" else "f" end)" else "" end' <<<"$out" 2>/dev/null ||
    die "replay-mix $name: the CI lane: loadgen ci-lane answered '$out', not its reading of the lane"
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
  local name=$1 pod=$2 pods spec deadline found
  copy_is_ours "the pod $CI_BACKFILL_POD" ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the lock does not give this run the pod $CI_BACKFILL_POD (above)"
  kube_for 360 delete pod "$CI_BACKFILL_POD" --ignore-not-found --wait=true --timeout=300s >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: deleting a pod $CI_BACKFILL_POD left by an earlier step failed"
  pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: listing the Dispatch pods failed"
  # shellcheck disable=SC2016 # $p, $name, $image, $rl, $run, $role, $res and $s are jq's variables
  spec=$(jq -ce --arg p "$pod" --arg name "$CI_BACKFILL_POD" --arg image "$CI_BACKFILL_IMAGE" --arg rl "$RUN_LABEL" --arg run "$RUN" \
    --arg role "$ROLE_LABEL" --argjson res "$CI_BACKFILL_POD_RESOURCES" '
    [.items[] | select(.metadata.name == $p)][0] as $d | $d.spec as $s
    | {apiVersion: "v1", kind: "Pod",
        metadata: {name: $name,
          labels: (($d.metadata.labels // {}) | with_entries(select(.key == "app.kubernetes.io/part-of" or .key == "theorem.dev/omp-session"))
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
  local commit image
  shift 4
  for owner in "$@"; do args+=(--steady-hour "$owner=0"); done
  commit=$(state .dispatch_commit) image=$(state .images.dispatch)
  [ "$runner" = "$pod" ] || commit=$CI_BACKFILL_COMMIT image=$CI_BACKFILL_IMAGE
  answer=$(ci_lane_fake "$name" "$pod" POST /_githubfake/ci-made) || exit 1
  made=$(jq -er '.made_at | select(type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))' <<<"$answer" 2>/dev/null) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: POST /_githubfake/ci-made of the GitHub fake answered '$answer', which names no made_at"
  answer=$(ci_lane_fake "$name" "$pod" PUT /_githubfake/limits "{\"core\":$CI_BACKFILL_FAKE_CORE}") || exit 1
  up=$(jq -e --argjson c "$CI_BACKFILL_FAKE_CORE" '.core | select(. == $c)' <<<"$answer" 2>/dev/null) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: PUT /_githubfake/limits {\"core\":$CI_BACKFILL_FAKE_CORE} of the GitHub fake answered '$answer', not that core limit"
  note "replay-mix $name: the CI lane: the GitHub fake stamps every head's check suites, check runs and workflow runs as made at $made, and answers a core rate limit of $up until the backfill ends"
  note "replay-mix $name: the CI lane: envoy-dispatch ci-backfill ${args[*]} of commit $commit in $runner with DISPATCH_TEST_HOOKS=1 and DISPATCH_TEST_CI_BACKFILL_SPACING=$CI_BACKFILL_SPACING, its reads answered by the GitHub fake: each installation's reading is 0, since only the copy's own loops spend the fake's budget, its calls go $CI_BACKFILL_SPACING apart, and the backfill still waits while the fake's remaining count is at or under 60% of its limit"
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
    die "replay-mix $name: the CI lane's step stopped the run before load: envoy-dispatch ci-backfill exited $rc: $(tail -n 5 "$dir/ci-backfill.log" 2>/dev/null | tr '\n' ' ')"
  line=$(grep '^ci-backfill: started ' "$dir/ci-backfill.log" 2>/dev/null | tail -n 1) || line=""
  [[ $line =~ ^ci-backfill:\ started\ ([^,]+),\ last\ call\ [^,]+,\ ([0-9]+)\ heads\ listed,\ ([0-9]+)\ heads\ read,.*\ ([0-9]+)\ objects\ published, ]] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: envoy-dispatch ci-backfill exited 0 and its log holds no last line (ci-backfill: started ...)"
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
      + (if $check == null then {} else {check: $check} end)')
  note "replay-mix $name: the CI lane: $line"
}

ci_lane_setup() {
  local name=$1 dir=$2 why="" pod runner text owners=() gen suspended=null evidence pause copied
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
  fi
  [ -z "${OPT[ci-lane]:-}" ] || why="--ci-lane serve${why:+, and $why}"
  if [ -z "$why" ]; then
    CI_LANE_JSON=$(jq -nc --argjson c "$copied" '{copied: $c, switched: false}')
    note "replay-mix $name: the CI lane: the copy does not serve it (its latest control as restored: generation $CI_LANE_GENERATION, $CI_LANE_OP), and the run does not switch it, so its results routes read GitHub, here the GitHub fake"
    return 0
  fi
  [ -n "$(state '.github_fake // empty | .latency')" ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: $why, and its full backfill reads GitHub, and run $RUN names no --github-fake to answer it"
  pod=$(find_pod dispatch) && [ -n "$pod" ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: no running Dispatch pod to run envoy-dispatch ci-lane in"
  text=$(psql_at dispatch "select coalesce(string_agg(distinct lower(split_part(repo, '/', 1)), ' '), '') from pull_request_heads where state in ('open', 'merged')") ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading the owners of the copy's open and merged pull request heads failed"
  read -r -a owners <<<"$text"
  ((${#owners[@]} > 0)) ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the copy holds no open or merged pull request head, so a full backfill lists none and ci-lane serve has no backfill to serve from"
  note "replay-mix $name: the CI lane: switching it to serving ($why): ci-lane activate, the full ci-backfill and ci-lane serve, each envoy-dispatch of the build in $pod${CI_BACKFILL_COMMIT:+, but the backfill that of head $CI_BACKFILL_COMMIT in a pod of its own}"
  gen=$((CI_LANE_GENERATION + 1))
  if [ "$CI_LANE_OP" = activate ]; then
    note "replay-mix $name: the CI lane: the copy's latest control, generation $CI_LANE_GENERATION, is an activation, and an activation follows only a suspension: ci-lane suspend --generation $gen first"
    ci_lane_control "$name" "$pod" suspend "$gen" "loadtest-$RUN-$name-suspend"
    suspended=$gen
    gen=$((gen + 1))
  fi
  ci_lane_streams "$name"
  runner=$pod
  [ -z "$CI_BACKFILL_COMMIT" ] || runner=$(ci_backfill_pod_start "$name" "$pod") || exit 1
  ci_lane_listener "$name" ENVOY_GITHUB_CI_COPIES=on
  evidence=$(ci_lane_evidence "$name") || exit 1
  ci_lane_control "$name" "$pod" activate "$gen" "loadtest-$RUN-$name-activate" "$evidence"
  pause=$(psql_at dispatch "select greatest(0, ceil(extract(epoch from recorded_at + interval '10 minutes' - clock_timestamp()))::int + 1) from ci_lane_controls where generation = $gen and op = 'activate'") &&
    [[ $pause =~ ^[0-9]+$ ]] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: reading activation $gen's time from ci_lane_controls failed (read '${pause:-}')"
  note "replay-mix $name: the CI lane: waiting $pause s, until the database's clock is 10 minutes past activation $gen, before which ci-backfill refuses to start"
  ((pause == 0)) || sleep "$pause"
  ci_lane_backfill "$name" "$pod" "$runner" "$dir" "${owners[@]}"
  [ "$runner" = "$pod" ] || ci_backfill_pod_delete "$name"
  ci_lane_listener "$name" ENVOY_CI_VERIFY=off
  ci_lane_control "$name" "$pod" serve "$gen"
  ci_lane_read "$name"
  [ "$CI_LANE_SERVING" = t ] ||
    die "replay-mix $name: the CI lane's step stopped the run before load: ci_lane_serving reads '${CI_LANE_SERVING:-absent}' after envoy-dispatch ci-lane serve --generation $gen"
  [ "$CI_LANE_CHECK_RUNS" = t ] || ci_lane_empty "$name" "after its backfill"
  CI_LANE_JSON=$(jq -nc --argjson c "$copied" --arg why "$why" --argjson s "$suspended" --argjson a "$gen" --argjson b "$CI_LANE_BACKFILL" --argjson e "$evidence" \
    '{copied: $c, switched: true, why: $why} + (if $s == null then {} else {suspended: $s} end)
      + {activated: $a, evidence: $e, listener: {ENVOY_GITHUB_CI_COPIES: "on", ENVOY_CI_VERIFY: "off"}, backfill: $b}')
  note "replay-mix $name: the CI lane: ci_lane_serving reads true; the copy serves activation $gen's record, which its own backfill wrote"
}

ci_lane_listener() {
  local name=$1 setting=$2
  copy_is_ours "deployment listener" ||
    die "replay-mix $name: the CI lane's step stopped the run before load: the lock does not give this run deployment listener to set $setting on"
  kube set env deployment/listener "$setting" >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: kubectl could not set $setting on deployment listener"
  kube_for 960 rollout status deployment/listener --timeout=900s >/dev/null ||
    die "replay-mix $name: the CI lane's step stopped the run before load: deployment listener did not finish rolling to $setting within 900 s"
  note "replay-mix $name: the CI lane: the copy's listener rolled to $setting"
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
