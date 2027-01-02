#!/usr/bin/env bash
# The task-end exercise: one task-finished notice per end of a task. See
# scripts/e2e/docs/task-end-live.md.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

usage() {
  printf '%s\n' 'Usage: task-end-live.sh [--target scratch|deployed] [--control wrong-topic|no-stop] [--evidence DIR]' \
    '' \
    '--target deployed creates a root on TASK_END_PROJECT and approves its spec and verification.md, so the' \
    'Dispatch credential must hold the approve scope: without it Dispatch answers OAUTH_SCOPE_REQUIRED. With' \
    'TASK_END_DISPATCH_VIA=cli the script reads the scopes from dispatch whoami and stops before it creates' \
    'anything when approve is missing. The stop of s is a release close, which Dispatch takes only from a' \
    'signed-in person or the project'"'"'s daemon; a refused close prints STOP REFUSED and the stopped line reads' \
    'MISSING. Run it only on a project whose controller has agreed to a new root. See' \
    'scripts/e2e/docs/task-end-live.md.'
}

target=scratch
control=''
evidence=${TASK_END_EVIDENCE_DIR:-}
while (($#)); do
  case "$1" in
    --target) (($# >= 2)) || { usage >&2; exit 2; }; target=$2; shift 2 ;;
    --control) (($# >= 2)) || { usage >&2; exit 2; }; control=$2; shift 2 ;;
    --evidence) (($# >= 2)) || { usage >&2; exit 2; }; evidence=$2; shift 2 ;;
    --help|-h) usage; exit 0 ;;
    *) printf 'FAIL setup: unknown argument: %s\n' "$1" >&2; usage >&2; exit 2 ;;
  esac
done
case $control in
  '') expected='' ;;
  wrong-topic) expected='MISSING: w done w passes' ;;
  no-stop) expected='MISSING: s stopped person stops s' ;;
  *) printf 'FAIL setup: --control must be wrong-topic or no-stop, not %s\n' "$control" >&2; exit 2 ;;
esac
case $target in
  scratch | deployed) ;;
  *) printf 'FAIL setup: --target must be scratch or deployed, not %s\n' "$target" >&2; exit 2 ;;
esac
if [[ -z $evidence ]]; then
  evidence=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-task-end.XXXXXXXX")
else
  mkdir -p -- "$evidence"
  evidence=$(mktemp -d "$evidence/run.XXXXXXXX")
fi
log=$evidence/proof.log
summary=$evidence/summary.log
: >"$log"
printf 'task-end-live: target=%s control=%s evidence=%s\n' "$target" "${control:-none}" "$evidence" >&2

# verdict reads the run's exit status and its summary, and exits as the doc says: 0 for a default
# run that passed; 1 for a default run that failed, or for a control that failed at its MISSING
# line, as it must; 2 for a setup error or a control the check did not catch; 3 for a default run
# whose read enumerated nothing (UNKNOWN).
verdict() {
  local status=$1
  if [[ -n $control ]]; then
    if ((status != 0)) && awk -v want="$expected" 'index($0, want) {found=1} END {exit !found}' "$summary"; then
      printf 'CONTROL %s: the check failed at %s, as it must (evidence: %s)\n' "$control" "$expected" "$evidence" >&2
      exit 1
    fi
    printf 'FAIL control %s: expected the check to fail with %s; got exit %s (evidence: %s)\n' \
      "$control" "$expected" "$status" "$evidence" >&2
    exit 2
  fi
  if awk '/^UNKNOWN: / {found=1} END {exit !found}' "$summary"; then
    printf 'UNKNOWN task-end-live: the read enumerated no notice of the root, so it proves nothing (evidence: %s)\n' "$evidence" >&2
    exit 3
  fi
  if ((status == 0)) && awk '/^PASS: / {found=1} END {exit !found}' "$summary"; then
    printf 'PASS task-end-live (evidence: %s)\n' "$evidence" >&2
    exit 0
  fi
  printf 'FAIL task-end-live: exit %s (evidence: %s)\n' "$status" "$evidence" >&2
  exit 1
}

# ---- scratch: a copy of the stack built from this checkout --------------------------------------

run_scratch() {
  local name
  for name in LEGION_TEST_PG_DSN LEGION_TEST_NATS_URL; do
    [[ -n ${!name:-} ]] || { printf 'FAIL setup: %s must name the daemon tests'"'"' scratch service\n' "$name" >&2; exit 2; }
  done
  # The scratch NATS server is leased to one test binary at a time, and the wait for it counts
  # against the timeout; the ends themselves take at most about 8 minutes.
  local args=(-test.run '^TestTaskEndLive$' -test.count=1 -test.v -test.timeout 45m)
  set +e
  if [[ -n ${TASK_END_TEST_BINARY:-} ]]; then
    # A test binary built from this checkout with `go test -tags e2e -c ./internal/daemon`.
    (cd "$root/packages/daemon/internal/daemon" && TASK_END_MODE=scratch TASK_END_CONTROL=$control \
      "$TASK_END_TEST_BINARY" "${args[@]}") >"$log" 2>&1
  else
    (cd "$root/packages/daemon" && TASK_END_MODE=scratch TASK_END_CONTROL=$control \
      go test -tags e2e -count=1 -v -timeout 45m -run '^TestTaskEndLive$' ./internal/daemon) >"$log" 2>&1
  fi
  local status=$?
  set -e
  # The test logs each line behind its file prefix, and the lines of one log after the first
  # indented: keep the driver's lines, the observation table and the verdict, without either.
  sed -e 's/^ *task_end_live_test.go:[0-9]*: //' -e 's/^ \{8\}//' "$log" |
    awk '/^TASK-END OBSERVATION/ {table=1} table {print} /^delivered task-finished notices/ {table=0; next}
      !table && /^(TASK-END |PASS: |FAIL: |UNKNOWN: |(MISSING|REPEATED|REASON|LATE|UNEXPECTED|OPEN): |--- )/ {print}' >"$summary"
  awk '{print}' "$summary" >&2
  if awk '/--- SKIP: TestTaskEndLive/ {found=1} END {exit !found}' "$log"; then
    printf 'FAIL: TestTaskEndLive skipped; a skip is not a pass (evidence: %s)\n' "$evidence" >&2
    exit 2
  fi
  verdict "$status"
}

# ---- deployed: a running stack, taken by its endpoints -----------------------------------------

window=${TASK_END_WINDOW:-3600}
reason_r='Task r is no longer needed: the task-end exercise removes it.'
reason_s='Task s was stopped by a person: the task-end exercise removes it.'

note() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$1" | tee -a "$log" >&2; }
line() { printf '%s\n' "$1" | tee -a "$log" >&2; }
die() { line "FAIL: $1"; verdict 1; }

# dispatch METHOD PATH [JSON]: one call as the person. With TASK_END_DISPATCH_TOKEN_FILE the
# person's token goes to curl on stdin and never on a command line. With TASK_END_DISPATCH_VIA=cli
# the call goes through `dispatch api`, under the credential of the session that runs the script.
# It prints the answer and fails on a status of 400 or more.
dispatch() {
  local method=$1 path=$2 body=${3:-}
  if [[ ${TASK_END_DISPATCH_VIA:-} == cli ]]; then
    if [[ $method == GET ]]; then
      (cd "$dispatch_cwd" && command dispatch api --path "$path")
    else
      printf '%s' "$body" | (cd "$dispatch_cwd" && command dispatch api --path "$path" --method "$method" --body-file -)
    fi
    return
  fi
  local config=(-sS --fail-with-body -X "$method" -H 'Content-Type: application/json')
  [[ -n $body ]] && config+=(--data-binary "$body")
  printf 'header = "Authorization: Bearer %s"\n' "$dispatch_token" |
    curl -K - "${config[@]}" "$dispatch_url$path"
}

workflow() { dispatch GET "/api/v2/issues/$key/workflow"; }
# slot prints the plan slot of one task. Dispatch also lists the project's default tasks (keys
# under default/), which the plan replaces or cancels; they are not the fixture's tasks.
slot() { workflow | jq -c --arg id "$1" '[.tasks[] | select(.id == $id and ((.key // "") | startswith("default/") | not))] | last // empty'; }
# default_ends counts the default tasks that a plan version cancelled with a reason: each is an
# end that the daemon tells, beside the fixture's own.
default_ends() { jq '[.tasks[] | select(((.key // "") | startswith("default/")) and .cancelled and (.cancel_reason // "") != "" and .cancellation != null)] | length'; }

# until_within SECONDS WHAT CMD...: CMD every 10 s until it succeeds; false after SECONDS.
until_within() {
  local seconds=$1 what=$2
  shift 2
  local deadline=$((SECONDS + seconds))
  note "waiting up to ${seconds}s for $what"
  until "$@"; do
    ((SECONDS < deadline)) || { note "gave up on $what"; return 1; }
    sleep 10
  done
  note "saw $what"
}

slot_is() { [[ $(slot "$1" | jq -r "$2") == true ]]; }

# delivered prints the task-finished notices the daemon recorded as delivered to the root's
# role (architect, or the implementer under --control wrong-topic), one per outbox row, oldest
# first: at, session. The daemon queues this worker-lane event only when the listener answered
# the publish (packages/daemon/internal/daemon/outbox.go, sendPublication, which calls
# recordRoleNotice in worker_events.go). A second argument replaces the notice-kind comparison.
delivered() {
  local role=$1 kind=${2:-"= 'task-finished'"}
  lane "kind = 'notice' AND role = '$role' AND JSONExtractString(event, 'notice') $kind"
}

# lane CONDITION prints the root's worker-lane events that meet CONDITION, one per outbox row,
# oldest first: at, session.
lane() {
  local query
  query=$(printf "SELECT toString(min(at)), any(session) FROM %s WHERE project = '%s' AND issue_key = '%s' AND %s GROUP BY deployment, run, outbox_key ORDER BY min(at) FORMAT TSV" \
    "${TASK_END_CLICKHOUSE_TABLE:-events.legion_worker_events_public}" "$project" "$key" "$1")
  if [[ -n ${TASK_END_CLICKHOUSE_TOKEN_FILE:-} ]]; then
    printf 'header = "Authorization: Bearer %s"\n' "$ch_token" |
      curl -K - -sS --fail-with-body --data-binary "$query" "$ch_url/"
  else
    printf 'user = "%s:%s"\n' "$ch_user" "$ch_password" |
      curl -K - -sS --fail-with-body --data-binary "$query" "$ch_url/"
  fi
}

run_deployed() {
  local name
  local -a required=(TASK_END_PROJECT TASK_END_REPO TASK_END_CLICKHOUSE_URL)
  if [[ ${TASK_END_DISPATCH_VIA:-} == cli ]]; then
    required+=(TASK_END_DISPATCH_CWD)
  else
    required+=(TASK_END_DISPATCH_URL TASK_END_DISPATCH_TOKEN_FILE)
  fi
  if [[ -z ${TASK_END_CLICKHOUSE_TOKEN_FILE:-} ]]; then
    required+=(TASK_END_CLICKHOUSE_USER TASK_END_CLICKHOUSE_PASSWORD_FILE)
  fi
  for name in "${required[@]}"; do
    [[ -n ${!name:-} ]] || { printf 'FAIL setup: %s is required for --target deployed\n' "$name" >&2; exit 2; }
  done
  for name in curl jq; do
    command -v "$name" >/dev/null || { printf 'FAIL setup: %s is required\n' "$name" >&2; exit 2; }
  done
  project=$TASK_END_PROJECT
  if [[ ${TASK_END_DISPATCH_VIA:-} == cli ]]; then
    command -v dispatch >/dev/null || { printf 'FAIL setup: TASK_END_DISPATCH_VIA=cli needs the dispatch command\n' >&2; exit 2; }
    dispatch_cwd=$TASK_END_DISPATCH_CWD
  else
    dispatch_url=${TASK_END_DISPATCH_URL%/}
    dispatch_token=$(<"$TASK_END_DISPATCH_TOKEN_FILE")
  fi
  ch_url=${TASK_END_CLICKHOUSE_URL%/}
  if [[ -n ${TASK_END_CLICKHOUSE_TOKEN_FILE:-} ]]; then
    ch_token=$(<"$TASK_END_CLICKHOUSE_TOKEN_FILE")
  else
    ch_user=$TASK_END_CLICKHOUSE_USER
    ch_password=$(<"$TASK_END_CLICKHOUSE_PASSWORD_FILE")
  fi
  summary=$log
  local role=architect
  [[ $control == wrong-topic ]] && role=implementer
  local stamp started
  stamp=$(date -u +%Y%m%dT%H%M%SZ)
  started=$(date -u +%FT%TZ)
  # The fixture approves its spec and verification.md, so the credential must hold Dispatch's
  # approve scope; without it Dispatch answers OAUTH_SCOPE_REQUIRED after the root exists. Check the
  # session's credential first, so a run without the scope creates nothing.
  if [[ ${TASK_END_DISPATCH_VIA:-} == cli ]]; then
    local scopes
    scopes=$(cd "$dispatch_cwd" && command dispatch whoami 2>&1) || { printf 'FAIL setup: dispatch whoami: %s\n' "$scopes" >&2; exit 2; }
    if ! grep -Eq '\bapprove\b' <<<"$scopes"; then
      printf 'FAIL setup: this credential lacks the approve scope that the spec approval needs (Dispatch answers OAUTH_SCOPE_REQUIRED); nothing was created. dispatch whoami: %s\n' "$(tr '\n' ' ' <<<"$scopes")" >&2
      exit 2
    fi
  fi

  local spec
  spec=$(printf '%s\n' "# Task-end exercise $stamp" '' '## Summary' '' \
    'This root checks that its architect is told each end of a task once. It changes no product.' \
    'Register plan.md as it stands. Change the plan only when a person comments on this issue to ask for one exact change, and then make that change alone, with the cancellation reason the comment gives.' '' \
    ':::requirement{#r-exercise}' '**Each end of a task of this root tells its architect once.**' ':::')
  local created
  created=$(dispatch POST /api/v1/issues "$(jq -nc --arg p "$project" --arg t "Task-end exercise $stamp" --arg s "$spec" --arg r "$TASK_END_REPO" \
    '{project: $p, title: $t, spec: $s, repo: $r, force: true}')") || die 'create the root issue'
  key=$(jq -r '.key' <<<"$created")
  local spec_id
  spec_id=$(jq -r '.primary_artifact_id' <<<"$created")
  [[ $key != null && $spec_id != null ]] || die "the created issue names no key or spec: $created"
  note "TASK-END root $key in $project (repository $TASK_END_REPO); the read is the $role's worker lane"
  local block="dispatch://$key/artifact/plan-md#b-"
  # One unmerged work task (w), which a and r attest. a ends done after w. s runs a task type that
  # holds no work (TASK_END_STOP_ROLE, a role of the project that reads and reports only), so a
  # person can stop it while it runs. r waits for s, so a later plan version removes it unstarted.
  local plan stop_role=${TASK_END_STOP_ROLE:-ci-reader}
  plan=$(printf ':::plan_task{#w role="implementer" merges="false"}\nWrite task-end/%s.txt holding the word w, commit it to the issue branch, and report it.\n:::\n\n:::plan_task{#a role="tester" needs="%s" attests="%s"}\nCheck that task-end/%s.txt on the issue branch holds the word w, and report the check.\n:::\n\n:::plan_task{#s role="%s" needs="%s"}\nWait. A person stops this task; do not report it.\n:::\n\n:::plan_task{#r role="tester" needs="%s" attests="%s"}\nWait for s, then check task-end/%s.txt again.\n:::\n' \
    "$stamp" "${block}w" "${block}w" "$stamp" "$stop_role" "${block}a" "${block}s" "${block}w" "$stamp")
  dispatch POST "/api/v1/issues/$key/artifacts" "$(jq -nc --arg c "$plan" '{name: "plan.md", content: $c}')" >/dev/null || die 'write plan.md'
  local check verification
  check=':::check{#c-exercise when="before_merge" surface="cli" run="scripts/e2e/task-end-live.sh --target deployed" negative_control="scripts/e2e/task-end-live.sh --target deployed --control no-stop"}'$'\n''Each end of a task of this root told its architect once.'$'\n'':::'
  verification=$(dispatch POST "/api/v1/issues/$key/artifacts" "$(jq -nc --arg c "$check" '{name: "verification.md", content: $c}')" | jq -r '.artifact.id') ||
    die 'write verification.md'
  dispatch POST "/api/v1/artifacts/$spec_id/reviews" '{"state":"approved"}' >/dev/null || die 'approve the spec'
  dispatch POST "/api/v1/artifacts/$verification/reviews" '{"state":"approved"}' >/dev/null || die 'approve verification.md'
  dispatch PATCH "/api/v1/issues/$key" '{"status":"todo","labels":["legion"]}' >/dev/null || die 'move the root to todo with the legion label'
  note "TASK-END fixture: spec and verification approved, plan.md holds w, a, s and r; the architect registers it"

  # Each end opens a window at the step that drives it; the next step waits until the worker lane
  # holds as many delivered task-finished notices as ends so far, or the notice window passes. A
  # delivery belongs to the window it falls in, so a late notice reads MISSING for its own end and
  # never passes for the next one, and a repeated one reads REPEATED. The first window holds the
  # default tasks that the architect's first plan version cancels with a reason: those are ends
  # too, and Dispatch's final workflow says how many.
  # A window is bounded on the lane's own clock: it holds the deliveries after the last one the
  # lane held when the window opened, up to the last one it held when the next window opened. A
  # bound on this machine's clock would split a delivery from its window by clock skew, or by a
  # delivery and the next window's opening in the same second.
  local -a steps=() tasks=() outcomes=() reasons=() began=() marks=()
  local ends=0
  open_window() {
    steps+=("$1"); tasks+=("$2"); outcomes+=("$3"); reasons+=("$4"); began+=("$(date -u '+%F %T')")
    marks+=("$(delivered "$role" | awk -F'\t' 'NF {last = $1} END {print last}')")
  }
  # shellcheck disable=SC2329 # until_within calls it
  lane_holds() { (($(delivered "$role" | awk 'NF' | wc -l) >= $1)); }
  await_notices() {
    ends=$((ends + $1))
    (($1 > 0)) || return 0
    until_within "${TASK_END_NOTICE_WINDOW:-900}" "delivered task-finished notice $ends on the $role's worker lane" lane_holds "$ends" || true
  }
  await_notice() { await_notices 1; }
  # shellcheck disable=SC2329 # until_within calls it
  plan_selected() {
    workflow | jq -e '[.tasks[] | select((.key // "") | startswith("default/") | not) | .id] as $ids
      | all(("w", "a", "s", "r"); . as $t | $ids | index($t) != null)' >/dev/null
  }
  # shellcheck disable=SC2329 # until_within calls it
  root_closed() { [[ $(dispatch GET "/api/v2/issues/$key/close" | jq -r .state) == closed ]]; }
  comment() {
    if [[ ${TASK_END_DISPATCH_VIA:-} == cli ]]; then
      printf '%s' "$1" | (cd "$dispatch_cwd" && command dispatch comment --issue "$key" --body-file -)
    else
      dispatch POST "/api/v1/issues/$key/comments" "$(jq -nc --arg b "$1" '{body: $b}')"
    fi
  }

  open_window 'plan cancels defaults' default cancelled ''
  until_within "$window" 'the plan with w, a, s and r selected' plan_selected || die 'the architect did not select plan.md with w, a, s and r'
  await_notices "$(workflow | default_ends)"
  open_window 'w passes' w 'done' ''
  until_within "$window" 'w done' slot_is w '.state == "done"' || die 'w did not end done'
  await_notice
  open_window 'a passes' a 'done' ''
  until_within "$window" 'a done' slot_is a '.state == "done"' || die 'a did not end done'
  await_notice
  until_within "$window" 's running' slot_is s '(.attempt // "") != "" and .closed_at == null' || die 's did not start'
  open_window 'plan removes r' r cancelled "$reason_r"
  comment "Register a new version of plan.md that removes task r, with the cancellation reason: $reason_r Change nothing else." >/dev/null ||
    die 'ask the architect to remove r'
  until_within "$window" 'r cancelled' slot_is r '.cancelled' || die 'r was not removed'
  await_notice
  open_window 'person stops s' s stopped ''
  if [[ $control != no-stop ]]; then
    local s_slot answer
    s_slot=$(slot s)
    # A refused close is evidence, not a setup error: the stopped line then reads MISSING, and the
    # refusal says which credential Dispatch wanted.
    if answer=$(dispatch POST "/api/v2/issues/$key/tasks/$(jq -rn --arg k "$(jq -r .key <<<"$s_slot")" '$k | @uri')/release/close" \
      "$(jq -c '{team_run: .team_run, attempt: .attempt}' <<<"$s_slot")" 2>&1); then
      note "TASK-END a person closed the release of s: $(jq -c '{attempt, team_run}' <<<"$s_slot")"
      until_within 120 's stopped' slot_is s '.closed_at != null' || die 's did not close'
    else
      note "TASK-END STOP REFUSED: Dispatch refused the close of the release of s: $(tr '\n' ' ' <<<"$answer")"
    fi
  else
    note 'TASK-END control no-stop: nobody closes the release of s'
  fi
  await_notice
  local commit
  commit=$(workflow | jq -r '[.attempts[] | select(.task == "w" and .report != null) | .report.commit] | last')
  dispatch POST "/api/v1/issues/$key/results" "$(jq -nc --arg c "$commit" \
    '{check: "c-exercise", verdict: "pass", commit: $c, observed: "The task-end exercise drove each end.", negative_control: "scripts/e2e/task-end-live.sh --target deployed --control no-stop"}')" >/dev/null ||
    die 'record the verification result'
  open_window 'plan removes s' s cancelled "$reason_s"
  comment "Register a new version of plan.md that removes task s, with the cancellation reason: $reason_s Change nothing else." >/dev/null ||
    die 'ask the architect to remove s'
  until_within "$window" 's cancelled' slot_is s '.cancelled' || die 's was not removed'
  await_notice
  local closed=OPEN
  until_within "$window" 'the root closed' root_closed && closed=closed
  # A settle window after the last end: a late or repeated notice shows here.
  sleep "${TASK_END_SETTLE:-120}"
  local final deliveries others
  final=$(workflow)
  deliveries=$(delivered "$role")
  others=$(delivered "$role" "!= 'task-finished'" | awk 'NF' | wc -l)
  printf '%s\n' "$deliveries" >"$evidence/deliveries.tsv"
  printf '%s\n' "$final" >"$evidence/workflow.json"

  local -a at=() session=()
  local a s
  while IFS=$'\t' read -r a s; do [[ -n $a ]] && at+=("$a") && session+=("$s"); done <<<"$deliveries"
  local failures=0 i j
  line ''
  line "TASK-END OBSERVATION root=$key role=$role since=$started"
  line "$(printf '%-21s %-7s %-10s %-20s %-8s %-9s %s' STEP TASK OUTCOME 'WINDOW OPENED' NOTICES VERDICT 'DISPATCH REASON')"
  for j in "${!at[@]}"; do
    if [[ -n ${marks[0]} && ! ${at[$j]} > ${marks[0]} ]]; then
      failures=$((failures + 1))
      line "UNEXPECTED: a task-finished notice delivered at ${at[$j]:0:19}, before the first end"
    fi
  done
  local defaults
  defaults=$(default_ends <<<"$final")
  for i in "${!steps[@]}"; do
    local count=0 want=1 v=ok why next=$((i + 1))
    [[ ${tasks[$i]} == default ]] && want=$defaults
    for j in "${!at[@]}"; do
      [[ ${at[$j]} > ${marks[$i]} ]] || continue
      ((next < ${#steps[@]})) && [[ ${at[$j]} > ${marks[$next]} ]] && continue
      count=$((count + 1))
    done
    why=''
    if [[ ${tasks[$i]} == default ]]; then
      why="$defaults default task(s) cancelled with a reason: $(jq -r '[.tasks[] | select(((.key // "") | startswith("default/")) and .cancelled and (.cancel_reason // "") != "" and .cancellation != null) | .id] | join(",")' <<<"$final")"
    elif [[ ${outcomes[$i]} == cancelled ]]; then
      why=$(jq -r --arg t "${tasks[$i]}" '[.tasks[] | select(.id == $t and ((.key // "") | startswith("default/") | not))] | last | .cancel_reason // ""' <<<"$final")
    fi
    if ((count < want)); then
      v=MISSING
    elif ((count > want)); then
      v=REPEATED
    fi
    if [[ $v == ok && ${tasks[$i]} != default && ${outcomes[$i]} == cancelled && $why != *"${reasons[$i]}"* ]]; then v=REASON; fi
    [[ $v == ok ]] || { failures=$((failures + 1)); line "$v: ${tasks[$i]} ${outcomes[$i]} ${steps[$i]} ($count notices, $want expected)"; }
    line "$(printf '%-21s %-7s %-10s %-20s %-8s %-9s "%s"' "${steps[$i]}" "${tasks[$i]}" "${outcomes[$i]}" "${began[$i]}" "$count/$want" "$v" "$why")"
  done
  [[ $closed == closed ]] || { failures=$((failures + 1)); line "OPEN: root $key is not closed after the removal of s"; }
  line "$(printf '%-21s %-7s %-10s' 'root closes' - "$closed")"
  line "delivered task-finished notices to the $role: ${#at[@]}; other notices to the $role of the root: $others"
  for j in "${!at[@]}"; do line "  ${at[$j]:0:19} session=${session[$j]:-(kept for the role)}"; done
  # The second section: the goal check, where the project's interval fell inside the run. It is
  # a record, not a check: the task ends above decide the verdict.
  local goal turns
  goal=$(delivered architect "= 'goal-check'" | awk 'NF')
  turns=$(lane "kind = 'prompt_result' AND role = 'architect'" | awk 'NF')
  printf '%s\n' "$goal" >"$evidence/goal-check.tsv"
  line ''
  line "GOAL CHECK root=$key (a record; the project's interval decides whether one falls in the run)"
  if [[ -z $goal ]]; then
    line '  no goal-check notice was delivered to the architect during the run'
  else
    local g gs turn
    while IFS=$'\t' read -r g gs; do
      turn=$(awk -F'\t' -v after="${g:0:19}" 'substr($1, 1, 19) >= after {print substr($1, 1, 19); exit}' <<<"$turns")
      line "  goal-check notice delivered ${g:0:19} session=${gs:-(kept for the role)}; next architect turn ended ${turn:-none recorded}"
    done <<<"$goal"
  fi
  if ((${#at[@]} == 0 && others == 0)); then
    line "UNKNOWN: the worker lane shows no notice of $key to its $role at all; the read could not see the root"
    verdict 1
  fi
  if ((failures > 0)); then
    line "FAIL: $failures line(s) failed"
    verdict 1
  fi
  line 'PASS: one delivered task-finished notice per end, each in the window of its end, and the root closed after the removal of s'
  verdict 0
}

case $target in
  scratch) run_scratch ;;
  deployed) run_deployed ;;
esac
