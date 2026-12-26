#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf '%s\n' 'usage: codex-worker-release.sh snapshot CONTEXT NAMESPACE ISSUE POD CLAIM NONCE IMAGE_DIGEST GENERATION EDIT_FILE' \
    '       codex-worker-release.sh {compare|compare-in-place|compare-fresh} BEFORE.json AFTER.json' >&2
  exit 2
}

snapshot() {
  [[ $# == 9 ]] || usage
  local context=$1 namespace=$2 issue=$3 pod=$4 claim=$5 nonce=$6 expected_image=$7 expected_generation=$8 edit=$9
  : "${LEGION_CHECK_CONFIG:?set the isolated daemon config path}"
  : "${LEGION_CHECK_OPERATOR_TOKEN_FILE:?set the isolated daemon operator token file}"
  [[ "$claim" =~ ^legion-[a-z0-9-]+$ && "$nonce" =~ ^[a-zA-Z0-9_-]{16,128}$ ]] || usage
  [[ "$issue" =~ ^[A-Z][A-Z0-9]*-[1-9][0-9]*$ ]] || usage
  [[ "$expected_image" =~ ^sha256:[0-9a-f]{64}$ ]] || usage
  [[ "$expected_generation" =~ ^[1-9][0-9]*$ ]] || usage
  local -a claims=(legion claims list --issue "$issue" --json --config "$LEGION_CHECK_CONFIG"
    --operator-token-file "$LEGION_CHECK_OPERATOR_TOKEN_FILE")
  local select_claim='def stamp: strings | sub("Z$"; "");
    [.claims[] | select(.token == $claim and .issue == $issue and .role == "implementer"
      and .locator.sandbox.podUid == $pod and .locator.sandbox.namespace == $namespace
      and .locator.sandbox.generation == .generation and (.processGone != true)
      and (.inTurn == false)
      and ((.lastTurnStart | stamp) > (.lastReady | stamp))
      and ((.lastTurnEnd | stamp) >= (.lastTurnStart | stamp))
      and (.session | strings | length > 0) and (.sessionFile | strings | length > 0))]
    | if length == 1 then .[0] | {generation, session, sessionFile, lastReady, lastTurnStart, lastTurnEnd}
      else error("expected one live Codex implementer claim with a completed turn on this pod") end'
  local -a kube=(kubectl --context "$context" --namespace "$namespace")
  local pod_json volume disk pod_uid runtime disk_uid binding image_id container_id
  pod_json=$("${kube[@]}" get pod "$pod" -o json)
  pod_uid=$(jq -er --arg issue "$issue" '
    select(.metadata.labels["legion.dev/issue"] == $issue and .status.phase == "Running") |
    .metadata.uid | strings | select(length > 0)' <<< "$pod_json")
  runtime=$(jq -er '.spec.runtimeClassName | strings | select(length > 0)' <<< "$pod_json")
  image_id=$(jq -er '.status.containerStatuses[] | select(.name == "roles" and .state.running) | .imageID' <<< "$pod_json")
  container_id=$(jq -er '.status.containerStatuses[] | select(.name == "roles" and .state.running) |
    .containerID | strings | select(length > 0)' <<< "$pod_json")
  if [[ "$image_id" != "$expected_image" && "$image_id" != *@"$expected_image" && "$image_id" != *://"$expected_image" ]]; then
    printf '%s\n' 'The running roles container has a different image digest' >&2
    exit 1
  fi
  local observed generation thread rollout marker ready rechecked
  observed=$("${claims[@]}" | jq -ce --arg claim "$claim" --arg issue "$issue" --arg pod "$pod_uid" \
    --arg namespace "$namespace" "$select_claim")
  generation=$(jq -er '.generation | numbers | select(. > 0)' <<< "$observed")
  if [[ "$generation" != "$expected_generation" ]]; then
    printf 'The claim is at generation %s, expected %s\n' "$generation" "$expected_generation" >&2
    exit 1
  fi
  thread=$(jq -er '.session' <<< "$observed")
  rollout=$(jq -er '.sessionFile' <<< "$observed")
  ready=$(jq -er '.lastReady' <<< "$observed")
  [[ "$rollout" == /legion/scratch/state/*/codex/"$claim"/*/sessions/*-"$thread".jsonl ]] || usage
  local home="${rollout%%/sessions/*}"
  marker="$home/thread-$generation.json"
  [[ "$edit" == "${home%/*}/work/Check.lean" ]] || usage
  volume=$(jq -er '.spec.containers[] | select(.name == "roles") | .volumeMounts[] |
    select(.mountPath == "/legion" and (.subPath // "") == "" and (.subPathExpr // "") == "") | .name' <<< "$pod_json")
  disk=$(jq -er --arg volume "$volume" '.spec.volumes[] | select(.name == $volume) |
    .persistentVolumeClaim.claimName | strings | select(length > 0)' <<< "$pod_json")
  disk_uid=$("${kube[@]}" get pvc "$disk" -o json | jq -er --arg issue "$issue" '
    select(.metadata.labels["legion.dev/volume"] == "kept" and
      .metadata.labels["legion.dev/issue"] == $issue and .status.phase == "Bound") |
    .metadata.uid | strings | select(length > 0)')
  binding=$("${kube[@]}" exec "$pod" -c roles -- sh -ceu '
    marker=$1 thread=$2 rollout=$3 nonce=$4 ready=$5 edit=$6
    [ "$(realpath -e "$marker")" = "$marker" ]
    [ "$(realpath -e "$rollout")" = "$rollout" ]
    jq -e --arg thread "$thread" --arg rollout "$rollout" \
      ".threadId == \$thread and .transcriptPath == \$rollout" "$marker" >/dev/null
    IFS= read -r metadata < "$rollout"
    printf "%s\n" "$metadata" | jq -e --arg thread "$thread" ".type == \"session_meta\" and .payload.id == \$thread" >/dev/null
    jq -es --arg nonce "$nonce" --arg ready "$ready" "
      def stamp: strings | rtrimstr(\"Z\");
      reduce .[] as \$row ({turn: null, matched: false, complete: false};
        if \$row.type == \"event_msg\" and \$row.payload.type == \"task_started\" then
          {turn: (if (\$row.timestamp | stamp) > (\$ready | stamp) then \$row.payload.turn_id else null end),
            matched: false, complete: false}
        elif .turn == null then .
        elif \$row.type == \"response_item\" and \$row.payload.type == \"message\" and \$row.payload.role == \"assistant\" then
          .matched = any(\$row.payload.content[]?; .type == \"output_text\" and .text == \$nonce)
        elif \$row.type == \"event_msg\" and \$row.payload.turn_id == .turn and
          (\$row.payload.type == \"task_complete\" or \$row.payload.type == \"turn_aborted\") then
          .complete = (.matched and \$row.payload.type == \"task_complete\") | .turn = null
        else . end)
      | .complete" "$rollout" >/dev/null
    codex=/opt/legion/codex
    version=$(cat "$codex/version")
    [ "$("$codex/bin/codex" --version)" = "codex-cli $version" ]
    test -s /opt/legion/claude-envoy/legion/codex-role-server.js
    test -x /opt/legion/codex-envoy/bin/dispatch
    test "$(realpath -e "$edit")" = "$edit"
    test "$(stat -c %m -- "$edit")" = /legion
    edit_evidence=$(python3 - /legion "$marker" "$edit" <<"PY"
import hashlib
import json
import os
import stat
import sys

root, marker, edit = sys.argv[1:]
owner = os.stat(marker, follow_symlinks=False).st_uid
relative = os.path.relpath(edit, root).split(os.sep)
if len(relative) < 2 or relative[0] == "..":
    sys.exit("the partial edit must be on the issue volume")
directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
dirfd = os.open(root, directory_flags)
device = os.fstat(dirfd).st_dev
for segment in relative[:-1]:
    child = os.open(segment, directory_flags, dir_fd=dirfd)
    os.close(dirfd)
    dirfd = child
name = relative[-1]
with os.fdopen(os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=dirfd), "rb") as file:
    parent, before = os.fstat(dirfd), os.fstat(file.fileno())
    if (
        parent.st_uid != owner or stat.S_IMODE(parent.st_mode) != 0o700
        or not stat.S_ISREG(before.st_mode) or before.st_uid != owner
        or stat.S_IMODE(before.st_mode) != 0o600 or before.st_nlink != 1
        or before.st_size <= 0 or before.st_dev != device
    ):
        sys.exit("the partial edit must be a private regular file on the issue volume")
    os.set_blocking(file.fileno(), True)
    digest = hashlib.file_digest(file, "sha256").hexdigest()
    after = os.fstat(file.fileno())
    if (before.st_size, before.st_mtime_ns, before.st_ctime_ns) != (after.st_size, after.st_mtime_ns, after.st_ctime_ns):
        sys.exit("the partial edit changed during the observation")
    print(json.dumps({"path": edit, "bytes": before.st_size, "sha256": digest}))
PY
    )
    jq -c --arg version "$version" --argjson edit "$edit_evidence" \
      ". + {version: \$version, edit: \$edit}" "$marker"
  ' sh "$marker" "$thread" "$rollout" "$nonce" "$ready" "$edit")
  local observed_container
  observed_container=$("${kube[@]}" get pod "$pod" -o json | jq -ce '
    .metadata.uid as $pod | .status.containerStatuses[] |
    select(.name == "roles" and .state.running) | [$pod, .containerID, .imageID]')
  if [[ "$observed_container" != "$(jq -cn --arg pod "$pod_uid" --arg container "$container_id" \
    --arg image "$image_id" '[$pod, $container, $image]')" ]]; then
    printf '%s\n' 'The running worker container changed during the observation' >&2
    exit 1
  fi
  rechecked=$("${claims[@]}" | jq -ce --arg claim "$claim" --arg issue "$issue" --arg pod "$pod_uid" \
    --arg namespace "$namespace" "$select_claim")
  if [[ "$observed" != "$rechecked" ]]; then
    printf '%s\n' 'The claim changed during the observation' >&2
    exit 1
  fi
  jq -en --arg context "$context" --arg namespace "$namespace" --arg issue "$issue" \
    --arg uid "$pod_uid" --arg runtime "$runtime" --arg disk "$disk_uid" --arg claim "$claim" --arg nonce "$nonce" \
    --arg image "$expected_image" \
    --argjson launch "$generation" --argjson binding "$binding" \
    '{context: $context, namespace: $namespace, issue: $issue, claim: $claim, pod: $uid, runtime: $runtime, image: $image,
      retainedVolume: $disk, generation: $launch, nonce: $nonce, binding: ($binding | del(.edit)),
      edit: $binding.edit}'
}

compare() {
  [[ $# == 3 ]] || usage
  local mode=$1
  shift
  jq -ers --arg mode "$mode" '
    if length != 2 then error("expected one observation from each pod") else . end |
    .[0] as $before | .[1] as $after |
    def require($name): if type == "string" and length > 0 then true else error("missing " + $name) end;
    if all([$before, $after][];
      (.context | require("cluster context")) and
      (.namespace | require("namespace")) and
      (.issue | require("issue")) and
      (.claim | require("claim token")) and
      (.nonce | require("turn proof nonce")) and
      (.runtime | require("runtime class")) and
      (.image | require("running worker image digest")) and
      (.pod | require("pod UID")) and
      (.retainedVolume | require("retained volume UID")) and
      (.edit.path | require("unfinished edit path")) and
      (.edit.bytes | numbers | select(. > 0)) and
      (.edit.sha256 | strings | test("^[0-9a-f]{64}$")) and
      (.binding.threadId | require("native thread ID")) and
      (.binding.transcriptPath | require("native rollout")) and
      (.binding.version | require("Codex version"))
    ) | not then error("missing worker observation")
    elif $before.context != $after.context or $before.namespace != $after.namespace or $before.issue != $after.issue
      then error("observations are from different issues")
    elif $before.claim != $after.claim then error("the claim changed")
    elif $before.runtime != $after.runtime then error("runtime class changed")
    elif $before.image != $after.image then error("the worker image digest changed")
    elif $mode == "replacement" and $before.pod == $after.pod then error("the pod was not replaced")
    elif $mode == "in-place" and $before.pod != $after.pod then error("the pod changed during an in-place retry")
    elif $before.retainedVolume != $after.retainedVolume then error("the issue volume was replaced")
    elif ($after.generation | type) != "number" or ($before.generation | type) != "number" or $after.generation <= $before.generation
      then error("the worker generation did not advance")
    elif $before.nonce == $after.nonce then error("the same turn nonce was used for both observations")
    elif $before.edit != $after.edit then error("the unfinished edit changed")
    elif $before.binding.version != $after.binding.version then error("the pinned Codex version changed")
    elif $mode == "fresh" then
      if $before.binding.threadId == $after.binding.threadId or $before.binding.transcriptPath == $after.binding.transcriptPath
      then error("the fresh launch reused the previous conversation") else "PASS: the explicit fresh launch opened a new native thread" end
    elif $before.binding != $after.binding then error("the native thread or rollout changed")
    else "PASS: the later worker generation completed a new turn in the same native thread"
    end' "$@"
}

[[ $# -gt 0 ]] || usage
command=$1
shift
case "$command" in
  snapshot) snapshot "$@" ;;
  compare) compare replacement "$@" ;;
  compare-in-place) compare in-place "$@" ;;
  compare-fresh) compare fresh "$@" ;;
  *) usage ;;
esac
