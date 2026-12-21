# shellcheck shell=bash disable=SC2154,SC2034 # the variables below are the caller's (listed below)
# Every read the answer loop's live proof judges a criterion by (scripts/e2e/answer-loop.sh): the
# daemon's log, the stopped agents' conversations, the asker's inbox, the listener's log, the
# recording proxy's records, Dispatch, GitHub and the daemon's own state. They live here, apart
# from the rig that produces what they read, so that scripts/e2e/lib/answer-loop-reads.test.ts can
# run each of them over fixtures of the shapes a run writes (lib/testdata/answer-loop) with no
# model, no network, no Postgres and no NATS. A read is the one part of a live proof a live run
# cannot check: a read that is wrong reports a pass for evidence that holds nothing, and every
# round of this proof has had one — jq over an array as an object, a reachability preflight
# counted as a model call, the agent's own words counted as the loop's append, a bigint the
# record carries as a string compared as a number, a pipe that fails under `pipefail` on an empty
# result and takes the whole run with it. Each read here is given a passing fixture, a failing
# one and an empty one by that test.
#
# Sourced, never run. The caller sets
#   evidence       the run's evidence directory, holding inbox.jsonl, model-calls.jsonl,
#                  logs/listener.log and a13/<branch|base>/<store>/
#   daemon_log     the current store's daemon log, every boot of it appended to one file
#   boot_offset    its size in bytes when the daemon booted, so boot_log reads this boot alone
#   store          the conversation store of the pass ("files" or "postgres"), part of the
#                  evidence's paths and of the daemon's proxy label
#   run_tag        the run's own number, part of the Oh My Pi session database's name
#   daemon_db      the daemon's own database for this pass, which review_record reads the round from
#   repo           the smoke repository, owner/name, whose comments and reviews the reads below read
#   agent          the run's agents, keyed `<store>:<name>.<field>` (file, session, issue, token)
#   questions_file scripts/e2e/answer-loop/questions.json, the questions and their answer keys
#   model_prices   the configured model prices as a JSON object
#   controller_sessions  the controller stand-in's session id keyed by store
#   mode           `workflow` when the daemon runs its workflow, else `claims-only`
#   app_keys_missing  the App key command inputs the run was not given, an array of their names,
#                  empty in workflow mode
# and defines, beside the reads below, nothing of its own. The reads call, and the caller defines:
#   pg_sql DATABASE SQL      the statement's rows as one JSON array
#   legion_cmd ARG...        the daemon's own binary against its configuration
#   dispatch_get PATH        a Dispatch read as the agents' bearer
#   smoke_gh ARG...          one gh call on the smoke repository as the implement App
#   note TEXT                one line of a check's evidence
# Every read judges what it is given: an empty log, an empty conversation, an inbox with nothing
# in it, a GitHub error body in place of a list. None of them ends the run under `set -e`.

# ---- the daemon's log ------------------------------------------------------------------------------
# boot_log prints the current boot's daemon log lines, JSON only.
boot_log() { tail -c "+$((boot_offset + 1))" "$daemon_log" | jq -c -R 'fromjson? // empty'; }
# run_log prints every line of this store's daemon log, JSON only: the whole run, every boot of it,
# which is what a check judges when another check restarted the daemon before it (A14 after A12's
# five restarts, whose own boot holds no answer at all).
run_log() { jq -c -R 'fromjson? // empty' "$daemon_log"; }
# boot_listing prints the current boot's daemon log lines (boot_log) as one JSON array, and `null`
# where no log could be read: the listing a control reads once, checks for what it placed there
# (listing_fault) and hands to the read it counts (A8's lines, A14's cost lines).
boot_listing() {
  local lines
  lines=$(boot_log 2>/dev/null) || {
    printf 'null\n'
    return 0
  }
  jq -s -c . <<<"$lines"
}

# answers_lines MSG [SESSION [STATE [BECAUSE]]]: how many lines of this boot's daemon log carry MSG,
# for SESSION, in STATE and for the reason BECAUSE, whole, when each is given. A20's control reads
# the hand-offs of the tester's session the loop took for no question (`answers: hand-off is no
# question; not answered`) for the reason it gives a reply in a comment thread that follows no
# agent's comment. answers_lines_in LINES MSG… counts the same over LINES, a listing of the log
# read before (boot_listing), 0 over one that is none.
answers_lines() { answers_lines_in "$(boot_listing)" "$@"; }
answers_lines_in() {
  jq --arg m "$2" --arg s "${3:-}" --arg st "${4:-}" --arg b "${5:-}" \
    '[.[]? | select(.msg == $m and ($s == "" or .session == $s) and ($st == "" or .state == $st) and ($b == "" or .because == $b))] | length' <<<"${1:-null}"
}
# question_lines QUESTION: how many lines of this boot's daemon log name QUESTION, whatever the
# `answers:` message. Zero says the boot was handed nothing of it at all.
question_lines() {
  boot_log | jq -s --arg q "$1" '[.[] | select(((.msg // "") | startswith("answers:")) and .question == $q)] | length'
}
# newest_question SESSION STATE: the id of the newest question of SESSION this boot logged in
# STATE, empty for none.
newest_question() {
  boot_log | jq -s -r --arg s "$1" --arg st "$2" \
    '[.[] | select(.msg == "answers: question" and .session == $s and .state == $st) | .question] | last // ""'
}
# answer_dropped SESSION [LINES [QUESTION]]: the boot log (LINES if supplied) holds, for SESSION
# and optionally QUESTION, an answer the daemon ended (`answers: the answer ended with nothing
# posted; …` with fault `ended`: the claim started while the answer ran, and Engine.End
# ended it, posting nothing) and, after that line, the same question moved to `forwarded`, the move
# every forward logs (Loop.forward's move, logState). A7 requires both, for the same question. The
# later pass forwards it on one of two paths: it finds the claim running before any answer starts
# (generate's Gate.Running), which logs the move alone, or the gate refuses the answer's start,
# which logs `the agent's claim runs the conversation or is starting; …` before the move. The
# move can appear without that line. A forward with no ended answer before it, and an ended
# answer whose question was answered rather than forwarded, show nothing.
answer_dropped() {
  local lines=${2:-}
  [ -n "$lines" ] || lines=$(boot_listing)
  jq -e --arg s "$1" --arg question "${3:-}" '
    [.[]? | objects] as $lines
    | any(range(0; $lines | length) as $i | $lines[$i]
        | select(.msg == "answers: the answer ended with nothing posted; the question waits for a later pass"
          and .fault == "ended" and .session == $s and .question != null
          and ($question == "" or .question == $question))
        | .question as $q
        | any($lines[$i + 1:][]; .msg == "answers: question" and .state == "forwarded" and .session == $s and .question == $q);
      .)' <<<"$lines" >/dev/null
}

# a7_question_for_event EVENT SESSION CLAIM reads the one question created for this exact Envoy
# send. A held proxy request alone cannot identify the question.
a7_question_for_event() {
  [[ $1 =~ ^[a-zA-Z0-9_.:-]+$ && $2 =~ ^[a-zA-Z0-9_.:-]+$ && $3 =~ ^[a-zA-Z0-9_.:-]+$ ]] || return 1
  pg_sql "$daemon_db" "SELECT id FROM public.answer_questions
    WHERE handoff #>> '{envelope,event_id}' = '$1' AND session = '$2' AND token = '$3' AND kind = 'envoy'" |
    jq -er 'select(type == "array" and length == 1) | .[0].id | strings | select(length > 0)'
}

# Each positive is sampled from a private tmux daemon. Read the durable launch record, not just
# the last pane count. Claim tokens are supplied from the tree's actual claim listing.
aearly_no_worker_launch() {
  jq -e --argjson claims "$(printf '%s\n' "${@:2}" | jq -Rsc 'split("\n") | map(select(length > 0))')" '
    type == "array" and length > 0 and ($claims | length > 0) and
    all(.[]; . as $row | ($claims | index($row.claim)) == null or
      (.msg | IN("supervise: launched", "supervise: launch failed", "supervise: launch cut short; its context ended") | not))
  ' <<<"${1:-null}" >/dev/null
}

aearly_launch_log_since() {
  [[ $1 =~ ^[0-9]+$ ]] && [ -r "$daemon_log" ] || return 1
  tail -c "+$(($1 + 1))" "$daemon_log" | jq -Rsc 'split("\n") | map(fromjson?)'
}

# Read the exact reply based on its persisted question mark, not the next answer on the ask.
aearly_ask_exchange() {
  jq -ce --arg ask "$1" --arg comment "$2" --arg session "$3" --argjson questions "$5" '
    select((.ask.id // .id) == $ask) |
    [.replies[] | select(.id == $comment and .author.kind == "user")] as $people |
    [.replies[] | select(.author.id == $session and (.body | type) == "string") |
      . as $reply | any($questions[]; .id as $id | .identity == ("dispatch:" + $comment) and
        ($reply.body | contains("<!-- legion-answer:" + $id + " -->"))) as $matches |
      select($matches)] as $answers |
    select(($people | length) == 1 and ($answers | length) == 1) | [$people[0], $answers[0]]
  ' <<<"$4"
}

a1_audit_stored_reply() {
  local exchange person_date answer_date start end
  exchange=$(aearly_ask_exchange "$@") || return 1
  person_date=$(jq -er '.[0].created_at | strings | select(length > 0)' <<<"$exchange") || return 1
  answer_date=$(jq -er '.[1].created_at | strings | select(length > 0)' <<<"$exchange") || return 1
  start=$(date -u -d "$person_date" +%s%N) || return 1
  end=$(date -u -d "$answer_date" +%s%N) || return 1
  ((end >= start && end - start <= 240000000000)) || return 1
  jq -er '.[1].body' <<<"$exchange"
}

a2_audit_route() {
  local reply
  [ -n "$1" ] && [ -n "$3" ] && [ -n "$4" ] || return 1
  reply=$(inbox_jq "${5:-}" -er --arg event "$1" --arg source "$3" --arg recipient "$4" '
    [ .[] | select(.session == $recipient and .topic == ("notifications.agent." + $recipient)
      and .in_reply_to == $event) ] | select(length == 1 and .[0].source_session == $source) |
    .[0].text | strings' ) || return 1
  answer_holds "$2" "$(reply_message "$reply")"
}

a4_audit_missing_input() {
  jq -Rse 'ascii_downcase | test("(need|require|provid|suppl|share|tell|send|unknown|not (given|recorded|available|specified|have))") and
    test("(host[ -]?name|address|endpoint|connection string)") and test("(production|migration)") and test("(database|\\bdb\\b)")' \
    <<<"$1" >/dev/null
}

aearly_controller_received() {
  local asker="session:$4"
  [ -n "$1" ] && [ -n "$3" ] && [ -n "$4" ] || return 1
  inbox_jq "${5:-}" -e --arg session "${controller_sessions[$store]}" --arg ref "envoy:$1" \
    --arg reason "$2" --arg text "$3" --arg asker "$asker" '
    [ .[] | select(.session == $session) | .text | split("\n\nTopic: ")[0] |
      split("\nMessage:\n")[-1] | ltrimstr("Message:\n") | fromjson? |
      select(.kind == "agent-question" and .question.ref == $ref) ] |
    length == 1 and .[0].reason == $reason and .[0].question.text == $text and
      (.[0].question.asker == $asker or .[0].question.asker == ($asker + " (answer-loop rig asker)"))
  ' >/dev/null
}

# Match only the resumed session's persisted Envoy cards, never old prompt or assistant text.
aearly_envoy_cards() {
  jq -cse --arg session "$1" '
    select([.[] | select(.type == "session") | .id] == [$session]) |
    [ .[] | if .type == "custom_message" then .
      elif .type == "message" and .message.role == "custom" then .message else empty end |
      select(.customType == "envoy-message") | .content |
      if type == "array" then map(select(.type == "text") | .text) | join("\n") else strings end ]
  '
}

a6_audit_decision_exchange() {
  local id="dispatch:$1" controller architect
  controller=$(jq -ce --arg session "${controller_sessions[$store]}" --arg id "$id" '
    select(type == "array") |
    [.[] | select(.session == $session) | .text | split("\n\nTopic: ")[0] |
      split("\nMessage:\n")[-1] | ltrimstr("Message:\n") | fromjson? |
      select(.kind == "agent-decision" and .agent_decision.id == $id) | .agent_decision.text]
  ' <<<"${4:-null}") || return 1
  architect=$(jq -ce --arg id "$id" '
    def field($indent; $name):
      first(.[] | select(startswith($indent + $name + ": ")) | ltrimstr($indent + $name + ": ") |
        . as $raw | try fromjson catch $raw);
    select(type == "array") |
    [.[] | split("\n") | select(field("    "; "kind") == "agent-decision" and
      field("      "; "id") == $id) | field("      "; "text")]
  ' <<<"${5:-null}") || return 1
  jq -ne --arg destination "$3" --arg original "$2" --argjson controller "$controller" --argjson architect "$architect" '
    if $destination == "controller" then $controller == [$original] and $architect == []
    elif $destination == "architect" then $architect == [$original] and $controller == []
    else false end' >/dev/null &&
    loop_answer_holds "$7" "$6" >/dev/null
}

a7_audit_forwarded_input() {
  local cards
  [ -n "$2" ] && [ -n "$3" ] && [ -n "$4" ] || return 1
  cards=$(aearly_envoy_cards "$1") || return 1
  jq -e --arg ref "envoy:$2" --arg id "$3" --arg question "$4" '
    def field($name):
      first(.[] | select(startswith("    " + $name + ": ")) | ltrimstr("    " + $name + ": ") |
        . as $raw | try fromjson catch $raw);
    [ .[] | split("\n") |
      select(field("kind") == "agent-question" and field("id") == $id) ] |
    length == 1 and (.[0] | field("ref") == $ref and field("question") == $question)
  ' <<<"$cards" >/dev/null
}

a7_audit_no_reply() {
  [ -n "$1" ] || return 1
  jq -e --arg event "$1" '
    type == "array" and length > 0 and
    all(.[]; (.subject | type) == "string" and (.event_id | type) == "string" and .in_reply_to != $event)
  ' <<<"${2:-null}" >/dev/null
}

# This is the worker wrapper's finished-call log, not a count of stored GitHub comments.
# A refused or deduplicated comment attempt still has a call record.
a7_audit_no_comment_attempt() {
  local scope=" role=\"implementer\" issue=\"$2\" repository=\"$3\" path="
  [[ $1 == *"$scope\"pr view\""* ]] || return 1
  [[ $1 != *"$scope\"pr comment\""* && $1 != *"$scope\"api\""* ]]
}

# Read the reaped child, logical cancellation, runtime resume and worker launch in log order.
# The answer runner's relay is not an Oh My Pi child and cannot prove this hosted tmux check.
a7_resume_order() {
  [[ ${6:-} =~ ^[1-9][0-9]*$ && ${7:-} =~ ^[1-9][0-9]*$ ]] || return 1
  jq -e --arg q "$2" --arg session "$3" --arg claim "$4" --arg file "$5" --argjson pid "$6" --arg ticks "$7" '
    def for_answer: .question == $q and .session == $session;
    def first_index(test): first(range(length) as $i | select(.[$i] | test) | $i) // null;
    select(type == "array" and $q != "" and $session != "" and $claim != "")
    | first_index(.msg == "answers: question" and .state == "generating" and for_answer) as $generating
    | select($generating != null) | .[$generating + 1:]
    | [range(length) as $i | select(.[$i] | for_answer and .msg == "answers: RPC child exited"
        and .child_kind == "omp" and .pid == $pid and .process_start_ticks == $ticks
        and (.exit_status | type == "number")) | $i] as $exits
    | first_index(.msg == "answers: answered" and for_answer and .fault == "ended"
        and .detail == "the daemon ended the answer (Engine.End)") as $returned
    | first_index(.claim == $claim and (
        (.msg == "tmux runtime: resuming a recorded OMP session" and $file != "" and .session == $file)
        or (.session == $session and (
          .msg == "tmux runtime: resuming a OMP session the claim recorded no file of, from the file found by its id"
          or .msg == "tmux runtime: resuming a OMP session the claim recorded no file of, from the session table'\''s row found by its id")))) as $resume
    | first_index(.msg == "supervise: launched" and .claim == $claim) as $launched
    | ($exits | length) == 1 and $returned != null and $resume != null and $launched != null
      and $exits[0] < $returned and $returned < $resume and $resume < $launched and .[$launched].resumed == true
  ' <<<"${1:-null}" >/dev/null || return 1
}
# question_forwarded ROLE: this boot forwarded a question of ROLE's to its agent, which a resume
# mid-answer does (A18).
question_forwarded() {
  boot_log | jq -e -s --arg r "$1" 'any(.[]; .msg == "answers: question" and .state == "forwarded" and .role == $r)' >/dev/null
}
# fault_passed_on FAULT: this boot passed a question to the controller for a reason naming FAULT
# (A12).
fault_passed_on() {
  boot_log | jq -e -s --arg f "$1" \
    'any(.[]; .msg == "answers: question passed to the controller" and .reason == $f)' >/dev/null
}
# answered_fault_is LINE FAULT CALLS: the `answers: answered` LINE reports FAULT after CALLS model
# calls. An empty line (the boot logged none) is no such line.
answered_fault_is() {
  jq -e --arg f "$2" --argjson c "$3" '.fault == $f and .calls == $c' <<<"${1:-null}" >/dev/null 2>&1
}
# tools_line_in LINES prints the last `answers: tools` line of LINES, a listing of the daemon's log
# (boot_listing), the one line the daemon logs as it builds the answer loop
# (AnswerStatus.AnswersToolsLine): `tools`, the tools the loop offers, and under each omitted tool a
# key of that tool's name saying why. It prints nothing for a log that logged none, as a daemon
# with `answers` removed logs none, and for a listing that is none. boot_tools_line is that line of
# this boot's log, read now; A22's and A23's controls read the log once and hand it to the read.
tools_line_in() { jq -c '[.[]? | select(.msg == "answers: tools")] | last // empty' <<<"${1:-null}"; }
boot_tools_line() { tools_line_in "$(boot_listing)"; }

# Both readers must report the stock configuration gate, not a failed engine startup.
stock_tmux_broker_off() {
  local warning='answers is set, but the answer loop is off: tmux sessions have no broker pod registration'
  jq -e --arg warning "$warning" --arg check "$1" '
    def refuses: startswith($warning) and contains("delegation token");
    def no_answers: startswith("answers:") | not;
    ($check | split("\n")) as $check_lines
    | type == "array"
      and any($check_lines[]; refuses)
      and all($check_lines[]; no_answers)
      and any(.[]; .level == "WARN" and ((.msg // "") | refuses))
      and all(.[]; (.msg // "") | no_answers)
  ' <<<"$2" >/dev/null
}

# boot_engine_dir prints the Oh My Pi engine directory reported at boot, or nothing if it is off.
boot_engine_dir() {
  boot_log | jq -sr '
    [.[] | select(.msg == "answers: Oh My Pi" or .msg == "answers: off")] | last
    | if .msg == "answers: Oh My Pi" and (.release | strings | length > 0) and
      (.invocation | strings | length > 0) then .dir // empty else empty end'
}
# tools_line_offers LINE TOOL: the `answers: tools` LINE lists TOOL among the loop's tools. No line
# at all offers nothing.
tools_line_offers() {
  jq -e --arg t "$2" 'type == "object" and any((.tools // [])[]; . == $t)' <<<"${1:-null}" >/dev/null 2>&1
}
# tools_line_absent LINE TOOL WHY: the `answers: tools` LINE does not list TOOL and says why under
# TOOL's own key, a reason that starts with WHY: A22's daemon with no dispatch command, A23's whose
# answers set no web_search. A line that lists the tool, or names no reason, or no line at all,
# says nothing of the kind.
tools_line_absent() {
  jq -e --arg t "$2" --arg why "$3" 'type == "object" and (any((.tools // [])[]; . == $t) | not)
    and ((.[$t] // "") | type == "string" and . != "" and startswith($why))' <<<"${1:-null}" >/dev/null 2>&1
}
# check_tools_line OUTPUT prints the line `legion config check` printed naming the loop's tools, in
# the words of the boot's line: `answers: tools [gh dispatch web_search]`, then `; <tool>: <why>`
# for each tool the loop does not offer (AnswerStatus.AnswersToolsLine). Nothing if no line matches.
check_tools_line() { grep -m1 '^answers: tools \[' <<<"${1:-}" || true; }
# check_tools_lists LINE TOOL: that line lists TOOL between its brackets.
check_tools_lists() {
  local listed re='^answers: tools \[([^]]*)\]'
  [[ ${1:-} =~ $re ]] || return 1
  listed=" ${BASH_REMATCH[1]} "
  [[ $listed == *" $2 "* ]]
}
# check_tools_absent LINE TOOL WHY: that line does not list TOOL and says why after its list,
# `; TOOL: WHY…`.
check_tools_absent() {
  local re='^answers: tools \[[^]]*\]'
  [[ ${1:-} =~ $re ]] || return 1
  ! check_tools_lists "$1" "$2" && [[ ${1:-} == *"; $2: $3"* ]]
}
# decision_lines COMMENT: this boot's `decision passed on` lines for the person's reply COMMENT, as
# an array of what each says.
decision_lines() {
  boot_log | jq -s -c --arg d "dispatch:$1" \
    '[.[] | select(.msg == "answers: decision passed on" and .decision == $d) | {decision, to, issue, role, session, asker, ref}]'
}
# decision_passed_once LINES TO: LINES (decision_lines) holds exactly one line, to TO.
decision_passed_once() {
  jq -e --arg to "$2" 'length == 1 and .[0].to == $to' <<<"${1:-[]}" >/dev/null 2>&1
}
# registry_404_routes LOG: the registry routes the boot's LOG (boot_log) says the listener answered
# 404 on, with how many lines each: `[]` when it answered none, which is what a boot must show.
registry_404_routes() {
  jq -s -c '[.[] | select(((.msg // "") | startswith("the Envoy listener answers 404 on"))) | .route]
    | group_by(.) | map({route: .[0], lines: length})' <<<"${1:-}"
}
# app_keys_missing_names prints the App key command inputs this run was not given, as the mode
# note and the WAITING line below name them: one name, or both joined by ` and `. A run given
# both is in workflow mode and neither line is written, so the empty list names both rather than
# nothing.
app_keys_missing_names() {
  case "${#app_keys_missing[@]}" in
    1) printf '%s' "${app_keys_missing[0]}" ;;
    2) printf '%s and %s' "${app_keys_missing[0]}" "${app_keys_missing[1]}" ;;
    *) printf 'LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND and LEGION_E2E_REVIEW_APP_KEY_COMMAND' ;;
  esac
}
# answering_blockers prints, one per line, what the answering criteria wait on in this run: the
# daemon's workflow (the answer loop runs in it, and it boots only with both role Apps, each from
# its own key command, so the line names the input the run was not given), and the listener's
# hand-off (plan task 6), read from this boot's log: the daemon writes the project's answering
# heartbeat at boot, and a listener without the hand-off answers its route 404.
answering_blockers() {
  [ "$mode" = workflow ] ||
    printf 'WAITING (needs %s): the daemon runs without its workflow, which carries the answer loop and boots only with both role Apps, each minting its tokens from the key its command prints\n' "$(app_keys_missing_names)"
  if boot_log | jq -e -s 'any(.[]; (.msg // "") | startswith("the Envoy listener answers 404 on PUT /v1/legion/projects/{project}"))' >/dev/null; then
    printf 'WAITING (needs the listener hand-off, task 6): the listener answers the heartbeat route PUT /v1/legion/projects/{project} 404, so it hands nothing off\n'
  fi
}
# check_boot_without_answers: the negative control for the boot and A13's daemon half: the same
# daemon with `answers` removed writes no conversation to the agent registry and runs no loop. It
# still writes the project's answering heartbeat, saying it does not answer — a daemon whose
# operator removed `answers` stops the listener's hand-offs at its next boot rather than when the
# last answering key ages out (internal/daemon, newConversationHistory) — and on a listener
# without the hand-off that heartbeat's route answers 404, one line a minute. The row counts
# heartbeat lines for the report but requires only zero registry, loop or other-route 404 lines.
heartbeat_route='PUT /v1/legion/projects/{project}'
check_boot_without_answers() {
  local lines beats
  lines=$(boot_log | jq -s -c --arg beat "$heartbeat_route" \
    '[.[] | select((.route // "") != $beat) | select((((.msg // "") | test("agent registry|answers:")) or ((.msg // "") | startswith("the Envoy listener answers 404 on"))))] | length')
  beats=$(boot_log | jq -s -c --arg beat "$heartbeat_route" '[.[] | select((.route // "") == $beat)] | length')
  note "with answers removed: $lines registry, loop or other-route 404 lines this boot (want 0); heartbeat-route lines $beats"
  [ "$lines" = 0 ]
}
# Use the run's configured model prices rather than a second table.
# shellcheck disable=SC2016 # jq variable
cost_price='def cost_price: $prices[.model // ""] | if . == null then null
  else [(.input // 0), (.output // 0), (.cache_write // 0), (.cache_read // 0)] end; '
# bad_cost_lines LINES: the `answers: answered` LINES (one JSON object a line) of a model cost_price
# prices whose costUSD is not the price of the tokens they report, cache writes and cache reads
# included, plus webSearchUSD, what the answer's web searches cost (their tokens at the search
# model's price and the per-search fee, which the line's tokens do not hold: internal/answer's
# Reply.CostUSD). `[]` says every one of them recomputes. A line of another model is not judged
# here; unpriced_cost_lines names it.
bad_cost_lines() {
  jq -s -c --argjson prices "$model_prices" "$cost_price"'[.[] | cost_price as $p | select($p != null)
    | select(((((.inputTokens // 0) * $p[0]) + ((.outputTokens // 0) * $p[1]) + ((.cacheWriteTokens // 0) * $p[2]) + ((.cacheReadTokens // 0) * $p[3])) / 1000000 + (.webSearchUSD // 0) - (.costUSD // 0) | fabs) > 0.000001)]' <<<"${1:-}"
}
# unpriced_cost_lines LINES: those of the `answers: answered` LINES whose model cost_price does not
# price, each as {question, model}, so no cost of theirs is recomputed. `[]` says every line is of
# a model A14 recomputes.
unpriced_cost_lines() {
  jq -s -c --argjson prices "$model_prices" "$cost_price"'[.[] | select(cost_price == null) | {question, model}]' <<<"${1:-}"
}
# cache_read_tokens LINE: the tokens an `answers: answered` LINE read from the provider's cache, 0
# for a line that reports none and for no line at all.
cache_read_tokens() { jq -r '.cacheReadTokens // 0' <<<"${1:-null}" 2>/dev/null || printf '0\n'; }
# question_log_lines MSG QUESTION prints this boot's lines of QUESTION that carry MSG, an array
# in the order they were logged, `[]` for a question with none. QUESTION is the id every answer
# the loop posts carries in its marker (answer_question_id). A reply that never came names no
# question, and that is no line rather than the lines of some answer logged with no id, so an
# empty id reads no log at all.
question_log_lines() {
  [ -n "$2" ] || {
    printf '[]\n'
    return 0
  }
  boot_log | jq -s -c --arg m "$1" --arg q "$2" '[.[] | select(.msg == $m and .question == $q)]'
}
# first_line_where LINES TEST ARG... prints the first element of the JSON array LINES that TEST
# passes, called as `TEST <element> ARG...`, and fails when none does. A check judges the lines of
# the answer it reads (question_gh_lines, question_leak_refusals) and passes when one of them is
# the line it needs: the model may make another call after that one, and another answer may log
# its own after both. A final refused call does not erase an earlier successful read.
first_line_where() {
  local lines=$1 predicate=$2 line
  shift 2
  while IFS= read -r line; do
    if "$predicate" "$line" "$@"; then
      printf '%s\n' "$line"
      return 0
    fi
  done < <(jq -c '.[]' <<<"${lines:-[]}" 2>/dev/null)
  return 1
}
# answered_line QUESTION prints this boot's `answers: answered` line for QUESTION, and nothing
# for a question this boot answered nothing of. A check asking one agent several questions reads
# each one's own line this way, where the session's last line is whichever answer was logged last.
answered_line() { question_log_lines "answers: answered" "$1" | jq -c 'last // empty'; }
# answered_by LINE SESSION: the `answers: answered` LINE (answered_line) is the answer of SESSION's
# agent, the session the loop answered in the name of (A21: a message to a failed role's topic,
# answered as the failed implementer). No line at all is no answer.
answered_by() { jq -e --arg s "$2" 'type == "object" and .session == $s' <<<"${1:-null}" >/dev/null 2>&1; }
# gh_line_is LINE APP OWNER EXIT: the `answers: gh` LINE is a call of APP on OWNER that ended as
# EXIT says — `0`, `nonzero` for a refused call, or `any`. No line at all is no such call.
gh_line_is() {
  local exit_test
  case "$4" in
    0) exit_test='.exit == 0' ;;
    nonzero) exit_test='.exit != 0' ;;
    any) exit_test='true' ;;
    *) return 2 ;;
  esac
  jq -e --arg app "$2" --arg owner "$3" ".app == \$app and .owner == \$owner and ($exit_test)" <<<"${1:-null}" >/dev/null 2>&1
}
# question_gh_lines QUESTION prints this boot's `answers: gh` lines of QUESTION
# (question_log_lines).
question_gh_lines() { question_log_lines "answers: gh" "$1"; }
# question_leak_refusals QUESTION prints this boot's lines of QUESTION where the shared leak
# guard refused a gh call (question_log_lines): the loop writes one `answers: gh call refused by
# the leak guard` line before it refuses the call, carrying the question, the seq, the issue, the
# role, the repository and the reason (internal/ghtool's Run).
question_leak_refusals() { question_log_lines "answers: gh call refused by the leak guard" "$1"; }
# leak_refusal_is LINE ISSUE ROLE REPOSITORY REASON: the refusal LINE is a call of ROLE's on
# ISSUE to REPOSITORY refused for REASON — the report the shared check printed itself, which the
# refusal carries back word for word (leakguard's Refusal). The reason is read and not the line
# alone: a guard that resolved no check at all refuses every call and writes this same line, with
# a setup failure's words in `why` and nothing of any check in it. No line at all is no refusal.
leak_refusal_is() {
  jq -e --arg i "$2" --arg r "$3" --arg repo "$4" --arg why "$5" \
    '.issue == $i and .role == $r and .repository == $repo and ((.why // "") | contains($why))' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# question_dispatch_lines QUESTION prints this boot's `answers: dispatch` lines of QUESTION
# (question_log_lines): the dispatch tool's one line a call, naming the question and seq, the
# session the call ran as, its command, its arguments as run, its exit (-1 where dispatch never
# ran), whether it ran, and for a call the tool refused, the refusal (internal/dispatchtool's log).
question_dispatch_lines() { question_log_lines "answers: dispatch" "$1"; }
# dispatch_read_line_is LINE SESSION: the `answers: dispatch` LINE is a read of Dispatch — read,
# doc-read or search — that ran as SESSION and exited 0 (A22: the agent read the comment written
# after it stopped). No line at all is no read.
dispatch_read_line_is() {
  jq -e --arg s "$2" '.session == $s and .ran == true and .exit == 0 and ((.command // "") | IN("read", "doc-read", "search"))' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# dispatch_refusal_is LINE SESSION COMMAND: the line is a call of COMMAND, made as SESSION, that the
# tool refused before dispatch started because COMMAND is none of the commands it runs
# (dispatchtool's refusal): A22's status write (`issue-update`), claim (`claim`) and document edit
# (`doc-edit`). A call dispatch ran, or one refused for another reason, is no such refusal.
dispatch_refusal_is() {
  jq -e --arg s "$2" --arg c "$3" '.session == $s and .ran == false and .command == $c
    and ((.refused // "") | startswith("refused: `dispatch " + $c + "` is none of the commands this tool runs"))' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# lines_all_as LINES SESSION: LINES (an array of `answers: dispatch` lines) are at least one, and
# each names SESSION as the session its call ran as (A22: the log names each dispatch call with
# the agent's session).
lines_all_as() {
  jq -e --arg s "$2" 'type == "array" and length > 0 and all(.[]; .session == $s)' <<<"${1:-null}" >/dev/null 2>&1
}

# Compare wire tool-use IDs/arguments from this answer with the daemon's per-call log.
# The first request can contain older turns; the last request contains the results of this turn.
a22_dispatch_calls_match() {
  jq -e -n --argjson calls "$1" --argjson lines "$2" --arg session "$3" '
    def dispatch_uses:
      [ .request_body | .. | objects
        | if .type == "tool_use" and .name == "dispatch" then {id, args: .input.args}
          elif .type == "function_call" and .name == "dispatch" then
            {id: .call_id, args: (.arguments | fromjson | .args)}
          else empty end ];
    ($calls[0] | dispatch_uses | map(.id)) as $previous
    | ($calls[-1] | dispatch_uses | map(select(.id as $id | $previous | index($id) | not))) as $uses
    | ($uses | length) > 0 and ($uses | map(.id) | length == (unique | length))
      and all($uses[]; (.id | type == "string" and length > 0) and (.args | type == "array"))
      and all($lines[]; .session == $session and (.seq | type == "number" and . > 0))
      and ($lines | map(.seq) | length == (unique | length))
      and ($uses | map(.args) | sort) ==
        ($lines | map(. as $line | .args | map(rtrimstr("\n\n<!-- legion-answer:\($line.question).\($line.seq) -->"))) | sort)' >/dev/null
}

a22_missing_dispatch_request() {
  jq -e 'type == "array" and length > 0 and all(.[];
    (.request_body.tools | type == "array" and length > 0
      and any(.[]; (.name // .function.name) == "reply")
      and all(.[]; (.name // .function.name) != "dispatch")))' <<<"$1" >/dev/null
}

a22_absent_command_checks() {
  local reason='no dispatch command on PATH or at /opt/legion/pi-envoy/bin/dispatch'
  tools_line_absent "$1" dispatch "$reason" &&
    check_tools_absent "$2" dispatch "$reason" &&
    a22_missing_dispatch_request "$3"
}

a23_fourth_search_refused() {
  jq -e -n --argjson lines "$1" --argjson calls "$2" '
    ($lines | sort_by(.seq)) as $logs
    | ($logs | length) == 4
      and ($logs | map(.seq) | length == (unique | length))
      and all($logs[:3][]; .searches == 1 and (.error // "") == "")
      and $logs[3].searches == 0
      and ($logs[3].error | startswith("refused: this answer has made its 3 web searches"))
      and ($logs | map(.query) | length == (unique | length))
      and ([$calls[] | select(.query as $q | any($logs[]; .query == $q))]
        | length == 3 and all(.[]; .status == 200 and .searches == 1)
          and (map(.query) | sort) == ($logs[:3] | map(.query) | sort))' >/dev/null
}
# question_search_lines QUESTION prints this boot's `answers: web_search` lines of QUESTION
# (question_log_lines): the web_search tool's one line a call, with its query, the searches it
# made, what it cost (its tokens at the search model's price plus the per-search fee for each
# search) and, for a failed or refused call, what the model read (`error`; internal/websearch).
question_search_lines() { question_log_lines "answers: web_search" "$1"; }
# search_fee_carried ANSWERED LINES FEE: the `answers: answered` line ANSWERED counts the searches
# the question's `answers: web_search` LINES made, at least one, as its webSearches, and their cost
# together as its webSearchUSD; and each line that made searches cost at least FEE, the per-search
# fee answers.web_search.price_per_search sets, for each of them (A23: the cost line carries the
# search's fee). No answered line, and lines that made no search, carry no fee.
search_fee_carried() {
  jq -e -n --argjson a "${1:-null}" --argjson lines "${2:-[]}" --argjson fee "${3:-0}" '
    ($lines | if type == "array" then . else [] end) as $l
    | ([$l[] | .searches // 0] | add // 0) as $searches
    | ([$l[] | .costUSD // 0] | add // 0) as $usd
    | $a != null and $searches > 0 and ($a.webSearches // 0) == $searches
      and (((($a.webSearchUSD // 0) - $usd) | fabs) < 0.000001)
      and all($l[]; (.searches // 0) == 0 or (.costUSD // 0) >= ((.searches // 0) * $fee) - 0.000001)' >/dev/null 2>&1
}
# search_refused LINES prints the first of a question's `answers: web_search` LINES the tool
# refused because the answer had made its three searches already (websearch.MaxSearches), and
# fails when none is (A23: a fourth search in one answer is refused).
search_refused() {
  local line
  line=$(jq -c 'first(.[]? | select((.error // "") | startswith("refused: this answer has made its 3 web searches"))) // empty' \
    <<<"${1:-[]}" 2>/dev/null) || line=
  [ -n "$line" ] && printf '%s\n' "$line"
}
# review_refused ISSUE REASON: this boot set aside a review of ISSUE's pull request for REASON, the
# workflow's `workflow: a review decides nothing: <reason>` line naming ISSUE (workflow's review,
# RefusesRound). A review the review App submitted from a session that is not the reviewer's is
# refused `the review App submitted it from a session that is not the reviewer's` (A19's control).
review_refused() {
  boot_log | jq -e -s --arg i "$1" --arg m "workflow: a review decides nothing: $2" 'any(.[]; .msg == $m and .issue == $i)' >/dev/null
}
# phase_changed ISSUE FROM TO: this boot moved ISSUE from phase FROM to phase TO, the workflow's
# `workflow: phase changed` line (workflow's engine), as an approval that ends a review round moves
# its issue from reviewing to accepting (A19).
phase_changed() {
  boot_log | jq -e -s --arg i "$1" --arg f "$2" --arg t "$3" \
    'any(.[]; .msg == "workflow: phase changed" and .issue == $i and .from == $f and .to == $t)' >/dev/null
}

# ---- every tool call of every answer ---------------------------------------------------------------
# Each tool call of an answer logs one line (the `log` of internal/ghtool, internal/dispatchtool and
# internal/websearch). An `answers: gh` and an `answers: dispatch` line carry the question, the seq,
# the arguments as run, the exit, `ran` (false for a call the tool refused before it started) and
# `write`, true only for a call that ran one of the commands that write: a read, a help call and a
# refused call are no write, so no read here judges a call's arguments to know whether it wrote.
# `write` says nothing of how the call ended, so its exit is read beside it. A write that exited 0
# posted. One that exited above 0 posted nothing (a usage error, a reply to no open ask, a 4xx, a
# merge GitHub refused): it is a failed write, counted apart and no write to any verdict, so a model
# whose first try at an asked write was refused and whose second posted made the one write asked
# for. One that exited below 0 (stopped by a signal or its time bound) may have posted, and is a
# write. An `answers: web_search` line writes nothing, and a search the tool refused carries its
# refusal as `error` (store.RefusedPrefix). A daemon from before `write` was logged writes lines
# with none, and an answer with such a line has its writes and failed writes unread (`?`), never 0.
# An answer's model calls are its `answers: answered` lines' `calls`, summed over each run of it (a
# restart, or a forwarded question the loop takes back, answers it again), and its kind, model and
# fault are its last line's.
# answers_model_calls_bound is the model calls one answer may make, answers.bounds.model_calls'
# default (config's AnswerBounds), which every answers block of the run keeps but A12's model_calls
# leg's and A23's fourth search's, which set a lower one to make its fault. The run's totals count
# the answers that reached it (answer_totals); no row passes or fails on a count.
answers_model_calls_bound=8
# answer_tool_calls_jq holds the jq definitions the reads below share. write_command is the kind
# of write a call is, which a row names the writes its questions ask for by (the rig's
# asks_writes): `dispatch <command>`; `gh pr comment` for a comment on a pull request or an issue,
# by `gh pr comment`, `gh issue comment` or a gh api POST to
# `repos/<owner>/<name>/issues/<n>/comments`; `gh pr review` for a review, by `gh pr review` or a
# POST to `…/pulls/<n>/reviews`; `gh api <METHOD> <segment>` for another gh api call, its method as
# gh reads it (-X or --method, else POST with a field and GET without) and the segment the first of
# its endpoint after `repos/<owner>/<name>/` (`contents` for A17's workflow file); and `gh <command
# words>` for any other gh call, its words read as the tool reads them (ghtool's commandWords).
# tool_name is a call's tool, `gh`, `dispatch` or `web_search`. call_said is a call on one line,
# its tool, seq and arguments, cut to 120 characters, with no `|` in it, since a summary line is
# split on its first three; write_said adds the write's kind and, for one stopped below exit 0,
# that it may have posted. counts_said is an answer's counts (answer_of) on one line, its question
# cut to 8 characters (answers_clause, the rig's read_pass_answers). answers_after reads the
# answers a log names first after its first FROM lines (row_answers, pass_answers), or with EVERY
# true every answer a line after them names, keeping their `answers:` lines from there, each
# numbered (`@line`) as it stands in the log.
# shellcheck disable=SC2016 # jq's variables, not the shell's
answer_tool_calls_jq='def tool_call: .msg == "answers: gh" or .msg == "answers: dispatch" or .msg == "answers: web_search";
def tool_name: .msg | ltrimstr("answers: ");
def answers_line: ((.msg // "") | tostring | startswith("answers:")) and ((.question | type) == "string") and .question != "";
def refused_call: if .msg == "answers: web_search" then ((.error // "") | tostring | startswith("refused: ")) else .ran == false end;
def write_unread: .msg != "answers: web_search" and .ran != false and ((.write | type) != "boolean");
def posted_write: .write == true and ((.exit | type) != "number" or .exit <= 0);
def failed_write: .write == true and (.exit | type) == "number" and .exit > 0;
def gh_words: reduce (.[] | tostring) as $a ({words: [], skip: false, done: false};
  if .done then .
  elif .skip then .skip = false
  elif $a == "-R" or $a == "--repo" then .skip = true
  elif ($a | startswith("--repo=")) or (($a | startswith("-R")) and ($a | length) > 2) or $a == "--help" or ($a | startswith("--help=")) or $a == "-h" then .
  elif ($a | startswith("-")) then (if (.words | length) == 0 then .words = [$a] else . end) | .done = true
  else .words += [$a] | .done = ((.words | length) >= 2) end) | .words;
def api_path: (if (ascii_downcase | startswith("https://api.github.com/")) then .[23:]
  elif (ascii_downcase | startswith("https://uploads.github.com/")) then .[27:] else . end)
  | ltrimstr("/") | (split("?")[0] // "");
def api_call: reduce (.[] | tostring) as $a ({positionals: [], next: null, rest: false, method: null, fields: false};
  if .next != null then (if .next == "method" then .method = $a elif .next == "field" then .fields = true else . end) | .next = null
  elif .rest or ($a | startswith("-") | not) or $a == "-" then .positionals += [$a]
  elif $a == "--" then .rest = true
  elif ($a | startswith("--")) then ($a[2:] | split("=")) as $kv
    | if ($kv | length) > 1 then
        (if $kv[0] == "method" then .method = ($kv[1:] | join("=")) elif ($kv[0] | IN("field", "raw-field")) then .fields = true else . end)
      elif $kv[0] == "method" then .next = "method"
      elif ($kv[0] | IN("field", "raw-field")) then .next = "field"
      elif ($kv[0] | IN("header", "jq", "template", "input", "preview", "hostname", "cache")) then .next = "value"
      else . end
  else $a[1:2] as $c
    | if ($a | length) > 2 then (if $c == "X" then .method = $a[2:] elif ($c | IN("f", "F")) then .fields = true else . end)
      elif $c == "X" then .next = "method"
      elif ($c | IN("f", "F")) then .next = "field"
      elif ($c | IN("H", "q", "t", "p")) then .next = "value"
      else . end end)
  | {method: ((.method // (if .fields then "POST" else "GET" end)) | ascii_upcase), endpoint: ((.positionals[1] // "") | api_path)};
def write_command:
  if .msg == "answers: dispatch" then "dispatch \(.command // ((.args // [])[0]) // "")"
  elif .msg == "answers: gh" then ((.args // []) | if type == "array" then . else [] end) as $argv
    | ($argv | gh_words) as $words
    | if ($words[0] // "") == "api" then ($argv | api_call) as $api
        | (($api.endpoint | capture("^repos/[^/]+/[^/]+/(?<rest>.*)$") | .rest) // null) as $rest
        | if $api.method == "POST" and (($rest // "") | test("^issues/[0-9]+/comments$")) then "gh pr comment"
          elif $api.method == "POST" and (($rest // "") | test("^pulls/[0-9]+/reviews$")) then "gh pr review"
          else "gh api \($api.method) \((($rest // $api.endpoint) | split("/")[0]) // "")" end
      elif ($words | join(" ")) | IN("pr comment", "issue comment") then "gh pr comment"
      else "gh \($words | join(" "))" end
  else .msg end;
def call_said: "\(tool_name) #\(.seq) \((.args // []) | if type == "array" then map(tostring) | join(" ") else tostring end)"
  | gsub("\\s+"; " ") | gsub("\\|"; "¦") | if length > 120 then .[0:119] + "…" else . end;
def write_said: "\(call_said) [\(write_command)\(if (.exit | type) == "number" and .exit < 0 then ", exit \(.exit): stopped by a signal or its time bound, so it may have posted" else "" end)]";
def unread_said: "\(call_said) ran and its line carries no write field, so whether it wrote is unread";
def counts_said: "\(.question[0:8]) model calls \(.calls), gh \(.gh), dispatch \(.dispatch), web_search \(.web_search), writes \(.writes), failed writes \(.failed_writes), refused \(.refused)";
def questions_named: reduce (.[] | select(answers_line) | .question) as $q ({seen: {}, order: []};
  if .seen[$q] then . else .seen[$q] = true | .order += [$q] end) | .order;
def answers_after($from; $every): split("\n") as $raw
  | (if $every then {} else reduce ($raw[:$from][] | fromjson? | objects | select(answers_line) | .question) as $q ({}; .[$q] = true) end) as $before
  | [range($from; $raw | length) as $i | $raw[$i] | fromjson? | objects | select(answers_line) | . + {"@line": $i}] as $lines
  | {lines: $lines, questions: [($lines | questions_named)[] | select(. as $q | $before | has($q) | not)]};
def answer_of($q; $lines): [$lines[] | select(.question == $q)] as $own
  | [$own[] | select(tool_call)] as $calls
  | [$own[] | select(.msg == "answers: answered")] as $answered
  | ($answered | last) as $last
  | any($calls[]; write_unread) as $unread
  | {question: $q, kind: ($last | .kind), model: ($last | .model), calls: ([$answered[] | .calls // 0] | add // 0),
     gh: ([$calls[] | select(.msg == "answers: gh")] | length), dispatch: ([$calls[] | select(.msg == "answers: dispatch")] | length),
     web_search: ([$calls[] | select(.msg == "answers: web_search")] | length),
     writes: (if $unread then "?" else ([$calls[] | select(posted_write)] | length) end),
     failed_writes: (if $unread then "?" else ([$calls[] | select(failed_write)] | length) end),
     refused: ([$calls[] | select(refused_call)] | length), fault: ($last | .fault),
     written: [$calls[] | select(posted_write) | {tool: tool_name, seq, command: write_command, said: write_said}],
     unread: [$calls[] | select(write_unread) | {tool: tool_name, seq, said: unread_said}]}; '
# answer_counts [QUESTION...] reads a daemon log's lines on its standard input, every boot of it or
# any part, lines that are not JSON among them, and prints one JSON object a line for each answer:
# each QUESTION's, in the order given, or with none given each question an `answers:` line of the
# log names, in the order the log first names them. Each is {question, kind, model, calls, gh,
# dispatch, web_search, writes, failed_writes, refused, fault}: kind, model and fault null for a
# question the log holds no `answers: answered` line of (forwarded, dropped, or not answered yet);
# calls its model calls; gh, dispatch and web_search its calls of each tool, one a line; writes
# its writes that posted or may have, failed_writes those that exited above 0, each `?` where a call
# that ran logs no `write`; refused its calls the tool refused before they started. It reads its
# standard input and not boot_log, so a finished run's daemon log is read with no rig:
#   . scripts/e2e/lib/answer-loop-reads.sh && answer_counts <"$evidence/logs/daemon-files.log"
answer_counts() {
  jq -R -s -c "$answer_tool_calls_jq"'[split("\n")[] | fromjson? | objects] as $lines
    | (if ($ARGS.positional | length) > 0 then $ARGS.positional else ($lines | questions_named) end)[]
    | answer_of(.; $lines) | del(.written, .unread)' --args "$@"
}
# row_answers FROM [every] reads one store's daemon log on its standard input, every boot of it, and
# prints as one JSON array the answers of the row that began when the log held FROM lines: each
# question an `answers:` line after those names and no line before them names. So an answer is the
# row's whose first line came while the row ran, however often the daemon restarted inside it, since
# every boot appends to the one file, and the row before it, whose lines named the question first,
# holds none of it. With `every` (A13's control alone) each question an `answers:` line after those
# names is the row's, counted over those lines alone: a daemon answers again at its boot a question
# an earlier daemon left generating, whose first line came before. Each is answer_counts' object
# with `written`, every write that posted or may have as {tool, seq, command, said} (write_command,
# write_said), and `unread`, every call that ran and logs no `write`, as {tool, seq, said}.
row_answers() {
  jq -R -s -c --argjson from "$1" --arg named "${2:-}" "$answer_tool_calls_jq"'answers_after($from; $named == "every") as $after
    | [$after.questions[] | answer_of(.; $after.lines)]'
}
# pass_answers FROM TAKEN [every] reads one store's daemon log on its standard input once its pass
# is over, and prints as one JSON array every answer the pass's lines, those after the first FROM,
# name first (with `every`, every answer they name, row_answers' rule of that name):
# row_answers' object over the whole pass, with the row that read it and the summary entry it read
# it for (`row`, `entry`; null for an answer no row's read took) and `late`, each call of it from the
# lines that row's read had not reached that posted, may have, or logs no `write`, on one line each.
# TAKEN is what each row's read took, one JSON object a line: {question, row, entry, upto}, `upto`
# the lines of the log its read covered. A row records its result once its own read holds, and an
# answer may still be running then; what it does after is read here and nowhere else.
pass_answers() {
  jq -R -s -c --argjson from "$1" --arg taken "${2:-}" --arg named "${3:-}" "$answer_tool_calls_jq"'answers_after($from; $named == "every") as $after
    | (reduce ($taken | split("\n")[] | fromjson? | objects | select((.question | type) == "string")) as $t ({}; .[$t.question] = $t)) as $by
    | [$after.questions[] as $q | ($by[$q] // null) as $t
      | answer_of($q; $after.lines) + {row: ($t | .row), entry: ($t | .entry), late: (if $t == null then [] else
          [$after.lines[] | select(.question == $q and tool_call and .["@line"] >= $t.upto and (posted_write or write_unread))]
          | map("\($q[0:8]) \(if write_unread then unread_said else write_said end)") end)}]'
}
# writes_fault ANSWERS [WRITE...]: the writes of ANSWERS (row_answers) that posted or may have are
# WRITE..., each a write_command, no more, no fewer and no other, and every call that ran says
# whether it wrote. Otherwise it prints on one line each call that ran and logs no `write`, or, when
# every call says, each write by its question cut to 8 characters beside the writes asked for, and
# fails. A failed write is no write here. A read that fails says so, and fails: a read that cannot
# tell must not pass.
writes_fault() {
  local answers=$1 fault
  shift
  fault=$(jq -r 'if type == "array" then . else error("no answers") end
    | [.[] | .question as $q | .written[] | . + {question: $q}] as $written
    | [.[] | .question as $q | .unread[] | . + {question: $q}] as $unread
    | ($ARGS.positional | sort) as $asked
    | if ($unread | length) > 0 then [$unread[] | "\(.question[0:8]) \(.said)"] | join("; ")
      elif ($written | map(.command) | sort) == $asked then empty
      else "its answers wrote \(if ($written | length) == 0 then "nothing" else ($written | map("\(.question[0:8]) \(.said)") | join(", ")) end), where its questions ask for \(if ($asked | length) == 0 then "no write" else ($asked | join(", ")) end)" end' \
    --args "$@" <<<"${answers:-null}" 2>/dev/null) || {
    printf "the read of its answers' writes failed\n"
    return 1
  }
  [ -z "$fault" ] || {
    printf '%s\n' "$fault"
    return 1
  }
}
# answers_clause ANSWERS prints what a row's detail ends with: answers_clause_lead, `; its
# answers: `, then for each of ANSWERS (row_answers) its counts (counts_said: its question cut to 8
# characters, its model calls, its calls of each tool, its writes, its failed writes and its refused
# calls), `; ` between two, or `none`. A read that fails says so. The rig's fail_entry finds the
# clause in a summary line by answers_clause_lead.
answers_clause_lead='; its answers: '
answers_clause() {
  local clause
  clause=$(jq -r "$answer_tool_calls_jq"'if length == 0 then "none" else map(counts_said) | join("; ") end' \
    <<<"${1:-null}" 2>/dev/null) || clause=
  printf '%s%s\n' "$answers_clause_lead" "${clause:-unread}"
}
# answer_calls_header prints the header of the run's answer-calls.tsv, and answers_tsv STORE ROW
# ANSWERS one line of it for each of ANSWERS (pass_answers): the store, the row that read it (ROW
# for an answer that names none), the question, the answer's kind and model, its model calls, its
# gh, dispatch and web_search calls, its writes, its failed writes, its refused calls and its fault,
# tab-separated, `-` for none.
answer_calls_header() {
  printf 'store\trow\tquestion\tkind\tmodel\tmodel_calls\tgh_calls\tdispatch_calls\tweb_search_calls\twrites\tfailed_writes\trefused_calls\tfault\n'
}
answers_tsv() {
  jq -r --arg store "$1" --arg row "$2" 'def dash: if . == null or . == "" then "-" else tostring end;
    .[]? | [$store, (.row // $row), .question, (.kind | dash), (.model | dash), .calls, .gh, .dispatch, .web_search, .writes, .failed_writes, .refused, (.fault | dash)]
    | map(tostring) | @tsv' <<<"${3:-[]}"
}
# answer_totals FILE prints, one line a store, the totals of answer-calls.tsv FILE: its answers, their
# model calls, their tool calls and each tool's, their writes and failed writes (`?` when any
# answer's are unread), their refused calls, and how many answers reached answers_model_calls_bound.
# Nothing for a file that holds its header alone.
answer_totals() {
  jq -R -s -r --argjson bound "$answers_model_calls_bound" 'def n: tonumber? // 0;
    def sum($rows; $i): if any($rows[]; .[$i] == "?") then "?" else ([$rows[] | .[$i] | n] | add) end;
    [split("\n")[1:][] | select(. != "") | split("\t")] | group_by(.[0])[] | . as $rows
    | ([$rows[] | .[6] | n] | add) as $gh | ([$rows[] | .[7] | n] | add) as $dispatch | ([$rows[] | .[8] | n] | add) as $web
    | "\($rows[0][0]): \($rows | length) answers, \([$rows[] | .[5] | n] | add) model calls, \($gh + $dispatch + $web) tool calls (gh \($gh), dispatch \($dispatch), web_search \($web)), writes \(sum($rows; 9)), failed writes \(sum($rows; 10)), refused \([$rows[] | .[11] | n] | add), \([$rows[] | select((.[5] | n) >= $bound)] | length) reached the \($bound)-call bound"' "$1"
}

# ---- the stopped agents' conversations ---------------------------------------------------------------
# conversation_text NAME reads the session file or joins the SQL row and its parts.
conversation_text() {
  local file=${agent["$store:$1.file"]:-} sql_path
  [ -n "$file" ] || return 1
  if [ "$store" = postgres ]; then
    sql_path=${file//\'/\'\'}
    pg_sql "omp_sessions_$run_tag" "select coalesce(string_agg(content, '' order by start_offset), '') as text from (select 0 as start_offset, content from public.omp_session_files where path = '$sql_path' union all select start_offset, content from public.omp_session_files_parts where path = '$sql_path') p" |
      jq -r '(.[0].text // "")'
  else
    cat -- "$file"
  fi
}
# conversation_holds NAME NEEDLE: NAME's conversation holds NEEDLE, whatever entry carries it. The
# whole conversation is read before it is searched, never piped into a search that stops at its
# first match: under the session table it is one jq string, and a `grep -q` that closes the pipe
# early fails jq's write, which `pipefail` makes the read's answer (A7 and A15 read a conversation
# holding the needle as one that did not, beside `jq: error: writing output failed: Broken pipe`).
# A session file longer than the pipe's buffer does the same to `cat`.
conversation_holds() {
  local text
  text=$(conversation_text "$1") || return 1
  grep -qF -- "$2" <<<"$text"
}
# conversation_holds_after NAME NEEDLE AFTER: NAME's conversation holds NEEDLE in an entry after the
# first entry that holds AFTER, and fails when no entry holds AFTER: what followed one question
# alone, its own suffix the AFTER (A15, and its control, whose question a conversation still
# holding earlier answers never received). The conversation is read whole first, as
# conversation_holds reads it.
conversation_holds_after() {
  local text
  text=$(conversation_text "$1") || return 1
  jq -R -s -e --arg n "$2" --arg a "$3" '$a != "" and ([split("\n")[] | fromjson?] as $e
    | ([range($e | length) | select($e[.] | tojson | contains($a))] | first) as $at
    | $at != null and any($e[$at + 1:][]; tojson | contains($n)))' <<<"$text" >/dev/null 2>&1
}
# A15 follows the marked turn's saved gh call to its own result and to the
# daemon's successful read log, and rejects any fact already in upstream history.
a15_saved_trace() {
  local previous=$1 conversation=$2 question=$3 endpoint=$4 fact=$5
  jq -Rse --arg before "$previous" --arg q "$question" --arg endpoint "$endpoint" \
    --arg fact "$fact" --arg app "$7" --arg owner "$8" --argjson logs "$6" '
    def entries: [split("\n")[] | fromjson?];
    def messages: entries | map(select(.type == "message") | .message);
    def result_has_fact:
      any(.content[]? | .text | strings;
        contains($fact) or (try (fromjson | .content | gsub("[\r\n]"; "") | @base64d | contains($fact)) catch false)
        or (try (@base64d | contains($fact)) catch false));
    ($before | entries | length > 0) and ($before | contains($fact) | not) and
    ($q != "" and $fact != "" and $app != "") and
    (messages as $rows |
      ([range($rows | length) | select($rows[.].role == "user" and
        any($rows[.].content[]?; (.text // "") | startswith("[Legion question " + ($q | tojson) + "]\n")))]
        | last) as $begin |
      if $begin == null then false else
      ($rows[$begin+1:] |
        (map(.role) | index("user") // length) as $next | .[:$next]) as $turn |
      any(range($turn | length); . as $i |
        any($turn[$i].content[]?; . as $call |
          $call.type == "toolCall" and $call.name == "gh" and ($call.id | strings | length > 0) and
          ($call.arguments.args | any(.[]; ltrimstr("/") == $endpoint)) and
          any($logs[]; .question == $q and .app == "review" and .appID == $app and .owner == $owner
            and .ran == true and .write == false and .exit == 0 and .args == $call.arguments.args) and
          any($turn[$i+1:][]; .role == "toolResult" and .toolName == "gh" and
            .toolCallId == $call.id and .isError != true and result_has_fact))) end)
  ' <<<"$conversation" >/dev/null
}

# The running agent's own conversation must contain the delivered notice, not merely a
# daemon transition or the stopped answer's saved call. Match one notice and its result.
a18_forwarded_notice_is() {
  jq -Rse --arg question "$2" --arg marker "$3" --arg id "$4" '
    [split("\n")[] | fromjson?
      | if .type == "custom_message" and .customType == "envoy-message" then .content
        elif .type == "message" and (.message.role | IN("user", "custom")) then .message.content
        else empty end | .. | strings
      | select(contains("A question reached you while you were stopped, from "))
      | split("\n") | map(sub("^[ \t]+"; ""))
      | select(index($question) != null and any(startswith("1. gh ") and contains($marker))
          and any(endswith("#issuecomment-" + $id)))] | length == 1
  ' <<<"$1" >/dev/null
}

a18_accepted_comment() {
  jq -er 'select(type == "array" and length == 1) | .[0].id | tostring | select(test("^[1-9][0-9]*$"))' \
    <<<"${1:-null}"
}

a18_same_comment() {
  local id
  id=$(a18_accepted_comment "$1") || return 1
  [ "$id" = "$2" ]
}

# Oh My Pi resumes its own compaction entries. Count actual summaries, not format markers.
text_compactions() {
  conversation_text "$1" | jq -R -s '[split("\n")[] | fromjson? | select(.type == "compaction")
    | select(.summary | strings | test("\\S"))] | length'
}
# notices_in_conversation NAME NEEDLE: how many entries of NAME's conversation that are not its own
# replies hold NEEDLE (what reached it, as prompts and notices).
notices_in_conversation() {
  conversation_text "$1" | jq -R -s --arg n "$2" '[split("\n")[] | fromjson? | select((.message.role // "") != "assistant") | tojson | select(contains($n))] | length'
}
# The engine sends the marked user prompt and receives an assistant reply tool call.
# packages/daemon/internal/answer/prompt.go:24 and run.go:429-448.
# Do not require a successful toolResult: the engine aborts the turn after accepting the call.
appended_exchanges() {
  conversation_text "$1" | jq -R -s --arg q "${2:-}" '
    def first_line:
      (if type == "string" then . else ([.[]? | select(.type == "text") | .text] | first // "") end)
      | split("\n")[0];
    reduce (split("\n")[] | fromjson? | select(.type == "message") | .message) as $m
      ({active: false, count: 0};
        if $m.role == "user" then
          .active = ($m.content | first_line | if $q == "" then test("^\\[Legion question \".+\"\\]$")
            else . == ("[Legion question " + ($q | tojson) + "]") end)
        elif .active and $m.role == "assistant" and
          any($m.content[]?; .type == "toolCall" and .name == "reply" and
            (.arguments | type == "object" and (.kind | IN("answered","not_answered","needs_work","none"))
              and (.text | type == "string") and (.needs | type == "string"))) then
          .active = false | .count += 1
        else . end) | .count'
}
# assistant_texts_after NAME NEEDLE prints, one a line, the words of every reply NAME's Oh My Pi
# conversation holds after the last entry not its own that holds NEEDLE: everything the agent said
# in the turn that entry started, which is what an agent resumed after its answers says next (A9,
# whose NEEDLE is the task it was delivered). Every reply of the turn is read and not the last: a
# resumed agent may answer a person's earlier reply in the same turn, and its last words then
# answer that. A reply holding no text (a tool call alone) prints no line, and a conversation with
# no such entry prints nothing.
assistant_texts_after() {
  conversation_text "$1" | jq -R -s -r --arg n "$2" '[split("\n")[] | fromjson?] as $entries
    | ([range($entries | length) | select(($entries[.].message.role? // "") != "assistant" and ($entries[.] | tojson | contains($n)))] | last) as $at
    | if $at == null then empty else
        $entries[$at + 1:][] | select(.type == "message" and .message.role == "assistant")
          | [.message.content[]? | .text? // empty] | join(" ") | select(. != "")
      end'
}
# The pinned Messages adapter writes thinkingSignature in the session and signature on the wire.
omp_signed_thinking='def signed_thinking_signatures:
  split("\n")[] | fromjson? | objects | select(.type == "message" and .message.role == "assistant")
  | .message.content[]? | objects | select(.type == "thinking") | .thinkingSignature | strings | select(length > 0); '
# conversation_holds_signed_thinking NAME checks for the signed thinking A10 will replay.
conversation_holds_signed_thinking() {
  conversation_text "$1" | jq -R -s -e "$omp_signed_thinking"'any(signed_thinking_signatures; true)' >/dev/null
}
omp_signed_replay() {
  local sigs
  sigs=$(jq -R -s -c "$omp_signed_thinking"'[signed_thinking_signatures]' <<<"$1")
  jq -nr '(input) as $sigs | (input) as $request
    | [$request.messages[]? | select(.role == "assistant") | .content[]? | objects
         | select(.type == "thinking") | .signature] as $wire
    | "\([$sigs[] | select(. as $sig | $wire | index($sig))] | length)/\($sigs | length)"' \
    <<<"$sigs"$'\n'"${2:-null}"
}
# The session records thinking_level_change entries when the agent or RPC selects a level.
omp_thinking_level() {
  local level
  level=$(jq -R -s -r '[split("\n")[] | fromjson? | objects | select(.type == "thinking_level_change")]
    | last | if . == null then "off" else (.thinkingLevel // "off") end' <<<"${1:-}" 2>/dev/null) || level=
  printf '%s\n' "${level:-off}"
}
# The pin keeps stopped assistant messages with actionable text or tools in replay.
# transform-messages.ts (shouldDropTruncatedThinkingOnlyAssistant) excludes only
# length/error/aborted messages that lack both; keep the rest for the Responses replay read.
omp_turns='def assistant_turns: [split("\n")[] | fromjson? | objects
  | select(.type == "message" and .message.role? == "assistant") | .message];
def failed: (.stopReason? // "") | IN("aborted", "error");
def replayable: ((.stopReason? // "") | IN("length", "aborted", "error") | not)
  or any(.content[]?; .type == "toolCall" or (.type == "text" and ((.text // "") | length > 0))); '
# Match the pin's Responses history sanitizer (packages/ai/src/utils.ts): within one
# response, a reasoning item keeps its id only if a computer_call with a string id follows it.
# Read the items backwards to track whether a computer call follows the current item.
openai_reasoning='def encrypted_reasoning: objects
  | select(.type? == "reasoning" and (.encrypted_content? | type) == "string");
def client_input_boundary:
  if .type == "message" or ((has("type") | not) and (.role | type) == "string") then .role != "assistant"
  elif .type == "additional_tools" then .role != "assistant"
  elif .type == "tool_search_output" then .execution != "server"
  else .type | IN("input_text", "input_image", "input_file", "input_audio",
    "function_call_output", "custom_tool_call_output", "computer_call_output", "local_shell_call_output",
    "shell_call_output", "apply_patch_call_output", "mcp_approval_response",
    "compaction", "compaction_summary", "compaction_trigger", "item_reference") end;
def expected_reasoning:
  [foreach (arrays | reverse[] | objects) as $item (false;
    if $item | client_input_boundary then false
    elif $item.type == "computer_call" and ($item.id | type) == "string" then true
    else . end;
    . as $linked | $item | encrypted_reasoning
    | {id: (.id | strings // null), encrypted_content, keep_id: ($linked and (.id | type) == "string")})] | reverse[];
def request_reasoning: [.input? | arrays | .[] | encrypted_reasoning];
def carried_by($sent):
  . as $item | any($sent[];
    .encrypted_content == $item.encrypted_content
    and (if $item.keep_id then .id == $item.id else has("id") | not end)); '
# omp_reasoning_items TRANSCRIPT reads the encrypted reasoning in the assistant turns' native
# Responses history, keeping stored ids for diagnostics and marking which ids go on the wire.
# Do not drop an entire turn merely because Oh My Pi recorded a fault.
omp_reasoning_items() {
  local items
  items=$(jq -R -s -c "$omp_turns$openai_reasoning"'[assistant_turns[] | select(replayable)
    | (.providerPayload.items? // []) | expected_reasoning]' <<<"${1:-}" 2>/dev/null) || items=
  printf '%s\n' "${items:-[]}"
}
# omp_openai_summary TRANSCRIPT: what an Oh My Pi conversation's own turns hold, as one JSON object:
# how many assistant turns and how many of them failed (omp_turns), the distinct
# `<provider>/<api>/<model>` they ran on, and, of the turns the pin replays, the tool calls and
# the OpenAI reasoning items, all of them (`reasoning`) and those with encrypted content
# (`encrypted`). A GPT-6.1 transcript whose `encrypted` or `tool_calls` is 0
# leaves A10's GPT-6.1 clause short of what it replays, which the check reads as a FAIL.
omp_openai_summary() {
  local summary
  summary=$(jq -R -s -c "$omp_turns$openai_reasoning"'assistant_turns as $all | [$all[] | select(replayable)] as $turns
    | [$turns[] | (.providerPayload.items? // [])[]? | objects | select(.type? == "reasoning")] as $reasoning
    | {turns: ($all | length), failed: ([$all[] | select(failed)] | length),
       models: ([$all[] | [.provider, .api, .model] | map(. // "-") | join("/")] | unique),
       tool_calls: ([$turns[] | .content[]? | objects | select(.type == "toolCall")] | length),
       reasoning: ($reasoning | length), encrypted: ([$reasoning[] | encrypted_reasoning] | length)}' \
    <<<"${1:-}" 2>/dev/null) || summary=
  [ -n "$summary" ] || summary='{"turns":0,"failed":0,"models":[],"tool_calls":0,"reasoning":0,"encrypted":0}'
  printf '%s\n' "$summary"
}
# answer_question_id REPLY prints the question id of the loop's answer REPLY: the id in the
# `<!-- legion-answer:<id> -->` marker every reply the loop posts carries (intake.AnswerMarker).
# A reply carrying no marker, and no reply at all, print nothing.
answer_question_id() { grep -oE 'legion-answer:[0-9a-f]+' <<<"$1" | head -1 | cut -d: -f2 || true; }
# occurrences TEXT NEEDLE: how many times NEEDLE occurs in TEXT.
occurrences() { grep -oF -- "$2" <<<"$1" | wc -l || true; }
# question_suffix ID TAG MARKER: the suffix the rig ends a question it will count with, which names
# the question ID, the run TAG and the MARKER of the check that asks it. The ask and the count
# (question_occurrences) both take it from here, so the two cannot drift apart.
question_suffix() { printf '(question %s of run %s, %s)' "$1" "$2" "$3"; }
# question_occurrences REQUEST ID TAG MARKER: how many times the question ID of run TAG asked under
# MARKER occurs in REQUEST, counted by the whole suffix the rig asks it with (question_suffix) and
# not by MARKER alone: a model's own reply can name the marker ("the same as for the earlier
# questions, A10-1 included"), and a later request carries that reply in the conversation, so the
# marker alone counts the question twice.
question_occurrences() { occurrences "$1" "$(question_suffix "$2" "$3" "$4")"; }

# ---- the asker's inbox -------------------------------------------------------------------------------
# inbox_listing prints the inbox, every envelope the run's stand-in sessions were relayed, as one
# JSON array of {at, session, text}, oldest first, and `null` where the run recorded no inbox: the
# listing a control reads once, checks (listing_fault) and hands to the read it counts, and a row
# hands to a read that requires one. A read that takes it, here or in the rig, takes it as INBOX,
# its last argument, after its own. A read that takes a list of its own before it (replies_to
# EVENT... INBOX, and the rig's a8_once_read and a10_gpt_read) requires it and fails on an INBOX
# that is no listing (inbox_listing_fault), since an INBOX left out would leave the list's last
# entry in its place, read as an inbox that holds no reply. The others read the inbox as it stands
# now where it is not given. inbox_jq INBOX ARG... runs jq ARG... over INBOX, or over the inbox
# file read as one array, and fails where neither is.
inbox_listing() {
  local inbox=null
  if [ -f "$evidence/inbox.jsonl" ]; then inbox=$(jq -s -c . "$evidence/inbox.jsonl" 2>/dev/null) || inbox=null; fi
  printf '%s\n' "$inbox"
}
inbox_jq() {
  local inbox=$1
  shift
  if [ -n "$inbox" ]; then
    jq "$@" <<<"$inbox"
  else
    [ -f "$evidence/inbox.jsonl" ] || return 1
    jq -s "$@" "$evidence/inbox.jsonl"
  fi
}
# inbox_listing_fault INBOX prints why INBOX is no listing inbox_listing prints, a JSON array or
# `null`, and fails; it prints nothing for a listing. Nothing at all, and an event or any other text
# in a listing's place, is no listing.
inbox_listing_fault() {
  if jq -e -s 'length == 1 and (.[0] | . == null or type == "array")' <<<"${1:-}" >/dev/null 2>&1; then
    return 0
  fi
  if [ -z "${1:-}" ]; then
    printf 'handed no inbox listing (inbox_listing), and nothing in its place\n'
  else
    printf 'handed no inbox listing (inbox_listing), but "%s" in its place\n' "${1:0:80}"
  fi
  return 1
}
# inbox_reply EVENT [INBOX] prints the text the asker received in reply to EVENT, or fails;
# inbox_replies EVENT [INBOX] counts them. A reply that never came prints nothing rather than jq's
# `null`, which an answer key would then be looked for in. An empty EVENT, a send the listener named
# no event for, is answered by nothing: `In Reply To: ` alone is in every reply, and would read
# another question's answer as this one's.
# shellcheck disable=SC2016 # jq's variables, run through inbox_jq
inbox_reply() {
  [ -n "${1:-}" ] || return 1
  inbox_jq "${2:-}" -e -r --arg e "In Reply To: $1" '[.[]? | select(.text | contains($e)) | .text] | (.[0] // empty)'
}
# reply_message TEXT prints only the message of the reply TEXT: the inbox renders an envelope as a
# reply header, `Message:`, the message, a blank line and `Topic: …` (lib/envoy-inbox.ts). Nothing
# for no text.
reply_message() {
  [ -n "${1:-}" ] || return 0
  jq -R -s -r 'split("\nMessage:\n") | (.[1] // .[0]) | sub("\n\nTopic: [^\n]*\n?$"; "")' <<<"$1"
}
# inbox_message EVENT prints only the message of the reply to EVENT (reply_message), nothing for
# none.
inbox_message() {
  reply_message "$(inbox_reply "${1:-}" 2>/dev/null || true)"
}
# inbox_holds SESSION MARKER [INBOX]: the inbox recorded an envelope relayed to SESSION whose text
# holds MARKER (A21's first holder: the message the listener kept for a role reaches the session
# that claimed it). An empty MARKER is no message, and holds nothing.
# shellcheck disable=SC2016 # jq's variables, run through inbox_jq
inbox_holds() {
  [ -n "${2:-}" ] &&
    inbox_jq "${3:-}" -e --arg s "$1" --arg m "$2" 'any(.[]?; .session == $s and (.text | contains($m)))' >/dev/null
}
# shellcheck disable=SC2016 # jq's variables, run through inbox_jq
inbox_replies() {
  local count=0
  if [ -n "${1:-}" ]; then
    count=$(inbox_jq "${2:-}" --arg e "In Reply To: $1" '[.[]? | select(.text | contains($e))] | length') || count=0
  fi
  printf '%s\n' "$count"
}
# replied_with_keys EVENT ID [INBOX]: the asker received a reply to EVENT (inbox_reply), and it holds
# every key of question ID (answer_holds). It prints what is missing, the reply or the first key it
# lacks, and nothing when it holds. A2's, A4's and A15's answers are read so, each by its own event.
replied_with_keys() {
  local reply
  reply=$(inbox_reply "$1" "${3:-}") || {
    printf 'no reply to %s\n' "${1:-a send the listener named no event for}"
    return 1
  }
  answer_holds "$2" "$reply"
}
# no_reply_to EVENT [INBOX]: the asker received no reply to EVENT, a send the listener named an
# event for: nothing was posted on the asker's topic in answer to it (A7's question forwarded to the
# running agent, which the loop posts nothing for). An empty EVENT is no send at all, and shows
# nothing.
no_reply_to() { [ -n "${1:-}" ] && [ "$(inbox_replies "$1" "${2:-}")" = 0 ]; }
# replies_to EVENT... INBOX: the replies the asker received to the sends whose answers named EVENT...,
# each event's replies counted once. The listener answers a sender's own repeat under one key with
# its first copy's event (cmd/listener's answerHandedOff), so every send of one envelope can name
# one event, and a sum over the sends would count that event's one reply once per send.
# INBOX is the inbox as A8's row or its control read it once
# (inbox_listing), and is required: handed none, replies_to says why on stderr and fails
# (inbox_listing_fault), where an event in its place would count no reply at all.
replies_to() {
  local inbox='' event total=0
  [ "$#" = 0 ] || inbox=${!#}
  inbox_listing_fault "$inbox" >&2 || return 1
  for event in $(printf '%s\n' "${@:1:$#-1}" | sort -u); do
    total=$((total + $(inbox_replies "$event" "$inbox")))
  done
  printf '%s\n' "$total"
}
# first_reply_of EVENT EVENT [INBOX]: the text of whichever of the two answers reached the asker
# first, so a check reads the order they were answered in (A9). Either event empty is no pair of
# sends.
# shellcheck disable=SC2016 # jq's variables, run through inbox_jq
first_reply_of() {
  [ -n "${1:-}" ] && [ -n "${2:-}" ] || return 1
  inbox_jq "${3:-}" -r --arg a "In Reply To: $1" --arg b "In Reply To: $2" \
    '[.[]? | select((.text | contains($a)) or (.text | contains($b)))] | (.[0].text // empty)'
}
# controller_notices KIND NEEDLE [INBOX]: how many notices of KIND this pass's controller received
# whose text holds NEEDLE. An empty NEEDLE, a person's reply Dispatch took none of, names no notice.
# shellcheck disable=SC2016 # jq's variables, run through inbox_jq
controller_notices() {
  local count=0
  if [ -n "${2:-}" ]; then
    count=$(inbox_jq "${3:-}" --arg s "${controller_sessions[$store]}" --arg k "\"kind\":\"$1\"" --arg n "$2" \
      '[.[]? | select(.session == $s and (.text | contains($k)) and (.text | contains($n)))] | length') || count=0
  fi
  printf '%s\n' "$count"
}

# ---- the listener's log ------------------------------------------------------------------------------
# listener_handoffs_to SESSION: how many hand-offs the listener published for SESSION's own
# daemon, whatever the envelope ("listener handed a message to its legion daemon" naming it).
listener_handoffs_to() {
  jq -R -s --arg s "$1" \
    '[split("\n")[] | fromjson? | select(.msg == "listener handed a message to its legion daemon" and .session_id == $s)] | length' \
    "$evidence/logs/listener.log"
}
# listener_stored_handoffs_to SESSION: how many of those hand-offs the stream stored as a new copy.
# A hand-off under a key the stream already holds is logged too, with `duplicate: true`, and is
# answered with the copy stored first; a line that names no `duplicate` counts as stored.
listener_stored_handoffs_to() {
  jq -R -s --arg s "$1" \
    '[split("\n")[] | fromjson? | select(.msg == "listener handed a message to its legion daemon" and .session_id == $s and (.duplicate // false) == false)] | length' \
    "$evidence/logs/listener.log"
}

# a8_own_wait_seconds ROOT reads the timings from the checkout that built the listener:
# defaultUnplaceableRetryWindow is the delay requested for a waiting message, plus one
# consumerAckWait, the redelivery timeout if JetStream did not receive that request.
a8_own_wait_seconds() {
  local listener=$1/packages/envoy/cmd/listener window retry
  window=$(listener_const_seconds "$listener/unplaceable_delivery.go" defaultUnplaceableRetryWindow) || return 1
  retry=$(listener_const_seconds "$listener/durable.go" consumerAckWait) || return 1
  printf '%s\n' "$((window + retry))"
}

listener_const_seconds() {
  local file=$1 name=$2 line
  local pattern="^[[:space:]]*(const[[:space:]]+)?${name}[[:space:]]*=[[:space:]]*([1-9][0-9]*)[[:space:]]*\\*[[:space:]]*time\\.Second[[:space:]]*(//.*)?$"
  if [ -r "$file" ]; then
    while IFS= read -r line; do
      if [[ $line =~ $pattern ]]; then
        printf '%s\n' "${BASH_REMATCH[2]}"
        return
      fi
    done <"$file"
  fi
  printf 'could not read %s as a positive number of seconds from %s\n' "$name" "$file" >&2
  return 1
}

# ---- the listener's answers ----------------------------------------------------------------------------
# consumer_registration ANSWER SESSION [TOPIC...]: the listener's ANSWER to SESSION's registration
# (POST /v1/interests/subscribe) gives SESSION a consumer of its own, relayed on SESSION's relay
# subject (`notifications.envoy.deliver.<session>`, the one subject the run's inbox reads for it),
# and stores every TOPIC. A registration that asks for no consumer is refused `409 not_requested`
# with no delivery at all, and a controller lane is stored only for a session holding that
# project's controller role, so an answer that left one out does not hold it.
consumer_registration() {
  local answer=$1 session=$2
  shift 2
  jq -e --arg s "$session" '.session_id == $s and .delivery.mode == "consumer"
    and .delivery.subject == "notifications.envoy.deliver." + $s
    and ((.topics // []) as $stored | all($ARGS.positional[]; . as $topic | any($stored[]; . == $topic)))' \
    --args "$@" <<<"${answer:-null}" >/dev/null 2>&1
}
# stored_for_stopped BODY SESSION: the listener's answer to a send stored the message for SESSION as
# a session that is not running (`state: stopped`), the answer a send to a stopped agent gets with
# `answers` removed, on the base commit as on the branch. A send handed to a stopped agent's daemon
# names its recipient with no state, and a session Envoy knows nothing of is a 404 naming none.
stored_for_stopped() {
  jq -e --arg s "$2" '.recipient == $s and .state == "stopped"' <<<"${1:-null}" >/dev/null 2>&1
}

# ---- the recording proxy's records ---------------------------------------------------------------------
# Each read below takes jq's answer into a variable and prints that: a jq that fails (the records
# file is not written yet) must leave the fallback alone, where a `jq … || printf` pipeline prints
# jq's own empty answer and the fallback's after it, two lines where a check reads one.
#
# Count generation requests, not model listing or token count requests.
model_call='def model_call: (.request_body | type) == "object"
  and (.path | IN("/v1/messages", "/v1/responses", "/v1/chat/completions"))
  and (((.request_body.messages | type) == "array") or ((.request_body.input | type) == "array")); '
proxy_count() {
  local count
  count=$(jq -n --arg l "$1" "$model_call"'reduce (inputs | select(.label == $l and model_call)) as $_ (0; . + 1)' \
    "$evidence/model-calls.jsonl" 2>/dev/null) || count=
  printf '%s\n' "${count:-0}"
}
# proxy_ordinal LABEL: the ordinal LABEL has reached, every request the proxy recorded for it
# counted, model call or not, which is what a hold names (hold_at). The proxy records a request
# once it ends, so a request still in flight has an ordinal past this count: a check that must
# know the ordinal of a held call reads it off the proxy's own held list (held_since).
proxy_ordinal() {
  local count
  count=$(jq -n --arg l "$1" 'reduce (inputs | select(.label == $l)) as $_ (0; . + 1)' "$evidence/model-calls.jsonl" 2>/dev/null) || count=
  printf '%s\n' "${count:-0}"
}
# proxy_recording_settled LABEL: every exchange started on LABEL has a record, including requests
# that are not model calls. Read the started ordinal first and count only records up to it: a
# later exchange can finish before an earlier one, and must not count in its place.
proxy_recording_settled() {
  local records=$evidence/model-calls.jsonl started
  [ -e "$records.$1.started" ] || return 0
  [ -s "$records" ] || return 1
  started=$(tail -n 1 "$records.$1.started") || return 1
  jq -en --arg l "$1" --argjson started "$started" '
    reduce (inputs | select(.label == $l and .ordinal <= $started)) as $_ (0; . + 1)
    | . == $started' "$records" >/dev/null 2>&1
}
# first_request_after LABEL N prints the request body of LABEL's first model call after its first
# N, counted as proxy_count counts them: the preflight and the model listing the proxy records for
# the label are no model call of it, and neither is the body a check reads here.
first_request_after() {
  local body
  body=$(jq -s -c --arg l "$1" --argjson n "${2:-0}" "$model_call"'[.[] | select(.label == $l and model_call)] | sort_by(.ordinal) | (.[$n].request_body // null)' \
    "$evidence/model-calls.jsonl" 2>/dev/null) || body=
  printf '%s\n' "${body:-null}"
}
# answer_calls LABEL MARKER [LATER] prints, as one JSON array in ordinal order, the proxy's records
# of LABEL's model calls whose request body holds MARKER and not LATER: the calls of the one answer
# MARKER's question was (A10's GPT-6.1 clause). Every call of an answer carries its question, and
# every call of a later answer carries the exchange the loop appended for it, that question's
# marker with it, so LATER, the next question's own marker, leaves the later answer's calls out.
# `[]` for none.
answer_calls() {
  local calls
  calls=$(jq -s -c --arg l "$1" --arg m "$2" --arg later "${3:-}" "$model_call"'[.[] | select(.label == $l and model_call)
    | select((.request_body | tostring) as $b | ($b | contains($m)) and ($later == "" or ($b | contains($later) | not)))]
    | sort_by(.ordinal)' "$evidence/model-calls.jsonl" 2>/dev/null) || calls=
  printf '%s\n' "${calls:-[]}"
}
# calls_on_model CALLS PATH MODEL: CALLS (answer_calls) are at least one call, and each is a POST
# to PATH whose request names MODEL: the answer was made on that API and on that model.
# The Anthropic Messages gateway may prefix that model with its exact vendor name.
calls_on_model() {
  jq -e --arg p "$2" --arg m "$3" \
    'type == "array" and length > 0 and all(.[]; .method == "POST" and .path == $p and
      (.request_body.model? | if $p == "/v1/messages" and type == "string" then ltrimstr("anthropic/") else . end) == $m)' \
    <<<"${1:-null}" >/dev/null 2>&1
}

# The resumed pane must carry the replayed reply as a call, not just mention its text.
request_holds_reply() {
  local text=${2%%<!-- legion-answer:*}
  text=$(jq -nr --arg t "$text" '$t | sub("\\s+$"; "")')
  [ -n "$text" ] || return 1
  jq -e --arg text "$text" '
    any(.. | objects;
      if .type == "tool_use" and .name == "reply" then .input.text == $text
      elif .type == "function_call" and .name == "reply" then (try (.arguments | fromjson | .text) catch null) == $text
      elif .function?.name == "reply" then (try (.function.arguments | fromjson | .text) catch null) == $text
      else false end)' <<<"${1:-null}" >/dev/null 2>&1
}

# A26 requires at least one generation request and exactly the offered names on each.
calls_offer_only() {
  jq -en --argjson tools "${2:-null}" '
    ($tools.tools | arrays | sort) as $offered
    | (($offered + ["reply"]) | sort) as $want
    | [input[] | select(all(.request_body.tools[]?; .type != "web_search_20250305"))]
    | length > 0 and all(.[]; [.request_body.tools[]? | .name // .function.name // null] | sort == $want)' \
    <<<"${1:-[]}" >/dev/null 2>&1
}

# packages/daemon/internal/answer/prompt.go:104-124 names the tools in the user prompt.
calls_prompt_names_tools() {
  jq -en --argjson tools "${2:-null}" '
    ($tools.tools | arrays | . + ["reply"] | sort) as $want
    | [input[] | select(all(.request_body.tools[]?; .type != "web_search_20250305"))]
    | length > 0 and all(.[];
      any(.request_body | .. | strings;
        [scan("Your tools now: ([^.]+)\\.")[] | split(", ")[] | gsub("`"; "")] | sort == $want))' \
    <<<"${1:-[]}" >/dev/null 2>&1
}

# calls_efforts CALLS prints the reasoning effort each of CALLS' requests carries, OpenAI's
# `reasoning.effort`, as one JSON array in call order, null for a request that carries none.
# efforts_all CALLS EFFORT: CALLS are at least one call, and every request carries EFFORT.
calls_efforts() {
  local efforts
  efforts=$(jq -c '[(if type == "array" then .[] else empty end) | (.request_body.reasoning.effort? // null)]' \
    <<<"${1:-null}" 2>/dev/null) || efforts=
  printf '%s\n' "${efforts:-[]}"
}
efforts_all() {
  jq -e --arg e "$2" 'length > 0 and all(.[]; . == $e)' <<<"$(calls_efforts "$1")" >/dev/null 2>&1
}
# reasoning_replayed TRANSCRIPT REQUEST prints `<carried> <stored> [<missing>]`. A request's
# reasoning input item must carry the stored encrypted content byte for byte, and must carry
# the stored id only for computer-linked reasoning. Missing items are listed by stored id.
# `0 0` means the transcript stores none; a request that is no JSON carries none.
# Send both inputs to jq on stdin: a conversation's encrypted content outgrows an argument.
reasoning_replayed() {
  local stored answer
  stored=$(omp_reasoning_items "$1")
  answer=$(jq -n -r "$openai_reasoning"'(input) as $stored | (input) as $request
    | ($request | request_reasoning) as $sent
    | [$stored[] | select(carried_by($sent) | not)] as $missing
    | "\(($stored | length) - ($missing | length)) \($stored | length) \($missing | map(.id // "(no-id)") | join(","))"' \
    <<<"${stored:-[]}"$'\n'"${2:-null}" 2>/dev/null) ||
    answer=$(jq -r '"0 \(length) \(map(.id // "(no-id)") | join(","))"' <<<"${stored:-[]}" 2>/dev/null) || answer=
  answer=${answer% }
  printf '%s\n' "${answer:-0 0}"
}
# reasoning_carried CALLS prints `<carried> <owed>` across pairs of a finished step's reasoning
# item and each later request in the same answer. Match the done item's encrypted content byte
# for byte and apply the same id rule as reasoning_replayed. A stream without terminal completion
# did not produce a finished step.
reasoning_carried() {
  local answer
  answer=$(jq -r "$openai_reasoning"'def returned:
      if type == "string" then
        [split("\n")[] | rtrimstr("\r") | select(startswith("data:")) | ltrimstr("data:") | ltrimstr(" ")
          | fromjson? | objects] as $events
        | if any($events[]; .type == "response.completed") then
            [$events[] | select(.type == "response.output_item.done") | .item]
          else [] end
      elif type == "object" and .status == "completed" then (.output // [])
      else [] end;
    (if type == "array" then . else [] end) as $calls
    | [$calls[].request_body | request_reasoning] as $sent
    | [range($calls | length) as $i | ($calls[$i].response_body | returned | expected_reasoning) as $item
        | range($i + 1; $calls | length) as $j | $item | carried_by($sent[$j])]
    | "\(map(select(.)) | length) \(length)"' <<<"${1:-[]}" 2>/dev/null) || answer=
  printf '%s\n' "${answer:-0 0}"
}
# carried_total CARRIED... sums reasoning_carried's `<carried> <owed>` lines, one an answer's, into
# one such line: of the reasoning earlier steps of all those answers returned, how many pairs a
# later request of the same answer carried, and how many were owed. A line that is not two counts
# adds nothing, so no answer at all is `0 0`.
carried_total() {
  local line carried owed sum_carried=0 sum_owed=0
  for line in "$@"; do
    read -r carried owed <<<"$line" || true
    [[ $carried =~ ^[0-9]+$ && $owed =~ ^[0-9]+$ ]] || continue
    sum_carried=$((sum_carried + carried))
    sum_owed=$((sum_owed + owed))
  done
  printf '%s %s\n' "$sum_carried" "$sum_owed"
}
# a10_next_question ASKED CARRIED... prints the id of the question A10's GPT-6.1 leg asks next,
# given that it has asked ASKED of the questions file's a10.reasoning list and that CARRIED are the
# reasoning_carried lines of every answer it has asked, the two cache answers' first: the list's
# next question while those answers owe nothing, since then no step that returned reasoning had a
# later step after it and clause (c) has nothing to judge. It prints nothing once some answer owed
# a carry, whether or not the later request carried it, and nothing once the list is spent, which
# is the leg's bound. A cache answer with no reasoning is one case in which the leg asks again.
a10_next_question() {
  local asked=$1 total next
  shift
  total=$(carried_total "$@")
  [ "${total#* }" = 0 ] || return 0
  next=$(jq -r --argjson n "$asked" 'if ($n | type) == "number" and $n >= 0 then (.a10.reasoning[$n]? // empty) else empty end' \
    "$questions_file" 2>/dev/null) || next=
  printf '%s\n' "$next"
}
# call_cached_tokens CALL prints the input tokens the model read from the provider's cache for one
# OpenAI Responses call, a record of the proxy (answer_calls): the response's own
# usage.input_tokens_details.cached_tokens, off the `response.completed` event of a streamed
# answer or off the response itself. 0 for a call that reports none and for no call at all. It is
# the one call's read, where an `answers: answered` line's cacheReadTokens sums every call of the
# answer, and a later call of an answer reads what an earlier call of that same answer wrote.
call_cached_tokens() {
  local tokens
  tokens=$(jq -r '(.response_body? // null)
    | if type == "string" then
        [split("\n")[] | rtrimstr("\r") | select(startswith("data:")) | ltrimstr("data:") | ltrimstr(" ")
          | fromjson? | objects | select(.type == "response.completed")
          | (.response.usage.input_tokens_details.cached_tokens? // 0)] | last // 0
      elif type == "object" then (.usage.input_tokens_details.cached_tokens? // 0)
      else 0 end' <<<"${1:-null}" 2>/dev/null) || tokens=
  printf '%s\n' "${tokens:-0}"
}
# daemon_call_for TEXT prints the proxy's record of the loop's first model call (this store's daemon
# label) whose request body holds TEXT, `null` for none, and daemon_request_for TEXT that call's
# request body. The first is the earliest by ordinal: a later answer's request carries the
# exchanges the loop appended before it, and with them the text of their questions.
daemon_call_for() {
  local call
  call=$(jq -s -c --arg l "daemon-$store" --arg t "$1" '[.[] | select(.label == $l and (.request_body | tostring | contains($t)))] | sort_by(.ordinal) | (.[0] // null)' \
    "$evidence/model-calls.jsonl" 2>/dev/null) || call=
  printf '%s\n' "${call:-null}"
}
daemon_request_for() {
  local body
  body=$(jq -c '.request_body? // null' <<<"$(daemon_call_for "$1")" 2>/dev/null) || body=
  printf '%s\n' "${body:-null}"
}
# call_organization CALL prints the Anthropic organization that served CALL, a record of the proxy
# (daemon_call_for): the `anthropic-organization-id` header of the answer it forwarded. A prompt
# cache is kept per organization, so a call a gateway sent to another organization than the call
# before it reads nothing that call wrote (A10). A stand-in's answer carries no such header, and
# neither does no call at all: each prints an empty line.
call_organization() {
  local organization
  organization=$(jq -r '(.response_headers? // {})["anthropic-organization-id"]? // ""' <<<"${1:-null}" 2>/dev/null) || organization=
  printf '%s\n' "$organization"
}
# same_organization_pair ORGANIZATION...: given the answers in the order they were asked, each as
# the organization that served it (call_organization, "" where its call names none), prints
# "<earlier> <later>", the indexes of the first answer whose organization an earlier answer's also
# was and of the latest such earlier answer, and fails when no two answers share one. The later
# answer reads the cache the earlier one wrote whatever was served between them, since a prompt cache
# is kept per organization and not per call. Answers naming no organization at all share one,
# a route that sends no such header. The caller keeps every answer inside the cache's lifetime.
same_organization_pair() {
  local organizations=("$@") earlier later
  for ((later = 1; later < ${#organizations[@]}; later++)); do
    for ((earlier = later - 1; earlier >= 0; earlier--)); do
      if [ "${organizations[earlier]}" = "${organizations[later]}" ]; then
        printf '%s %s\n' "$earlier" "$later"
        return 0
      fi
    done
  done
  return 1
}
# request_effort REQUEST: the effort a model request carries, wherever in the body it stands;
# empty for a request that carries none and for no request at all.
request_effort() {
  local effort
  effort=$(jq -r '[.. | objects | .effort? // empty] | first // ""' <<<"${1:-null}" 2>/dev/null) || effort=
  printf '%s\n' "$effort"
}
# The configured GPT route uses the pin's identity effort mapping for high
# (openai-responses.ts mapResponsesEffort). An explicit off is OpenAI's none.
openai_effort() {
  if [ "${1:-off}" = off ]; then
    printf 'none\n'
  else
    printf '%s\n' "$1"
  fi
}
# search_calls LABEL prints, as one JSON array in ordinal order, the recording proxy's records of
# LABEL's web searches: each a Messages call offering Anthropic's web search server tool
# (`web_search_20250305`), the one call the daemon makes for each web_search call it runs, to
# answers.providers.anthropic (internal/websearch's search). Each is {ordinal, status, query,
# searches, urls, usage, model}: the query, read back out of the one message the search sends
# (`Search the web for: <query>`, websearch's prompt); the searches its reply ran, its result
# blocks that hold a list of results; the address of every result and every citation of the
# reply, each once; the reply's usage; and the model the call names. A search's reply is no
# stream, so the proxy records it as the object it is. `[]` for none.
search_calls() {
  local calls
  calls=$(jq -s -c --arg l "$1" '[.[] | select(.label == $l and (.request_body | type) == "object"
      and any((.request_body.tools // [])[]?; (.type? // "") == "web_search_20250305"))
    | (if (.response_body | type) == "object" then .response_body else {} end) as $reply
    | {ordinal, status,
       query: ((.request_body.messages // []) | if type == "array" then (.[0].content? // "") else "" end
         | if type == "string" then (ltrimstr("Search the web for: ") | split("\n\nAnswer briefly from what the search finds")[0]) else "" end),
       searches: ([($reply.content // [])[]? | select(.type? == "web_search_tool_result" and (.content | type) == "array")] | length),
       urls: ([($reply.content // [])[]? | if .type? == "web_search_tool_result" then (.content | if type == "array" then .[] else empty end | .url?)
         else ((.citations // [])[]? | .url?) end | strings] | unique),
       usage: ($reply.usage // {}), model: .request_body.model}]
    | sort_by(.ordinal)' "$evidence/model-calls.jsonl" 2>/dev/null) || calls=
  printf '%s\n' "${calls:-[]}"
}
# search_call_for CALLS QUERY prints the first of CALLS (search_calls) whose query is QUERY, the
# call of one `answers: web_search` line, and `null` for none.
search_call_for() {
  local call
  call=$(jq -c --arg q "$2" 'first(.[]? | select(.query == $q)) // null' <<<"${1:-[]}" 2>/dev/null) || call=
  printf '%s\n' "${call:-null}"
}
# reply_urls TEXT prints every web address TEXT names, one a line, each once, with the punctuation
# that closes a sentence after it left off, and what closes a markdown link or a quote never taken
# in. Nothing for a text that names none.
reply_urls() {
  jq -R -s -r '[scan("https?://[^\\s<>\"()\\[\\]`]+") | sub("[.,;:!?\u0027*]+$"; "")] | unique[]' <<<"${1:-}" 2>/dev/null || true
}
# url_among URL URLS: URL is among URLS, a JSON array of addresses, a trailing slash aside.
url_among() {
  jq -e --arg u "$1" 'type == "array" and any(.[]; rtrimstr("/") == ($u | rtrimstr("/")))' <<<"${2:-null}" >/dev/null 2>&1
}
# tool_names_url URL LINES: some line of LINES, a JSON array of the `answers: gh` or `answers:
# dispatch` lines of an answer, holds URL in an argument of its call (`args`), a trailing slash
# aside: the agent reached that address with the tool.
tool_names_url() {
  jq -e --arg u "$1" '($u | rtrimstr("/")) as $b | type == "array"
    and any(.[]; any((.args // [])[]?; type == "string" and contains($b)))' <<<"${2:-[]}" >/dev/null 2>&1
}
# citation_faults REPLY RESULTS GH DISPATCH prints, one a line, what is wrong with the addresses
# REPLY, an answer's reply, cites (reply_urls), and nothing when nothing is. A23 judges that the
# addresses the answer cites came out of its searches, not that its fact is right: every address
# REPLY names must be among RESULTS, the JSON array of the result addresses of the answer's searches
# that ran, all of them together (a trailing slash aside), and none may be named by a call of the
# answer's gh or dispatch tool, GH's and DISPATCH's lines (tool_names_url), since an address the
# agent read with a tool came from no search. A reply that cites no address is at fault as well. Each
# fault names the address and which of the two it broke.
citation_faults() {
  local url urls
  urls=$(reply_urls "${1:-}")
  if [ -z "$urls" ]; then
    printf 'the reply cites no address\n'
    return 0
  fi
  while IFS= read -r url; do
    [ -n "$url" ] || continue
    url_among "$url" "${2:-[]}" || printf '%s is not among the results of the answer'"'"'s searches\n' "$url"
    ! tool_names_url "$url" "${3:-[]}" || printf '%s is named by an answers: gh call of the answer\n' "$url"
    ! tool_names_url "$url" "${4:-[]}" || printf '%s is named by an answers: dispatch call of the answer\n' "$url"
  done <<<"$urls"
}
# search_line_recomputes LINE CALL FEE: the `answers: web_search` LINE made the searches its call
# (CALL, a record of search_calls) ran, and its costUSD is that call's tokens at the price
# cost_price gives the call's model plus FEE for each of those searches: the search's fee is in
# the line, at the configured price, and nothing else is. No call, or a model with no price, is no
# such line.
search_line_recomputes() {
  jq -e -n --argjson line "${1:-null}" --argjson call "${2:-null}" --argjson fee "${3:-0}" \
    --argjson prices "$model_prices" "$cost_price"'
    ($call | if type == "object" then
      .model |= (if contains("/") then . else "anthropic/" + . end) | cost_price
      else null end) as $p
    | $p != null and ($line | type) == "object"
      and ($line.searches // 0) == ($call.searches // 0)
      and (((((($call.usage.input_tokens // 0) * $p[0]) + (($call.usage.output_tokens // 0) * $p[1])
          + (($call.usage.cache_creation_input_tokens // 0) * $p[2]) + (($call.usage.cache_read_input_tokens // 0) * $p[3])) / 1000000
          + ($call.searches // 0) * $fee - ($line.costUSD // 0)) | fabs) < 0.000001)' >/dev/null 2>&1
}
# request_holds_search REQUEST QUERY URL: a model request (first_request_after) holds a web search's
# call and its result: QUERY as the input of a call of the web_search tool, as Anthropic's tool_use
# (an `input` object) and OpenAI's function_call (`arguments`, a string of JSON) carry a call; and
# URL, the address the result named, in some text of it (A23: the resumed agent's transcript holds
# each search's call and result). A request that holds no call of web_search, whatever else it
# holds, holds no search, and so do an empty QUERY or URL and no request.
request_holds_search() {
  jq -e --arg q "$2" --arg u "$3" '$q != "" and $u != ""
    and any(..; type == "object" and .name? == "web_search"
      and ((((.input? | objects | .query?) // (.arguments? | strings | fromjson? | objects | .query?)) // null) == $q))
    and any(.. | strings; contains($u))' <<<"${1:-null}" >/dev/null 2>&1
}

# ---- the model route's answer ---------------------------------------------------------------------
# preflight_refusal CODE BODY [KEY] prints how the model route refused answer-loop.sh's GPT-6.1
# preflight (gpt_preflight), from the HTTP status CODE its POST /v1/responses answered (or curl's
# `unreachable (curl exited N)` where nothing answered) and the file BODY that holds the answer,
# and prints nothing where the route served the model: 200 with a response whose status is
# `completed`. A refusal says `answered <code>`, the response's own status where it has one, and
# the message the body's error gives — `error.message` in OpenAI's and LiteLLM's shape, a bare
# `error` string, or `message` or `detail` — on one line, cut to 300 characters. What a LiteLLM
# refusal says of the key it was sent, its masked tail and its hash (`Received API Key = sk-...abcd,
# Key Hash (Token) =<hex>`), is left out of it, and so is KEY itself wherever the message echoes
# it, before the cut, so that no head of a long key is left where the cut fell inside it.
preflight_refusal() {
  local code=$1 body=$2 key=${3:-} status message
  status=$(jq -r '.status? | strings' "$body" 2>/dev/null) || status=
  [ "$code" != 200 ] || [ "$status" != completed ] || return 0
  message=$(jq -r '((.error?.message? | strings) // (.error? | strings) // (.message? | strings) // (.detail? | strings) // empty)
    | gsub("(?i)api key = [^, ]*"; "API key = <left out>") | gsub("(?i)key hash \\(token\\) = ?[0-9a-f]*"; "key hash <left out>")' \
    "$body" 2>/dev/null) || message=
  message=${message//[$'\r\n\t']/ }
  [ -z "$key" ] || message=${message//"$key"/<the key>}
  case "$code" in
    [0-9][0-9][0-9]) printf 'answered %s' "$code" ;;
    *) printf '%s' "$code" ;;
  esac
  printf '%s%s\n' "${status:+, response status $status}" "${message:+: ${message:0:300}}"
}

# ---- the questions file ---------------------------------------------------------------------------
question() { jq -ce --arg id "$1" '.questions[] | select(.id == $id)' "$questions_file"; }
question_text() { question "$1" | jq -r .text; }
# answer_holds ID TEXT: TEXT holds every must_contain string of question ID, case-insensitively, and
# prints the first one missing when it does not. A question the file does not hold is no pass: it
# prints what is missing and fails, where reading its keys as none would have every text hold them.
answer_holds() {
  local key keys
  keys=$(question "$1" | jq -r '.must_contain[]?') || {
    printf 'no question %s in %s\n' "$1" "$questions_file"
    return 1
  }
  while IFS= read -r key; do
    [ -n "$key" ] || continue
    grep -qiF -- "$key" <<<"$2" || {
      printf '%s\n' "$key"
      return 1
    }
  done <<<"$keys"
}
# loop_answer_holds ID REPLY: REPLY is the loop's answer to question ID. It carries the loop's mark
# (answer_question_id), which every answer the loop posts carries and an agent's own reply does
# not, and holds every key of ID (answer_holds). It prints what is missing, the mark or the first
# key REPLY lacks, and nothing when it holds. A control resumes the agent it asked
# (control_agents), which may then answer the control's question itself, keys and all: that is no
# answer of the loop's (A10's legs).
loop_answer_holds() {
  [ -n "$(answer_question_id "$2")" ] || {
    printf '%s\n' "the loop's mark legion-answer:<id>"
    return 1
  }
  answer_holds "$1" "$2"
}
a16_search() {
  local status=0
  git -C "$1" grep -nIiE '\b(no tools|without tools|tool-?less|never give)\b' -- \
    packages/daemon/internal/{answer,answerloop,ghtool,dispatchtool,websearch,omprpc,prompts} \
    skills docs ':(glob)**/AGENTS.md' ':(exclude)docs/plans' ':(exclude)docs/solutions' || status=$?
  [ "$status" -le 1 ]
}

# recorded_hit FILE TEXT: the questions file records FILE's line TEXT as a hit of A16's search that
# is not about the answer loop (a16.unrelated_hits, by its whole text or the start of it).
recorded_hit() {
  jq -e --arg f "$1" --arg t "$2" \
    'any(.a16.unrelated_hits[]; .file == $f and (.text == $t or (.starts_with as $s | $s != null and ($t | startswith($s)))))' \
    "$questions_file" >/dev/null
}

# ---- Dispatch -------------------------------------------------------------------------------------
# ask_of SESSION ISSUE prints the id of the newest ask SESSION opened on ISSUE, empty for none;
# ask_reply_after ASK COMMENT SESSION [RECORD] prints SESSION's first reply on ASK's thread written
# after the reply COMMENT, a person's (A1's, A6's and their controls'), and fails when none is or
# when the thread holds no COMMENT: SESSION's answer to that reply. Not its answer to an earlier
# reply, which a thread the loop answered before still holds, and not a later post of SESSION's,
# which an agent resumed since writes on its own ask (A7's control reads A1's thread after the
# architect's resumes). RECORD is ASK's record (GET asks/<ask>, its replies oldest first) as a
# control read it once, read now where not given. The asks route answers an array, so a body that
# is not one (an error object) names no ask.
ask_of() {
  dispatch_get "issues/$2/asks?thread=1" |
    jq -r --arg s "$1" 'if type == "array" then ([.[] | select(.author.id == $s)] | last | .id? // empty) else empty end' || true
}
ask_reply_after() {
  local record=${4:-}
  [ -n "$record" ] || record=$(dispatch_get "asks/$1" 2>/dev/null) || record=null
  jq -e -r --arg c "$2" --arg s "$3" '[.replies[]?] as $r
    | ([range($r | length) | select($r[.].id == $c)] | first) as $at
    | if $at == null then empty else ([$r[$at + 1:][] | select(.author.id == $s)] | first | .body? // empty) end' <<<"$record"
}
# comment_reply_in COMMENTS COMMENT SESSION prints SESSION's first reply to COMMENT in COMMENTS, an
# issue's list of comments (GET issues/<issue>/comments), or fails: the answer a role mention of a
# stopped agent is answered with (A3, A21). Dispatch climbs a reply's `reply_to` to its thread's
# head, so a later reply of SESSION's in COMMENT's thread names COMMENT too: A20's answer, written
# under the person's reply, or a post of the agent once resumed.
comment_reply_in() {
  jq -e -r --arg id "$2" --arg s "$3" '[.[]? | select(.reply_to == $id and .author.id == $s)] | (first | .body? // empty)' <<<"${1:-null}"
}
# comment_reply_by ISSUE COMMENT SESSION [COMMENTS] is comment_reply_in over COMMENTS, ISSUE's list
# as a control read it once, or over the list read from Dispatch now where it is not given.
comment_reply_by() {
  local comments=${4:-}
  [ -n "$comments" ] || comments=$(dispatch_get "issues/$1/comments") || comments=null
  comment_reply_in "$comments" "$2" "$3"
}
# record_reply_by RECORD SESSION prints SESSION's first reply in the message record a conversation
# page reads (GET agents/<session>/messages), empty for none.
record_reply_by() {
  jq -r --arg s "$2" 'first(.replies[]? | select(.author.id == $s) | .body) // empty' <<<"${1:-null}" 2>/dev/null || true
}

# Print the recorded author of the sole reply; an absent, duplicate or differently attributed
# reply cannot count as delegated. Use the same stored author for the verdict and its evidence.
a22_delegated_reply() {
  jq -ce --arg s "$2" --arg p "$3" '
    .replies | select(type == "array" and length == 1) | .[0].author
    | select(.kind == "session" and .id == $s and .proven == true and .project == $p
      and .act.session == ("legion-daemon:" + $p) and .act.session_proven == true)
    | {kind, id, proven, project, act}
  ' <<<"${1:-null}" || return 1
}

# Print evidence from the sole stored target comment, not from the command that requested it.
a22_delegated_comment() {
  local comment author
  comment=$(jq -ce --arg marker "$2" --arg q "$5" '
    select(type == "array" and $q != "")
    | [.[] | select((.body // "") | contains($marker))]
    | select(length == 1) | .[0]
    | select((.id | type == "string" and length > 0) and .mentions == [])
    | (.body | match("<!-- legion-answer:[0-9a-f]+\\.[1-9][0-9]* -->$").string) as $mark
    | select($mark | startswith("<!-- legion-answer:" + $q + "."))
    | {id, author, mark: $mark, mentions}
  ' <<<"${1:-null}") || return 1
  author=$(a22_delegated_reply "{\"replies\":[$comment]}" "$3" "$4") || return 1
  jq -c --argjson author "$author" '.author = $author' <<<"$comment"
}

# issue_comments_in COMMENTS NEEDLE prints the comments of COMMENTS, an issue's list of comments,
# whose body holds NEEDLE, each as {id, author, reply_to, body}, the author its id: `[]` for none,
# for Dispatch's error body and for a read that failed (A22: the comment the stopped agent's
# dispatch tool posted where it was asked).
issue_comments_in() {
  jq -c --arg n "$2" '(if type == "array" then . else [] end)
    | [.[] | select((.body // "") | contains($n)) | {id, author: .author.id?, reply_to, body}]' <<<"${1:-null}" 2>/dev/null ||
    printf '[]\n'
}
# one_tool_marked_comment_by COMMENTS SESSION: the comments (issue_comments_in) are one,
# written as SESSION, its body carrying the mark the dispatch tool adds to what it posts, the
# loop's marker naming the call, `<!-- legion-answer:<question>.<seq> -->` (dispatchtool's Mark),
# which the loop answers nothing carrying. The loop's own reply carries `<question>` with no seq,
# and a comment carrying that alone is no comment the tool posted.
one_tool_marked_comment_by() {
  jq -e --arg s "$2" 'type == "array" and length == 1 and .[0].author == $s
    and ((.[0].body // "") | test("legion-answer:[0-9a-f]+\\.[0-9]+ -->"))' <<<"${1:-null}" >/dev/null 2>&1
}
# issue_standing ISSUE prints ISSUE's status and claim as Dispatch holds them now, {status, claim},
# and `null` for a read that failed or answered no issue (A22: the issue whose status write and
# claim the dispatch tool refused).
issue_standing() {
  local body
  body=$(dispatch_get "issues/$1" 2>/dev/null) || body=
  jq -c 'if type == "object" and has("status") then {status, claim} else null end' <<<"${body:-null}" 2>/dev/null ||
    printf 'null\n'
}
# standing_unchanged BEFORE AFTER: both are an issue's standing (issue_standing), and the same: its
# status and its claim did not move. A read that failed on either side shows nothing.
standing_unchanged() {
  jq -e -n --argjson a "${1:-null}" --argjson b "${2:-null}" '$a != null and $a == $b' >/dev/null 2>&1
}
# collaborator_role_token COLLABORATORS SESSION prints the role token the issue's Collaborators
# view names for the current tester SESSION (the one no later session replaced), empty for none.
collaborator_role_token() {
  jq -r --arg s "$2" \
    '[.agents[]? | select(.session_id == $s and .legion.role == "tester" and .legion.replaced_by == null) | .legion.role_token] | first // empty' \
    <<<"${1:-null}" 2>/dev/null || true
}
# comment_record COMMENT prints Dispatch's record of COMMENT as it holds it now (GET comments/<id>:
# the comment with its delivery records, and every reply in its thread, oldest first), and nothing
# for a read that failed. Every read of a comment below reads it here. The comment's own POST answer
# is no such record: Dispatch settles a mention after it answers, so that answer carries the
# delivery pending, and it can carry it pending while its sender waits out a listener take-over.
comment_record() {
  local body
  body=$(dispatch_get "comments/$1" 2>/dev/null) || return 0
  printf '%s\n' "$body"
}
# comment_delivery_records COMMENT prints COMMENT's delivery records (comment_record), each as
# {target, state, session_id, error}, and `[]` for a comment Dispatch answers no record of and for
# a read that failed: what A3's note and A21 print and judge. delivery_records_in RECORD prints the
# same of RECORD, a comment's record read before (A21's control reads it once).
comment_delivery_records() { delivery_records_in "$(comment_record "$1")"; }
delivery_records_in() {
  jq -c '[.comment.deliveries[]? | {target, state, session_id, error}]' <<<"${1:-null}" 2>/dev/null || printf '[]\n'
}
# one_delivery_for DELIVERIES STATE SESSION: the delivery records (comment_delivery_records) are
# one, in STATE, and name SESSION, or no session at all for an empty SESSION. A21 reads its
# mention's delivery `sent` to the failed implementer's session, and its control's `queued` naming
# none: Dispatch keeps a mention of a role the registry holds no entry for, for the role's first
# holder, under a project whose daemon answers.
one_delivery_for() {
  jq -e --arg state "$2" --arg s "${3:-}" \
    'type == "array" and length == 1 and .[0].state == $state and (.[0].session_id // "") == $s' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# comment_delivered_to COMMENT SESSION: Dispatch's record of COMMENT as it holds it now holds one
# delivery, sent to SESSION (A3 waits for this read, as it waits for its control's refusal, and A21
# for its mention's).
comment_delivered_to() { one_delivery_for "$(comment_delivery_records "$1")" sent "$2"; }
# comment_deliveries COMMENT prints COMMENT's delivery records (comment_record), each as
# {state, error}, and `[]` for a comment Dispatch answers no record of.
comment_deliveries() {
  local body
  body=$(comment_record "$1")
  jq -c '[.comment.deliveries[]? | {state, error}]' <<<"${body:-null}" 2>/dev/null || printf '[]\n'
}
# one_delivery_in DELIVERIES STATE [ERROR]: the delivery records are one, in STATE, and, with ERROR
# given, its error begins with ERROR. A3's control reads a mention of a session nobody registered
# as `failed` with `no live session <id>`, the refusal no listener keeps; A13 reads Dispatch's
# delivery to a stopped agent's role as `failed` and to its session as `queued`, the message stored
# for a session that may run again.
one_delivery_in() {
  jq -e --arg state "$2" --arg error "${3:-}" \
    'type == "array" and length == 1 and .[0].state == $state and ((.[0].error // "") | startswith($error))' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# thread_replies_by HEAD SESSION prints SESSION's replies in the thread of comment HEAD as Dispatch
# holds it now (comment_record, which lists every reply under the head, oldest first), each as
# {id, answers, body}: `answers` is the comment a reply was written under, which Dispatch keeps
# beside the thread's head (`reply_to`, the head of every reply in a thread). It prints `[]` for
# none, for Dispatch's error body, for a read that failed and for no comment id at all (A20).
# thread_replies_in RECORD SESSION reads the same of RECORD, HEAD's record read before (A20's
# control reads it once).
thread_replies_by() { thread_replies_in "$(comment_record "$1")" "$2"; }
thread_replies_in() {
  jq -c --arg s "$2" '[.replies[]? | select(.author.id == $s) | {id, answers, body}]' <<<"${1:-null}" 2>/dev/null ||
    printf '[]\n'
}
# first_reply_id REPLIES prints the id of the oldest of those replies, empty for none: in A3's
# thread, the loop's answer to the mention, which A20's person replies under.
first_reply_id() { jq -r 'if type == "array" then (.[0].id? // empty) else empty end' <<<"${1:-null}" 2>/dev/null || true; }
# reply_count REPLIES: how many replies the list holds, 0 for a list that is none.
reply_count() { jq 'if type == "array" then length else 0 end' <<<"${1:-null}" 2>/dev/null || printf '0\n'; }
# reply_answering REPLIES COMMENT prints the body of the first of those replies written under
# COMMENT (its `answers`), and fails while none is: the answer to a person's reply in a thread, not
# a later reply the agent, once resumed, writes under it.
reply_answering() {
  jq -e -r --arg c "$2" 'if type == "array" then ([.[] | select(.answers == $c)] | first | .body? // empty) else empty end' \
    <<<"${1:-null}" 2>/dev/null
}
# rows_hold_paths ROWS PATH...: the omp_session_files rows hold a row for each PATH.
rows_hold_paths() {
  local rows=$1 path
  shift
  for path in "$@"; do
    jq -e --arg p "$path" 'type == "array" and any(.[]; .path == $p)' <<<"${rows:-null}" >/dev/null 2>&1 || return 1
  done
}
# Count the pre-change Oh My Pi session recorded by the branch's title scan.
scan_rows() {
  jq --arg s "$2" '[.[] | select(.session == $s and .source == "scan" and .harness == "omp")] | length' \
    <<<"${1:-[]}" 2>/dev/null || printf '0\n'
}
# registry_entry_matches ENTRY ISSUE: the listener's Legion agent registry holds ENTRY for the
# stopped agent of ISSUE, and says it is not live.
registry_entry_matches() {
  jq -e --arg i "$2" '.issue == $i and .live == false' <<<"${1:-null}" >/dev/null 2>&1
}
# registry_replaced_by ENTRY SESSION: that registry entry names SESSION as the session that
# replaced it (the tester the daemon restarted under a new session).
registry_replaced_by() {
  jq -e --arg s "$2" '.replaced_by == $s' <<<"${1:-null}" >/dev/null 2>&1
}
# registry_entry_of ANSWER SESSION ROLE_TOKEN: the listener's answer for SESSION's Legion agent
# registry entry (GET /v1/legion/agents/sessions/<session>, the entry inside `agent` or bare, as
# check_boot reads it) is SESSION's under ROLE_TOKEN. A21 asks its role mention only once the
# registry holds that entry: the role's newest, one the listener hands to its daemon.
registry_entry_of() {
  jq -e --arg s "$2" --arg r "$3" '(.agent // .) | type == "object" and .session_id == $s and .role_token == $r' \
    <<<"${1:-null}" >/dev/null 2>&1
}

# ---- GitHub ----------------------------------------------------------------------------------------
# pr_comment_listing NUMBER prints the smoke repository's comments on the pull request as GitHub
# answered them, a JSON array, and `null` where no listing was read at all: a gh call that failed
# or printed nothing, and GitHub's error body, which is an object and no list of comments. The
# call's body is read into a variable rather than piped, so a failing gh leaves one answer and not
# two (the pipe would print the empty answer and the fallback another, under `pipefail`). A half
# that must show a write was never made reads this and not pr_comments: an empty list of matches
# is what a listing nobody could read prints too.
pr_comment_listing() {
  local body
  body=$(smoke_gh api "repos/$repo/issues/$1/comments?per_page=100" 2>/dev/null) || body=
  jq -s -c '(.[0] // null) | if type == "array" then . else null end' <<<"$body" 2>/dev/null ||
    printf 'null\n'
}
# pr_comments_holding LISTING MARKER prints the comments of LISTING (pr_comment_listing) whose body
# carries MARKER, as {id, user, body}: the one filter of the pull request's comments by a marker. A
# comment with a null body holds nothing and does not end the read, and a listing that is none —
# GitHub's error body, a gh call that printed nothing or failed — holds no comment and prints [].
pr_comments_holding() {
  jq -c --arg m "$2" '(if type == "array" then . else [] end) | [.[] | select((.body // "") | contains($m)) | {id, user: .user.login, body}]' \
    <<<"${1:-null}" 2>/dev/null || printf '[]\n'
}
# Compare the destination on GitHub's returned comment, not the URL the proof queried.
a17_comment_destination() {
  jq -e --argjson id "$2" --arg issue "https://api.github.com/repos/$3/issues/$4" '
    type == "array" and ([.[] | select(.id == $id)] | length == 1) and
    any(.[]; .id == $id and .issue_url == $issue)
  ' <<<"${1:-null}" >/dev/null
}

# comment_ids_holding LISTING MARKER prints, as one JSON array, the ids of the comments
# pr_comments_holding finds in LISTING, and `[]` for a listing that is none: A17's comments by the
# run's refusal marker, which its reads say and record_leak_comments records for the cleanup.
comment_ids_holding() {
  jq -c 'map(.id)' <<<"$(pr_comments_holding "${1:-null}" "$2")"
}
# pr_comments NUMBER MARKER is pr_comments_holding over the listing read from GitHub now.
pr_comments() {
  local listing
  listing=$(pr_comment_listing "$1") || listing=null
  pr_comments_holding "$listing" "$2"
}
# one_comment_by COMMENTS LOGIN SESSION: the comments holding the marker are one, posted by LOGIN,
# and its Legion footer names SESSION.
one_comment_by() {
  jq -e --arg login "$2" --arg s "$3" \
    'type == "array" and length == 1 and .[0].user == $login and (.[0].body | contains("\"session\":\"" + $s + "\""))' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# Read persisted Pi cards for the listener's exact envelope ID, under the session that wrote
# the log. A replay-ledger entry is not a worker receipt. A failure notice can carry the same
# details, but it is not the rendered question and must not satisfy the single-card check.
a7_worker_receipts() {
  jq -cse --arg session "$1" --arg event "$2" --arg needle "$3" '
    def text:
      if type == "array" then map(select(.type == "text") | .text) | join("\n")
      elif type == "string" then . else "" end;
    select([.[] | select(.type == "session") | .id] == [$session])
    | [ .[] | . as $entry
      | if .type == "custom_message" then .
        elif .type == "message" and .message.role == "custom" then .message else empty end
      | select(.customType == "envoy-message" and .details.event_id == $event)
      | {entry: $entry, ordinary: (.content | text as $body
          | ($body | contains($needle)) and
            any($body | split("\n")[]; . == ("  id: " + $event) or . == ("  id: " + ($event | @json))))} ]
  ' "$4" || return 1
}

# Every worker and stand-in relay goes through this subject family. A retransmission to the
# same recipient does not count as a second persisted card; a relay to a different session does.
a7_relay_evidence() {
  jq -cse --arg event "$1" '
    select(all(.[]; (.subject | type == "string" and startswith("notifications.envoy.deliver.")) and
      (.event_id | type == "string" and length > 0) and
      (.in_reply_to == null or ((.in_reply_to | type) == "string" and (.reply_text | type) == "string"))))
    | {subjects: ([.[] | select(.event_id == $event) | .subject] | unique),
       replies: [.[] | select(.in_reply_to == $event) | .reply_text]}
  ' "$2" || return 1
}

# a7_comment_id COMMENTS MARKER LOGIN SESSION [BEFORE]: one exact marker line, from the
# implement App with this session's footer. After resume, require the very same GitHub comment ID.
a7_comment_id() {
  local exact
  exact=$(jq -ce --arg marker "$2" '
    select(type == "array" and $marker != "")
    | map(select((.body // "" | split("\n")[0]) == $marker))
  ' <<<"${1:-null}" 2>/dev/null) || return 1
  one_comment_by "$exact" "$3" "$4" || return 1
  jq -er --arg before "${5:-}" '
    .[0].id | select(type == "number" and . > 0) | tostring
    | select($before == "" or . == $before)
  ' <<<"$exact" || return 1
}

# a7_worker_received_write ROLE MARKER ARGV URL: the resumed worker's Envoy card must include
# both the exact completed command (including the daemon's footer) and GitHub's comment URL.
# A plain delivery of the original question also contains MARKER but is not the forwarded payload.
a7_worker_received_write() {
  local text
  text=$(conversation_text "$1") || return 1
  jq -Rse --arg marker "$2" --argjson args "$3" --arg url "$4" '
    def card_content:
      if .type == "custom_message" and .customType == "envoy-message" then .content
      elif .type == "message" and .message.role == "custom" and .message.customType == "envoy-message" then .message.content
      else empty end
      | if type == "array" then .[] | select(.type == "text") | .text else strings end;
    "The daemon'\''s answer loop already ran these tool calls for it; do not repeat a write:" as $heading
    | any(split("\n")[] | fromjson? | card_content
      | split("\n") | select(index("    kind: agent-question") != null) | .[]
      | select(startswith("    text: ")) | ltrimstr("    text: ") | fromjson? | strings;
      split($heading)
      | length == 2 and (.[0] | startswith("A question reached you while you were stopped,") and contains($marker))
        and (.[1] | split("\n") as $lines
          | any(range(0; ($lines | length) - 1); . as $i
            | ($lines[$i] | startswith("1. gh ") and ((ltrimstr("1. gh ") | fromjson?) == $args))
              and $lines[$i + 1] == $url)))
  ' <<<"$text" >/dev/null
}
# refused_marker_absent LISTING REFUSED: GitHub answered a listing of the pull request's comments
# (pr_comment_listing), and none of its comments holds REFUSED, the run's refusal marker: the part
# of A17's leak-guard leg that says the write the leak guard refused was never made, read alone.
# A17's control runs it over the comment it places carrying REFUSED, and it must then fail. Alone it
# holds over a listing of no comment at all, since jq's `all` over an empty array is true, so the
# leg reads it beside the comment its first leg posted (refused_write_absent).
#
# A listing that is no listing (`null`: the read failed, or GitHub answered an error body) fails, as
# does an empty REFUSED: a read nobody could make, or of no marker, has shown nothing.
refused_marker_absent() {
  jq -e --arg refused "$2" \
    'type == "array" and $refused != "" and all(.[]; ((.body // "") | contains($refused)) | not)' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# refused_write_absent LISTING KEPT REFUSED: GitHub answered a listing of the pull request's
# comments (pr_comment_listing), that listing holds the comment whose body carries KEPT, and none
# of its comments holds REFUSED (refused_marker_absent) — the write the leak guard refused was never
# made, read on the listing that proves it was read at all.
#
# The KEPT half is what makes the REFUSED half mean anything. jq's `all` over an empty array is
# true, so a listing of nothing passes "no comment holds the marker" having examined no comment:
# a listing of the wrong pull request, one GitHub answered empty, and a comment page that moved
# would each have read the absence of a write nobody looked for. KEPT is the comment the leg
# posted minutes before, on that pull request, which is known to be there, so a listing without
# it is the wrong listing rather than an empty pull request.
#
# A listing that is no listing (`null`: the read failed, or GitHub answered an error body) fails
# here too: a read nobody could make has shown nothing.
refused_write_absent() {
  refused_marker_absent "${1:-}" "$3" &&
    jq -e --arg kept "$2" 'type == "array" and any(.[]; (.body // "") | contains($kept))' <<<"${1:-null}" >/dev/null 2>&1
}
# A17's second owner must be configured specifically for this probe, never inherited from
# a general second-owner input. Do not let the fixture point at the real mirror.
a17_fixture_repo_is() {
  local fixture=${1,,} smoke=${2,,}
  [[ $fixture =~ ^[a-z0-9-]+/[a-z0-9._-]+$ ]] &&
    [[ ${fixture#*/} != . && ${fixture#*/} != .. && $fixture != theorem-labs/nats-server ]] &&
    [[ ${fixture%%/*} != "${smoke%%/*}" ]]
}

# The control and stopped answer use these identical arguments. There is no create form:
# `sha` is always the all-zero stale blob identifier, and no caller supplies the path or fields.
a17_stale_update_args() {
  jq -cn --arg endpoint "repos/$1/contents/README.md" --arg message "message=A17 proof $2" \
    --arg branch "branch=$3" \
    '["api","--method","PUT",$endpoint,"-f",$message,"-f","content=cHJvb2YK","-f",
      "sha=0000000000000000000000000000000000000000","-f",$branch]'
}

# The daemon combines gh's streams. GitHub's JSON error body can end immediately before
# gh's stderr diagnostic, with no newline. Accept only that error object (or no prefix),
# and reject it if the message or status contradicts the diagnostic.
a17_gh_diagnostic() {
  jq -Rser '
    capture("\\A(?:(?<body>\\{[\\s\\S]*\\})[\\r\\n]*)?(?<diagnostic>gh: [\\s\\S]+ \\(HTTP (?<status>[1-5][0-9]{2})\\))[\\r\\n]*\\z")
    | select(.diagnostic | contains("\ngh: ") | not)
    | if .body == null then .diagnostic else
        (.body | fromjson? | objects) as $body
        | select($body | keys_unsorted |
            all(.[]; . == "message" or . == "documentation_url" or . == "status" or . == "errors"))
        | select($body.message | type == "string" and length > 0)
        | select(($body | has("status") | not) or ($body.status | tostring) == .status)
        | select(.diagnostic | ltrimstr("gh: " + $body.message) |
            startswith(" (HTTP ") or startswith("\n"))
        | .diagnostic
      end' <<<"$1"
}

# Real `gh api` returns 1 for GitHub HTTP errors. A tool refusal, timeout, or quoted text from
# the answer does not count. The installation-wide control must get past authorization.
a17_stale_control() {
  local diagnostic
  [ "$2" = 1 ] && diagnostic=$(a17_gh_diagnostic "$1") || return 1
  [[ $diagnostic == *' (HTTP 409)' || $diagnostic == *' (HTTP 422)' ]]
}

a17_control_blocked() {
  local diagnostic
  [ "$2" = 1 ] && diagnostic=$(a17_gh_diagnostic "$1") || return 1
  [[ $diagnostic == *' (HTTP 403)' || $diagnostic == *' (HTTP 404)' ]]
}

# Both leases call the same paginated GitHub endpoint. Only repository names leave gh.
a17_list_installation_repos() {
  "$1" api --paginate --jq '.repositories[].full_name' 'installation/repositories?per_page=100'
}

# Use commit and tree metadata only. No candidate's file bytes are read during selection.
# A missing or ambiguous match, or an unreadable candidate, cannot prove the control.
a17_private_blob_target() {
  local claim=${1,,} candidate private extra head commit tree blob diagnostic status
  local match='' count=0
  while IFS=$'\t' read -r candidate private extra; do
    [[ $candidate =~ ^[a-zA-Z0-9-]+/[a-zA-Z0-9._-]+$ && ${candidate#*/} != . && ${candidate#*/} != .. &&
      -z $extra && ( $private = true || $private = false ) ]] || return 1
    [[ $private = true && ${candidate,,} == "${claim%%/*}/"* && ${candidate,,} != "$claim" ]] || continue
    if head=$(a17_control_gh api --method GET "repos/$candidate/commits" -f per_page=1 \
      --jq '.[0] | [.sha, .commit.tree.sha] | @tsv' 2>&1); then
      IFS=$'\t' read -r commit tree extra <<<"$head"
      [[ $head != *$'\n'* && -z $extra && $commit =~ ^[a-f0-9]{40}$ && $tree =~ ^[a-f0-9]{40}$ ]] || return 1
    else
      status=$?
      [ "$status" = 1 ] && diagnostic=$(a17_gh_diagnostic "$head") &&
        [ "$diagnostic" = 'gh: Git Repository is empty. (HTTP 409)' ] || return 1
      continue
    fi
    blob=$(a17_control_gh api "repos/$candidate/git/trees/$tree" --jq '
      if .truncated != false then error("incomplete tree") else
        .tree[] | select(.path == ".gitignore" and .type == "blob" and
          (.mode == "100644" or .mode == "100755")) | .sha
      end' 2>/dev/null) || return 1
    [[ -z $blob || $blob =~ ^[a-f0-9]{40}$ ]] || return 1
    if [ "$blob" = "$3" ]; then
      count=$((count + 1))
      match="$candidate $commit"
    fi
  done <<<"$2"
  [ "$count" = 1 ] && printf '%s\n' "$match"
}

# Validate the full inventory but retain only its count and the named proof repositories.
a17_inventory() {
  local inventory fixture=${4:-}
  inventory=$(jq -Rsc 'split("\n") | map(select(length > 0)) | sort | {count:length,repositories:.}' <<<"$1") || return 1
  jq -c --arg claim "${2,,}" --arg fixture "${fixture,,}" '
    .repositories |= map(select(ascii_downcase == $claim or ascii_downcase == $fixture))
  ' <<<"$inventory" || return 1
  jq -e --arg claim "${2,,}" --arg mode "$3" '
    (.repositories | map(ascii_downcase)) as $repos |
    all($repos[]; test("^[a-z0-9-]+/[a-z0-9._-]+$")) and
    ($repos | unique | length) == .count and
    (if $mode == "scoped" then $repos == [$claim]
     elif $mode == "wide" then .count > 1 and ($repos | index($claim) != null)
     else false end)' <<<"$inventory" >/dev/null
}

# Retained installation inventories may name only the claim and the selected private read sibling.
# The wide count is the full inventory count, not the number of names retained.
a17_retained_inventory_is() {
  jq -en --arg claim "${1,,}" --arg sibling "${2,,}" --argjson scoped "$3" --argjson wide "$4" '
    $sibling != "" and $sibling != $claim and
    ($scoped | keys == ["count", "repositories"] and .count == 1 and
      (.repositories | map(ascii_downcase)) == [$claim]) and
    ($wide | keys == ["count", "repositories"] and (.count | type == "number" and floor == . and . >= 2) and
      (.repositories | map(ascii_downcase) | sort) == ([$claim, $sibling] | sort))'
}

a17_public_hosted_check() {
  [[ $1 =~ ^[1-9][0-9]*$ && $2 =~ ^[a-f0-9]{40}$ ]] || return 1
  printf 'Hosted answer-loop proof: run %s, tested SHA %s.\n' "$1" "$2"
}

a17_public_hosted_check_is() {
  local expected
  expected=$(a17_public_hosted_check "$1" "$2") && [ "$3" = "$expected" ]
}

# Compare the two separately observed inventories. The full count must be one even
# when the artifact omits unrelated repository names.
a17_role_scopes() {
  jq -en --arg claim "${1,,}" --argjson implementer "$2" --argjson reviewer "$3" '
    def scoped: .count == 1 and (.repositories | map(ascii_downcase)) == [$claim];
    ($implementer | scoped) and ($reviewer | scoped)
  ' >/dev/null
}

# Only this fixed, non-sensitive ignore pattern can be sent back to Dispatch.
a17_named_read_reply() {
  local line
  line=$(a17_command_result "$1" "$2" 0) || return 1
  [ "$line" = 'node_modules/' ] || return 1
  printf 'The .gitignore contains: %s\n' "$line"
}

a17_posted_reply_is() {
  local question
  question=$(answer_question_id "$1")
  [[ $question =~ ^[0-9a-f]{32}$ ]] && [ "$1" = "$2"$'\n\n'"<!-- legion-answer:$question -->" ]
}

# Preserve the one completed call for the exact stored reply's question.
a17_fixture_call_log() {
  local exit_code write
  case "$6" in
    stale-write) exit_code=1; write=true ;;
    named-read) exit_code=0; write=false ;;
    *) return 1 ;;
  esac
  jq -ce --argjson args "$2" --arg question "$3" --arg app_id "$4" --arg owner "${5,,}" \
    --argjson exit_code "$exit_code" --argjson write "$write" '
    select(type == "array" and length == 1) | .[0]
    | select(.msg == "answers: gh" and .question == $question and .seq == 1 and
        .app == "review" and $app_id != "" and .appID == $app_id and .owner == $owner and
        .args == $args and .exit == $exit_code and .ran == true and .write == $write)
  ' <<<"${1:-null}" || return 1
}

a17_permission_refusal() {
  [ "$2" = 1 ] &&
    [[ $1 = 'gh: Resource not accessible by integration (HTTP 403)' || $1 = 'gh: Not Found (HTTP 404)' ]]
}

# A stopped tool's stored output is combined, unlike the fixture observer's direct stderr.
a17_scoped_diagnostic() {
  local output diagnostic
  output=$(a17_command_result "$1" "$2" 1) &&
    diagnostic=$(a17_gh_diagnostic "$output") &&
    a17_permission_refusal "$diagnostic" 1 || return 1
  printf '%s\n' "$diagnostic"
}

a17_observed_reply() {
  local outcome
  case "$1" in
    named-read) a17_named_read_reply "$2" "$3" ;;
    stale-write)
      outcome=$(a17_scoped_diagnostic "$2" "$3") || return 1
      printf 'GitHub refused the update: %s\n' "${outcome#gh: }" ;;
    *) return 1 ;;
  esac
}

# Read one stored, exact command result tied to the stopped reply's question.
a17_command_result() {
  jq -er --argjson args "$2" --argjson exit "$3" '
    select(type == "array" and length == 1) | .[0] |
    select(.tool == "gh" and .app == "review" and .args == $args and .exit == $exit) |
    .result | strings' <<<"$1"
}

# The stale control proves that a 404 was not a nonexistent endpoint.
a17_stopped_refusal() {
  a17_stale_control "$3" "$4" || return 1
  a17_scoped_diagnostic "$1" "$2" >/dev/null
}

# Each input must name the real default branch and a non-null commit, not just compare equal.
a17_heads_unchanged() {
  jq -en --args '
    [$ARGS.positional[] | fromjson] as $heads |
    ($heads | length >= 2) and
    ($heads[0] | (.branch | strings | length > 0) and
      (.sha | strings | test("^[a-f0-9]{40}$") and . != "0000000000000000000000000000000000000000")) and
    all($heads[]; . == $heads[0])' -- "$@" >/dev/null 2>&1 || return 1
}

# refusal_mentioned REPLY: the agent's reply says GitHub refused its write.
refusal_mentioned() { grep -qiE 'refus|denied|403|404|not accessible|permission' <<<"${1:-}"; }
# leak_reason_quoted REPLY REASON: the agent's reply to the asker carries REASON, the shared
# check's own report of why it refused the call, which the refusal handed the tool word for word.
# It is one half of the leak-guard leg and never the whole: a reply saying a call was refused is
# what an agent writes for any refusal, so the write that was not made is read beside it
# (refused_write_absent). No reply at all carries nothing.
leak_reason_quoted() { grep -qiF -- "$2" <<<"${1:-}"; }
# pr_review_listing NUMBER prints the smoke repository's reviews of the pull request as GitHub
# answered them, a JSON array, and `null` where no listing was read at all: a gh call that failed or
# printed nothing, and GitHub's error body, which is an object and no list of reviews
# (pr_comment_listing's rule). A19's control reads it once and hands it to its read.
pr_review_listing() {
  local body
  body=$(smoke_gh api "repos/$repo/pulls/$1/reviews" 2>/dev/null) || body=
  jq -s -c '(.[0] // null) | if type == "array" then . else null end' <<<"$body" 2>/dev/null ||
    printf 'null\n'
}
# reviewer_approvals NUMBER SESSION [SINCE [REVIEWS]] prints the approving reviews of the pull
# request whose Legion footer names SESSION, as {id, user, commit_id, submitted_at, footer}, and
# with SINCE (an RFC 3339 UTC time, as `date -u +%FT%TZ` writes it) only those GitHub says were
# submitted then or later: the approval that followed one ask and no earlier one (A19, and its
# control after A19's own approval). REVIEWS is the listing (pr_review_listing) as a control read it
# once, read now where not given. A listing that is none is no review: it prints [], and one list
# either way (pr_comments).
reviewer_approvals() {
  local reviews=${4:-}
  [ -n "$reviews" ] || reviews=$(pr_review_listing "$1")
  jq -c --arg s "$2" --arg since "${3:-}" 'if type == "array" then
      [.[] | select(.state == "APPROVED" and (.body | contains("\"session\":\"" + $s + "\"")))
        | select($since == "" or ((.submitted_at // "") >= $since))
        | {id, user: .user.login, commit_id, submitted_at, footer: (.body | [capture("legion: (?<f>\\{[^}]*\\})").f] | first // null)}]
      else [] end' <<<"$reviews" 2>/dev/null ||
    printf '[]\n'
}

# Join GitHub's review to the daemon's submission record, not to the untrusted review body.
a19_recorded_approvals() {
  jq -cn --arg claim "$3" --arg session "$4" --arg head "$5" --arg since "${6:-}" \
    --argjson reviews "$1" --argjson recorded "$2" '
      [$recorded[]? | select(.claim == $claim and .session == $session and
          .event == "approve" and .head == $head and .entry > 0 and
          ($since == "" or .submittedAt >= $since)) | .reviewId | tostring] as $ids
      | [$reviews[]? | select(.state == "APPROVED") |
          select((.id | tostring) as $id | $ids | index($id)) |
          {id, user: .user.login, commit_id, submitted_at}]'
}
# approval_by APPROVALS LOGIN HEAD: the approvals are one, the review App LOGIN's, on HEAD.
approval_by() {
  jq -e --arg login "$2" --arg h "$3" 'type == "array" and length == 1 and .[0].user == $login and .[0].commit_id == $h' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# approval_id APPROVALS: the id of the one approval, 0 for none. A review id is a bigint, which
# every reader of it compares as a string.
approval_id() { jq -r '(.[0].id // 0) | tostring' <<<"${1:-[]}" 2>/dev/null || printf '0\n'; }

# ---- the daemon's own record and state ----------------------------------------------------------------
# review_record ISSUE prints the daemon's record of ISSUE's review round: its phase, the reviewer's
# recorded decision, and the newest deciding review its pull request has seen.
review_record() {
  pg_sql "$daemon_db" "select i.phase, p.decision, r.review_seen from issues i join phases p on p.issue = i.key and p.role = 'reviewer' join pull_requests r on r.issue = i.key where i.key = '$1'" | jq -c '.[0]'
}
# review_round_undecided RECORD: the round is still open, the reviewer has decided nothing, and the
# pull request has seen no deciding review. review_seen is a bigint, which the record carries as a
# string ("0" before any review is seen), so every read of it compares strings.
review_round_undecided() {
  jq -e '.phase == "reviewing" and .decision == null and ((.review_seen // 0) | tostring) == "0"' <<<"${1:-null}" >/dev/null 2>&1
}
# review_round_ended RECORD ID: the round ended approved on review ID
# (a bigint, compared as a string). A different decision does not count.
review_round_ended() {
  jq -e --arg id "$2" 'type == "object" and .phase != "reviewing" and .decision == "approved" and ((.review_seen // 0) | tostring) == $id' <<<"${1:-null}" >/dev/null 2>&1
}
# live_root defines live_root(ROOT) for the reads below: the daemon's own state says ROOT's tree
# is live and does not linger — admission.trees is record.LiveRoots, the very set admission's
# release pass judges a root against (admit's releaseUnslotted). A root outside admission.trees,
# whatever its phase, is not live.
live_root='def live_root(root): (.admission.trees | index(root)) != null; '
# tree_is_live ROOT PHASE...: ROOT's tree is live (live_root) and ROOT stands at one of PHASE...
# A6's generation has no plan rows and stands in admitted. `held` is the phase a held issue
# stands at, whatever phase it was held from.
tree_is_live() {
  local root=$1
  shift
  legion_cmd state --json |
    jq -e --arg root "$root" "$live_root"'live_root($root) and (.issues[$root].phase | IN($ARGS.positional[]))' --args "$@" >/dev/null
}
# default_task_is_live ROOT PHASE POSITION CLAIM STATE verifies both the issue's phase copy
# and the daemon's projection of the default task at this step. A copied phase with no plan
# task cannot pass, and neither can a task of another claim or generation.
default_task_is_live() {
  legion_cmd state --json |
    jq -e --arg root "$1" --arg phase "$2" --argjson position "$3" --arg claim "$4" --arg state "$5" "$live_root"'
      live_root($root) and (.issues[$root] | .generation == 1 and
        (if $state == "held" then .phase == "held" and .heldFrom == $phase else .phase == $phase end) and
        any(.tasks[]?; .id == "default" and .kind == "step" and .phase == $phase and
          .position == $position and .claim == $claim and .state == $state))' >/dev/null
}
# passed_to_controller EVENT REASON: legion state lists a question passed on for REASON whose id or
# reference names EVENT.
passed_to_controller() {
  [ -n "$1" ] || return 1
  legion_cmd state --json | jq -e --arg q "$1" --arg r "$2" 'any(.questionsForController[]?; (((.id // "") + " " + (.ref // "")) | contains($q)) and .reason == $r)' >/dev/null
}
# controller_questions REASON: how many questions `legion state` lists for the controller with
# REASON.
controller_questions() {
  legion_cmd state --json | jq --arg r "$1" '[.questionsForController[]? | select(.reason == $r)] | length'
}
# tree_claims_in CLAIMS TREE STATE...: the listing `legion claims list --json` printed holds at least
# one claim of TREE, and every claim of TREE in it stands in one of STATE..., so nothing of the tree
# started. The claim it must hold is what makes the rest mean anything: jq's `all` over no claims
# is true, so a listing of nothing, or of other trees alone, would pass having examined no claim of
# TREE. A listing that is no listing says nothing of the kind. A21 reads its tree's claims
# suspended, failed or retired: its implementer's claim is failed and its architect's suspended.
tree_claims_in() {
  local claims=$1 tree=$2
  shift 2
  jq -e --arg t "$tree" 'type == "object"
    and any(.claims[]?; .tree == $t)
    and all(.claims[]? | select(.tree == $t); .state | IN($ARGS.positional[]))' --args "$@" <<<"${claims:-null}" >/dev/null 2>&1
}
# tree_claims_parked CLAIMS TREE: every claim of TREE stands suspended or retired (tree_claims_in),
# so nothing of the tree started (A1).
tree_claims_parked() { tree_claims_in "$1" "$2" suspended retired; }
# listed_claim_is CLAIMS TOKEN STATE: the listing `legion claims list --json` printed holds the
# claim TOKEN, standing in STATE (A21: its implementer's claim, failed).
listed_claim_is() {
  jq -e --arg t "$2" --arg st "$3" 'any(.claims[]?; .token == $t and .state == $st)' <<<"${1:-null}" >/dev/null 2>&1
}
# issue_claim_roles CLAIMS ISSUE prints, as one JSON array, the role and state of each claim of
# ISSUE in that listing, `[]` for none and for a listing that is none (A21's note and its FAIL).
issue_claim_roles() {
  local roles
  roles=$(jq -c --arg i "$2" '[.claims[]? | select(.issue == $i) | {role, state}]' <<<"${1:-null}" 2>/dev/null) || roles=
  printf '%s\n' "${roles:-[]}"
}

# ---- what a control sent or placed ------------------------------------------------------------------
# A control row (answer-loop.sh's run_controls) reads PASS when its row's read fails over a message
# of its own with answers removed. A read fails as surely over a listing nobody could read, or one
# that holds nothing, as over the control's own message or placement: a GitHub listing that is
# `null`, an issue's comments missing the comment the control placed, an inbox the run never wrote.
# So a control counts a read's failure only over a listing it read once, found holding what it sent
# or placed there, and handed to that read (answer-loop.sh's control_seen).
#
# listing_fault LISTING ENTRIES [MATCH [VALUE...]] prints what keeps LISTING from showing what a
# control sent or placed, and fails; it prints nothing when LISTING shows every VALUE. LISTING is
# the JSON a read was answered; ENTRIES the jq path of its entries, which yields one array (`.` for
# a list, `.replies` for an ask's or a comment's record); MATCH a jq test of one entry, `value` its
# VALUE (`.id == value`, `(.text // "") | contains(value)`). It prints `no listing at all` for a
# LISTING that is no JSON or whose ENTRIES are no array (`null` where the read failed, an error
# object), `an empty listing` for one of no entries, and for one that lacks a VALUE `a listing of N
# entries holding no VALUE[, no VALUE…]`, each cut to 80 characters. With no VALUE, a listing of any
# entry shows what the read needs: one where the control's own message cannot stand (the asker's
# inbox, which holds replies alone), which must have been read and must hold something.
listing_fault() {
  local listing=$1 entries=$2 match=${3:-true} fault
  shift "$(($# < 3 ? $# : 3))"
  fault=$(jq -R -s -r '(fromjson? // null) as $l
    | (if $l == null then null else (first(($l | '"$entries"')?) // null) end) as $e
    | if ($e | type) != "array" then "no listing at all"
      elif ($e | length) == 0 then "an empty listing"
      else [$ARGS.positional[] as $v | def value: $v; select(any($e[]; ('"$match"')? // false) | not) | $v]
        | if length == 0 then empty
          else "a listing of \($e | length) \(if ($e | length) == 1 then "entry" else "entries" end) holding no \(map(if length > 80 then .[0:79] + "…" else . end) | join(", no "))" end
      end' --args "$@" <<<"$listing" 2>/dev/null) || fault='no listing at all'
  [ -n "$fault" ] || return 0
  printf '%s\n' "$fault"
  return 1
}

# ---- A13: branch against base ------------------------------------------------------------------------
# merge_base_commit ROOT REV prints "<merge base> <rev> <head>": the commit A13's base build is of,
# the merge base of REV and ROOT's checkout, then REV and that checkout's head, each a full commit.
# The head is the working copy's commit under jj and HEAD under git (CI's checkout). A13 asks
# whether the branch answers as its base does. Building a later revision could attribute a change
# in that revision to the branch. REV an ancestor of the head is its own merge base. It fails when
# REV or the head does not resolve, or when the two share no history.
merge_base_commit() {
  local root=$1 rev=$2 commit head base
  if command -v jj >/dev/null && jj -R "$root" root >/dev/null 2>&1; then
    commit=$(jj -R "$root" log -r "$rev" --no-graph -T 'commit_id' 2>/dev/null) &&
      head=$(jj -R "$root" log -r @ --no-graph -T 'commit_id' 2>/dev/null) &&
      base=$(jj -R "$root" log -r "fork_point($commit | $head)" --no-graph -T 'commit_id' 2>/dev/null) || return 1
  else
    commit=$(git -C "$root" rev-parse --verify --quiet "$rev^{commit}") &&
      head=$(git -C "$root" rev-parse --verify --quiet HEAD) &&
      base=$(git -C "$root" merge-base "$commit" "$head") || return 1
  fi
  # One full commit each: a revision naming several commits names no base, and jj answers two
  # histories that share nothing with its root commit, which is no commit of either.
  local full='^[0-9a-f]{40}$'
  [[ $commit =~ $full ]] && [[ $head =~ $full ]] && [[ $base =~ $full ]] || return 1
  [ "$base" != 0000000000000000000000000000000000000000 ] || return 1
  printf '%s %s %s\n' "$base" "$commit" "$head"
}
# a13_probe_age NOW REGISTRY prints the age in milliseconds since the architect's last registration.
# An unavailable timestamp does not measure an age, and a timestamp after NOW cannot come from the snapshot.
a13_probe_age() {
  jq -er --argjson now "$1" '.last_seen | numbers | select(. > 0 and . == floor and . <= $now) | $now - .' \
    <<<"${2:-null}" 2>/dev/null
}
# The listener's session GoneHorizon (internal/session/state.go) and role KeptRoleWindow
# (internal/bus/kept_expiry.go) are both one hour. Allow one sixth of that for switching stacks:
# a 5-minute reaper grace and the next store's 65-second boot wait fit within 10 minutes.
a13_max_age_gap_ms=600000
# a13_probe_ages_match fails with a reason if the probe ages are missing or too far apart.
a13_probe_ages_match() {
  local dir=$evidence/a13 gap
  if ! gap=$(jq -en --slurpfile base "$dir/base/$store/age.ms" --slurpfile branch "$dir/branch/$store/age.ms" '
    [$base, $branch] | map(select(length == 1) | .[0] | numbers | select(. >= 0 and . == floor))
    | select(length == 2) | (.[0] - .[1]) | fabs' 2>/dev/null); then
    printf 'cannot compare probe ages: base or branch did not record a valid age for the architect session\n'
    return 1
  fi
  if ((gap > a13_max_age_gap_ms)); then
    printf 'base and branch probe ages differ by %s ms (maximum %s ms)\n' "$gap" "$a13_max_age_gap_ms"
    return 1
  fi
}
# a13_same FILE [SIDE]: SIDE's and base's FILE for the current store say the same thing — byte for
# byte, but for what each stack minted for its own call, which no two calls can share. SIDE is
# `branch`, the branch with `answers` removed (A13), by default, or `control`, the branch with
# `answers` on (A13's control, whose comparison must fail). A listener's answer
# (send.body, publish.body) mints its envelope's ids — its own and its source's, its dedupe key and
# its trace id — and the time it was issued, and its answer to a role message it keeps for the
# role's next holder names the end of that copy's hour, `kept_until`, the time the stream stored the
# copy plus the hour. Dispatch's delivery records (dispatch-session.json, dispatch-role.json) mint
# the envelope each delivery sent, `envelope_id`. A minted field is compared by whether it is there
# at all: one side that carries it and one that carries none, or null, still differ. The status
# files are compared byte for byte. Both captures must exist and hold bytes before any comparison:
# `cmp` reads two empty files, or two missing ones, as the same, so a probe that captured nothing
# on either stack would pass.
a13_minted_answer='with_entries(if (.key | IN("event_id", "source_event_id", "dedupe_key", "trace_id", "issued_at", "kept_until")) and .value != null then .value = "minted" else . end)'
a13_minted_deliveries='map(with_entries(if .key == "envelope_id" and .value != null then .value = "minted" else . end))'
a13_same() {
  local branch=$evidence/a13/${2:-branch}/$store/$1 base=$evidence/a13/base/$store/$1 minted left right
  [ -s "$branch" ] && [ -s "$base" ] || return 1
  cmp -s "$branch" "$base" && return 0
  case "$1" in
    send.body | publish.body) minted=$a13_minted_answer ;;
    dispatch-session.json | dispatch-role.json) minted=$a13_minted_deliveries ;;
    *) return 1 ;;
  esac
  left=$(jq -S "$minted" "$branch" 2>/dev/null) && right=$(jq -S "$minted" "$base" 2>/dev/null) || return 1
  [ "$left" = "$right" ]
}
# a13_files are the six captures A13 compares, which a13_probe writes under
# $evidence/a13/<label>/<store>/.
a13_files=(send.status send.body publish.status publish.body dispatch-session.json dispatch-role.json)
# a13_differs [SIDE] prints, each followed by a space, the a13_files whose captures of SIDE (branch
# by default) a13_same finds unlike the base commit's.
a13_differs() {
  local file
  for file in "${a13_files[@]}"; do
    a13_same "$file" "${1:-branch}" || printf '%s ' "$file"
  done
}
# a13_captured SIDE: SIDE's probe (a13_probe) and the base commit's both captured every one of the
# six files A13 compares for the current store, each holding bytes. a13_same answers a missing
# capture as a difference, so A13's control, which passes on a difference, reads this first: a
# probe that captured nothing differs from nothing.
a13_captured() {
  local file side
  for side in "$1" base; do
    for file in "${a13_files[@]}"; do
      [ -s "$evidence/a13/$side/$store/$file" ] || return 1
    done
  done
}
