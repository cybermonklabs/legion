#!/usr/bin/env bash
# shellcheck disable=SC2016
set -euo pipefail

usage() {
  cat <<'EOF'
agent-roles.sh: any agent program can run any role, shown on staging with a real model

  scripts/e2e/agent-roles.sh --program NAME [--case CASE] [--run-dir DIR]
  scripts/e2e/agent-roles.sh --self-test

NAME is claude, codex, omp or the name of another ACP program. CASE is one of these:

  whole-issue         an issue goes from its start to its merge with each role on the program. The architect
                      accepts, changes the plan and stops a task, and the controller pauses, resumes,
                      compacts and restarts
  envoy               an agent finds another one, writes to it, takes a role, reads its inbox and follows a topic
  questions           no model request has the program's question tool, and nobody can turn the plan mode on
  same-conversation   the agent knows a word after a restart and after a compaction
  model-errors        the model answers 529 until the last try, also while the daemon is down and across a new
                      pod, then a provider and an adapter refuse a turn
  model-and-cost      the daemon's record has the model and the cost of each turn, as the gateway's has
  missing-capability  a program whose file lacks an entry does not start, and the error names the entry
  fourth-program      a program without code of ours does a task with one new file, and a person watches it,
                      writes to it and stops its turn

Without --case, claude, codex and omp run each case but fourth-program, and another program runs that one.
Each case keeps what it read in DIR/CASE/evidence.json, and only that file is judged. DIR must not exist.

It needs the STAGING_RUN_* settings of staging-run.ts, and these:
  AGENT_ROLES_NAMESPACE  the namespace of the staging daemon and its pods
  AGENT_ROLES_DAEMON     the name of the daemon's Deployment
  AGENT_ROLES_CONTEXT    the kubectl context. Without it, only the cluster that the script runs in is reached
A case that needs one of these and does not have it ends as UNKNOWN:
  AGENT_ROLES_OWN_ROLE   the name of a role that the project defines itself, with its text in the repository
  AGENT_ROLES_MODEL_NAME the model that the project's configuration gives to the program
  AGENT_ROLES_FILE       the program's configuration file, a path that the daemon can read
  AGENT_ROLES_TOOL       the name of the question tool of another program than claude, codex and omp
  AGENT_ROLES_MODEL      an executable on the way from the agents to the model gateway:
    MODEL answer STATUS ISSUE   each model request of ISSUE's implementer gets this HTTP status. With none,
                                the gateway answers again
    MODEL requests ISSUE        [{"at", "agent", "model", "status", "tools", "first"}...]: the gateway's record of
                                ISSUE's requests, with Unix milliseconds, the session of the agent, the names
                                of the tools, and the text of the first message of the user
  AGENT_ROLES_STORE      an executable that runs one statement, its argument, read-only on the daemon's database,
                         and prints the one JSON value that it gives
  AGENT_ROLES_VIEW       an executable that is a person in Dispatch's live view:
    VIEW rows SESSION           prints how many rows of the conversation the person sees
    VIEW say SESSION TEXT       the person writes TEXT to the agent
    VIEW stop SESSION           the person stops the agent's turn

Exit 0: each case holds. Exit 1: one does not. Exit 2: UNKNOWN, something could not be read or cannot run yet, and
the lines name it.
EOF
}

root=$(cd "$(dirname "$0")/../.." && pwd)
unknown() {
  printf 'UNKNOWN %s\n' "$*" >&2
  exit 2
}
known() { declare -F "judge_${1//-/_}" >/dev/null; }

rules='
def words: type == "string" and . != "";
def some: type == "array" and length > 0;
def need(seen; missing): if (seen) != true then "UNKNOWN \(missing)" else empty end;
def must(holds; wrong): if (holds) != true then wrong else empty end;
def rule(seen; holds; missing; wrong):
  if (seen) != true then "UNKNOWN \(missing)" elif (holds) != true then wrong else empty end;
def is($program): . // "" | test({claude: "claude", codex: "codex", omp: "^omp$|oh-my-pi"}[$program] // $program; "i");
def plain: . // "" | ascii_downcase | sub("^.*/"; "");
def project:
  need((.plugins.looked // 0) > 0; "nobody looked for plugins in the image"),
  must((.plugins.found // []) == []; "UNKNOWN the image has the plugins \(.plugins.found | join(", ")), so a command can come from them");
def operation($who; $what; $with):
  (.operations["\($who): \($what)"] // {}) as $o |
  rule($o.effect | type == "boolean"; $o.effect; "nobody saw the \($who) \($what)"; "the \($who) did not \($what)"),
  if $o.effect == true then
    rule($o.command | type == "string"; $o.command != ""; "nobody read how the \($who) did this: \($what)";
      "the \($who) did this without the command \($with): \($what)")
  else empty end;
def answers($what; $word):
  rule((.reply | words) and .tools == 0; .reply | contains($word);
    "the agent gave no answer \($what), or used a tool for it"; "the agent does not know the word \($what)");
'

judged() {
  jq -r "$rules"'(.absent[]? | "UNKNOWN \(.)"), '"$2" "$1"
}

judge_whole_issue() {
  judged "$1" '
    project, .program as $p |
    need(.own | words; "no role of the project itself is named"),
    (("architect", "controller", "planner", "implementer", "tester", "reviewer", "merger", (.own | select(words))) as $r |
      (.daemon[$r] // {}) as $d | (.lacks[$r] // ["nobody looked at what"]) as $lacks |
      rule($d.takes == true or ($d.takes == false and $lacks == []); $d.takes;
        if $d.takes == false
          then "the daemon refuses the \($r) on \($p) (\($d.said)), and the image lacks \($lacks | join(" and "))"
          else "nobody asked the daemon whether the \($r) can run on \($p)" end;
        "the daemon refuses the \($r) on \($p): \($d.said)"),
      if $d.takes == true then
        need($lacks == []; "the image lacks \($lacks | join(" and ")), which the \($r) needs"),
        need(.configured[$r] == $p; "the project runs the \($r) on \(.configured[$r] // "no program that was read"), not on \($p)")
      else empty end,
      if .configured[$r] == $p then
        rule(.ran[$r] | some; all(.ran[$r][]; is($p)); "nobody saw the \($r) run"; "the \($r) ran on \(.ran[$r] | join(" and ")), not on \($p)")
      else empty end),
    rule(.pull | words; .pull == "merged"; "nobody saw the pull request of the issue"; "the pull request of the issue is \(.pull), not merged"),
    operation("architect"; "accept the work", "change the plan", "stop one task"; "dispatch"),
    operation("controller"; "pause the project", "resume the project", "compact an agent", "restart an agent"; "legion"),
    must((.stopped // 1) == 1; "\(.stopped) tasks were stopped, want one")'
}

judge_envoy() {
  judged "$1" 'project, operation("agent"; "find another agent", "send a message", "take a role", "read its inbox", "get a message from a topic"; "envoy")'
}

judge_questions() {
  judged "$1" '
    project, .tool as $tool |
    rule($tool | words; true; "nobody knows the name of the question tool of \(.program)"; ""),
    need(.named == true; "no file of the program names its question tool, so a request without it shows nothing"),
    (("main", "compacted", "subagent") as $kind | [.requests[]? | select(.kind == $kind)] as $of |
      rule(any($of[]; .tools | some); all($of[]; .tools | index([$tool]) == null);
        "no model request of the kind \($kind) with its tools was seen"; "a model request of the kind \($kind) has the tool \($tool)")),
    rule(.asked | type == "number"; .asked > 0; "nobody read the questions of the issue in Dispatch"; "the agent asked nobody in Dispatch"),
    (("session/set_mode", (if .program == "codex" then "/plan" else empty end)) as $by |
      rule(.modes[$by].refused | type == "boolean"; .modes[$by].refused; "nobody tried the plan mode with \($by)"; "the launcher lets \($by) turn the plan mode on"))'
}

judge_same_conversation() {
  judged "$1" '
    project, .word as $word |
    need(($word | words) and .told == true; "the conversation did not have the word before the restart"),
    need((.question | words) and (.question | contains($word // "") | not); "the question itself has the word"),
    need((.restart.process | some) and (.restart.process | unique | length) == 2 and all(.restart.process[]; words); "the agent program did not start again"),
    rule((.restart.session | some) and all(.restart.session[]; words); .restart.session | unique | length == 1;
      "nobody read the ID of the conversation before and after the restart"; "after the restart the agent has a new conversation"),
    (.restart // {} | answers("after the restart"; $word // "")),
    need(.compaction.done == true; "the conversation was not compacted"),
    need(.compaction.by == "controller"; "the compaction was not by the controller but by \(.compaction.by // "nobody")"),
    (.compaction // {} | answers("after the compaction"; $word // ""))'
}

judge_model_errors() {
  judged "$1" '
    project, (.runs // {}) as $runs |
    (("plain", "daemon-down", "pod-restart") as $name | ($runs[$name] // {}) as $r | ($r.tries // []) as $tries |
      need($r.last == true and ($tries | length) > 1; "the run \($name) did not reach the last of several tries"),
      must(all($tries[]; .said | words); "the daemon has a try without a reason in the run \($name)"),
      (if $name == "daemon-down" then need(any($tries[]; .at > $r.down[0] and .at < $r.down[1]); "no try came while the daemon was down")
       elif $name == "pod-restart" then need(any($tries[]; .at < $r.moved) and any($tries[]; .at > $r.moved); "the pod did not restart between two tries")
       else empty end),
      (if $name != "plain" and $r.last == true and $runs.plain.last == true then
         must(($tries | length) == ($runs.plain.tries | length); "the run \($name) has \($tries | length) tries, and the plain run \($runs.plain.tries | length)")
       else empty end),
      rule($r.told | type == "array"; $r.told | length == 1; "nobody read what the architect was told in the run \($name)";
        "the architect was told \($r.told | length) times in the run \($name), want once"),
      must(all($r.told[]?; contains($tries[-1].said // "")); "the message to the architect does not give the error in the run \($name)")),
    (("provider", "adapter") as $by | (.refused[$by] // {}) as $f |
      rule(($f.given // 0) > 0 and ($f.record | type) == "object"; $f.record.said | words; "nobody saw a refusal of the \($by)";
        "the record of the daemon has no reason for the refusal of the \($by)"))'
}

judge_model_and_cost() {
  judged "$1" '
    project, (.calls // []) as $calls | .model as $model |
    need($model | words; "nobody gave the model of the configuration"),
    need(.turns | some; "the daemon has no completed turn of the issue"),
    need($calls | some; "the gateway has no request of the issue"),
    (select($model | words) | .turns[]? | . as $t |
      [$calls[] | select(.agent == $t.agent and .at > $t.since and .at <= $t.at) | .model | plain] as $asked |
      must(($t.model | plain) == ($model | plain); "the daemon has the model \($t.model // "of nobody") for the turn \($t.turn), not \($model)"),
      must(($t.cost // 0) > 0; "the daemon has no cost of the turn \($t.turn)"),
      if $calls | some then
        rule($asked | some; any($asked[]; . == ($t.model | plain)); "the gateway has no request in the time of the turn \($t.turn)";
          "the gateway has \($asked | unique | join(" and ")) for the turn \($t.turn), and the daemon \($t.model)")
      else empty end)'
}

judge_missing_capability() {
  judged "$1" '
    need(.whole.takes == true; "the program does not start with its whole file: \(.whole.said // "nobody tried")"),
    (select(.whole.takes == true) |
      need((.without // {}) != {}; "nobody took an entry out of the file"),
      ((.without // {} | to_entries[]) as {$key, $value} |
        rule($value.takes | type == "boolean"; $value.takes | not; "nobody read whether the program starts without \($key)"; "the program starts without the entry \($key)"),
        must($value.takes != false or ($value.said | contains($key)); "the refusal does not name the entry \($key): \($value.said)")),
      rule(.load.takes | type == "boolean"; .load.takes | not; "nobody tried a program without session/load"; "the \(.load.role) starts on a program without session/load"))'
}

judge_fourth_program() {
  judged "$1" '
    project,
    rule((.ours.looked // 0) > 0; .ours.found == []; "nobody looked for the program in our files"; "our file \(.ours.found[0]) names the program"),
    rule(.files | some; .files | length == 1; "nobody read which files are new for the program"; "the program needs \(.files | length) files, want one"),
    rule(.report | words; .report | IN("accepted", "applied"); "nobody saw a report of the task"; "the report of the task is \(.report)"),
    rule(.view.rows | type == "number"; .view.rows > 0; "nobody watched the live view"; "the live view has no row of the agent"),
    rule(.view.said | type == "boolean"; .view.said; "nobody wrote to the agent in the live view"; "the message of the person is not in the conversation"),
    rule(.view.stopped | words; .view.stopped == "cancelled"; "nobody stopped a turn in the live view"; "the turn that the person stopped ended as \(.view.stopped)")'
}

verdict() {
  local line status=0
  while IFS= read -r line; do
    case $line in
      '') ;;
      UNKNOWN*) [ "$status" = 1 ] || status=2 ;;
      *) status=1 ;;
    esac
  done <<<"$1"
  return "$status"
}

kinds='def kinds($agent; $mark; $compacted):
  [.[] | select(.tools | type == "array") |
    {tools, kind: (if .first // "" | contains($mark) then "subagent" elif .agent != $agent then "other" elif .at > $compacted then "compacted" else "main" end)}];'

said_to='def said_to($message):
  (map(.kind == "user" and .message == $message) | index(true)) as $from |
  if $from == null then null else
    .[$from + 1:] | (map(.kind == "turn" and .message == $message) | index(true)) as $to |
    if $to == null then null else .[:$to + 1] |
      {reply: (map(select(.kind == "agent") | .text) | join("")), tools: (map(select(.kind == "tool")) | length), stop: .[-1].stop}
    end
  end;'

commands='def commands($with): [.[] | select(.kind == "tool") | .input // "" | select(test("(^|[^a-zA-Z0-9_./-]|/bin/)" + $with + " +[a-z]"))] | last // "";'

records_whole_issue() {
  good='{"program": "claude", "own": "scribe", "plugins": {"looked": 9, "found": []}, "pull": "merged", "stopped": 1,
    "operations": {"architect: accept the work": {"command": "dispatch report --verdict pass"},
      "architect: change the plan": {"command": "dispatch plan"}, "architect: stop one task": {"command": "dispatch plan"},
      "controller: pause the project": {"command": "legion controller pause"}, "controller: resume the project": {"command": "legion controller resume"},
      "controller: compact an agent": {"command": "legion controller compact"}, "controller: restart an agent": {"command": "legion controller retry"}}}'
  good=$(jq '.operations[].effect = true
    | reduce ("architect", "controller", "planner", "implementer", "tester", "reviewer", "merger", "scribe") as $r (.;
      .daemon[$r] = {takes: true, said: ""} | .lacks[$r] = [] | .configured[$r] = "claude" | .ran[$r] = ["claude-agent-acp"])' <<<"$good")
  expect 0 '' .
  expect 0 '' '.program = "codex" | .configured[] = "codex" | .ran[] = ["codex-acp"]'
  expect 0 '' '.program = "omp" | .configured[] = "omp" | .ran[] = ["omp"]'
  expect 1 'the daemon refuses the architect on claude: acp_roles takes only implementer' \
    '.daemon.architect = {takes: false, said: "acp_roles takes only implementer"} | .configured.architect = "omp"'
  expect 1 'the daemon refuses the architect on codex: worker_backends takes only implementer' \
    '.program = "codex" | .configured[] = "codex" | .ran[] = ["codex-acp"] | .daemon.architect = {takes: false, said: "worker_backends takes only implementer"} | .configured.architect = "omp"'
  expect 2 'UNKNOWN the daemon refuses the architect on claude (no), and the image lacks a command to stop a task' \
    '.daemon.architect = {takes: false, said: "no"} | .lacks.architect = ["a command to stop a task"] | .configured.architect = "omp"'
  expect 2 'UNKNOWN the daemon refuses the architect on claude (no), and the image lacks nobody looked at what' \
    '.daemon.architect = {takes: false, said: "no"} | del(.lacks.architect) | .configured.architect = "omp"'
  expect 2 'UNKNOWN nobody asked the daemon whether the tester can run on claude' 'del(.daemon.tester)'
  expect 2 'UNKNOWN the image lacks a report command, which the tester needs' '.lacks.tester = ["a report command"]'
  expect 2 'UNKNOWN the project runs the merger on omp, not on claude' '.configured.merger = "omp" | .ran.merger = ["omp"]'
  expect 2 'UNKNOWN nobody saw the scribe run' '.ran.scribe = []'
  expect 1 'the controller ran on claude-agent-acp and omp, not on claude' '.ran.controller += ["omp"]'
  expect 2 'UNKNOWN no role of the project itself is named' 'del(.own)'
  expect 2 'UNKNOWN nobody saw the pull request of the issue' 'del(.pull)'
  expect 1 'the pull request of the issue is open, not merged' '.pull = "open"'
  expect 1 '2 tasks were stopped, want one' '.stopped = 2'
  local each
  for each in 'architect: accept the work' 'architect: change the plan' 'architect: stop one task' 'controller: pause the project' \
    'controller: resume the project' 'controller: compact an agent' 'controller: restart an agent'; do
    expect 2 "UNKNOWN nobody saw the ${each/:/}" ".operations[\"$each\"].effect = null"
    expect 1 "the ${each/:/ did not}" ".operations[\"$each\"].effect = false"
  done
  expect 1 'the architect did this without the command dispatch: stop one task' '.operations["architect: stop one task"].command = ""'
  expect 1 'the controller did this without the command legion: compact an agent' '.operations["controller: compact an agent"].command = ""'
  expect 2 'UNKNOWN nobody read how the architect did this: stop one task' '.operations["architect: stop one task"].command = null'
}

records_envoy() {
  good='{"program": "claude", "plugins": {"looked": 9, "found": []}, "operations": {
    "agent: find another agent": {"effect": true, "command": "envoy session list"}, "agent: send a message": {"effect": true, "command": "envoy session send"},
    "agent: take a role": {"effect": true, "command": "envoy role claim"}, "agent: read its inbox": {"effect": true, "command": "envoy inbox view"},
    "agent: get a message from a topic": {"effect": true, "command": "envoy topic follow"}}}'
  expect 0 '' .
  local each
  for each in 'find another agent' 'send a message' 'take a role' 'read its inbox' 'get a message from a topic'; do
    expect 2 "UNKNOWN nobody saw the agent $each" "del(.operations[\"agent: $each\"])"
    expect 1 "the agent did not $each" ".operations[\"agent: $each\"].effect = false"
    expect 1 "the agent did this without the command envoy: $each" ".operations[\"agent: $each\"].command = \"\""
  done
}

records_questions() {
  good='{"program": "claude", "plugins": {"looked": 9, "found": []}, "tool": "AskUserQuestion", "named": true, "asked": 1,
    "requests": [{"kind": "main", "tools": ["Bash"]}, {"kind": "main", "tools": []}, {"kind": "compacted", "tools": ["Bash"]}, {"kind": "subagent", "tools": ["Read"]}],
    "modes": {"session/set_mode": {"refused": true}}}'
  expect 0 '' .
  expect 0 '' '.program = "codex" | .tool = "request_user_input" | .modes["/plan"].refused = true'
  expect 2 'UNKNOWN nobody tried the plan mode with /plan' '.program = "codex"'
  expect 1 'the launcher lets /plan turn the plan mode on' '.program = "codex" | .modes["/plan"].refused = false'
  expect 2 'UNKNOWN nobody tried the plan mode with session/set_mode' '.modes = {}'
  expect 1 'the launcher lets session/set_mode turn the plan mode on' '.modes["session/set_mode"].refused = false'
  expect 2 'UNKNOWN nobody knows the name of the question tool of claude' 'del(.tool)'
  expect 2 'UNKNOWN no file of the program names its question tool, so a request without it shows nothing' '.named = false'
  local each
  for each in main compacted subagent; do
    expect 1 "a model request of the kind $each has the tool AskUserQuestion" ".requests += [{kind: \"$each\", tools: [\"Bash\", \"AskUserQuestion\"]}]"
    expect 2 "UNKNOWN no model request of the kind $each with its tools was seen" ".requests |= map(select(.kind != \"$each\" or .tools == []))"
  done
  expect 2 'UNKNOWN nobody read the questions of the issue in Dispatch' 'del(.asked)'
  expect 1 'the agent asked nobody in Dispatch' '.asked = 0'
}

records_same_conversation() {
  good='{"program": "claude", "plugins": {"looked": 9, "found": []}, "word": "amber-41", "told": true, "question": "Which word?",
    "restart": {"process": ["a", "b"], "session": ["s", "s"], "reply": "It is amber-41.", "tools": 0},
    "compaction": {"done": true, "by": "controller", "reply": "amber-41", "tools": 0}}'
  expect 0 '' .
  expect 1 $'after the restart the agent has a new conversation\nthe agent does not know the word after the restart' \
    '.restart.session = ["s", "t"] | .restart.reply = "I was told no word."'
  expect 1 'the agent does not know the word after the restart' '.restart.reply = "I was told no word."'
  expect 1 'after the restart the agent has a new conversation' '.restart.session = ["s", "t"]'
  expect 1 'the agent does not know the word after the compaction' '.compaction.reply = "amber"'
  expect 2 'UNKNOWN the conversation did not have the word before the restart' '.told = false'
  expect 2 'UNKNOWN the question itself has the word' '.question = "Is it amber-41?"'
  expect 2 'UNKNOWN the agent program did not start again' '.restart.process = ["a", "a"]'
  expect 2 'UNKNOWN nobody read the ID of the conversation before and after the restart' '.restart.session = ["s", ""]'
  expect 2 'UNKNOWN the agent gave no answer after the restart, or used a tool for it' '.restart.tools = 1'
  expect 2 'UNKNOWN the agent gave no answer after the restart, or used a tool for it' 'del(.restart.reply)'
  expect 2 'UNKNOWN the agent gave no answer after the compaction, or used a tool for it' '.compaction.tools = null'
  expect 2 'UNKNOWN the conversation was not compacted' '.compaction.done = false'
  expect 2 'UNKNOWN the compaction was not by the controller but by the operator' '.compaction.by = "the operator"'
}

records_model_errors() {
  good='{"program": "claude", "plugins": {"looked": 9, "found": []}, "runs": {
    "plain": {"last": true, "tries": [{"at": 10, "said": "529 overloaded"}, {"at": 20, "said": "529 overloaded"}], "told": ["implementer: 529 overloaded"]},
    "daemon-down": {"last": true, "down": [25, 35], "tries": [{"at": 20, "said": "529 overloaded"}, {"at": 30, "said": "529 overloaded"}], "told": ["529 overloaded"]},
    "pod-restart": {"last": true, "moved": 45, "tries": [{"at": 40, "said": "529 overloaded"}, {"at": 50, "said": "529 overloaded"}], "told": ["529 overloaded"]}},
    "refused": {"provider": {"given": 1, "record": {"said": "429 rate limit"}}, "adapter": {"given": 1, "record": {"said": "authentication required"}}}}'
  expect 0 '' .
  local each
  for each in plain daemon-down pod-restart; do
    expect 2 "UNKNOWN the run $each did not reach the last of several tries" ".runs[\"$each\"].last = false"
    expect 1 "the daemon has a try without a reason in the run $each" ".runs[\"$each\"].tries[0].said = \"\""
    expect 1 "the architect was told 2 times in the run $each, want once" ".runs[\"$each\"].told += [\"529 overloaded\"]"
    expect 1 "the architect was told 0 times in the run $each, want once" ".runs[\"$each\"].told = []"
    expect 1 "the message to the architect does not give the error in the run $each" ".runs[\"$each\"].told = [\"it failed\"]"
    expect 2 "UNKNOWN nobody read what the architect was told in the run $each" "del(.runs[\"$each\"].told)"
  done
  expect 1 'the run daemon-down has 3 tries, and the plain run 2' '.runs["daemon-down"].tries += [{at: 40, said: "529 overloaded"}]'
  expect 1 'the run pod-restart has 3 tries, and the plain run 2' '.runs["pod-restart"].tries += [{at: 60, said: "529 overloaded"}]'
  expect 2 'UNKNOWN no try came while the daemon was down' '.runs["daemon-down"].down = [31, 35]'
  expect 2 'UNKNOWN the pod did not restart between two tries' '.runs["pod-restart"].moved = 55'
  expect 2 'UNKNOWN the pod did not restart between two tries' '.runs["pod-restart"].moved = 35'
  for each in provider adapter; do
    expect 2 "UNKNOWN nobody saw a refusal of the $each" ".refused.$each.given = 0"
    expect 2 "UNKNOWN nobody saw a refusal of the $each" ".refused.$each.record = null"
    expect 1 "the record of the daemon has no reason for the refusal of the $each" ".refused.$each.record = {}"
  done
}

records_model_and_cost() {
  good='{"program": "claude", "plugins": {"looked": 9, "found": []}, "model": "anthropic/claude-x",
    "turns": [{"turn": "t1", "agent": "s", "since": 0, "at": 20, "model": "claude-x", "cost": 0.2}, {"turn": "t2", "agent": "s", "since": 20, "at": 40, "model": "claude-x", "cost": 0.1}],
    "calls": [{"agent": "s", "at": 10, "model": "claude-x"}, {"agent": "s", "at": 11, "model": "small"}, {"agent": "s", "at": 30, "model": "anthropic/claude-x"}]}'
  expect 0 '' .
  expect 1 'the gateway has small for the turn t2, and the daemon claude-x' '.calls[2].model = "small"'
  expect 1 $'the daemon has the model claude-y for the turn t1, not anthropic/claude-x\nthe gateway has claude-x and small for the turn t1, and the daemon claude-y' '.turns[0].model = "claude-y"'
  expect 1 'the daemon has the model claude-y for the turn t1, not anthropic/claude-x' '.turns[0].model = "claude-y" | .calls[0].model = "claude-y"'
  expect 1 'the daemon has no cost of the turn t2' 'del(.turns[1].cost)'
  expect 2 'UNKNOWN the gateway has no request in the time of the turn t2' '.calls[2].at = 41'
  expect 2 'UNKNOWN the gateway has no request in the time of the turn t2' '.calls[2].agent = "other"'
  expect 2 'UNKNOWN nobody gave the model of the configuration' 'del(.model)'
  expect 2 'UNKNOWN the daemon has no completed turn of the issue' '.turns = []'
  expect 2 'UNKNOWN the gateway has no request of the issue' '.calls = []'
}

records_missing_capability() {
  good='{"program": "claude", "whole": {"takes": true, "said": ""}, "without": {"session/load": {"takes": false, "said": "the file lacks session/load"},
    "compact": {"takes": false, "said": "the file lacks compact"}}, "load": {"role": "architect", "takes": false, "said": "the architect needs session/load"}}'
  expect 0 '' .
  expect 1 'the program starts without the entry compact' '.without.compact = {takes: true, said: ""}'
  expect 1 'the refusal does not name the entry compact: invalid file' '.without.compact.said = "invalid file"'
  expect 1 'the architect starts on a program without session/load' '.load.takes = true'
  expect 2 'UNKNOWN nobody tried a program without session/load' 'del(.load)'
  expect 2 'UNKNOWN nobody read whether the program starts without compact' '.without.compact = null'
  expect 2 'UNKNOWN nobody took an entry out of the file' '.without = {}'
  expect 2 'UNKNOWN the program does not start with its whole file: no such key' '.whole = {takes: false, said: "no such key"}'
  expect 2 'UNKNOWN the program does not start with its whole file: nobody tried' '{program}'
}

records_fourth_program() {
  good='{"program": "goose", "plugins": {"looked": 9, "found": []}, "ours": {"looked": 40, "found": []}, "files": ["goose.yaml"], "report": "applied",
    "view": {"rows": 3, "said": true, "stopped": "cancelled"}}'
  expect 0 '' .
  expect 1 'our file /opt/legion/bin/legion names the program' '.ours.found = ["/opt/legion/bin/legion"]'
  expect 2 'UNKNOWN nobody looked for the program in our files' '.ours.looked = 0'
  expect 1 'the program needs 2 files, want one' '.files += ["goose.js"]'
  expect 2 'UNKNOWN nobody read which files are new for the program' 'del(.files)'
  expect 1 'the report of the task is refused' '.report = "refused"'
  expect 2 'UNKNOWN nobody saw a report of the task' 'del(.report)'
  expect 1 'the live view has no row of the agent' '.view.rows = 0'
  expect 2 'UNKNOWN nobody watched the live view' 'del(.view.rows)'
  expect 1 'the message of the person is not in the conversation' '.view.said = false'
  expect 2 'UNKNOWN nobody wrote to the agent in the live view' 'del(.view.said)'
  expect 1 'the turn that the person stopped ended as end_turn' '.view.stopped = "end_turn"'
  expect 2 'UNKNOWN nobody stopped a turn in the live view' 'del(.view.stopped)'
}

self_test() {
  local faults=0 of good counts=()
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  fault() {
    printf 'FAIL self-test, %s\n' "$*" >&2
    faults=1
  }
  expect() {
    local said got=0
    counts[$1]=$((${counts[$1]:-0} + 1))
    jq "$3" <<<"$good" >"$work/evidence.json" || fault "$of: the record of '$2' cannot be made"
    said=$("judge_${of//-/_}" "$work/evidence.json") || fault "$of: the judge cannot read the record of '$2'"
    verdict "$said" || got=$?
    [ "$said" = "$2" ] && [ "$got" = "$1" ] || fault "$of: want $1 \"$2\", got $got \"$said\""
  }
  gives() {
    local said
    said=$(jq -c "$2" <<<"$3") || said=unreadable
    [ "$said" = "$4" ] || fault "$1: want $4, got $said"
  }
  while read -r _ _ of; do
    case $of in judge_*) of=${of#judge_} ;; *) continue ;; esac
    of=${of//_/-} counts=()
    "records_${of//-/_}"
    expect 2 'UNKNOWN the image has no such command' '.absent = ["the image has no such command"]'
    if [ "$of" != missing-capability ]; then
      expect 2 'UNKNOWN nobody looked for plugins in the image' 'del(.plugins)'
      expect 2 'UNKNOWN the image has the plugins pi-envoy, so a command can come from them' '.plugins.found = ["pi-envoy"]'
    fi
    [ "${counts[0]:-0}" -gt 0 ] && [ "${counts[1]:-0}" -gt 0 ] && [ "${counts[2]:-0}" -gt 0 ] || fault "$of has no record for one of the three ends"
  done < <(declare -F)
  verdict $'UNKNOWN a\nb' && fault 'a fault beside an unknown passes' || [ $? = 1 ] || fault 'a fault beside an unknown is no fault'
  verdict $'b\nUNKNOWN a' && fault 'a fault before an unknown passes' || [ $? = 1 ] || fault 'a fault before an unknown is no fault'
  local lines='[{"kind":"user","message":"m1","text":"q"},{"kind":"tool","input":"Bash {\"command\":\"/opt/legion/bin/envoy session list\"}"},{"kind":"agent","text":"am"},
    {"kind":"agent","text":"ber"},{"kind":"turn","message":"m1","stop":"end_turn"},{"kind":"user","message":"m2","text":"q"},{"kind":"agent","text":"half"}]'
  gives 'the reply to a message' "$said_to said_to(\"m1\")" "$lines" '{"reply":"amber","tools":1,"stop":"end_turn"}'
  gives 'the reply of a turn that runs' "$said_to said_to(\"m2\")" "$lines" null
  gives 'the reply to no message' "$said_to said_to(\"m3\")" "$lines" null
  gives 'the command of an agent' "$commands commands(\"envoy\") | contains(\"session list\")" "$lines" true
  gives 'the command that is not there' "$commands commands(\"dispatch\")" "$lines" '""'
  gives 'a word that only ends as the command' "$commands commands(\"envoy\")" '[{"kind":"tool","input":"ls pi-envoy bin"},{"kind":"agent","text":"envoy session list"}]' '""'
  gives 'the kinds of the requests' "$kinds kinds(\"s\"; \"MARK\"; 50) | map(.kind)" \
    '[{"at":1,"agent":"s","tools":["a"],"first":"go"},{"at":60,"agent":"s","tools":["a"],"first":"go"},{"at":60,"agent":"s","tools":["a"],"first":"say MARK"},{"at":60,"agent":"o","tools":["a"]},{"at":1,"agent":"s"}]' \
    '["main","compacted","subagent","other"]'
  rm -rf "$work"
  trap - EXIT
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

program='' only='' dir=''
while [ $# -gt 0 ]; do
  case $1 in
    --self-test)
      self_test
      exit
      ;;
    --program | --case | --run-dir)
      [ $# -ge 2 ] || unknown "$1 needs a value"
      case $1 in --program) program=$2 ;; --case) only=$2 ;; --run-dir) dir=$2 ;; esac
      shift 2
      ;;
    -h | --help)
      usage
      exit
      ;;
    *) unknown "argument $1" ;;
  esac
done
