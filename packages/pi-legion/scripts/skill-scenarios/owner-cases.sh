# shellcheck shell=bash

owner_cases_repo=cybermonklabs/legion
owner_cases_branch=main

owner_cases_case() {
  local cases value=${SKILL_SCENARIOS_OWNER_CASES_CASE:-}
  cases=$(bun "$here/owner-cases.ts" cases | cut -d' ' -f1) || fail "owner-cases.ts cases failed"
  [ -n "$value" ] ||
    fail "SKILL_SCENARIOS_OWNER_CASES_CASE is unset: an owner-cases run takes one run case, <case>-<arm>-<family>, of $(paste -sd' ' <<<"$cases")"
  grep -qxF -- "$value" <<<"$cases" ||
    fail "SKILL_SCENARIOS_OWNER_CASES_CASE is '$value', none of owner-cases' run cases: $(paste -sd' ' <<<"$cases")"
  owner_cases_inputs "$value"
  printf '%s\n' "$value"
}

owner_cases_entry() {
  local list=${SKILL_SCENARIOS_OWNER_CASES_LIST:-$here/worlds/owner-cases/cases.json}
  jq -ce --arg case "$1" 'first(.[] | select(.case == $case))' "$list" ||
    fail "the case list $list holds no case $1"
}

owner_cases_arm() {
  local facts
  facts=$(bun "$here/owner-cases.ts" arm "$1") || fail "owner-cases.ts arm $1 failed"
  read -r arm_label arm_guidance arm_question <<<"$facts"
}

owner_cases_inputs() {
  local kase arm bundles=${SKILL_SCENARIOS_OWNER_CASES_BUNDLES:-} guidance=${SKILL_SCENARIOS_OWNER_CASES_GUIDANCE:-}
  IFS=- read -r kase arm _ <<<"$1"
  [ -n "$bundles" ] ||
    fail "SKILL_SCENARIOS_OWNER_CASES_BUNDLES is unset: name the directory of the cases' staged bundles, <case>.json each, as rebuild.ts stage stages one"
  [ -f "$bundles/$kase.json" ] ||
    fail "the directory of staged bundles $bundles holds no $kase.json, the staged case of $kase"
  owner_cases_arm "$arm"
  if [ "$arm_guidance" = yes ]; then
    [ -n "$guidance" ] && [ -f "$guidance" ] ||
      fail "arm $arm runs with the deployment's plan guidance: set SKILL_SCENARIOS_OWNER_CASES_GUIDANCE to its file (got '$guidance')"
  fi
}

run_owner_cases() {
  local name=$1 run_case=$2 kase arm family entry guidance bundle status=0 source=${SKILL_SCENARIOS_SOURCE_FEATURES:-}
  require_label_texts "$co" "$3"
  owner_cases_inputs "$run_case"
  if [ -z "$source" ]; then
    [ "$3" = head ] || fail "a control requires SKILL_SCENARIOS_SOURCE_FEATURES from the original source head before controls"
    source=$P/features.json
  fi
  IFS=- read -r kase arm family <<<"$run_case"
  entry=$(owner_cases_entry "$kase")
  if [ "$arm_guidance" = yes ]; then
    guidance=$(realpath -e -- "$SKILL_SCENARIOS_OWNER_CASES_GUIDANCE")
    printf 'plan-guidance %s\n' "$(sha256sum <"$guidance" | cut -d' ' -f1)" >>"$maps/built-from/$name"
  fi
  bundle=$(mktemp "$work/.bundle.XXXXXX")
  cp -- "$SKILL_SCENARIOS_OWNER_CASES_BUNDLES/$kase.json" "$bundle"
  SKILL_SCENARIOS_LABEL_CHECKOUT=$co SKILL_SCENARIOS_SOURCE_FEATURES=$source SKILL_SCENARIOS_LABEL_FEATURES=$P/features.json SKILL_SCENARIOS_PARSERS=$work/parsers bun "$here/owner-cases-run.ts" run "$bundle" "$R" "$entry" "$arm" "$family" -- \
    bash "$here/rig.sh" owner-cases-session "$name" "$3" "$run_case" || status=$?
  rm -f -- "$bundle"
  [ "$status" = 0 ] || exit 1
}

cmd_owner_cases_session() {
  [ $# = 3 ] || fail "usage: rig.sh owner-cases-session <run> <label> <run case>"
  local variable sub=${SKILL_SCENARIOS_REPLAY_SUB_OWNER:-} question=${SKILL_SCENARIOS_REPLAY_QUESTION:-} sub_dir issue='' task=''
  load_label "$2"
  R=$(readlink -f -- "$maps/runs/$1") && [ -d "$R" ] && [ "${R%/*}" = "$work/runs" ] ||
    fail "the map names no run directory $1"
  for variable in SKILL_SCENARIOS_REPLAY_DISPATCH_URL SKILL_SCENARIOS_REPLAY_BIN SKILL_SCENARIOS_REPLAY_RUN SKILL_SCENARIOS_REPLAY_CHECKOUT SKILL_SCENARIOS_REPLAY_SESSION_ID; do
    [ -n "${!variable:-}" ] ||
      fail "$variable is unset: the owner's session runs inside its case's replay, which owner-cases-run.ts starts"
  done
  [ -z "$sub" ] || [ -z "$question" ] ||
    fail "a session is a sub-owner's (SKILL_SCENARIOS_REPLAY_SUB_OWNER) or the owner's question turn (SKILL_SCENARIOS_REPLAY_QUESTION), never both"
  [ -f "${SKILL_SCENARIOS_REPLAY_CATCH_UP:-}" ] ||
    fail "the case's replay gives the session no catch-up record (SKILL_SCENARIOS_REPLAY_CATCH_UP '${SKILL_SCENARIOS_REPLAY_CATCH_UP:-}')"
  if [ -n "$sub" ]; then
    sub_dir=$(readlink -f -- "$(dirname -- "$sub")")
    IFS=$'\t' read -r issue task < <(jq -r '[.issue, .task] | @tsv' "$sub")
    [ "$sub_dir" = "$R/sub-owners/$issue/$task" ] ||
      fail "the sub-owner's file $sub is not the sub-owner.json of a sub-owner of the run $1"
    R=$sub_dir evidence=$sub_dir
    on_exit owner_cases_replay_stop
  elif [ -n "$question" ]; then
    [ "$(readlink -f -- "$question")" = "$R/questions.txt" ] ||
      fail "the question file $question is not the questions.txt of the run $1"
    R=$R/question
    evidence=$R
    on_exit owner_cases_replay_stop
  else
    evidence=$(run_logs_dir "$R")
    on_exit stop_run
  fi
  owner_cases_session "$1" "$3" "$issue" "$task"
}

# shellcheck disable=SC2329 # on_exit's trap runs it
owner_cases_replay_stop() {
  stop_run
  stop_env_processes "$SKILL_SCENARIOS_REPLAY_RUN"
}

owner_cases_texts() {
  local listed texts=() text present=()
  listed=$(bun "$here/owner-cases.ts" texts) && [ -n "$listed" ] || fail "owner-cases.ts texts failed"
  mapfile -t texts <<<"$listed"
  for text in "${texts[@]}"; do
    rm -rf -- "${1:?}/$text"
    [ -e "$co/$text" ] || continue
    mkdir -p -- "$(dirname -- "$1/$text")"
    cp -R -- "$co/$text" "$1/$text"
    present+=("$text")
  done
  {
    owner_cases_git "$1" rm -r -q --cached --ignore-unmatch -- "${texts[@]}" &&
      { [ ${#present[@]} = 0 ] || owner_cases_git "$1" add -f -- "${present[@]}"; } &&
      { owner_cases_git "$1" diff --cached --quiet ||
        owner_cases_git "$1" commit -q -m "The owner's texts"; }
  } || fail "could not commit the label's owner texts onto the case's checkout $1"
}

owner_cases_git() {
  local checkout=$1
  shift
  env -i PATH="$PATH" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 \
    git -C "$checkout" -c core.hooksPath=/dev/null -c commit.gpgSign=false \
    -c user.name=rig -c user.email=rig@example.invalid "$@"
}

#     the owner's world answer's one notice, which the launch records without sending; the rig
#     publishes it live to the owner's role topic (owner_cases_publish_notice). The workspace is
#     the case's checkout, with the label's owner texts (owner_cases_texts) and, for a case of B3,
#     `.legion/roles` files the label reads from the workspace. The replay's gh comes first on the
#     pane's PATH. An arm given guidance passes SKILL_SCENARIOS_OWNER_CASES_GUIDANCE as
#     planGuidanceFile (owner_cases_arm);
# the launch (owner_cases_launch) takes its claim (texts/claim.json) and no notice, with the same
# guidance and role files as the owner's. LEGION_ISSUE is the sub-owner's issue and the checkout
# already holds the owner's texts. The rig sends the launch answer's `task` as one RPC prompt,
# not an Envoy notice. An answer with no task is a rig error that names the answer file and its
owner_cases_session() {
  local name=$1 kase arm entry owner tree project port guidance='' texts=$R/texts thens=() starts=()
  local bin=$SKILL_SCENARIOS_REPLAY_BIN checkout=$SKILL_SCENARIOS_REPLAY_CHECKOUT dispatch=$SKILL_SCENARIOS_REPLAY_DISPATCH_URL
  local sub=${SKILL_SCENARIOS_REPLAY_SUB_OWNER:-} question=${SKILL_SCENARIOS_REPLAY_QUESTION:-} issue role=architect task=- claimed generation claim=() world answer part_log=''
  local record=${SKILL_SCENARIOS_REPLAY_CATCH_UP:-}
  IFS=- read -r kase arm _ <<<"$2"
  owner_cases_arm "$arm"
  [ -z "$question" ] || [ "$arm_question" = yes ] ||
    fail "arm $arm is asked no question, and SKILL_SCENARIOS_REPLAY_QUESTION names $question"
  entry=$(owner_cases_entry "$kase")
  owner=$(jq -r .owner <<<"$entry")
  tree=$(jq -r .tree <<<"$entry")
  issue=$owner
  if [ -n "$sub" ]; then
    issue=${3:-} task=${4:--}
    if [ -z "$issue" ]; then
      IFS=$'\t' read -r issue task < <(jq -r '[.issue, .task] | @tsv' "$sub")
    fi
    role=sub-owner
  elif [ -z "$question" ]; then
    case ${SKILL_SCENARIOS_REPLAY_PART_END:-} in
    register-plan) part_log=$evidence/daemon.log ;;
    plan-write) ;;
    *) fail "SKILL_SCENARIOS_REPLAY_PART_END is '${SKILL_SCENARIOS_REPLAY_PART_END:-}', neither register-plan nor plan-write: owner-cases-run.ts names the act the owner's planning part ends at" ;;
    esac
  fi
  project=${issue%-*}
  mkdir -p "$texts" "$R/state" "$evidence/logs"
  [ "$task" = - ] || claim=(--agent-file "$R/texts/agent")
  [ -z "${SKILL_SCENARIOS_REPLAY_ROLES:-}" ] || claim+=(--roles "$SKILL_SCENARIOS_REPLAY_ROLES")
  generation=$(jq -er '.generation' "$record") ||
    fail "the catch-up record $record names no generation for the owner's issue to stand at"
  if [ -n "$sub" ]; then
    claimed=planning
    claim+=(--generation "$generation" "$owner")
    owner_cases_issues "$record" "$owner" |
      jq --arg issue "$issue" --arg tree "$tree" '
        if any(.[]; .key == $issue)
        then map(if .key == $issue then . + {phase: "planning", status: "in_progress"} else . end)
        else . + [{key: $issue, tree: $tree, phase: "planning", status: "in_progress"}] end' \
        >"$texts/issues.json" ||
      fail "the catch-up record $record holds no issue of the owner $owner, whose tree the sub-owner's stand-in holds"
    world=$texts/claim.json answer=$texts/notices.json
    jq -n --arg project "$project" --arg issue "$issue" --arg role "$role" --arg tree "$tree" --arg repository "$owner_cases_repo" --arg branch "$owner_cases_branch" \
      '{project: $project, repository: $repository, defaultBranch: $branch, subject: $issue, role: $role, issues: [{key: $issue, tree: $tree}]}' >"$world"
    echo '{"notices": []}' >"$answer"
  else
    claim+=(--dispatch-writes "$SKILL_SCENARIOS_REPLAY_RUN/dispatch-writes.jsonl" --generation "$generation")
    claimed=$(jq -er --arg key "$owner" '.issues[] | select(.key == $key) | .phase | strings' "$record") ||
      fail "the catch-up record $record gives the owner's issue $owner no phase for its claim to stand in"
    owner_cases_issues "$record" "$owner" >"$texts/issues.json" ||
      fail "the catch-up record $record holds no issue of the owner $owner, whose tree its stand-in holds"
    world=$texts/world-request.json
    if [ -n "$question" ]; then
      answer=$texts/notices.json
      owner_cases_world_request "$record" "$owner" "$project" "$checkout"
      echo '{"notices": []}' >"$answer"
    else
      answer=$texts/owner-world-answer.json
      owner_cases_world "$record" "$owner" "$project" "$checkout"
    fi
  fi
  owner_daemon "${project,,}" "$issue" "$role" "$owner_cases_repo" "$owner_cases_branch" "$claimed" \
    --tree "$tree" --issues "$texts/issues.json" --label "$co" --dispatch "$dispatch" "${claim[@]}"
  base_env "$R/bin" "$R/tmp" "$checkout"
  standins
  pod_standins
  [ "$arm_guidance" != yes ] || guidance=$(realpath -e -- "$SKILL_SCENARIOS_OWNER_CASES_GUIDANCE")
  [ -n "$sub$question" ] || owner_cases_texts "$checkout"
  owner_cases_launch "http://127.0.0.1:$port" "$guidance" "$world" "$answer" "$checkout" "$bin/gh" "$bin:$R/bin:$PATH"
  {
    echo "DISPATCH_URL=$dispatch"
    echo "DISPATCH_TOKEN=local"
    echo "LEGION_ISSUE=$issue"
    echo "SKILL_SCENARIO_RUN=$SKILL_SCENARIOS_REPLAY_RUN"
  } >>"$R/pane.env"
  cp "$(jq -r .systemPromptFile "$texts/launch-answer.json")" "$R/system-prompt.md"
  if [ -n "$sub" ]; then
    jq -j '.task // empty' "$texts/launch-answer.json" >"$R/task.txt"
    [ -s "$R/task.txt" ] ||
      fail "the sub-owner's launch answer $texts/launch-answer.json names no task (its fields: $(jq -r 'keys | join(", ")' "$texts/launch-answer.json"))"
    starts=("$R/task.txt")
  elif [ -n "$question" ]; then
    starts=("$question")
  else
    owner_cases_task "$answer"
    if [ "$arm_question" = yes ]; then
      bun "$here/owner-cases.ts" question "$arm" >"$R/questions.txt" || fail "owner-cases.ts question $arm failed"
      [ "$SKILL_SCENARIOS_REPLAY_PART_END" = register-plan ] || thens=("$R/questions.txt")
    fi
    # shellcheck disable=SC2034 # rpc.sh's launch_rpc reads it
    rpc_part_done=(bun "$here/acts-made.ts" "$SKILL_SCENARIOS_REPLAY_RUN" "$kase" ${part_log:+"$part_log"})
    # shellcheck disable=SC2034 # rpc.sh's launch_rpc reads it
    rpc_notice_publish=(owner_cases_publish_notice "$texts/launch-answer.json" "$texts/launch-request.json" "${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}")
  fi
  route_scored_model "$name" "${SKILL_SCENARIOS_TIMEOUT:-1500}"
  rpc_cwd=$checkout rpc_session=$SKILL_SCENARIOS_REPLAY_SESSION_ID rpc_sessions=${question:+${question%/*}/sessions}
  launch_rpc "${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}" "${starts[@]}" -- "${thens[@]}"
}

owner_cases_issues() {
  jq -e --arg owner "$2" \
    'select(any(.issues[]; .key == $owner)) | [.issues[] | {key, tree, phase, status}]' "$1"
}

owner_cases_world_request() {
  jq --arg project "$3" --arg repository "$owner_cases_repo" --arg branch "$owner_cases_branch" \
    --arg workspace "$4" --arg owner "$2" '
    {project: $project, repository: $repository, defaultBranch: $branch, workspace: $workspace,
     issues, gates, subject: $owner, plan: null, earlier: [], pullRequest: null,
     moment: "owner", role: "architect", generation}' "$1" >"$R/texts/world-request.json"
}

owner_cases_world() {
  local texts=$R/texts count
  owner_cases_world_request "$@"
  batch_pg_url
  label_texts world "$texts/world-request.json" "$texts/world-answer.json"
  jq --arg owner "$2" '
    {starts: [], notices: [.notices[]
      | select(.kind == "catch-up" and .issue == $owner)
    ]}' "$texts/world-answer.json" >"$texts/owner-world-answer.json"
  count=$(jq '.notices | length' "$texts/owner-world-answer.json")
  [ "$count" = 1 ] ||
    fail "the label's world answer $texts/world-answer.json holds $count catch-up notices on $2, not one"
}

owner_cases_task() {
  local launch=$R/texts/launch-answer.json key count
  key=legion-outbox:$(jq -r '.notices[0].row' "$1")
  count=$(jq --arg key "$key" '[.published[] | select(.key == $key)] | length' "$launch")
  [ "$count" = 1 ] ||
    fail "the label's launch answer $launch holds $count publishes of the catch-up (key $key), not one"
  {
    jq -j --arg key "$key" '.published[] | select(.key == $key) | .message' "$launch"
    printf '\n\n'
    jq -c '.notices[0].payload' "$1"
  } >"$R/task.txt"
}

# by the answer's file and its fields. The launch reads B3's `.legion/roles` files from the
# workspace; neither request carries role definitions.
# Both launch functions save the request and append the pane's environment. This one also
# passes the sub-owner's task and saves its agent.
owner_cases_launch() {
  local sub=${SKILL_SCENARIOS_REPLAY_SUB_OWNER:-}
  local -x RIG_TEXTS_SKIP_PUBLISH=1
  if [ -z "$sub" ]; then
    owner_launch "$@"
    return
  fi
  [ -f "$sub" ] || fail "the sub-owner's file $sub of its launch does not exist"
  launch_request "${3:-$R/texts/world-request.json}" "${4:-$R/texts/world-answer.json}" "$1" "${2:-}" "${@:5}" |
    jq --slurpfile sub "$sub" '.claim += {task: $sub[0].task} | . + {plan: $sub[0].plan}' |
    owner_only "$R/texts/launch-request.json"
  (umask 077 && label_texts launch "$R/texts/launch-request.json" "$R/texts/launch-answer.json")
  if [ -n "$sub" ]; then
    jq -er '.agent | strings | select(. != "")' "$R/texts/launch-answer.json" >"$R/texts/agent" ||
      fail "the sub-owner's launch answer $R/texts/launch-answer.json names no agent (its fields: $(jq -r 'keys | join(", ")' "$R/texts/launch-answer.json"))"
  fi
  launch_env "$R/texts/launch-answer.json" >>"$R/pane.env"
}

owner_cases_publish_notice() {
  local answer=$1 request=$2 bound=$3
  local url token_file topic message key body route status deadline
  url=$(service_value ENVOY_URL)
  token_file=$(service_value ENVOY_TOKEN_FILE)
  topic=$(jq -er '.published[0].topic' "$answer") &&
    message=$(jq -er '.published[0].message' "$answer") &&
    key=$(jq -er '.published[0].key' "$answer") ||
    fail "the owner's launch answer $answer holds no publish to take its catch-up's topic, message and key from"
  body=$(jq -c --arg topic "$topic" --arg message "$message" --arg key "$key" \
    '{topic: $topic, keep: false, handoff: false, message: $message, dedupe_key: $key,
      payload: (.notices[0].payload | tojson)}' "$request") ||
    fail "the owner's launch request $request holds no notice to publish"
  route=$url/v1/messages/publish
  deadline=$((SECONDS + bound))
  while :; do
    status=$(printf 'Authorization: Bearer %s' "$(<"$token_file")" |
      curl -sS -o /dev/null -w '%{http_code}' -H @- -H 'Content-Type: application/json' \
        --data-binary "$body" "$route" 2>/dev/null) || status=000
    printf '%s the owner'\''s catch-up publish to %s answered HTTP %s\n' "$(date -u +%FT%TZ)" "$topic" "$status"
    case $status in
    200) return 0 ;;
    404 | 000) ;;
    *) fail "the owner's catch-up publish to $topic answered HTTP $status" ;;
    esac
    [ "$SECONDS" -lt "$deadline" ] ||
      fail "the owner's catch-up was not taken by a live holder within ${bound}s: the owner never claimed its architect role"
    sleep 2
  done
}

owner_cases_cell() {
  local rows=() launches counted limited arm verdict
  IFS=- read -r _ arm _ <<<"$2"
  mapfile -t rows < <(run_rows owner-cases "$1" "$2")
  launches=${#rows[@]}
  counted=$(scored_count owner-cases "$1" "$2")
  limited=$(gateway_429_count owner-cases "$1" "$2")
  verdict="verdict counted, in arm $arm's cells (score.ts arms)"
  [ "$counted" -ge "$3" ] || verdict="verdict UNKNOWN: $counted scored runs of $3"
  printf 'cell owner-cases %s %s: %s launches, %s of them ended on a gateway 429; %s scored, %s rig errors, count %s; %s\n' \
    "$1" "$2" "$launches" "$limited" "$counted" "$((launches - counted))" "$3" "$verdict"
}
