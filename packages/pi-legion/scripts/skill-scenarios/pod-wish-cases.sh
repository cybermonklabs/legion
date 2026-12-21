#!/usr/bin/env bash
# Sourced by rig.sh. It owns the checkout, run paths, process logs and RPC variables.
# shellcheck disable=SC2154

pod_wish_case() {
  [ -z "${RT_STORE:-}" ] || fail 'pod decision replays cannot write case evidence to the shared run store'
  if [ "${SKILL_SCENARIOS_POD_WISH_NAMESPACE:-}" != builds-pod-wish-replay ]; then
    case ${SKILL_SCENARIOS_MODEL:-} in
    standin | standin-report) ;;
    *) fail 'real pod decisions require a fenced replay Job; shared-machine RPC is synthetic only' ;;
    esac
  fi
  local id=${SKILL_SCENARIOS_POD_WISH_CASE:-}
  [[ $id =~ ^pw[0-9a-f]{16}$ ]] || fail 'SKILL_SCENARIOS_POD_WISH_CASE must name a collected case'
  [ -s "${SKILL_SCENARIOS_POD_WISH_BUNDLE:-}" ] || fail 'SKILL_SCENARIOS_POD_WISH_BUNDLE must name the staged case'
  bun "$here/pod-wish-cases-run.ts" check "$SKILL_SCENARIOS_POD_WISH_BUNDLE" "$id" || return 1
  printf '%s\n' "$id"
}

run_pod_wish() {
  mkdir -p "$R/texts"
  bun "$here/pod-wish-cases-run.ts" "$SKILL_SCENARIOS_POD_WISH_BUNDLE" "$R" "$2" -- \
    bash "$here/rig.sh" pod-wish-session "$1" "$3" "$R"
}

cmd_pod_wish_session() {
  [ "$#" = 3 ] || fail 'pod-wish-session is the historical replay launcher'
  local name=$1 label=$2 port issue project tree role phase checkout texts repository branch
  local -x SKILL_SCENARIOS_REPLAY_SUB_OWNER='' SKILL_SCENARIOS_INSTRUCTIONS_FILE
  local claims=()
  R=$3
  [ "${R%/*}" = "$work/runs" ] && [ "$R" = "$(readlink -f -- "$maps/runs/$name")" ] ||
    fail 'pod-wish-session requires the mapped run directory'
  texts=$R/texts
  # shellcheck disable=SC2034 # Read by the rig's service launcher.
  evidence=$(run_logs_dir "$R")
  on_exit stop_run
  load_label "$label"
  checkout=${SKILL_SCENARIOS_REPLAY_CHECKOUT:?}
  issue=$(jq -er .subject "$texts/world-request.json")
  project=$(jq -er '.project | ascii_downcase' "$texts/world-request.json")
  tree=$(jq -er '.issues[0].tree' "$texts/world-request.json")
  phase=$(jq -er '.issues[0].phase' "$texts/world-request.json")
  role=$(jq -er .role "$texts/world-request.json")
  repository=$(jq -er .repository "$texts/world-request.json")
  branch=$(jq -er .defaultBranch "$texts/world-request.json")
  if [ "$role" = sub-owner ]; then
    SKILL_SCENARIOS_REPLAY_SUB_OWNER=$texts/sub-owner.json
    claims=(--agent-file "$texts/agent")
  fi
  if [ "$label" = ctl-sub-owner-pod-line ] && [ "$role" != sub-owner ]; then
    fail 'the sub-owner control cannot run another role'
  fi
  if [ "$label" = ctl-pod-line ] && [ "$role" = sub-owner ]; then
    fail 'a sub-owner requires the composed-prompt control'
  fi
  SKILL_SCENARIOS_INSTRUCTIONS_FILE=$texts/deployment.md
  mkdir -p "$R/state"
  owner_daemon "$project" "$issue" "$role" "$repository" "$branch" "$phase" \
    --tree "$tree" --label "$co" --dispatch "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL" "${claims[@]}"
  base_env "$R/bin" "$R/tmp" "$checkout"
  cp "$R/case/fixtures.json" "$R/fixtures.json"
  standins
  pod_standins credentials
  owner_cases_launch "http://127.0.0.1:$port" '' "$texts/world-request.json" \
    "$texts/world-answer.json" "$checkout" "$R/bin/gh" "$R/bin:$PATH"
  {
    printf 'DISPATCH_URL=%s\n' "$SKILL_SCENARIOS_REPLAY_DISPATCH_URL"
    printf '%s\n' 'DISPATCH_TOKEN=local' 'GIT_ALLOW_PROTOCOL=file'
  } >>"$R/pane.env"
  cp "$(jq -er .systemPromptFile "$texts/launch-answer.json")" "$R/system-prompt.md"
  if [ "$label" = ctl-sub-owner-pod-line ]; then
    bun "$here/pod-wish-cases.ts" remove-line "$R/system-prompt.md"
  fi
  route_scored_model "$name" "${SKILL_SCENARIOS_TIMEOUT:-1500}"
  # shellcheck disable=SC2034 # launch_rpc reads these two variables.
  rpc_cwd=$checkout rpc_session=${SKILL_SCENARIOS_REPLAY_SESSION_ID:?}
  launch_rpc "${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}" "$texts/checkpoint.txt"
}

pod_wish_cell() {
  bun "$here/score.ts" cell "$maps/runs" pod-wish-cases - "$1" "$2" "$3"
}
