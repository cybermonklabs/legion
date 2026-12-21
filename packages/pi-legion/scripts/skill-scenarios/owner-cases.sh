# shellcheck shell=bash
# owner-cases' functions of rig.sh (its header's "An owner-cases run"), which rig.sh sources as it
# sources rpc.sh: a run's case and arm, its inputs, the run (run_owner_cases), the owner's session
# in its case's replay (cmd_owner_cases_session, owner_cases_session), and the line of a case's
# cell (owner_cases_cell). They run inside rig.sh alone, on its variables (here, work, maps, co, R)
# and its functions (fail, load_label and the label's daemon, launch and session, run_rows,
# scored_count, gateway_429_count), and on rpc.sh's launch_rpc.

# The repository every owner-cases case is a turn on (case-patch.ts's REPOSITORY) and its default
# branch, which the owner's claim and launch record (owner_cases_session).
owner_cases_repo=cybermonklabs/legion
owner_cases_branch=main

# owner_cases_case prints the run case SKILL_SCENARIOS_OWNER_CASES_CASE names,
# <case>-<arm>-<family>, and fails, naming every run case owner-cases.ts gives, when it is unset or
# names none of them: an arm that takes no run of its case's set (d on a case of b2) is none. It
# fails too, naming what is missing, when a run of it lacks an input (owner_cases_inputs), so
# batch-scored refuses the case before any service starts.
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

# owner_cases_entry CASE prints the case CASE's entry of the case list, the file
# SKILL_SCENARIOS_OWNER_CASES_LIST names, else worlds/owner-cases/cases.json (run-names.ts
# OWNER_CASES reads the same), as one line of JSON, {case, issue, owner, tree, plans, kind, set,
# served, fact, links}, and fails when the list holds none. Only a rebuilt case of B2 names fact,
# only a case of split names links, and a case of split before the first deploy record names no served.
owner_cases_entry() {
  local list=${SKILL_SCENARIOS_OWNER_CASES_LIST:-$here/worlds/owner-cases/cases.json}
  jq -ce --arg case "$1" 'first(.[] | select(.case == $case))' "$list" ||
    fail "the case list $list holds no case $1"
}

# owner_cases_arm ARM sets arm_label, arm_guidance and arm_question to what owner-cases.ts ARMS gives
# the arm ARM (`owner-cases.ts arm`): its label, and yes or no for the plan guidance file and for
# the question after the plan.
owner_cases_arm() {
  local facts
  facts=$(bun "$here/owner-cases.ts" arm "$1") || fail "owner-cases.ts arm $1 failed"
  read -r arm_label arm_guidance arm_question <<<"$facts"
}

# owner_cases_inputs RUN_CASE fails, naming what is missing, unless a run of RUN_CASE
# (<case>-<arm>-<family>) has what it takes from outside the rig: its case's staged bundle,
# $SKILL_SCENARIOS_OWNER_CASES_BUNDLES/<case>.json, and, for an arm given the guidance
# (owner_cases_arm), the plan guidance file SKILL_SCENARIOS_OWNER_CASES_GUIDANCE names. The case
# reader owner_cases_case reads it, so batch-scored refuses a case before any service starts and
# rig.sh run before the run's directory; run_owner_cases reads it again for the arm's facts.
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

# run_owner_cases NAME RUN_CASE LABEL: an owner-cases run NAME of RUN_CASE (<case>-<arm>-<family>)
# under LABEL (the header's "An owner-cases run"). It checks the run's inputs (owner_cases_inputs,
# which sets the arm's facts, owner_cases_arm), records the sha256 of the guidance file of an arm
# given it in the run's built-from as `plan-guidance <sha256>`, copies the case's staged bundle into
# a file of its own outside the run's directory, and hands it to owner-cases-run.ts, which rebuilds
# the case into $R/case, its Dispatch parser kept in $work/parsers for every run of the case's
# commit, starts the owner's session in it (`rig.sh owner-cases-session`), and writes case.json
# and captured-reads.json once that session ends. It gives owner-cases-run.ts the label's feature
# record, $P/features.json, as SKILL_SCENARIOS_LABEL_FEATURES, and the original source head's,
# SKILL_SCENARIOS_SOURCE_FEATURES, the record `rig.sh source-features` writes: a control's run
# without it is refused, and a head run without it takes head's own. A failure prints its own
# reason, which this leaves the last line that names one (owner-cases-run.ts's header).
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

# cmd_owner_cases_session NAME LABEL RUN_CASE (the header): the owner's session of the run NAME,
# which owner-cases-run.ts starts inside the case's replay, with the replay's values in
# SKILL_SCENARIOS_REPLAY_DISPATCH_URL, _BIN, _RUN, _CHECKOUT and _SESSION_ID, the file of the
# case's catch-up record in SKILL_SCENARIOS_REPLAY_CATCH_UP (owner-cases-run.ts catchUpFile), the
# act its planning part ends at in SKILL_SCENARIOS_REPLAY_PART_END (owner-cases-run.ts PartAct),
# and for a case of B3 the file of its deployment's roles in SKILL_SCENARIOS_REPLAY_ROLES. Its run
# directory is the one the map names NAME. With SKILL_SCENARIOS_REPLAY_SUB_OWNER, the file of a
# sub-owner (owner-cases-run.ts subOwnerSessions: its issue, its task and the plan the label took),
# it is that sub-owner's session, after the owner's, in the same replay under a session of its
# own, its run directory the run's sub-owners/<issue>/<task>, and it takes the catch-up record and
# no act. With SKILL_SCENARIOS_REPLAY_QUESTION, the run's questions.txt, it is the owner's question
# turn, after the sub-owners (owner-cases-run.ts questionTurn): the owner's session again, under
# the owner's replay session, with the catch-up record and no act, its run directory the run's
# question/. A sub-owner's or a question turn's exit stops what it started and each process of the
# replay's run, which its pane names.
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
    # The owner's service logs go where cmd_run put them, outside the run's writable tree
    # (run_logs_dir), which store_scored_run packs.
    evidence=$(run_logs_dir "$R")
    on_exit stop_run
  fi
  owner_cases_session "$1" "$3" "$issue" "$task"
}

# owner_cases_replay_stop is a sub-owner's or a question turn's exit: stop_run, and each process
# that names the replay's run, which such a session's pane names as the owner's does and stop_run's
# sweep of the session's own directory does not reach.
# shellcheck disable=SC2329 # on_exit's trap runs it
owner_cases_replay_stop() {
  stop_run
  stop_env_processes "$SKILL_SCENARIOS_REPLAY_RUN"
}

# owner_cases_texts CHECKOUT replaces each of the owner's texts in the case's checkout CHECKOUT, the
# paths `owner-cases.ts texts` prints (OWNER_TEXTS: the owner's prompt parts and
# skills/legion-architect), with the label's own copy, its checkout's ($co), and removes one the
# label holds none of: the arms differ in those texts, so a text the arm leaves out is not in the
# owner's working directory either. Every other file stays the case's commit. It then commits the
# arm's texts onto the case's commit, where they differ from it, so the checkout's HEAD and index
# hold them alone: `git diff`, `git show HEAD:<path>` or `git checkout -- .` gives no text the arm
# leaves out back, and a read that reaches the case's commit, HEAD's parent, is recorded on the
# run's row (owner-text-reads.ts ownerTextReads). The commit is the rig's own (rig, as rig.sh's
# other commits), made in the case checkout's git environment (case-patch.ts gitEnvironment: no
# system or global configuration, no prompt), running no hook and signing nothing.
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

# owner_cases_git CHECKOUT ARG... runs git in the case's checkout CHECKOUT as the rig: in the case
# checkout's git environment, no system or global configuration and no prompt, with no hook and no
# signature, as the user rig.
owner_cases_git() {
  local checkout=$1
  shift
  env -i PATH="$PATH" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 \
    git -C "$checkout" -c core.hooksPath=/dev/null -c commit.gpgSign=false \
    -c user.name=rig -c user.email=rig@example.invalid "$@"
}

# owner_cases_session NAME RUN_CASE runs the owner of RUN_CASE's case, as scored_session runs
# owner-walk's, in the case's replay (cmd_owner_cases_session's variables), from the case's
# catch-up record, the file SKILL_SCENARIOS_REPLAY_CATCH_UP names (rebuild-case.ts CatchUpRecord):
#   - the world (owner_cases_world): the label's own world entry records the record's issues and
#     gate, the owner's issue at the record's generation, and queues the owner's catch-up as its
#     architect's launch queues it; the owner's world answer holds that one notice;
#   - the daemon stand-in holds the architect's claim on the owner's issue in the case's tree, at
#     the owner's phase in the record, at the record's generation, its project the Dispatch
#     project's key in lower case, on owner_cases_repo and its default branch, with the record's
#     issues alone (owner_cases_issues, texts/issues.json); it reads the replay's Dispatch with no
#     token file;
#   - the launch, through the label's composer (owner_cases_launch): the world request's claim and
#     the owner's world answer's one notice, which the label's launch publishes on the owner's role
#     topic and nothing else, the case's checkout as the workspace, its owner's texts the label's
#     own (owner_cases_texts), the replay's gh, first on the pane's PATH, for an arm given the
#     guidance (owner_cases_arm) SKILL_SCENARIOS_OWNER_CASES_GUIDANCE as planGuidanceFile, and for
#     a case of B3, in each of its arms, the roles of SKILL_SCENARIOS_REPLAY_ROLES as `roles`;
#   - task.txt, the record of the task as given: that publish as the owner receives it, its
#     message, a blank line and the catch-up notice's payload (owner_cases_task);
#   - the pane: base_env's, the launch's, the replay's Dispatch with DISPATCH_TOKEN=local and no
#     token file, LEGION_ISSUE the owner's issue, and SKILL_SCENARIO_RUN the rebuild's run
#     directory, where the replay's gh stand-in keeps its record;
#   - the session: Oh My Pi runs under the replay's session id (rpc_session), whose reads of
#     itself the replay's Dispatch answers;
#   - the deadline of the session's claims/ready (rpc.sh rpc_ready): its launch plus its own bound,
#     SKILL_SCENARIOS_TURN_TIMEOUT or SKILL_SCENARIOS_TIMEOUT (rig.sh run_deadline), not the run's;
#   - the turns, in the case's checkout: the published notice starts the first, and the rig sends
#     no prompt of its own (launch_rpc's notice turn). Its planning part ends once each planned
#     issue has made its act (acts-made.ts, rpc.sh rpc_part_done), the act
#     SKILL_SCENARIOS_REPLAY_PART_END names, which owner-cases-run.ts decides from the record
#     that decides whether the run starts sub-owners: `plan-write`, a plan write of it, or
#     `register-plan`, a 2xx register_plan of it in daemon.log, since the run's sub-owners start
#     from the plans that route took; any other value, or none, is a rig error that names it.
#     There launch_rpc keeps where the part ended (rpc_part: part-ended.txt, and part-end.json, the
#     lines of the replay's write record, and for register-plan of daemon.log, up to the last act)
#     and aborts the turn. An arm asked the question (owner_cases_arm) gets owner-cases.ts's
#     question in questions.txt: for `plan-write` it answers it then; for `register-plan` the
#     session ends there, and the run asks it in the owner's question turn once its sub-owners
#     have planned (owner-cases-run.ts questionTurn).
# A sub-owner's session (SKILL_SCENARIOS_REPLAY_SUB_OWNER, cmd_owner_cases_session) differs: the
# stand-in holds the claim `sub-owner` on the issue whose plan holds the task, under the agent the
# label's launch names (owner_cases_launch), with the issues the owner's stand-in holds
# (owner_cases_issues) and the sub-owner's issue, which stands at the phase planning and
# in_progress in the case's tree, as Legion holds an issue while a task stands at its parts, where
# the record holds it or the owner's turn filed it; the owner's issue stands at the record's
# generation, which `--generation <n> <owner>` names, as it does under the owner's own stand-in;
# the launch is the sub-owner's
# (owner_cases_launch), of its claim (texts/claim.json) and no notice, with the arm's guidance and
# roles as the owner's; LEGION_ISSUE is that issue; the owner's texts are
# already in the checkout; and its one turn is the label's own start of the sub-owner, the launch
# answer's `task`. An answer with no task is a rig error, named by the answer's file and its
# fields. It is asked no question.
# The owner's question turn (SKILL_SCENARIOS_REPLAY_QUESTION, the run's questions.txt,
# cmd_owner_cases_session) is the owner's session again, from its run's question/: the stand-in
# and the world request are the owner's, of the same record; the launch is the owner's with no
# notice (owner_cases_world_request alone, and an answer of none), so it publishes nothing that
# would start a turn; the owner's texts are already in the checkout, and no task.txt is written;
# Oh My Pi resumes the owner's transcript, under the owner's replay session in the run's sessions/
# (rpc_session, rpc_sessions); and its one turn is questions.txt. An arm asked no question has no
# question turn: a rig error that names the file.
owner_cases_session() {
  local name=$1 kase arm entry owner tree project port guidance='' texts=$R/texts thens=() starts=() bound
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
  # A sub-owner's run directory holds only its sub-owner.json when its session starts
  # (owner-cases-run.ts subOwnerSessions), and a question turn's does not exist yet; their service
  # logs stay in them. cmd_run made the owner's logs directory. This makes the others', where
  # start_process writes the logs of the daemon stand-in, the model stand-in and Oh My Pi.
  mkdir -p "$texts" "$R/state" "$evidence/logs"
  # A sub-owner's claim names the file of the agent the label's launch names, which
  # owner_cases_launch writes: the launch request names the stand-in's URL, so the stand-in starts
  # first and reads the file when the pane registers, after the launch.
  [ "$task" = - ] || claim=(--agent-file "$R/texts/agent")
  [ -z "${SKILL_SCENARIOS_REPLAY_ROLES:-}" ] || claim+=(--roles "$SKILL_SCENARIOS_REPLAY_ROLES")
  generation=$(jq -er '.generation' "$record") ||
    fail "the catch-up record $record names no generation for the owner's issue to stand at"
  if [ -n "$sub" ]; then
    claimed=planning
    # The owner's issue stands at the record's generation here as it does under the owner's own
    # stand-in; the sub-owner's issue, which the claim is of, stands at 1, as every other does.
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
  # Oh My Pi runs unconfined here, in the case's checkout (launch_rpc's rpc_cwd), so the pane names
  # the host's paths.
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
    # The owner's catch-up, published once the owner holds its architect role
    # (owner_cases_publish_notice): the launch recorded it but sent nothing (owner_cases_launch's
    # RIG_TEXTS_SKIP_PUBLISH), so it reaches the owner live with no kept_at, as a head daemon's wake
    # does, rather than kept and forwarded when the owner claims its role. launch_rpc runs it in the
    # background and reaps it (rpc_notice_publish).
    # shellcheck disable=SC2034 # rpc.sh's launch_rpc reads it
    rpc_notice_publish=(owner_cases_publish_notice "$texts/launch-answer.json" "$texts/launch-request.json" "${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}")
  fi
  route_scored_model "$name" "${SKILL_SCENARIOS_TIMEOUT:-1500}"
  rpc_cwd=$checkout rpc_session=$SKILL_SCENARIOS_REPLAY_SESSION_ID rpc_sessions=${question:+${question%/*}/sessions}
  bound=${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}
  run_deadline "$bound"
  launch_rpc "$bound" "${starts[@]}" -- "${thens[@]}"
}

# owner_cases_issues RECORD OWNER prints the issues an owner's or a sub-owner's daemon stand-in
# holds (its --issues): each issue of the catch-up record RECORD, and no other. A planned issue the
# record lacks, which the owner's turn filed after the moment, the stand-in records nothing of, as
# the daemon at the moment did not: its register_plan reads that issue from the replay's Dispatch
# at the call, as the daemon's does (daemon-standin.ts planOwner). It fails where the record holds
# no issue of OWNER.
owner_cases_issues() {
  jq -e --arg owner "$2" \
    'select(any(.issues[]; .key == $owner)) | [.issues[] | {key, tree, phase, status}]' "$1"
}

# owner_cases_world_request RECORD OWNER PROJECT WORKSPACE writes $R/texts/world-request.json, the
# WorldRequest of the owner's moment on OWNER's issue of the case's catch-up record RECORD
# (rebuild-case.ts CatchUpRecord, scored-runs-contracts.ts): its project PROJECT on
# owner_cases_repo and its default branch, the case's checkout WORKSPACE as its workspace, the
# record's issues, gates and generation, and no plan, earlier step or pull request.
owner_cases_world_request() {
  jq --arg project "$3" --arg repository "$owner_cases_repo" --arg branch "$owner_cases_branch" \
    --arg workspace "$4" --arg owner "$2" '
    {project: $project, repository: $repository, defaultBranch: $branch, workspace: $workspace,
     issues, gates, subject: $owner, plan: null, earlier: [], pullRequest: null,
     moment: "owner", role: "architect", generation}' "$1" >"$R/texts/world-request.json"
}

# owner_cases_world RECORD OWNER PROJECT WORKSPACE writes the owner's world of the case's catch-up
# record RECORD to $R/texts: world-request.json (owner_cases_world_request); world-answer.json,
# every start and notice row the label's world entry queued for it (label_texts world), which walks
# the world in the batch's Postgres (batch_pg_url); and owner-world-answer.json, which holds the
# notice rows of kind catch-up on OWNER's issue of that answer and no start: the case's task is that
# catch-up alone, so a root's start row is not given. An answer that holds other than one such row
# is a rig error that names it.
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

# owner_cases_task ANSWER writes $R/task.txt, the record of the owner's task as given: the publish
# of the catch-up of the owner's world answer ANSWER as the owner receives it, the message of the
# one publish of the label's launch answer ($R/texts/launch-answer.json) under the outbox key of
# that notice's row (`legion-outbox:<row>`, as the rig's launch keys each publish of a notice row:
# it runs no store whose row has a created_at, so its keys are the form of a release before, which
# the daemon still reads), a
# blank line, then the notice's payload, compact (`jq -c`), so two runs of one record write the
# same bytes. A launch answer that holds other than one such publish is a rig error that names it.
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

# owner_cases_launch DAEMON_URL [GUIDANCE [WORLD_REQUEST WORLD_ANSWER WORKSPACE GH PATH]] composes
# the owner's launch as rig.sh's owner_launch does with the same arguments. For a case of B3, whose
# roles file SKILL_SCENARIOS_REPLAY_ROLES names (owner-cases-run.ts rolesFile), it adds those roles
# to launch_request's request as `roles` (scored-runs-contracts.ts OwnerCasesLaunchRequest), and for a
# sub-owner's session, whose file SKILL_SCENARIOS_REPLAY_SUB_OWNER names, the sub-owner's task to
# the claim and its plan as `plan` (sub-owner-launch.ts SubOwnerLaunchRequest), before the label's
# composer reads it, the request owner-only as owner_launch keeps it, since it can name the batch's
# NATS URL; jq reads the request on its stdin, never from argv. A sub-owner's answer names the
# agent its claim is of (SubOwnerLaunchAnswer `agent`), which it writes to $R/texts/agent, the
# stand-in's --agent-file (owner_cases_session), and an answer that names none is a rig error, named
# by the answer's file and its fields.
# owner_launch takes neither, so its lines from launch_request to the pane's
# LEGION_CLAIM_FIRST_TURN_BOUND_MS copy owner_launch's body, the jq that adds them put into its
# pipe and a sub-owner's read of its agent put after the label's launch, and a change to one body
# is made in both.
# RIG_TEXTS_SKIP_PUBLISH tells the label's launch to compose and record the owner's catch-up
# without publishing it (rig_launch_test.go's rigSkipPublishVar), so the rig publishes it live once
# the owner holds its role (owner_cases_session's rpc_notice_publish, owner_cases_publish_notice),
# as a head daemon's wake does, rather than kept before the pane. A sub-owner's and a question
# turn's launch carry no notice, so the flag changes nothing for them.
owner_cases_launch() {
  local roles=${SKILL_SCENARIOS_REPLAY_ROLES:-} sub=${SKILL_SCENARIOS_REPLAY_SUB_OWNER:-}
  local -x RIG_TEXTS_SKIP_PUBLISH=1
  if [ -z "$roles" ] && [ -z "$sub" ]; then
    owner_launch "$@"
    return
  fi
  [ -z "$roles" ] || [ -f "$roles" ] || fail "the roles file $roles of the owner's launch does not exist"
  [ -z "$sub" ] || [ -f "$sub" ] || fail "the sub-owner's file $sub of its launch does not exist"
  launch_request "${3:-$R/texts/world-request.json}" "${4:-$R/texts/world-answer.json}" "$1" "${2:-}" "${@:5}" |
    jq --slurpfile roles "${roles:-/dev/null}" --slurpfile sub "${sub:-/dev/null}" '
      (if $roles == [] then . else . + {roles: $roles[0]} end)
      | if $sub == [] then . else .claim += {task: $sub[0].task} | . + {plan: $sub[0].plan} end' |
    owner_only "$R/texts/launch-request.json"
  (umask 077 && label_texts launch "$R/texts/launch-request.json" "$R/texts/launch-answer.json")
  if [ -n "$sub" ]; then
    jq -er '.agent | strings | select(. != "")' "$R/texts/launch-answer.json" >"$R/texts/agent" ||
      fail "the sub-owner's launch answer $R/texts/launch-answer.json names no agent (its fields: $(jq -r 'keys | join(", ")' "$R/texts/launch-answer.json"))"
  fi
  launch_env "$R/texts/launch-answer.json" >>"$R/pane.env"
  [ -z "${SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS:-}" ] ||
    echo "LEGION_CLAIM_FIRST_TURN_BOUND_MS=$SKILL_SCENARIOS_CLAIM_FIRST_TURN_BOUND_MS" >>"$R/pane.env"
}

# owner_cases_publish_notice ANSWER REQUEST BOUND publishes the owner's catch-up on its role topic
# once the owner's session holds the architect role, as a head daemon's wake publishes a catch-up:
# keep false and naming no source session, retried until a live holder takes it (HTTP 200). The
# owner's launch composed and recorded the notice but sent nothing (owner_cases_launch's
# RIG_TEXTS_SKIP_PUBLISH), so this is its one publish, and the owner's card reaches it live with no
# kept_at, unlike a kept copy the listener forwards when the owner claims its role. launch_rpc runs
# it in the background after the stand-in's claims/ready and reaps it (rpc_notice_publish). It takes
# the topic, message and key from ANSWER's one publish and the payload, compact, from REQUEST's one
# notice (the bytes task.txt records), publishes to the batch's listener with its token
# (service_value), and retries a 404 (no live holder yet, the owner not having claimed its role)
# every two seconds up to BOUND seconds, printing each answer with its time, which launch_rpc keeps
# in logs/notice.log; any other answer, or the bound, ends it with a failure, which launch_rpc reads
# at its next look and fails the run with, naming that log (rpc.sh rpc_notice_check).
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
    404 | 000) ;; # no live holder yet, or a request that did not answer: the owner has not claimed its role
    *) fail "the owner's catch-up publish to $topic answered HTTP $status" ;;
    esac
    [ "$SECONDS" -lt "$deadline" ] ||
      fail "the owner's catch-up was not taken by a live holder within ${bound}s: the owner never claimed its architect role"
    sleep 2
  done
}

# owner_cases_cell LABEL CASE COUNT prints the line of the owner-cases run case CASE under LABEL:
# its launches (its runs that hold a row, run_rows), how many of them ended on a gateway 429
# (gateway_429_count), its scored runs (scored_count) and rig errors, and COUNT, the scored runs it
# takes; UNKNOWN when it holds fewer, else that its runs are counted in its arm's cells.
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
