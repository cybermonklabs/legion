#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${IMAGE_DRIFT_EVIDENCE_DIR:?}" "${LEGION_E2E_IMAGE:?}"

verify_live() {
  local name=$1 case
  shift
  local log="$IMAGE_DRIFT_EVIDENCE_DIR/live/$name/proof.log"
  for case in "$name" "$@"; do
    if ! awk -v want="--- PASS: $case (" '
      { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
      index($0, want) == 1 { passes++ }
      END { exit passes != 1 }
    ' "$log"; then
      printf 'FAIL kind %s: no complete observation for %s\n' "$name" "$case" >&2
      return 1
    fi
  done
}

verify_lifecycle_note() {
  local report=$1 step=$2 prefix=$3
  jq -e --arg step "$step" --arg prefix "$prefix" '
    any(.steps[]; .name == $step and .ok == true and
        any(.notes[]?; startswith($prefix)))
  ' "$report" >/dev/null ||
    { printf 'FAIL kind: missing evidence for %s in %s\n' "$step" "$report" >&2; return 1; }
}

jq_clock='
  def time_order:
    (capture("^(?<seconds>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\\.(?<fraction>[0-9]{1,9}))?Z$") //
     error("invalid recorded timestamp")) |
    [(.seconds + "Z" | fromdateiso8601), (((.fraction // "") + "000000000")[:9] | tonumber)];
'

verify_converted_receipt() {
  local evidence=$1 case=$2
  jq -e --arg case "$case" --slurpfile kube "$evidence/kubernetes.json" "$jq_clock"'
    def eviction: .Method == "POST" and (.Path | endswith("/eviction"));
    def job_scan: (.Path | endswith("/exec") or startswith("/apis/batch/") and (split("/") | index("jobs") != null));
    . as $proof |
    ($kube[0] | map(select(eviction)) | sort_by(.At | time_order)) as $evictions |
    ($kube[0] | map(select(job_scan))) as $scans |
    .originalUid and (.auditStart | time_order) < (.due | time_order)
    and .launcherAfterDue > 0 and .launcherAfterDue <= (.launcherFrames | length)
    and all(.launcherFrames[]; test("job|^launcher_(admission|exec|run_command)$") | not)
    and any($kube[0][]; (.At | time_order) >= ($proof.due | time_order))
    and (if $case == "undeclared-job" then
           ($scans | length) == 1 and $scans[0] == .jobsControl
           and .jobsControl.Method == "GET" and .jobsControl.Path == "/apis/batch/v1/jobs" and .jobsControl.Status == 403
           and (.jobsControl.At | time_order) < (.auditStart | time_order)
         else ($scans | length) == 0 end)
    and (if $case == "backlog-stops-with-report-pending" then
           ($evictions | length) == 0 and .release == null
         else
           .firstEviction == $evictions[0]
           and all($evictions[]; .UID == $proof.originalUid and .Path == $proof.firstEviction.Path and .Project and .Account)
           and ([$evictions[] | select(.Status == 200 or .Status == 201)] | length) == 1
           and (.release | time_order) < (.firstEviction.At | time_order)
         end)
    and (if $case == "report-clears-first" or $case == "writer-clears-first" then
           .writer.podUid == .originalUid and .writer.session and .writer.generation > 0
           and (.writer.completed | time_order) < (.writer.idle | time_order)
           and (.writer.writerTime | time_order) < (.writer.sampled | time_order)
           and .acceptedReport.id and .acceptedReport.run and .acceptedReport.launch > 0
           and ((.acceptedReport.received_at | time_order) as $report
             | (.writer.idle | time_order) as $idle
             | if $case == "report-clears-first" then $report < $idle and (.release | time_order) == $idle
               else $idle < $report and (.release | time_order) == $report end)
         else true end)
  ' "$evidence/converted-image-drift.json" >/dev/null ||
    { printf 'FAIL kind: invalid launcher, Kubernetes or release evidence for %s\n' "$case" >&2; return 1; }
}

verify_only=false
if [[ ${1:-} == --verify ]]; then
  verify_only=true
  shift
fi
if [[ ${1:-} == --fault || ${1:-} == authorities ]]; then
  fault=
  if [[ $1 == --fault ]]; then
    if [[ ! -f ${2:-} ]] || "$verify_only"; then
      printf 'usage: %s [--fault <patch>] authorities <case>...\n' "$0" >&2
      exit 2
    fi
    fault=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
    shift 2
  fi
  if [[ ${1:-} != authorities ]] || (( $# < 2 )); then
    printf 'usage: %s [--verify] [--fault <patch>] authorities <case>...\n' "$0" >&2
    exit 2
  fi
  shift
  test_name=TestEngineAuthoritiesKind
  cases=("$@")
  if ! "$verify_only"; then
    if ! LEGION_E2E_FAULT_PATCH="$fault" AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR="$IMAGE_DRIFT_EVIDENCE_DIR/live" \
      bash "$root/scripts/e2e/automatic-upgrade-kind.sh" --test "$test_name" "${cases[@]}"; then
      printf 'FAIL kind %s: the installed run did not finish as required\n' "$test_name" >&2
      exit 1
    fi
  fi
  if [[ -n $fault ]]; then
    printf 'the fault %s failed %s at its named assertion; see %s\n' "$fault" "${cases[*]}" "$IMAGE_DRIFT_EVIDENCE_DIR/live/fault/proof.log"
    exit 0
  fi
  required=()
  for case in "${cases[@]}"; do
    required+=("$test_name/$case")
  done
  verify_live "$test_name" "${required[@]}"
  for case in "${cases[@]}"; do
    evidence="$IMAGE_DRIFT_EVIDENCE_DIR/live/$test_name/$case"
    jq -e '.steps | length > 0 and all(.[]; .ok == true)' "$evidence/report.json" >/dev/null ||
      { printf 'FAIL authorities: no successful steps for %s\n' "$case" >&2; exit 1; }
    observations=()
    case "$case" in
      installed-ownership)
        observations=(allowed-owner-and-uid:201 foreign-owner-with-correct-uid:403 unknown-owner-with-correct-uid:403
          missing-uid:403 wrong-uid:403 live-worker-with-its-uid:201 live-worker-with-another-uid:403 live-worker-without-uid:403
          other-namespace:403 absent-target:404 same-name-successor-with-original-uid:403
          removed-binding-allows-foreign-uid:201 restored-binding-refuses-foreign-uid:403)
        ;;
      cold-cache)
        observations=(cold-allowed-owner-and-uid:201 cold-foreign-owner-with-correct-uid:403 cold-wrong-uid:403)
        jq -e 'length == 3 and all(.[]; (.server | length > 0) and (.serverBefore | length > 0) and .server != .serverBefore and
          (.down | type == "string")) and ([.[].server] | unique | length == 3)' "$evidence/engine-authorities.json" >/dev/null ||
          { printf 'FAIL authorities: each cold request needs its own restarted API server\n' >&2; exit 1; }
        ;;
      absent-target)
        observations=(truly-absent-target:404 empty-namespace:422)
        ;;
      permitted-retry)
        jq -e '([.[] | select(.Pod != "")] | (map(select(.Status == 429)) | length >= 2) and (map(select(.Status == 201 or .Status == 200)) | length == 1))' \
          "$evidence/kubernetes.json" >/dev/null ||
          { printf 'FAIL authorities: the daemon eviction record lacks two budget refusals and one acceptance\n' >&2; exit 1; }
        ;;
      refused-same-uid|refused-successor-uid|refused-failed-read)
        jq -e --arg case "${case#refused-}" '
          .case == $case and .released == 0 and .accepted == 0 and .suspended == 0 and .deleted == 0 and
          .eviction.Status == 403 and .eviction.UID == .original and .review.Allowed == true and .read.Status > 0 and
          (if $case == "successor-uid" then .replaced == 1 and .kept == .successor and .kept != .original and .read.UID == .successor
           else .replaced == 0 and .kept == .original and .attempts >= 2 end)
        ' "$evidence/engine-refusal.json" >/dev/null ||
          { printf 'FAIL authorities: no joined refusal receipt for %s\n' "$case" >&2; exit 1; }
        ;;
      workspace-backends)
        jq -e '.revision as $revision | .checkout as $checkout |
          .tmux.task and .sandbox.task and .tmux.route == "host" and .sandbox.route == "pod-launcher" and
          .tmux.task.revision == $revision and .sandbox.task.revision == $revision and
          .tmux.product == $checkout and .sandbox.product == $checkout and
          .tmux.failed.mismatch and .sandbox.failed.mismatch and .tmux.firstAlive and .sandbox.firstAlive' \
          "$evidence/workspace-backends.json" >/dev/null ||
          { printf 'FAIL authorities: no joined tmux and Sandbox workspace receipt\n' >&2; exit 1; }
        ;;
    esac
    for observation in "${observations[@]}"; do
      jq -e --arg name "${observation%:*}" --argjson status "${observation##*:}" '
        [.[] | select(.case == $name)] | length == 1 and .[0].status == $status and
        .[0].account == "system:serviceaccount:legion:image-drift-daemon" and (.[0].policy | length > 0)
      ' "$evidence/engine-authorities.json" >/dev/null ||
        { printf 'FAIL authorities: need one %s answer with HTTP %s under the daemon account in %s\n' "${observation%:*}" "${observation##*:}" "$case" >&2; exit 1; }
    done
  done
  printf 'authorities: %s passed with their receipts\n' "${cases[*]}"
  exit 0
fi
part=${1:-replacement}
if (( $# > 1 )); then
  printf 'usage: %s [--verify] [replacement|native|converted-{activity,reports,release,mixed}|admission|--admission-only]\n' "$0" >&2
  exit 2
fi
selection=()
case "$part" in
  replacement)
    test_name=TestImageDriftKind
    cases=(published dirty unpushed issue-completion project-release)
    ;;
  native)
    test_name=TestImageDriftNativeKind
    cases=(task-report-accepted task-removed-from-owner-plan kept-volume-report)
    ;;
  converted-activity)
    test_name=TestImageDriftConvertedKind
    cases=(active-turn unfinished-between-turns waiting-for-checks waiting-for-own-job launcher-state-unknown-after-restart)
    selection=("${cases[@]}")
    ;;
  converted-reports)
    test_name=TestImageDriftConvertedKind
    cases=(unanswered-saved-report process-exit-with-pending-report revoked-report-authority another-run-after-not-yet unreadable-report)
    selection=("${cases[@]}")
    ;;
  converted-release)
    test_name=TestImageDriftConvertedKind
    cases=(accepted-work replaced-attempt removed-task process-exit backlog-stops-with-report-pending undeclared-job)
    selection=("${cases[@]}")
    ;;
  converted-mixed)
    test_name=TestImageDriftConvertedKind
    cases=(report-clears-first writer-clears-first)
    selection=("${cases[@]}")
    ;;
  admission)
    test_name=TestImageDriftRefusalKind
    cases=(admission same-uid successor-uid failed-read)
    ;;
  --admission-only)
    test_name=TestInstalledEvictionAdmissionKind
    cases=()
    ;;
  *)
    printf 'Unknown image drift kind part: %s\n' "$part" >&2
    exit 2
    ;;
esac

if ! "$verify_only"; then
  out="$IMAGE_DRIFT_EVIDENCE_DIR/live"
  if ! AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR="$out" bash "$root/scripts/e2e/automatic-upgrade-kind.sh" --test "$test_name" "${selection[@]}"; then
    printf 'FAIL kind %s: the installed run did not finish successfully\n' "$test_name" >&2
    exit 1
  fi
fi
required=()
for case in "${cases[@]}"; do
  required+=("$test_name/$case")
done
verify_live "$test_name" "${required[@]}"
for case in "${cases[@]}"; do
  evidence="$IMAGE_DRIFT_EVIDENCE_DIR/live/$test_name/$case"
  jq -e '.steps | length > 0 and all(.[]; .ok == true)' "$evidence/report.json" >/dev/null ||
    { printf 'FAIL kind %s: no successful lifecycle steps for %s\n' "$test_name" "$case" >&2; exit 1; }
  jq -e 'type == "array" and length > 0' "$evidence/kubernetes.json" >/dev/null ||
    { printf 'FAIL kind %s: no Kubernetes requests for %s\n' "$test_name" "$case" >&2; exit 1; }
  if [[ $part == replacement && $case == project-release ]]; then
    verify_lifecycle_note "$evidence/report.json" original-worker-begins-a-native-task 'pod '
    verify_lifecycle_note "$evidence/report.json" dirty-worktree 'native worker pod '
    verify_lifecycle_note "$evidence/report.json" workspace-notice-recorder-control 'the live Dispatch observer recorded the planted workspace notice at '
    verify_lifecycle_note "$evidence/report.json" project-release-holds-unfinished-task-then-deletes-dirty-pod 'recorded an unfinished-task hold beyond its bound for sandbox '
    verify_lifecycle_note "$evidence/report.json" release-no-direct-or-helper-workspace-reads 'the observers saw '
    verify_lifecycle_note "$evidence/report.json" release-no-direct-or-helper-workspace-reads 'the live Dispatch observer found no workspace effect in '
    jq -e "$jq_clock"'
      .originalUid and .attempt and .launch > 0 and .binding and .originalProcess.pid > 0
      and .released.id > 0 and .released.sandbox and .released.claim
      and (.released.heldAt | time_order) < (.released.passedAt | time_order)
      and (.released.boundAt | time_order) <= (.released.passedAt | time_order)
      and (.released.passedAt | time_order) < (.deletedAt | time_order)
    ' "$evidence/native-image-drift.json" >/dev/null ||
      { printf 'FAIL replacement: no exact unfinished task hold and deletion in the release receipt\n' >&2; exit 1; }
  fi
  if [[ $part == replacement && $case == issue-completion ]]; then
    issue=$(jq -er '.issue' "$evidence/report.json")
    jq -e --arg issue "$issue" "$jq_clock"'
      .originalUid and .closed.issue == $issue and .closed.state == "closed" and .closed.revision > 0
      and (.deletedAt | time_order | first) > 0
    ' "$evidence/native-image-drift.json" >/dev/null ||
      { printf 'FAIL replacement: no committed Dispatch close and original pod deletion\n' >&2; exit 1; }
    verify_lifecycle_note "$evidence/report.json" completion-no-direct-or-helper-workspace-reads 'the live Dispatch observer found no workspace effect in '
  fi
  if [[ $part == native ]]; then
    jq -e '.originalUid and .originalProcess.pid > 0 and .round.round and .attempt and .launch > 0 and .binding and .eviction.UID == .originalUid' \
      "$evidence/native-image-drift.json" >/dev/null ||
      { printf 'FAIL native: no original launch and eviction receipt for %s\n' "$case" >&2; exit 1; }
  fi
  if [[ $part == admission && $case != admission ]]; then
    jq -e '.Original and (.Calls | length > 0)' "$evidence/eviction-refusal.json" >/dev/null ||
      { printf 'FAIL admission: no eviction refusal receipt for %s\n' "$case" >&2; exit 1; }
  fi
  if [[ $test_name == TestImageDriftConvertedKind ]]; then
    verify_converted_receipt "$evidence" "$case"
    verify_lifecycle_note "$evidence/report.json" observed-kubernetes-and-launcher-without-job-scan 'observed '
    if [[ $case != backlog-stops-with-report-pending ]]; then
      verify_lifecycle_note "$evidence/report.json" eviction-follows-release-and-names-original-uid 'first eviction request at '
    fi
    case "$case" in
      active-turn)
        verify_lifecycle_note "$evidence/report.json" release-active-turn 'observed turn '
        ;;
      report-clears-first|writer-clears-first)
        verify_lifecycle_note "$evidence/report.json" "establish-$case" 'the daemon accepted the running async-job report from plugin session '
        verify_lifecycle_note "$evidence/report.json" "release-$case" 'writer completion marker from original UID '
        verify_lifecycle_note "$evidence/report.json" "release-$case" 'observed writer end from plugin session '
        verify_lifecycle_note "$evidence/report.json" "release-$case" 'Dispatch accepted key '
        ;;
      undeclared-job)
        verify_lifecycle_note "$evidence/report.json" cluster-wide-job-request-is-visible-to-the-recorder \
          'the daemon recorder saw the planted GET /apis/batch/v1/jobs returned by Kubernetes with HTTP 403 at '
        jq -e 'any(.[]; .Method == "GET" and .Path == "/apis/batch/v1/jobs" and .Status == 403 and (.At | type == "string"))' \
          "$evidence/kubernetes.json" >/dev/null ||
          { printf 'FAIL kind %s: no recorded cluster-wide jobs control response\n' "$test_name" >&2; exit 1; }
        ;;
    esac
  fi
done
if [[ $part == native ]]; then
  evidence="$IMAGE_DRIFT_EVIDENCE_DIR/live/$test_name/kept-volume-report"
  image=$(jq -er '.images[1]' "$evidence/report.json")
  issue=$(jq -er '.issue' "$evidence/report.json")
  jq -e --arg image "$image" --arg issue "$issue" "$jq_clock"'
    . as $receipt |
    (.savedBytes | @base64d | fromjson) as $saved |
    .successorUid and .successorUid != .originalUid and .successorImage == $image
    and .successorProcess.pid > 0 and .successorProcess.started and .successorSession
    and .successorTask.state == "started" and .successorTask.issue == $issue
    and .successorTask.task_key == "default/read-kept-report" and .successorTask.session == .successorSession
    and .successorTask.attempt and .successorTask.attempt != .attempt and .successorTask.launch > 0
    and (.successorTask.binding_id | strings | length > 0)
    and .reader.pid > 1 and .reader.roleInitPid > 1 and .reader.pid != .reader.roleInitPid and .reader.generation > 0
    and (.readTool | startswith("upgrade_kept_report_"))
    and .originalDisk.pvcUid and .originalDisk.pvUid and .successorDisk == .originalDisk
    and .savedBytes and .savedBytes == .readBytes
    and (.eviction.At | time_order) < (.successorTask.at | time_order)
    and (.successorTask.at | time_order) <= (.readAt | time_order)
    and ((.readAt | time_order) | .[0] += 60) <= (.quietUntil | time_order)
    and $saved.v == 1 and $saved.kind == "report" and $saved.key == .reportKey
    and $saved.issue == $issue and $saved.attempt == .attempt and $saved.launch == .launch
    and $saved.session == .session and $saved.binding_id == .binding and $saved.method == "PUT"
    and $saved.path == ("/api/v2/issues/" + $issue + "/runs/" + .attempt + "/reports")
    and .originalIp and any(.reportCalls[]; .status == 403 and .key == $saved.key and .path == $saved.path
      and .method == $saved.method and .body == $saved.body and .source == $receipt.originalIp
      and (.answer | fromjson | .code == "RUN_REPORT_FORBIDDEN"))
    and all(.reportCalls[]; (.at | time_order) < ($receipt.eviction.At | time_order))
  ' "$evidence/native-image-drift.json" >/dev/null ||
    { printf 'FAIL native: no saved report read by the successor on the remounted volume\n' >&2; exit 1; }
fi
if [[ $part == admission || $part == --admission-only ]]; then
  log="$IMAGE_DRIFT_EVIDENCE_DIR/live/$test_name/proof.log"
  for observation in \
    'matching-owner-and-uid 201' \
    'foreign-owner-with-correct-uid 403' \
    'unknown-owner-with-correct-uid 403' \
    'missing-uid 403' \
    'wrong-uid 403' \
    'other-namespace 403' \
    'absent-target 404' \
    'same-name-successor-with-original-uid 403' \
    'empty-namespace 422' \
    'no-binding-control-allows-foreign-uid 201' \
    'policy-fault-6.1 201' \
    'policy-fault-6.2 201' \
    'policy-fault-6.3 404' \
    'policy-fault-6.4 201' \
    'policy-fault-6.5 409' \
    'policy-fault-6.6 409' \
    'policy-fault-7 201'; do
    read -r case code <<< "$observation"
    if ! awk -v case="$case:" -v status=" HTTP=$code " '
      { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
      index($0, case) == 1 && index($0, status) { found++ }
      END { exit found != 1 }
    ' "$log"; then
      printf 'FAIL admission: need one recorded response for %s (HTTP %s)\n' "$case" "$code" >&2
      exit 1
    fi
  done
fi
if [[ $part == admission ]]; then
  control_log="$IMAGE_DRIFT_EVIDENCE_DIR/live/accept-forbidden-eviction/proof.log"
  awk '
    { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
    /^--- FAIL: TestImageDriftRefusalKind\/same-uid \(/ { same++ }
    /^--- FAIL: TestImageDriftRefusalKind\/failed-read \(/ { unread++ }
    /accepted a refused eviction without proof:/ { assertions++ }
    /^FAIL$/ { terminal++ }
    END { exit !(same == 1 && unread == 1 && assertions == 2 && terminal == 1) }
  ' "$control_log" || { printf 'FAIL admission: the accept-all control lacks both failures\n' >&2; exit 1; }
fi
