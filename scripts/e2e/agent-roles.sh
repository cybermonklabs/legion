#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2030,SC2031,SC2329
set -euo pipefail

usage() {
  cat <<'EOF'
agent-roles.sh: any agent program can run any role, shown on staging with a real model

  scripts/e2e/agent-roles.sh --program NAME [--case CASE] [--run-dir DIR]
  scripts/e2e/agent-roles.sh --case role-mail --run RUN [--program NAME] [--run-dir DIR]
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
  role-mail           the role of an agent moves to its newest session, the messages of a role keep their order,
                      and a new conversation gets the messages to its role, also those from the time between two
                      conversations and those after a pod that ended from outside
  fourth-program      a program without code of ours does a task with one new file, and a person watches it,
                      writes to it and stops its turn

Without --case, claude, codex and omp run each case but fourth-program, and another program runs that one.
Each case keeps what it read in DIR/CASE/evidence.json, and only that file is judged. DIR must not exist.

Without --run, role-mail does each RUN but moved. alone gives the implementer a new conversation by an order of Legion,
because no agent program opens a new session at a typed /clear, and writes to its role while no session has it. moved
gives it a new conversation too, while another session claims its role each second. That session gets the role, because
nobody has it for some seconds, so moved runs only when --run names it. dead ends the implementer's pod from outside, so that nobody
stops its session at Envoy, has Legion give it a new conversation, and writes to its role before the first turn of
that conversation ends. alone and dead share one issue when both run. replaced, deferred, refused, window and later
are the runs of TestRoleMail in packages/envoy/internal/beside: envoy-agent, Envoy's listener and the NATS server are
real there, and the launcher is a stand-in. They need Go, and no program and none of the settings below.

It needs the STAGING_RUN_* settings of staging-run.ts, and these:
  AGENT_ROLES_NAMESPACE  the namespace of the staging daemon and its pods
  AGENT_ROLES_DAEMON     the name of the daemon's Deployment
  AGENT_ROLES_DISPATCH_URL  the address that the configuration of the daemon has for that Dispatch. Without it,
                         STAGING_RUN_DISPATCH_URL
  AGENT_ROLES_CONTEXT    the kubectl context. Without it, only the cluster that the script runs in is reached
It changes nothing before the configuration of that daemon names the Dispatch and the project of the STAGING_RUN_*
settings, and that Dispatch has an address of staging. On a copy of the system (STAGING_RUN_TARGET=scratch) Dispatch
must be on this machine, and the daemon must name the project alone: it reaches the same Dispatch by another address.
A case that needs one of these and does not have it ends as UNKNOWN:
  AGENT_ROLES_OWN_ROLE   the name of a role that the project defines itself, with its text in the repository. The
                         type in that text says which program runs it: the role runs on the program of Legion's role of that type
  AGENT_ROLES_MODEL_NAME the model that the project's configuration gives to the program
  AGENT_ROLES_FILE       the program's configuration file, a path that the daemon can read
  AGENT_ROLES_TOOL       the name of the question tool of another program than claude, codex and omp
  AGENT_ROLES_AGENT_NAME the name that such a program gives itself on ACP. Without it, NAME
  AGENT_ROLES_MODEL      an executable on the way from the agents to the model gateway:
    MODEL answer STATUS ISSUE AGENT  each model request of the session AGENT, which is ISSUE's implementer, gets
                                this HTTP status. With none, the gateway answers again
    MODEL requests ISSUE        [{"at", "agent", "model", "status", "tools", "first"}...]: the gateway's record of
                                ISSUE's requests, with Unix milliseconds, the session of the agent, the names
                                of the tools, and the text of the first message of the user
  AGENT_ROLES_VIEW       an executable that is a person in Dispatch's live view:
    VIEW rows SESSION           prints how many rows of the conversation the person sees
    VIEW say SESSION TEXT       the person writes TEXT to the agent
    VIEW stop SESSION           the person stops the agent's turn
  AGENT_ROLES_ENVOY_URL  the address of Envoy's listener, and AGENT_ROLES_ENVOY_TOKEN_FILE, the file with its API
                         token. role-mail claims the role with them as another session

Exit 0: each case holds. Exit 1: one does not. Exit 2: UNKNOWN, something could not be read or cannot run yet, and
the lines name it.
EOF
}

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=scripts/e2e/lib/agent-target.sh
. "$root/scripts/e2e/lib/agent-target.sh"
unknown() {
  printf 'UNKNOWN %s\n' "$*" >&2
  exit 2
}
known() { declare -F "judge_${1//-/_}" >/dev/null; }

rules='
def words: type == "string" and . != "";
def some: type == "array" and length > 0;
def two: type == "array" and length == 2 and all(.[]; words);
def need(seen; missing): if (seen) != true then "UNKNOWN \(missing)" else empty end;
def must(holds; wrong): if (holds) != true then wrong else empty end;
def says($reason): "\(.code // "") \(.said // "")" | test($reason; "i");
def rule(seen; holds; missing; wrong):
  if (seen) != true then "UNKNOWN \(missing)" elif (holds) != true then wrong else empty end;
def is($name): . == ({claude: "@agentclientprotocol/claude-agent-acp", codex: "@agentclientprotocol/codex-acp"}[$name] // $name);
def plain: . // "" | ascii_downcase | sub("^.*/"; "");
def project:
  need((.plugins.looked // 0) > 0 and (.plugins.found | type) == "array"; "nobody looked for plugins in the image"),
  must((.plugins.found // []) == []; "UNKNOWN the image has the plugins \(.plugins.found | join(", ")), so a command can come from them");
def one_agent:
  project, (.name // .program) as $name |
  rule(.runs_on | words; .runs_on | is($name); "nobody read which program the agent runs"; "UNKNOWN the agent runs \(.runs_on), not \($name)");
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
  local filter=$rules'def judge: (.absent[]? | "UNKNOWN \(.)"), ('$2'); '
  if [ "$1" = --filter ]; then printf '%s' "$filter"; else [ -s "$1" ] && jq -r "$filter judge" "$1"; fi
}

judge_whole_issue() {
  judged "$1" '
    project, .program as $p | (.name // $p) as $name |
    need(.own | words; "no role of the project itself is named"),
    must(.own | IN("architect", "controller", "planner", "implementer", "tester", "reviewer", "merger") | not;
      "UNKNOWN the \(.own) is a role of Legion, not one of the project itself"),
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
        rule(.ran[$r] | some; all(.ran[$r][]; is($name)); "nobody saw the \($r) run"; "the \($r) ran on \(.ran[$r] | join(" and ")), not on \($p)"),
        (select($r | IN("architect", "controller") | not) | (.work[$r] // {}) as $w |
          rule($w.status | words; $w.status | IN("accepted", "applied"); "nobody saw a report of the \($r)"; "the report of the \($r) is \($w.status)"),
          need($w.given == true; "nobody saw the text of the task in the conversation of the \($r) that reported it"),
          rule($w.command | type == "string"; $w.command != ""; "nobody read how the \($r) reported its task";
            "the \($r) reported its task without the command dispatch"))
      else empty end),
    rule(.pull | words; .pull == "merged"; "nobody saw the pull request of the issue"; "the pull request of the issue is \(.pull), not merged"),
    operation("architect"; "accept the work", "change the plan", "stop one task"; "dispatch"),
    operation("controller"; "pause the project", "resume the project", "compact an agent", "restart an agent"; "legion"),
    rule(.stopped | type == "number"; .stopped == 1; "nobody counted the tasks that were stopped"; "\(.stopped) tasks were stopped, want one")'
}

judge_envoy() {
  judged "$1" 'one_agent, operation("agent"; "find another agent", "send a message", "take a role", "read its inbox", "get a message from a topic"; "envoy")'
}

judge_questions() {
  judged "$1" '
    one_agent, .tool as $tool |
    need($tool | words; "nobody knows the name of the question tool of \(.program)"),
    need(.named == true; "no file of the program names its question tool, so a request without it shows nothing"),
    need(all(.requests[]?; .tools | type == "array"); "the gateway has requests without the list of their tools"),
    (("main", "compacted", "subagent") as $kind | [.requests[]? | select(.kind == $kind)] as $of |
      rule(any($of[]; .tools | some); all($of[]; .tools // [] | index([$tool]) == null);
        "no model request of the kind \($kind) with its tools was seen"; "a model request of the kind \($kind) has the tool \($tool)")),
    need(all(.requests[]? | select(.kind == "other"); .tools // [] | index([$tool]) == null);
      "a model request that names another agent of the issue, or none, has the tool \($tool)"),
    rule(.asked | type == "number"; .asked > 0; "nobody read the questions of the agent in Dispatch"; "the agent asked nobody in Dispatch"),
    (("session/set_mode", (if .program == "codex" then "/plan" else empty end)) as $by |
      (.modes[$by] // {}) as $answer |
      ($answer.error // {} | (.code == -32600 and .data.reason == "plan_mode") or ($by != "/plan" and .code == -32601)) as $refused |
      rule($refused or $answer.result != null; $refused;
        if $answer.error then "the answer to \($by) is no refusal of the plan mode: \($answer.error | tojson)" else "nobody tried the plan mode with \($by)" end;
        "the launcher lets \($by) turn the plan mode on"))'
}

judge_same_conversation() {
  judged "$1" '
    one_agent, .word as $word |
    need(($word | words) and .told == true; "the conversation did not have the word before the restart"),
    need((.question | words) and (.question | contains($word // "") | not); "the question itself has the word"),
    need(.restart.process | two and .[0] != .[1]; "the agent program did not start again"),
    rule(.restart.session | two; .restart.session[0] == .restart.session[1];
      "nobody read the ID of the conversation before and after the restart"; "after the restart the agent has a new conversation"),
    (.restart // {} | answers("after the restart"; $word // "")),
    need(.compaction.done == true; "the conversation was not compacted"),
    need(.compaction.by == "controller"; "the compaction was not by the controller but by \(.compaction.by // "nobody")"),
    (.compaction // {} | answers("after the compaction"; $word // ""))'
}

judge_model_errors() {
  judged "$1" '
    one_agent, (.runs // {}) as $runs |
    (("plain", "daemon-down", "pod-restart") as $name | ($runs[$name] // {}) as $r | ($r.tries // []) as $tries |
      need($r.last == true and ($tries | length) > 1; "the run \($name) did not reach the last of several tries"),
      must(all($tries[]; .said | words); "the daemon has a try without a reason in the run \($name)"),
      need(all($tries | to_entries[]; . as {$key, $value} | (if $key == 0 then $r.since // infinite else $tries[$key - 1].at end) as $from |
          any($r.given[]?; .agent == $value.agent and .at > $from and .at <= $value.at)); "the gateway has no answer 529 to the agent for a try of the run \($name)"),
      need(all($tries[]; (.said | words | not) or says("529|overload")); "a try of the run \($name) failed for another reason than the status 529"),
      (if $name == "daemon-down" then need(any($tries[]; .at > $r.down[0] and .at < $r.down[1]); "no try came while the daemon was down")
       elif $name == "pod-restart" then need(any($tries[]; .at < $r.moved) and any($tries[]; .at > $r.moved); "the pod did not restart between two tries")
       else empty end),
      (if $name != "plain" and $r.last == true and $runs.plain.last == true then
         must(($tries | length) == ($runs.plain.tries | length); "the run \($name) has \($tries | length) tries, and the plain run \($runs.plain.tries | length)")
       else empty end),
      # An architect that starts the task again gets one more message, about the new launch.
      ([$r.told[]? | [scan("attempt [0-9a-f-]+, launch [0-9]+")][0] // ""] | group_by(.) | map(length)) as $each |
      rule($r.told | type == "array"; $each != [] and all($each[]; . == 1); "nobody read what the architect was told in the run \($name)";
        "the architect was told \($each | max // 0) times in the run \($name), want once"),
      must(all($r.told[]?; contains($tries[-1].said // "")); "the message to the architect does not give the error in the run \($name)")),
    (("provider", "adapter") as $by | (.refused[$by] // {}) as $f |
      rule(($f.given // 0) > 0 and ($f.record | type) == "object"; $f.record.said | words; "nobody saw a refusal of the \($by)";
        "the record of the daemon has no reason for the refusal of the \($by)")),
    need(.refused.provider.record.said == null or (.refused.provider.record | says("429|rate.?limit")); "the first turn was refused for another reason than the status 429"),
    need(.refused.adapter.record.said == null or (.refused.adapter.record | says("^-[0-9]+ |authentication required")); "the provider and not the adapter refused the second turn")'
}

judge_model_and_cost() {
  judged "$1" '
    one_agent, (.calls // []) as $calls | .model as $model |
    need($model | words; "nobody gave the model of the configuration"),
    need($calls | some; "the gateway has no request of the issue"),
    need(.turns | type == "array"; "nobody read the turns that the daemon has"),
    (select(.turns | type == "array") | (.ended // {}) as $ended | ([.turns[] | select(.agent == $ended.agent)] | length) as $known |
      rule(($ended.turns // 0) > 1; $known >= $ended.turns; "nobody counted the two turns that the case asks for in the conversation";
        "the daemon has \($known) of the \($ended.turns) turns of the conversation")),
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
      rule(.load.takes | type == "boolean"; .load.takes | not; "nobody tried a program without session/load"; "the \(.load.role) starts on a program without session/load"),
      must(.load.takes != false or (.load.said // "" | test("session/load|session_load|loadSession")); "the refusal of the \(.load.role) does not name session/load: \(.load.said)"))'
}

judge_role_mail() {
  judged "$1" '
    need(.runs | some; "nobody asked for a run"),
    (select(any(.runs[]?; IN("alone", "moved", "dead"))) | one_agent),
    (.runs[]? as $run |
      if $run == "alone" then
        (.alone // {}) as $alone | ($alone.sessions // []) as $sessions |
        first(
          need($sessions | two and .[0] != .[1]; "nobody saw a new conversation of the agent"),
          need($alone.ended | type == "number"; "nobody saw the old session end"),
          need($alone.sent | type == "number"; "nobody sent a message to the role"),
          need($alone.before | type == "string" and . != $sessions[1]; "the message was not sent before the new session had the role"),
          rule($alone.at != null or ($alone.until // $alone.opened) - $alone.opened > 120000; $alone.at != null;
            "nobody looked long enough for the message in the new conversation";
            "the new conversation did not get the message that came to its role while the agent moved"),
          rule($alone.holder | type == "string"; $alone.holder == $sessions[1]; "nobody read who has the role at the end";
            "at the end the role is with \($alone.holder | if . == "" then "nobody" else . end), not with the newest session of the agent"))
      elif $run == "moved" then
        (.moved.sessions // []) as $sessions | (.moved.claims // []) as $claims |
        need($sessions | two and .[0] != .[1]; "nobody saw a new conversation of the agent"),
        need($claims | some and all(.[]; .status == 200 or .status == 409); "a claim of the other session had no answer"),
        need($claims[0].holder == $sessions[0]; "the agent did not have the role before its new conversation"),
        need(.moved.ended | type == "number"; "nobody saw the old session end"),
        need(.moved.ended as $ended | any($claims[]; .at > $ended and (.holder | type == "string" and . != $sessions[1])); "the other session did not claim the role between the two sessions of the agent"),
        must(all($claims[]; .status != 200); "the other session got the role while the agent moved"),
        need([range(1; $claims | length) as $n | $claims[$n].at - $claims[$n - 1].at] | max // 0 | . < 5000; "the other session did not claim the role each second"),
        rule($claims[-1].holder | type == "string"; $claims[-1].holder == $sessions[1]; "nobody read who has the role at the end";
          "at the end the role is with \($claims[-1].holder | if . == "" then "nobody" else . end), not with the newest session of the agent")
      elif $run == "dead" then
        (.dead // {}) as $dead | ($dead.sessions // []) as $sessions |
        first(
          need($dead.outside == true; "the daemon did not see the pod of the agent end from outside"),
          need($sessions | two and .[0] != .[1]; "nobody saw a new conversation of the agent after its pod ended"),
          need($dead.pods | two and .[0] != .[1]; "the agent did not start in a new pod"),
          need($dead.sent | type == "number"; "nobody sent a message to the role"),
          need($dead.registered | type == "string"; "nobody read the registration of the old session"),
          need($dead.registered | IN("live", "unresponsive"); "the old session was not registered when the message was sent, so its role did not stay with a dead session"),
          rule($dead.at != null or ($dead.until // $dead.sent) - $dead.sent > 120000; $dead.at != null and $dead.at - $dead.sent <= 120000;
            "nobody looked long enough for the message in the new conversation";
            "the new conversation \(if $dead.at == null then "did not get the message of its role in \(($dead.until - $dead.sent) / 1000 | floor) s"
              else "got the message of its role \(($dead.at - $dead.sent) / 1000 | floor) s after it was sent" end); the role was with \($dead.holder |
              if . == $sessions[0] then "the old session" elif . == $sessions[1] then "the new session" elif . == "" or . == null then "nobody" else . end) when it was sent"))
      else
        rule(.tests[$run] | IN("pass", "fail"); .tests[$run] == "pass"; "the test TestRoleMail/\($run) did not run to its end"; "the test TestRoleMail/\($run) failed"),
        if .tests[$run] == "pass" then
          rule(.go | type == "number"; .go == 0; "nobody read how go test ended"; "go test ended with \(.go), and TestRoleMail/\($run) passed")
        else empty end
      end)'
}

judge_fourth_program() {
  judged "$1" '
    one_agent,
    rule((.ours.looked // 0) > 0; .ours.found == []; "nobody looked for the program in our files"; "our file \(.ours.found[0]) names the program"),
    need(.file.without.takes == false; "the daemon does not refuse the program without its configuration file, so the file shows nothing: \(.file.without.said // "nobody tried")"),
    need(.file.installed == true; "the daemon does not run the program with this configuration file, so the run shows nothing for it"),
    rule(.file.with.takes | type == "boolean"; .file.with.takes; "nobody gave the daemon the configuration file"; "the daemon refuses the program with its configuration file: \(.file.with.said)"),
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

asks='def asked($agent): [.asks[]? | select($agent != "" and .author.id == $agent)] | length;'

stopped='def stopped: [.tasks[]? | select(.cancelled == true)];
def stopped($key): any(stopped[]; .key | . == $key or endswith("/" + $key));'

messages='def sent($who; $word): any(.[]; .kind == "user" and .who == $who and (.text | contains($word) and (test("(^|\n)dispatch: ") | not)));
def aimed($with; $word; $target): [.[] | select(.done == true) | .runs[]? | select(startswith($with + " "))] |
  def to: [splits(" +")][:4] | if any(.[]; startswith("-")) then null else .[3] end;
  any(.[]; to == $target) and all(.[]; (contains($word) | not) or to == $target);'

# A compacted conversation begins with a summary, which can name the word of the subagent.
kinds='def kinds($agent; $mark; $compacted):
  [.[] |
    {tools, kind: (if .agent == $agent and .at > $compacted then "compacted" elif .first // "" | contains($mark) then "subagent" elif .agent != $agent then "other" else "main" end)}];'

said_to='def said_to($message):
  (map(.kind == "user" and .message == $message) | index(true)) as $from |
  if $from == null then null else
    .[$from + 1:] | (map(.kind == "turn") | index(true)) as $to |
    if $to == null then null else .[:$to + 1] |
      {reply: (map(select(.kind == "agent") | .text) | join("")), tools: (map(select(.kind == "tool")) | length), stop: .[-1].stop}
    end
  end;'

work='def last_report($r): [.attempts[]? | select(.definition.role == $r and .report != null)] | last // {};
def ran($seen; $roles): . as $flow | reduce $roles[] as $r ({};
  ([$flow.attempts[]? | select(.definition.role == $r) | .launches[]?.session // empty | $seen.sessions[.].program // empty] + ($seen.homes[$r] // []) | unique) as $on |
  if $on == [] then . else .[$r] = $on end);
def flat: [scan("\\S+")] | join(" ");
def text: .definition.text // "" | flat;
def gives($texts): (.given // "" | flat) as $given |
  [$texts[] as $text | $given | index($text) | select(. != null) | {at: ., long: -($text | length), $text}] | min_by([.at, .long]).text;
def work($seen; $roles; $with; $verbs): . as $flow | reduce $roles[] as $r ({};
  ($flow | last_report($r)) as $a | $seen.sessions[$a.report.session // ""] as $agent | ($a | text) as $task |
  ([$flow.attempts[]? | text | select(. != "")] | unique) as $texts |
  ([$agent.lines[]? | .task = gives($texts)] | (map(.task == $task) | rindex(true)) as $from | if $from == null then null else .[$from + 1:] end) as $after |
  ($after // [] | (map(.task != null) | index(true)) as $to | .[:$to]) as $own |
  .[$r] = {status: $a.report.status,
    given: (if $agent and $task != "" then $after != null else null end),
    command: (if $agent then [{done: true, runs: [$own[].runs[]?]}] | commands($with; $verbs) else null end)});
def saw($homes): reduce ($homes | to_entries[]) as {$key, $value} (.;
  .homes[$key] = ((.homes[$key] // []) + [$value.program] | unique)
  | .sessions[$value.session] |= {program: $value.program, lines: ((.lines // []) + $value.lines | unique_by(.n))});'

answers='def refusals($turn; $since; $status):
  [.[] | select(.status == $status and .agent == $turn.agent and .at >= $since and .at <= $turn.at)] | length;'

ran_tests='def ran_tests: [split("\n")[] | fromjson? | select((.Action | IN("pass", "fail", "skip")) and (.Test // "" | startswith("TestRoleMail/")))]
  | map({key: (.Test | ltrimstr("TestRoleMail/")), value: .Action}) | from_entries;'

commands='def commands($with; $verbs):
  [.[] | select(.done == true) | .runs[]? | select(test("^" + $with + " (" + $verbs + ")( |$)"))] | last // "";'

records_whole_issue() {
  good='{"program": "claude", "own": "scribe", "plugins": {"looked": 9, "found": []}, "pull": "merged", "stopped": 1,
    "operations": {"architect: accept the work": {"command": "dispatch report --verdict pass"},
      "architect: change the plan": {"command": "dispatch plan"}, "architect: stop one task": {"command": "dispatch plan"},
      "controller: pause the project": {"command": "legion controller pause"}, "controller: resume the project": {"command": "legion controller resume"},
      "controller: compact an agent": {"command": "legion controller compact"}, "controller: restart an agent": {"command": "legion controller retry"}}}'
  good=$(jq '.operations[].effect = true
    | reduce ("architect", "controller", "planner", "implementer", "tester", "reviewer", "merger", "scribe") as $r (.;
      .daemon[$r] = {takes: true, said: ""} | .lacks[$r] = [] | .configured[$r] = "claude" | .ran[$r] = ["@agentclientprotocol/claude-agent-acp"])
    | reduce ("planner", "implementer", "tester", "reviewer", "merger", "scribe") as $r (.;
      .work[$r] = {status: "applied", given: true, command: "dispatch report --body $()"})' <<<"$good")
  expect 0 '' .
  expect 0 '' '.program = "codex" | .configured[] = "codex" | .ran[] = ["@agentclientprotocol/codex-acp"]'
  expect 0 '' '.program = "omp" | .configured[] = "omp" | .ran[] = ["omp"]'
  expect 1 'the daemon refuses the architect on claude: acp_roles takes only implementer' \
    '.daemon.architect = {takes: false, said: "acp_roles takes only implementer"} | .configured.architect = "omp"'
  expect 1 'the daemon refuses the architect on codex: worker_backends takes only implementer' \
    '.program = "codex" | .configured[] = "codex" | .ran[] = ["@agentclientprotocol/codex-acp"] | .daemon.architect = {takes: false, said: "worker_backends takes only implementer"} | .configured.architect = "omp"'
  expect 2 'UNKNOWN the daemon refuses the architect on claude (no), and the image lacks a command to stop a task' \
    '.daemon.architect = {takes: false, said: "no"} | .lacks.architect = ["a command to stop a task"] | .configured.architect = "omp"'
  expect 2 'UNKNOWN the daemon refuses the architect on claude (no), and the image lacks nobody looked at what' \
    '.daemon.architect = {takes: false, said: "no"} | del(.lacks.architect) | .configured.architect = "omp"'
  expect 2 'UNKNOWN nobody asked the daemon whether the tester can run on claude' 'del(.daemon.tester)'
  expect 2 'UNKNOWN the image lacks a report command, which the tester needs' '.lacks.tester = ["a report command"]'
  expect 2 'UNKNOWN the project runs the merger on omp, not on claude' '.configured.merger = "omp" | .ran.merger = ["omp"]'
  expect 2 'UNKNOWN nobody saw the scribe run' '.ran.scribe = []'
  expect 1 'the controller ran on @agentclientprotocol/claude-agent-acp and omp, not on claude' '.ran.controller += ["omp"]'
  expect 1 'the tester ran on not-claude-agent-acp, not on claude' '.ran.tester = ["not-claude-agent-acp"]'
  expect 1 'the tester ran on goose, not on g..se' '.program = "g..se" | .configured[] = "g..se" | .ran[] = ["g..se"] | .ran.tester = ["goose"]'
  expect 2 'UNKNOWN no role of the project itself is named' 'del(.own)'
  expect 2 'UNKNOWN the tester is a role of Legion, not one of the project itself' '.own = "tester"'
  expect 2 'UNKNOWN nobody saw the pull request of the issue' 'del(.pull)'
  expect 1 'the pull request of the issue is open, not merged' '.pull = "open"'
  expect 1 '2 tasks were stopped, want one' '.stopped = 2'
  expect 1 '0 tasks were stopped, want one' '.stopped = 0'
  expect 2 'UNKNOWN nobody counted the tasks that were stopped' 'del(.stopped)'
  local each
  for each in planner implementer tester reviewer merger scribe; do
    expect 2 "UNKNOWN nobody saw a report of the $each" ".work.$each.status = null"
    expect 1 "the report of the $each is returned" ".work.$each.status = \"returned\""
    expect 2 "UNKNOWN nobody saw the text of the task in the conversation of the $each that reported it" "del(.work.$each.given)"
    expect 2 "UNKNOWN nobody read how the $each reported its task" "del(.work.$each.command)"
    expect 1 "the $each reported its task without the command dispatch" ".work.$each.command = \"\""
  done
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
  good='{"program": "claude", "runs_on": "@agentclientprotocol/claude-agent-acp", "plugins": {"looked": 9, "found": []}, "operations": {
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
  good='{"program": "claude", "runs_on": "@agentclientprotocol/claude-agent-acp", "plugins": {"looked": 9, "found": []}, "tool": "AskUserQuestion", "named": true, "asked": 1,
    "requests": [{"kind": "main", "tools": ["Bash"]}, {"kind": "main", "tools": []}, {"kind": "compacted", "tools": ["Bash"]}, {"kind": "subagent", "tools": ["Read"]}, {"kind": "other", "tools": ["Bash"]}],
    "modes": {"session/set_mode": {"result": null, "error": {"code": -32601, "message": "Method not found"}}}}'
  expect 0 '' .
  local codex='.program = "codex" | .runs_on = "@agentclientprotocol/codex-acp"'
  expect 0 '' "$codex"' | .tool = "request_user_input" | .modes["/plan"] = {error: {code: -32600, data: {reason: "plan_mode"}}}'
  expect 2 'UNKNOWN nobody tried the plan mode with /plan' "$codex"
  expect 1 'the launcher lets /plan turn the plan mode on' "$codex"' | .modes["/plan"] = {result: {stopReason: "end_turn"}, error: null}'
  expect 2 'UNKNOWN the answer to /plan is no refusal of the plan mode: {"code":-32600,"data":{"reason":"not_writer"}}' \
    "$codex"' | .modes["/plan"] = {error: {code: -32600, data: {reason: "not_writer"}}}'
  expect 0 '' '.modes["session/set_mode"].error = {code: -32600, data: {reason: "plan_mode"}}'
  expect 2 'UNKNOWN the answer to session/set_mode is no refusal of the plan mode: {"code":-32600,"data":{"reason":"not_writer"}}' \
    '.modes["session/set_mode"].error = {code: -32600, data: {reason: "not_writer"}}'
  expect 2 'UNKNOWN nobody tried the plan mode with session/set_mode' '.modes = {}'
  expect 1 'the launcher lets session/set_mode turn the plan mode on' '.modes["session/set_mode"] = {result: {}, error: null}'
  expect 2 'UNKNOWN the answer to session/set_mode is no refusal of the plan mode: {"message":"the agent hung up"}' \
    '.modes["session/set_mode"].error = {message: "the agent hung up"}'
  expect 2 'UNKNOWN the gateway has requests without the list of their tools' '.requests += [{kind: "main", tools: null}]'
  expect 2 'UNKNOWN a model request that names another agent of the issue, or none, has the tool AskUserQuestion' '.requests += [{kind: "other", tools: ["Bash", "AskUserQuestion"]}]'
  expect 2 'UNKNOWN nobody knows the name of the question tool of claude' 'del(.tool)'
  expect 2 'UNKNOWN no file of the program names its question tool, so a request without it shows nothing' '.named = false'
  local each
  for each in main compacted subagent; do
    expect 1 "a model request of the kind $each has the tool AskUserQuestion" ".requests += [{kind: \"$each\", tools: [\"Bash\", \"AskUserQuestion\"]}]"
    expect 2 "UNKNOWN no model request of the kind $each with its tools was seen" ".requests |= map(select(.kind != \"$each\" or .tools == []))"
  done
  expect 2 'UNKNOWN nobody read the questions of the agent in Dispatch' 'del(.asked)'
  expect 1 'the agent asked nobody in Dispatch' '.asked = 0'
}

records_same_conversation() {
  good='{"program": "claude", "runs_on": "@agentclientprotocol/claude-agent-acp", "plugins": {"looked": 9, "found": []}, "word": "amber-41", "told": true, "question": "Which word?",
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
  expect 2 'UNKNOWN the agent program did not start again' '.restart.process = ["a"]'
  expect 2 'UNKNOWN nobody read the ID of the conversation before and after the restart' '.restart.session = ["s"]'
  expect 2 'UNKNOWN nobody read the ID of the conversation before and after the restart' '.restart.session = ["s", ""]'
  expect 2 'UNKNOWN the agent gave no answer after the restart, or used a tool for it' '.restart.tools = 1'
  expect 2 'UNKNOWN the agent gave no answer after the restart, or used a tool for it' 'del(.restart.reply)'
  expect 2 'UNKNOWN the agent gave no answer after the compaction, or used a tool for it' '.compaction.tools = null'
  expect 2 'UNKNOWN the conversation was not compacted' '.compaction.done = false'
  expect 2 'UNKNOWN the compaction was not by the controller but by the operator' '.compaction.by = "the operator"'
}

records_model_errors() {
  good='{"program": "claude", "runs_on": "@agentclientprotocol/claude-agent-acp", "plugins": {"looked": 9, "found": []}, "runs": {
    "plain": {"since": 1, "given": [{"at": 9, "agent": "a"}, {"at": 19, "agent": "a"}], "last": true, "tries": [{"at": 10, "agent": "a", "said": "529 overloaded"}, {"at": 20, "agent": "a", "said": "529 overloaded"}], "told": ["implementer: 529 overloaded"]},
    "daemon-down": {"since": 11, "given": [{"at": 19, "agent": "a"}, {"at": 29, "agent": "a"}], "last": true, "down": [25, 35], "tries": [{"at": 20, "agent": "a", "said": "529 overloaded"}, {"at": 30, "agent": "a", "said": "529 overloaded"}], "told": ["529 overloaded"]},
    "pod-restart": {"since": 31, "given": [{"at": 39, "agent": "a"}, {"at": 48, "agent": "a"}, {"at": 49, "agent": "a"}], "last": true, "moved": 45, "tries": [{"at": 40, "agent": "a", "said": "529 overloaded"}, {"at": 50, "agent": "a", "said": "529 overloaded"}], "told": ["529 overloaded"]}},
    "refused": {"provider": {"given": 1, "record": {"said": "429 rate limit", "code": "rate_limit"}}, "adapter": {"given": 1, "record": {"said": "authentication required", "code": "-32000"}}}}'
  expect 0 '' .
  local each
  for each in plain daemon-down pod-restart; do
    expect 2 "UNKNOWN the run $each did not reach the last of several tries" ".runs[\"$each\"].last = false"
    expect 2 "UNKNOWN the gateway has no answer 529 to the agent for a try of the run $each" ".runs[\"$each\"].given |= .[:1]"
    expect 2 "UNKNOWN the gateway has no answer 529 to the agent for a try of the run $each" ".runs[\"$each\"].given[].agent = \"b\""
    expect 2 "UNKNOWN the gateway has no answer 529 to the agent for a try of the run $each" "del(.runs[\"$each\"].since)"
    expect 2 "UNKNOWN a try of the run $each failed for another reason than the status 529" \
      ".runs[\"$each\"] |= (.tries[].said = \"permission denied\" | .told = [\"permission denied\"])"
    expect 0 '' ".runs[\"$each\"] |= (.tries[] |= . + {code: \"529\", said: \"it failed\"} | .told = [\"it failed\"])"
    expect 1 "the daemon has a try without a reason in the run $each" ".runs[\"$each\"].tries[0].said = \"\""
    expect 1 "the architect was told 2 times in the run $each, want once" ".runs[\"$each\"].told += [\"529 overloaded\"]"
    expect 0 '' ".runs[\"$each\"].told = [1, 2 | \"529 overloaded, attempt 0a-1, launch \\(.)\"]"
    expect 1 "the architect was told 2 times in the run $each, want once" ".runs[\"$each\"].told = [2, 2 | \"529 overloaded, attempt 0a-1, launch \\(.)\"]"
    expect 1 "the architect was told 0 times in the run $each, want once" ".runs[\"$each\"].told = []"
    expect 1 "the message to the architect does not give the error in the run $each" ".runs[\"$each\"].told = [\"it failed\"]"
    expect 2 "UNKNOWN nobody read what the architect was told in the run $each" "del(.runs[\"$each\"].told)"
  done
  expect 2 'UNKNOWN the provider and not the adapter refused the second turn' '.refused.adapter.record = {said: "invalid x-api-key", code: "authentication_error"}'
  expect 0 '' '.refused.adapter.record.code = "401"'
  expect 2 'UNKNOWN the first turn was refused for another reason than the status 429' '.refused.provider.record = {said: "the adapter has no writer", code: "-32600"}'
  expect 0 '' '.refused.provider.record = {said: "Codex turn failed.", code: "429"}'
  expect 1 'the run daemon-down has 3 tries, and the plain run 2' '.runs["daemon-down"].tries += [{at: 40, agent: "a", said: "529 overloaded"}] | .runs["daemon-down"].given += [{at: 39, agent: "a"}]'
  expect 1 'the run pod-restart has 3 tries, and the plain run 2' '.runs["pod-restart"].tries += [{at: 60, agent: "a", said: "529 overloaded"}] | .runs["pod-restart"].given += [{at: 59, agent: "a"}]'
  expect 1 $'the run daemon-down has 2 tries, and the plain run 3\nthe run pod-restart has 2 tries, and the plain run 3' '.runs.plain.tries += [{at: 30, agent: "a", said: "529 overloaded"}] | .runs.plain.given += [{at: 29, agent: "a"}]'
  expect 2 $'UNKNOWN the run plain did not reach the last of several tries\nUNKNOWN the run daemon-down did not reach the last of several tries\nUNKNOWN the run pod-restart did not reach the last of several tries\nUNKNOWN the pod did not restart between two tries' '.runs[].tries |= .[1:]'
  expect 2 'UNKNOWN the gateway has no answer 529 to the agent for a try of the run plain' '.runs.plain.given[1].at = 21'
  expect 2 'UNKNOWN no try came while the daemon was down' '.runs["daemon-down"].down = [31, 35]'
  expect 2 'UNKNOWN no try came while the daemon was down' '.runs["daemon-down"].down = [5, 9]'
  expect 2 'UNKNOWN the pod did not restart between two tries' '.runs["pod-restart"].moved = 55'
  expect 2 'UNKNOWN the pod did not restart between two tries' '.runs["pod-restart"].moved = 35'
  for each in provider adapter; do
    expect 2 "UNKNOWN nobody saw a refusal of the $each" ".refused.$each.given = 0"
    expect 2 "UNKNOWN nobody saw a refusal of the $each" ".refused.$each.record = null"
    expect 1 "the record of the daemon has no reason for the refusal of the $each" ".refused.$each.record = {}"
  done
}

records_model_and_cost() {
  good='{"program": "claude", "runs_on": "@agentclientprotocol/claude-agent-acp", "plugins": {"looked": 9, "found": []}, "model": "anthropic/claude-x",
    "turns": [{"turn": "t1", "agent": "s", "since": 0, "at": 20, "model": "claude-x", "cost": 0.2}, {"turn": "t2", "agent": "s", "since": 20, "at": 40, "model": "claude-x", "cost": 0.1}],
    "ended": {"agent": "s", "turns": 2},
    "calls": [{"agent": "s", "at": 10, "model": "claude-x"}, {"agent": "s", "at": 11, "model": "small"}, {"agent": "s", "at": 30, "model": "anthropic/claude-x"}]}'
  expect 0 '' .
  expect 1 'the gateway has small for the turn t2, and the daemon claude-x' '.calls[2].model = "small"'
  expect 1 $'the daemon has the model claude-y for the turn t1, not anthropic/claude-x\nthe gateway has claude-x and small for the turn t1, and the daemon claude-y' '.turns[0].model = "claude-y"'
  expect 1 'the daemon has the model claude-y for the turn t1, not anthropic/claude-x' '.turns[0].model = "claude-y" | .calls[0].model = "claude-y"'
  expect 1 'the daemon has no cost of the turn t2' 'del(.turns[1].cost)'
  expect 2 'UNKNOWN the gateway has no request in the time of the turn t2' '.calls[2].at = 41'
  expect 2 'UNKNOWN the gateway has no request in the time of the turn t2' '.calls[2].agent = "other"'
  expect 2 'UNKNOWN nobody gave the model of the configuration' 'del(.model)'
  expect 2 'UNKNOWN nobody read the turns that the daemon has' 'del(.turns)'
  expect 1 'the daemon has 0 of the 2 turns of the conversation' '.turns = []'
  expect 1 'the daemon has 2 of the 3 turns of the conversation' '.ended.turns = 3'
  expect 1 'the daemon has 0 of the 2 turns of the conversation' '.ended.agent = "other"'
  expect 2 'UNKNOWN nobody counted the two turns that the case asks for in the conversation' '.ended.turns = 1'
  expect 2 'UNKNOWN nobody counted the two turns that the case asks for in the conversation' 'del(.ended)'
  expect 2 'UNKNOWN the gateway has no request of the issue' '.calls = []'
}

records_missing_capability() {
  good='{"program": "claude", "whole": {"takes": true, "said": ""}, "without": {"session/load": {"takes": false, "said": "the file lacks session/load"},
    "compact": {"takes": false, "said": "the file lacks compact"}}, "load": {"role": "architect", "takes": false, "said": "the architect needs session/load"}}'
  expect 0 '' .
  expect 1 'the program starts without the entry compact' '.without.compact = {takes: true, said: ""}'
  expect 1 'the refusal does not name the entry compact: invalid file' '.without.compact.said = "invalid file"'
  expect 1 'the architect starts on a program without session/load' '.load.takes = true'
  expect 1 'the refusal of the architect does not name session/load: invalid file' '.load.said = "invalid file"'
  expect 2 'UNKNOWN nobody tried a program without session/load' 'del(.load)'
  expect 2 'UNKNOWN nobody read whether the program starts without compact' '.without.compact = null'
  expect 2 'UNKNOWN nobody took an entry out of the file' '.without = {}'
  expect 2 'UNKNOWN the program does not start with its whole file: no such key' '.whole = {takes: false, said: "no such key"}'
  expect 2 'UNKNOWN the program does not start with its whole file: nobody tried' '{program}'
}

records_role_mail() {
  good='{"program": "claude", "runs_on": "@agentclientprotocol/claude-agent-acp", "plugins": {"looked": 9, "found": []}, "runs": ["alone", "moved", "dead", "deferred"], "tests": {"deferred": "pass"}, "go": 0,
    "alone": {"sessions": ["a", "b"], "ended": 1500, "before": "", "sent": 1600, "opened": 9000, "at": 9500, "until": 9900, "holder": "b"},
    "moved": {"sessions": ["a", "b"], "ended": 1500, "claims": [{"at": 1000, "status": 409, "holder": "a"}, {"at": 2100, "status": 409, "holder": "a"}, {"at": 3200, "status": 409, "holder": "b"}]},
    "dead": {"sessions": ["c", "d"], "pods": ["p1", "p2"], "outside": true, "sent": 5000, "registered": "live", "holder": "d", "at": 5800, "until": 6000}}'
  expect 0 '' .
  expect 0 '' '.alone.before = "a"'
  expect 1 'the new conversation did not get the message that came to its role while the agent moved' '.alone.at = null | .alone.until = 205000'
  expect 2 'UNKNOWN nobody looked long enough for the message in the new conversation' '.alone.at = null | .alone.until = null'
  expect 1 'at the end the role is with a, not with the newest session of the agent' '.alone.holder = "a"'
  expect 1 'at the end the role is with nobody, not with the newest session of the agent' '.alone.holder = ""'
  expect 2 'UNKNOWN nobody read who has the role at the end' '.alone.holder = null'
  expect 2 'UNKNOWN the message was not sent before the new session had the role' '.alone.before = "b"'
  expect 2 'UNKNOWN nobody saw the old session end' '.alone.ended = null'
  expect 2 'UNKNOWN nobody saw a new conversation of the agent' '.alone.sessions = ["a", "a"]'
  expect 2 'UNKNOWN nobody sent a message to the role' 'del(.alone.sent)'
  expect 1 $'the other session got the role while the agent moved\nat the end the role is with other, not with the newest session of the agent' '.moved.claims[1:][] |= (.status = 200 | .holder = "other")'
  expect 1 'the other session got the role while the agent moved' '.moved.claims[1] |= (.status = 200 | .holder = "other")'
  expect 2 'UNKNOWN nobody saw the old session end' '.moved.ended = null'
  expect 2 'UNKNOWN the other session did not claim the role between the two sessions of the agent' '.moved.ended = 2200'
  expect 2 'UNKNOWN the other session did not claim the role between the two sessions of the agent' '.moved.claims[1].holder = null'
  expect 1 'go test ended with 1, and TestRoleMail/deferred passed' '.go = 1'
  expect 2 'UNKNOWN nobody read how go test ended' 'del(.go)'
  expect 1 'at the end the role is with a, not with the newest session of the agent' '.moved.claims[2].holder = "a"'
  expect 1 'at the end the role is with nobody, not with the newest session of the agent' '.moved.claims[2].holder = ""'
  expect 1 'the test TestRoleMail/deferred failed' '.tests.deferred = "fail"'
  expect 2 'UNKNOWN the test TestRoleMail/deferred did not run to its end' '.tests.deferred = "skip"'
  expect 2 'UNKNOWN the test TestRoleMail/deferred did not run to its end' 'del(.tests)'
  expect 2 'UNKNOWN nobody asked for a run' '.runs = []'
  expect 2 'UNKNOWN nobody saw a new conversation of the agent' '.moved.sessions = ["b", "b"] | .moved.claims[0].holder = "b"'
  expect 2 'UNKNOWN a claim of the other session had no answer' '.moved.claims[1].status = 0'
  expect 2 'UNKNOWN the agent did not have the role before its new conversation' '.moved.claims[0].holder = "other"'
  expect 2 'UNKNOWN the other session did not claim the role each second' '.moved.claims[2].at = 9000'
  expect 2 'UNKNOWN nobody read who has the role at the end' '.moved.claims[2].holder = null'
  expect 0 '' '.runs = ["deferred"] | del(.runs_on)'
  expect 0 '' '.dead.at = 125000'
  expect 1 'the new conversation got the message of its role 121 s after it was sent; the role was with the new session when it was sent' '.dead.at = 126000'
  expect 1 'the new conversation did not get the message of its role in 200 s; the role was with the old session when it was sent' '.dead.at = null | .dead.until = 205000 | .dead.holder = "c"'
  expect 1 'the new conversation did not get the message of its role in 200 s; the role was with the new session when it was sent' '.dead.at = null | .dead.until = 205000'
  expect 1 'the new conversation did not get the message of its role in 200 s; the role was with nobody when it was sent' '.dead.at = null | .dead.until = 205000 | .dead.holder = ""'
  expect 2 'UNKNOWN nobody looked long enough for the message in the new conversation' '.dead.at = null'
  expect 2 'UNKNOWN nobody looked long enough for the message in the new conversation' '.dead.at = null | .dead.until = null'
  expect 2 'UNKNOWN the old session was not registered when the message was sent, so its role did not stay with a dead session' '.dead.registered = "gone"'
  expect 2 'UNKNOWN the old session was not registered when the message was sent, so its role did not stay with a dead session' '.dead.registered = ""'
  expect 2 'UNKNOWN nobody sent a message to the role' '.dead.sent = null'
  expect 2 'UNKNOWN nobody read the registration of the old session' '.dead.registered = null'
  expect 2 'UNKNOWN the agent did not start in a new pod' '.dead.pods = ["p1", "p1"]'
  expect 2 'UNKNOWN nobody saw a new conversation of the agent after its pod ended' '.dead.sessions = ["c", "c"]'
  expect 2 'UNKNOWN the daemon did not see the pod of the agent end from outside' 'del(.dead)'
}

records_fourth_program() {
  good='{"program": "goose", "name": "goose-acp", "runs_on": "goose-acp", "plugins": {"looked": 9, "found": []}, "ours": {"looked": 40, "found": []},
    "file": {"with": {"takes": true, "said": ""}, "without": {"takes": false, "said": "no program goose"}, "installed": true}, "report": "applied",
    "view": {"rows": 3, "said": true, "stopped": "cancelled"}}'
  expect 0 '' .
  expect 1 'our file /opt/legion/bin/legion names the program' '.ours.found = ["/opt/legion/bin/legion"]'
  expect 2 'UNKNOWN nobody looked for the program in our files' '.ours.looked = 0'
  expect 0 '' 'del(.name) | .runs_on = "goose"'
  expect 1 'the daemon refuses the program with its configuration file: no such key' '.file.with = {takes: false, said: "no such key"}'
  expect 2 'UNKNOWN nobody gave the daemon the configuration file' '.file.with = null'
  expect 2 'UNKNOWN the daemon does not run the program with this configuration file, so the run shows nothing for it' '.file.installed = false'
  expect 2 'UNKNOWN the daemon does not refuse the program without its configuration file, so the file shows nothing: ' '.file.without = {takes: true, said: ""}'
  expect 2 'UNKNOWN the daemon does not refuse the program without its configuration file, so the file shows nothing: nobody tried' 'del(.file.without)'
  expect 1 'the report of the task is refused' '.report = "refused"'
  expect 2 'UNKNOWN nobody saw a report of the task' 'del(.report)'
  expect 1 'the live view has no row of the agent' '.view.rows = 0'
  expect 2 'UNKNOWN nobody watched the live view' 'del(.view.rows)'
  expect 1 'the message of the person is not in the conversation' '.view.said = false'
  expect 2 'UNKNOWN nobody wrote to the agent in the live view' 'del(.view.said)'
  expect 1 'the turn that the person stopped ended as end_turn' '.view.stopped = "end_turn"'
  expect 2 'UNKNOWN nobody stopped a turn in the live view' 'del(.view.stopped)'
}

client=$root/scripts/e2e/agent-roles-client.ts
workers=(planner implementer tester reviewer merger)

self_test() {
  local faults=0 of good counts=() ends=() wanted=() edits=() asked=() filters=() gave=()
  amiss() {
    printf 'FAIL self-test, %s\n' "$*" >&2
    faults=1
  }
  expect() {
    ends+=("$1") wanted+=("$2") edits+=("$3")
    counts[$1]=$((${counts[$1]:-0} + 1))
  }
  compare() {
    local i got said all=()
    mapfile -t all < <(jq -r "$("judge_${of//-/_}" --filter). as \$good | $(printf '($good | (%s) | [judge] | join(" // ")), ' "${edits[@]}")\"end\"" <<<"$good")
    [ "${#all[@]}" = $((${#edits[@]} + 1)) ] || amiss "$of: ${#all[@]} lines for ${#edits[@]} records"
    for i in "${!edits[@]}"; do
      said=${all[i]:-} got=0
      verdict "${said// \/\/ /$'\n'}" || got=$?
      [ "$said" = "${wanted[i]//$'\n'/ // }" ] && [ "$got" = "${ends[i]}" ] || amiss "$of: want ${ends[i]} \"${wanted[i]}\", got $got \"$said\""
    done
  }
  gives() { asked+=("$1") filters+=("$3 | try ($2) catch \"unreadable\"") gave+=("$4"); }
  compare_all() {
    local i got=()
    mapfile -t got < <(jq -nc "$rules$targets$serves$said_to$answers$asks$stopped$messages$commands$work$kinds$ran_tests$(printf '(%s), ' "${filters[@]}")\"end\"")
    [ "${#got[@]}" = $((${#asked[@]} + 1)) ] || amiss "${#got[@]} lines for ${#asked[@]} questions"
    for i in "${!asked[@]}"; do [ "${got[i]:-}" = "${gave[i]}" ] || amiss "${asked[i]}: want ${gave[i]}, got ${got[i]:-}"; done
  }

  tool_calls() {
    cat <<'EOF'
a command|envoy session list --json|{"name": "Bash", "rawInput": {"command": "envoy session list --json"}}
a command that Codex wraps|envoy session list|{"name": "exec_command", "rawInput": {"command": "/bin/bash -lc 'envoy session list'"}}
a command of a tool without a name|envoy session list|{"rawInput": {"command": "envoy session list"}}
a path, assignments and more commands|envoy session list|{"name": "Bash", "rawInput": {"command": "cd /x && A=b env C=d timeout 5 /opt/legion/bin/envoy session list; true"}}
the last command behind another|envoy session list|{"name": "Bash", "rawInput": {"command": "true; test -f /x && envoy session list"}}
a command behind another, and more commands||{"name": "Bash", "rawInput": {"command": "false && envoy session list; true"}}
a command behind another, and a next line||{"name": "Bash", "rawInput": {"command": "false && envoy session list\ntrue"}}
a command in a group||{"name": "Bash", "rawInput": {"command": "true \u007c\u007c { true; envoy session list; }"}}
a command in a subshell||{"name": "Bash", "rawInput": {"command": "! (envoy session list)"}}
a command after a group|envoy session list|{"name": "Bash", "rawInput": {"command": "{ true; }; (true); envoy session list"}}
a command over two lines|envoy session list|{"name": "Bash", "rawInput": {"command": "envoy session \\\n  list"}}
a command behind another, in a substitution||{"name": "Bash", "rawInput": {"command": "false && echo $(envoy session list); true"}}
a command behind another in a substitution||{"name": "Bash", "rawInput": {"command": "echo $(false && envoy session list)"}}
a command after an exit||{"name": "Bash", "rawInput": {"command": "exit 0; envoy session list"}}
a command after an exit in an if||{"name": "Bash", "rawInput": {"command": "if true; then exit 0; fi; envoy session list"}}
a command after another program took over||{"name": "Bash", "rawInput": {"command": "exec true; envoy session list"}}
a command in a substitution|envoy session list|{"name": "Bash", "rawInput": {"command": "x=\"$(envoy session list)\""}}
a text that names the command||{"name": "Bash", "rawInput": {"command": "echo envoy session list"}}
a text in quotes||{"name": "Bash", "rawInput": {"command": "echo 'x; envoy session list'"}}
a comment||{"name": "Bash", "rawInput": {"command": "true # ; envoy session list"}}
the body of a here-document||{"name": "Bash", "rawInput": {"command": "cat <<'X'\nenvoy session list\nX\ntrue"}}
another program with that ending||{"name": "Bash", "rawInput": {"command": "pi-envoy session list"}}
a longer word||{"name": "Bash", "rawInput": {"command": "envoy session list-all"}}
a branch of an if||{"name": "Bash", "rawInput": {"command": "if false; then envoy session list; fi"}}
the condition of an if||{"name": "Bash", "rawInput": {"command": "if envoy session list; then true; fi"}}
a command after an if|envoy session list|{"name": "Bash", "rawInput": {"command": "if a; then b; else c; fi; envoy session list"}}
a loop||{"name": "Bash", "rawInput": {"command": "for x in 1; do envoy session list; done"}}
a case||{"name": "Bash", "rawInput": {"command": "case x in y) envoy session list;; esac"}}
a function||{"name": "Bash", "rawInput": {"command": "f() { envoy session list; }; true"}}
a function in a subshell||{"name": "Bash", "rawInput": {"command": "f() (envoy session list); true"}}
a command after a function in a subshell|envoy session list|{"name": "Bash", "rawInput": {"command": "f() (true); envoy session list"}}
a command after a function|envoy session list|{"name": "Bash", "rawInput": {"command": "f() { true; }; envoy session list"}}
a command whose failure is allowed||{"name": "Bash", "rawInput": {"command": "envoy session list \u007c\u007c true"}}
a command that runs after a failure||{"name": "Bash", "rawInput": {"command": "true \u007c\u007c envoy session list"}}
a command after such a list|envoy session list|{"name": "Bash", "rawInput": {"command": "true \u007c\u007c false; envoy session list"}}
a command whose failure is wanted||{"name": "Bash", "rawInput": {"command": "! envoy session list"}}
a command in the background||{"name": "Bash", "rawInput": {"command": "envoy session list & true"}}
a command with its output in a file|envoy session list|{"name": "Bash", "rawInput": {"command": "envoy session list &> /tmp/x"}}
a command in a pipe|envoy session list|{"name": "Bash", "rawInput": {"command": "envoy session list \u007c cat"}}
a command that failed||{"name": "Bash", "status": "failed", "rawInput": {"command": "envoy session list"}}
a command that ended with an error||{"name": "exec_command", "rawInput": {"command": "envoy session list"}, "_meta": {"terminal_exit": {"exit_code": 1}}}
a command that still runs||{"name": "Bash", "status": "in_progress", "rawInput": {"command": "envoy session list"}}
the command of a tool of a plugin||{"name": "mcp__envoy__run", "rawInput": {"command": "envoy session list"}}
a tool of another kind with a command||{"kind": "other", "rawInput": {"command": "envoy session list"}}
a tool of a plugin that names the command||{"name": "mcp__envoy__list", "kind": "other", "rawInput": {"reason": "envoy session list"}}
EOF
  }
  test_commands() {
    local cases got who what wanted with verbs
    cases=$(tool_calls | jq -Rnc '[inputs | split("|") | {what: .[0], want: .[1], update: ({sessionUpdate: "tool_call", kind: "execute", status: "completed"} + (.[2] | fromjson))}]')
    got=$(jq -c 'to_entries | map({update: (.value.update + {toolCallId: "\(.key)"})})' <<<"$cases" | bun "$client" lines) || got='[]'
    got=$(jq -sc 'transpose | map({key: .[0].what, value: [.[1]]})' <<<"$cases"$'\n'"$got") || got='[]'
    gives 'the calls of tools' 'map(.value |= commands("envoy"; "session list")) | from_entries' \
      "$got" "$(jq -c 'map({key: .what, value: .want}) | from_entries' <<<"$cases")"
    got=$(jq -nc '[{kind: "execute", name: "Bash", sessionUpdate: "tool_call", rawInput: {}, status: "pending"},
      {rawInput: {command: "dispatch report --body \"$(cat <<'\''X'\''\n{\"summary\": \"a; dispatch plan register\"}\nX\n)\""}}, {status: "completed"}]
      | map({update: ({sessionUpdate: "tool_call_update", toolCallId: "1"} + .)})' | bun "$client" lines) || got='[]'
    gives 'a command of several updates' 'commands("dispatch"; "report")' "$got" '"dispatch report --body $()"'
    gives 'a command in the text of a report' 'commands("dispatch"; "plan register")' "$got" '""'
    while IFS='|' read -r who what wanted; do
      IFS=';' read -r with verbs < <(needed "$who" "$what") || amiss "the $who has no command to $what"
      gives "the command of the $who to $what" "commands(\"$with\"; \"$verbs\")" "[{\"done\": true, \"runs\": [\"$wanted\"]}]" "\"$wanted\""
      gives "a command of the $who that does not $what" "commands(\"$with\"; \"$verbs\")" \
        '[{"done": true, "runs": ["dispatch read", "envoy help", "legion controller state"]}]' '""'
    done <<'EOF'
architect|accept the work|dispatch report --body x
architect|change the plan|dispatch plan register --issue A-1
architect|stop one task|dispatch plan register --issue A-1
controller|pause the project|legion controller pause --reason x
controller|resume the project|legion controller resume
controller|compact an agent|legion controller compact --claim x
controller|restart an agent|legion controller retry --claim x
agent|find another agent|envoy session list
agent|send a message|envoy session send x
agent|take a role|envoy role claim x
agent|read its inbox|envoy inbox view
agent|get a message from a topic|envoy topic follow x
tester|report its task|dispatch report --body x
EOF
  }

  test_refusals() {
    local requests='[{"at": 5, "agent": "a", "status": 429}, {"at": 6, "agent": "a", "status": 200}, {"at": 7, "agent": "b", "status": 429}, {"at": 9, "agent": "a", "status": 429}]'
    gives 'the refusals before the failed turn' 'refusals({agent: "a", at: 8}; 1; 429)' "$requests" 1
    gives 'the refusals of a turn of another agent' 'refusals({agent: "c", at: 8}; 1; 429)' "$requests" 0
    gives 'the refusals since a later time' 'refusals({agent: "a", at: 8}; 6; 429)' "$requests" 0
    gives 'the refusals with another status' 'refusals({agent: "a", at: 8}; 1; 401)' "$requests" 0
  }

  test_messages() {
    local conversation runs
    conversation='[{"kind": "user", "who": "agent:a", "text": "Envoy message\nfrom: a (x)\n\nThe word-1."}, {"kind": "agent", "who": "agent:b", "text": "word-1"},
      {"kind": "user", "who": "agent:b", "text": "Envoy message\nfrom: b\ndispatch: comment.created on A-1 by session b\n\nword-1"}, {"kind": "user", "who": "person:p", "text": "word-2"}]'
    gives 'a message of an agent' 'sent("agent:a"; "word-1")' "$conversation" true
    gives 'another word of an agent' 'sent("agent:a"; "word-2")' "$conversation" false
    gives 'a comment in Dispatch that is no message of its agent' 'sent("agent:b"; "word-1")' "$conversation" false
    gives 'a message of nobody' 'sent("agent:"; "word-1")' "$conversation" false
    of_helper() { gives "$1" 'map({done: true} + .) | aimed("envoy"; "word-1"; "role.roles-7")' "$2" "$3"; }
    of_helper 'a message to the role' '[{"runs": ["envoy session list", "envoy session send role.roles-7 word-1"]}]' true
    of_helper 'a message whose text is in a file' '[{"runs": ["envoy session send role.roles-7 --file x"]}]' true
    of_helper 'a message to the session' '[{"runs": ["envoy session send a word-1"]}]' false
    of_helper 'a message to the session that names the role' '[{"runs": ["envoy session send a role.roles-7 word-1"]}]' false
    of_helper 'a message to another role' '[{"runs": ["envoy session send role.roles-77 word-1"]}]' false
    of_helper 'a message to the role with an option after it' '[{"runs": ["envoy session send role.roles-7 --json word-1"]}]' true
    of_helper 'a message with an option before its destination' '[{"runs": ["envoy session send --json role.roles-7 word-1"]}]' false
    of_helper 'a message to the session with a file that is named like the role' '[{"runs": ["envoy session send --file role.roles-7 a"]}]' false
    of_helper 'a message to the session with such a file before the command' '[{"runs": ["envoy session --file role.roles-7 send a"]}]' false
    of_helper 'a message to the role and one to the session' '[{"runs": ["envoy session send role.roles-7 word-1"]}, {"runs": ["envoy session send a word-1"]}]' false
    of_helper 'a message that failed' '[{"done": false, "runs": ["envoy session send role.roles-7 word-1"]}]' false
    of_helper 'a message with another program' '[{"runs": ["dispatch comment roles-7 word-1"]}]' false
    gives 'the questions of an agent' '[asked("a"), asked("c"), asked("")]' \
      '{"asks": [{"author": {"id": "a"}}, {"author": {"id": "b"}}, {"author": {"id": "a"}}, {"author": {"id": ""}}, {}]}' '[2,0,0]'
    runs='{"tasks": [{"key": "A-1/steps", "cancelled": true}, {"key": "A-1/spare"}, {"key": "b-other-spare", "cancelled": true}]}'
    gives 'a task that was not stopped' '[stopped("spare"), (stopped | length)]' "$runs" '[false,2]'
    gives 'a task that was stopped' '.tasks[1].cancelled = true | [stopped("spare"), (stopped | length)]' "$runs" '[true,3]'
    gives 'an empty record' . "$(if judge_envoy /dev/null >/dev/null; then echo true; else echo false; fi)" false
  }

  test_work() {
    local flow='{"attempts": [{"definition": {"role": "tester", "text": "\nCheck the line.\n  All of it."}, "launches": [{"session": "s1"}, {"session": "s2"}],
      "report": {"session": "s2", "status": "applied"}}, {"definition": {"role": "tester", "text": "Check the line.\nBut later."}, "launches": []}, {"definition": {"role": "merger", "text": "Check the line.\nAll of it. Merge."}}]}' seen
    seen=$(jq -c "$commands$work"'saw({tester: {program: "a", session: "s2", lines: [{n: 3, given: "Work.\n\nCheck the line.\nAll of it.\n\nCheck the line. But later."}, {n: 4, runs: ["dispatch read"]}]}})
      | saw({tester: {program: "a", session: "s2", lines: [{n: 4, runs: ["dispatch read"]}, {n: 5, runs: ["dispatch report --body x"]}]}})
      | saw({other: {program: "b", session: "s1", lines: [{n: 1, given: "No."}]}})' <<<'{"homes": {}, "sessions": {}}')
    of_role() {
      gives "$1" "($2) as \$seen | $flow | $3 | [ran(\$seen; [\"tester\"]), work(\$seen; [\"tester\"]; \"dispatch\"; \"report\").tester]" "$seen" "$4"
    }
    of_role 'the report of an agent' . . '[{"tester":["a","b"]},{"status":"applied","given":true,"command":"dispatch report --body x"}]'
    of_role 'a report before the task' '.sessions.s2.lines[2].n = 2 | .sessions.s2.lines |= sort_by(.n)' . '[{"tester":["a","b"]},{"status":"applied","given":true,"command":""}]'
    of_role 'a report of the next task, with the same first line' '.sessions.s2.lines[2] = {n: 5, given: "Check the line.\nBut later."} | .sessions.s2.lines += [{n: 6, runs: ["dispatch report --body y"]}]' . \
      '[{"tester":["a","b"]},{"status":"applied","given":true,"command":""}]'
    of_role 'a report after the task of another, with the same first line' '.sessions.s2.lines[0].given = "Check the line.\nBut later."' . \
      '[{"tester":["a","b"]},{"status":"applied","given":false,"command":""}]'
    of_role 'a report after a task that begins with the same text' '.sessions.s2.lines[0].given = "Check the line.\nAll of it. Merge."' . \
      '[{"tester":["a","b"]},{"status":"applied","given":false,"command":""}]'
    of_role 'the report of another agent of the role' . '.attempts[0].report.session = "s1"' '[{"tester":["a","b"]},{"status":"applied","given":false,"command":""}]'
    of_role 'the report of an agent that nobody saw' . '.attempts[0].report.session = "s3"' '[{"tester":["a","b"]},{"status":"applied","given":null,"command":null}]'
    of_role 'the last report of a role' . '.attempts |= [{definition: {role: "tester", text: "First."}, report: {session: "s1", status: "refused"}}] + .' \
      '[{"tester":["a","b"]},{"status":"applied","given":true,"command":"dispatch report --body x"}]'
    of_role 'a task without a report' . 'del(.attempts[0].report)' '[{"tester":["a","b"]},{"status":null,"given":null,"command":null}]'
    of_role 'a role that nobody saw' '{"homes": {}, "sessions": {}}' . '[{},{"status":"applied","given":null,"command":null}]'
  }

  test_target() {
    local url=https://dispatch.staging.example.com inside=http://dispatch.example.svc.cluster.local:8766
    of_target() {
      gives "$1" '.set as $s | .daemon | [targets($s.mode; $s.dispatch; $s.inside // $s.dispatch; $s.project; $s.repository)] | join(" // ")' \
        "{set: {mode: \"staging\", dispatch: \"$url\", project: \"STG\", repository: \"acme/x-staging-sandbox\"}, daemon: {dispatch_url: \"$url/\", projects: {STG: {}}}} | $2" \
        "\"$3\""
    }
    of_target 'the daemon of staging' . ''
    of_target 'a daemon of production' '.daemon.dispatch_url = "https://dispatch.example.com"' "the daemon works for the Dispatch https://dispatch.example.com, not for $url"
    of_target 'a daemon that names its Dispatch inside the cluster' "(.set.inside, .daemon.dispatch_url) = \"$inside\"" ''
    of_target 'a daemon of another Dispatch inside the cluster' ".set.inside = \"$inside\"" "the daemon works for the Dispatch $url/, not for $inside"
    of_target 'a daemon without a Dispatch' 'del(.daemon.dispatch_url)' "the daemon works for the Dispatch null, not for $url"
    of_target 'a daemon of another project' '.daemon.projects = {PROD: {}}' 'the daemon works for the projects PROD, not for STG alone'
    of_target 'a daemon of one more project' '.daemon.projects.PROD = {}' 'the daemon works for the projects PROD and STG, not for STG alone'
    of_target 'settings of production' '(.set.dispatch, .daemon.dispatch_url) = "https://dispatch.example.com"' 'STAGING_RUN_DISPATCH_URL is no address of staging: https://dispatch.example.com'
    of_target 'another target' '.set.mode = "single-node"' 'STAGING_RUN_TARGET is single-node, and this script works on staging or on a copy only'
    local copy=".set.mode = \"scratch\" | .set.dispatch = \"http://127.0.0.1:8080\" | .set.repository = \"acme/x\" | .daemon.dispatch_url = \"$inside\""
    of_target 'a copy' "$copy" ''
    of_target 'a real daemon beside the Dispatch of a copy' "$copy | .daemon.dispatch_url = \"$url\"" "the daemon works for the Dispatch $url, which is no copy"
    of_target 'a copy that names staging' "$copy | .set.dispatch = \"$url\"" "STAGING_RUN_DISPATCH_URL is no address of this machine: $url"
    of_target 'a daemon of another project on a copy' '.set = {mode: "scratch", dispatch: "http://localhost:1", project: "STG", repository: ""} | .daemon = {dispatch_url: "http://x", projects: {PROD: {}}}' 'the daemon works for the projects PROD, not for STG alone'
    of_target 'another repository' '.set.repository = "acme/x"' 'STAGING_RUN_REPOSITORY is not the test repository of staging: acme/x'
  }

  test_pods() {
    local held what who wanted
    while IFS='|' read -r what who wanted; do
      held=$(
        issue=STG-1 STAGING_RUN_PROJECT=STG client=/dev/null
        cluster() {
          case "$1 $2" in
            'get pods') asked_for=$4 && jq -nc --arg name "$asked_for" '{items: [{metadata: {name: $name}, status: {phase: "Running"}}]}' ;;
            'exec -i') echo "$3 $5" ;;
          esac
        }
        at=$(mktemp -d)
        operator() { jq -nc '{claims: [{token: "legion-stg-stg-1-place-2", role: "implementer", state: "running"}]}'; }
        talk "$who" read
      ) || held=failed
      gives "$what" . "$(jq -nc --arg held "$held" '$held')" "\"$wanted\""
    done <<'EOF'
the pod of an agent of the issue|implementer|legion.dev/issue=STG-1 roles
the pod of the controller of this project|controller|legion.dev/project=stg,legion.dev/role=controller controller
EOF
  }

  test_serves() {
    local what edit wanted
    while IFS='|' read -r what edit wanted; do
      gives "$what" "serves(1)" "{metadata: {generation: 3}, spec: {replicas: 1}, status: {observedGeneration: 3, replicas: 1, updatedReplicas: 1, availableReplicas: 1}} | $edit" "$wanted"
    done <<'EOF'
a daemon that serves|.|true
a daemon whose change nobody has seen|.metadata.generation = 4|false
a daemon that is scaled to zero|.spec.replicas = 0|false
a daemon with its old pod|.status.replicas = 2|false
a daemon whose pod is not ready|del(.status.availableReplicas)|false
EOF
  }

  test_own_role() {
    local held what text wanted
    while IFS='|' read -r what text wanted; do
      held=$(
        own=scribe STAGING_RUN_REPOSITORY=acme/x-staging-sandbox
        github() {
          [ "$1" = repos/acme/x-staging-sandbox/contents/.legion/roles/scribe.md ] && [ -n "$text" ] &&
            printf '%b' "$text" | base64 -w 20 | jq -Rs '{content: .}'
        }
        role_of_own 2>/dev/null
      ) || held=none
      gives "$what" . "\"$held\"" "\"$wanted\""
    done <<'EOF'
an own role that plans|---\ntype: planning\n---\nWrite.\n|planner
an own role that implements|---\nname: x\ntype: implementation\n---\nWrite.\n|implementer
an own role that tests|---\ntype: testing\n---\n|tester
an own role that reviews|---\ntype: review\n---\n|reviewer
an own role of another type|---\ntype: design\n---\n|none
an own role without a type|Write. type: planning\n|none
an own role without a file||none
EOF
  }

  test_turn_ends() {
    local held what table wanted
    while IFS='|' read -r what table wanted; do
      held=$(
        store() { [ "$table" != fails ] && echo "$table"; }
        lack() { echo "$*" && return 1; }
        has_turn_ends && echo yes
      ) || true
      gives "$what" . "\"$held\"" "\"$wanted\""
    done <<'EOF'
a database with the ends of turns|true|yes
a database without the ends of turns|false|the database of the daemon has no table of the ends of turns
a database that nobody can read|fails|nobody can read the database of the daemon
EOF
  }

  test_has_file() {
    local held what path wanted
    while IFS='|' read -r what path wanted; do
      held=$(
        reference='[{"name": "agents.files"}]' config='{"agents.files": {"a": "'$path'"}}' program=a file='{"b":[1,2]}'
        setting() { echo agents.files; }
        daemon() {
          case $2 in
            /same) echo 'b: [1, 2]' ;;
            /other) echo 'b: [1]' ;;
            /broken) echo 'b: [1' ;;
            *) return 1 ;;
          esac
        }
        has_file 2>/dev/null
      ) || held=failed
      gives "$what" . "\"$held\"" "\"$wanted\""
    done <<'EOF'
the same file of a program|/same|true
another file of the program|/other|false
a file that is no YAML|/broken|false
a file that nobody can read|/none|false
a program without a file||false
EOF
  }

  test_finish() {
    local fails held made
    for fails in none put_back cleanup issue time; do
      made=',"capture --label end","cleanup --abort"'
      [ "$fails" != issue ] || made=''
      [ "$fails" != time ] || made=',"cleanup --abort"'
      held=$(
        at=$(mktemp -d) undo=(first put_back) code=0 hurry=''
        [ "$fails" != time ] || hurry=30
        mkdir "$at/run" && echo '{}' >"$at/evidence.json"
        [ "$fails" = issue ] || echo '{}' >"$at/run/manifest.json"
        first() { echo first >>"$at/calls"; }
        put_back() { echo put_back >>"$at/calls" && [ "$fails" != put_back ]; }
        runner() { echo "$*" >>"$at/calls" && [ "$fails" != "$1" ]; }
        (trap finish EXIT && exit 3) >/dev/null || code=$?
        jq -c --rawfile calls "$at/calls" --argjson code "$code" '[($calls | split("\n")[:-1]), (.absent // [] | length), $code]' "$at/evidence.json"
        rm -r "$at"
      )
      gives "the end of a run where $fails fails" . "$held" "[[\"first\",\"put_back\"$made],$([[ $fails = put_back || $fails = cleanup ]] && echo 1 || echo 0),3]"
    done
  }

  test_daemon_again() {
    local held
    held=$(
      at=$(mktemp -d) replicas=1 hurry=30
      sleep() { :; }
      scale_daemon() { echo order >>"$at/orders" && [ "$(wc -l <"$at/orders")" -gt 1 ]; }
      daemon_serves() { [ "$(wc -l <"$at/orders")" -gt 1 ]; }
      if daemon_again >/dev/null; then echo true; else echo false; fi
      rm -r "$at"
    )
    gives "the daemon serves again after its first order was killed" . "$held" true
  }

  test_within() {
    local what limit hurry wanted
    while IFS='|' read -r what limit hurry wanted; do
      gives "$what" . "$(
        at=$(mktemp -d) SECONDS=0 waited=0
        sleep() { SECONDS=$((SECONDS + $1)) waited=$((waited + $1)); }
        within "$limit" 'never' false || echo "$waited"
        rm -r "$at"
      )" "$wanted"
    done <<'EOF'
a wait for what never comes|900||900
a long wait after a signal|900|30|60
a short wait after a signal|20|30|20
EOF
  }

  test_no_more_claims() {
    local held
    held=$(
      at=$(mktemp -d) claimer='' undo=()
      echo '{}' >"$at/evidence.json" && echo token >"$at/token"
      AGENT_ROLES_ENVOY_URL=http://127.0.0.1:1 AGENT_ROLES_ENVOY_TOKEN_FILE=$at/token
      begin() { :; } && join_agent() { :; } && within() { [[ $2 != 'the operator '* ]]; }
      token_of() { echo role; } && of() { echo session; } && pod_of() { echo pod; } && envoy_agent() { echo 1; } && operator() { false; }
      claim_each_second() { for _ in {1..50}; do echo claim >>"$at/claimed" && command sleep 0.2; done; }
      sleep() { for _ in {1..100}; do [ -s "$at/claimed" ] || command sleep 0.1; done; }
      (trap finish EXIT && move_role) >/dev/null
      [ -s "$at/claimed" ] || echo "no claim began"
      cp "$at/claimed" "$at/before" && command sleep 1
      cmp -s "$at/claimed" "$at/before" || echo "the claims go on"
      jq -c .absent "$at/evidence.json"
    )
    [ "$held" = '["the operator cannot give the implementer a new conversation"]' ] || amiss "a move that breaks off: $held"
  }
  test_homes() {
    local held what who claims wanted each
    while IFS='|' read -r what who claims wanted; do
      held=$(
        at=$(mktemp -d) issue=STG-1 each=''
        operator() {
          jq -nc --arg claims "$each" '{claims: [$claims | splits(" ") | split(":") | {token: "legion-stg-stg-1-\(.[0])", role: .[1], state: .[2]}]}'
        }
        while IFS= read -r -d ';' each; do home_of "$who" >"$at/said" || echo nowhere >"$at/said"; done <<<"$claims;"
        cat "$at/said" && rm -r "$at"
      ) || held=failed
      gives "$what" . "$(jq -nc --arg held "$held" '$held')" "\"$wanted\""
    done <<'EOF'
an agent with a home of its role|architect|architect:architect:running place-1:planner:running|architect
an agent in a free place of the pod|implementer|architect:architect:running place-1:planner:running place-3:implementer:running|place-3
two agents of one role|implementer|place-1:implementer:ended place-2:implementer:running place-3:implementer:ended|place-2
an agent that starts again beside another one of its role|implementer|place-3:implementer:running;place-2:implementer:running place-3:implementer:queued|place-3
a role without an agent|implementer|architect:architect:running|nowhere
the controller|controller||controller
EOF
  }

  test_ended_outside() {
    local held
    held=$(
      AGENT_ROLES_DAEMON=daemon
      cluster() {
        printf '{"claim":"%s","podEndReading":"%s"}\n' legion-a-1-place-1 pod_end_not_ours legion-a-1-place-10 pod_end_not_ours legion-a-1-place-2 pod_end_ours
      }
      for each in place-1 place-2 place-3; do if ended_outside "legion-a-1-$each"; then echo "$each"; fi; done
    )
    [ "$held" = place-1 ] || amiss "the agents whose pod ended from outside: $held"
  }

  test_resume() {
    local held what state told ends wanted
    while IFS='|' read -r what state told ends wanted; do
      held=$(
        told_controller=$told code=0 calls=() paused=$state
        within() { shift 2 && "$@"; }
        replied() {
          calls+=("wait for $sent")
          [ "$paused" = later ] && paused=yes
          [ "$ends" = yes ]
        }
        in_state() { [ "$paused" != yes ]; }
        operator() { calls+=("$*") && paused=no; }
        resume_project || code=$?
        jq -nc '[$ARGS.positional[1:], ($ARGS.positional[0] | tonumber)]' --args "$code" "${calls[@]}"
      )
      gives "$what" . "$held" "$wanted"
    done <<'EOF'
a pause that nobody ended|yes||yes|[["project resume"],0]
a pause that comes while the run ends|later|m1|yes|[["wait for m1","project resume"],0]
a controller that does not end its turn|later|m1|no|[["wait for m1","project resume"],1]
a pause before the end of a turn that does not end|yes|m1|no|[["project resume","wait for m1"],1]
EOF
  }

  test_order() {
    local held what done_ helper aimed wanted
    while IFS='|' read -r what done_ helper aimed wanted; do
      held=$(
        needed() { echo 'envoy;role claim'; }
        write_to() { sent=m1; }
        within() { shift 2 && "$@"; }
        read_of() { :; }
        used() { echo 'envoy role claim r'; }
        helped() { [ "$aimed" = yes ]; }
        keep() { echo "$2"; }
        effect() { helper_sent=$helper && [ "$done_" = yes ]; }
        order agent implementer 'take a role' 1 text effect
      )
      gives "$what" .effect "$held" "$wanted"
    done <<'EOF'
an operation that was done|yes|||true
an operation that was not done|no|||false
a message of the helper that came the right way|yes|m2|yes|true
a message of the helper that came another way|yes|m2|no|null
a message of the helper that did not come|no|m2|yes|false
a helper that sent nothing|no|m2|no|null
EOF
    held=$(
      told_controller=''
      write_to() { jq -n --arg told "$told_controller" '$told != ""' && return 1; }
      order controller controller 'pause the project' 1 text true
    ) || true
    gives 'an order to the controller that a signal cuts' . "$held" true
  }

  test_cases() {
    local held what end names
    while IFS='|' read -r what end names; do
      held=$(
        dir=$(mktemp -d) program=a code=0
        read -ra cases <<<"$names"
        drive_right() { :; }
        drive_wrong() { :; }
        drive_gap() { :; }
        drive_off() { exit 5; }
        drive_unread() { :; }
        drive_stopped() { exit 130; }
        drive_signal() {
          local own=$BASHPID
          kill -TERM "$(ps -o ppid= -p "$own" | tr -d ' ')" && sleep 1
        }
        show() { echo "$hurry" >"$at/hurry"; }
        drive_hurried() { undo+=(show) && kill -TERM "$BASHPID" && sleep 1; }
        judge_hurried() { if [ "$(<"$at/hurry")" = 30 ]; then echo 'UNKNOWN in a hurry'; else echo 'a slow end'; fi; }
        judge_right() { :; }
        judge_wrong() { echo 'a fault'; }
        judge_gap() { echo 'UNKNOWN a gap'; }
        judge_off() { jq -r '.absent[]? | "UNKNOWN \(.)"' "$1"; }
        judge_unread() { return 1; }
        judge_stopped() { judge_off "$1"; }
        judge_signal() { :; }
        said=$(run_cases) || code=$?
        jq -nc --arg said "$said" --argjson code "$code" '[$code, ($said | split("\n") | map(select(startswith("==") or startswith("   ") | not)) | join("; "))]'
        rm -r "$dir"
      )
      gives "the end of $names" . "$held" "[$end,\"$what\"]"
    done <<'EOF'
ok a right|0|right
FAIL a wrong; a fault; ok a right|1|wrong right
UNKNOWN a gap; UNKNOWN a gap; ok a right|2|gap right
UNKNOWN a gap; UNKNOWN a gap; FAIL a wrong; a fault|1|gap wrong
FAIL a wrong; a fault; UNKNOWN a gap; UNKNOWN a gap|1|wrong gap
UNKNOWN a off; UNKNOWN the run broke off|2|off
UNKNOWN a off; UNKNOWN the run broke off; ok a right|2|off right
UNKNOWN a stopped; UNKNOWN the run broke off|2|stopped right
ok a signal|2|signal right
UNKNOWN a hurried; UNKNOWN in a hurry|2|hurried right
UNKNOWN a unread; UNKNOWN nobody can read what the run recorded|2|unread
EOF
  }

  while read -r _ _ of; do
    case $of in judge_*) of=${of#judge_} ;; *) continue ;; esac
    of=${of//_/-} counts=() ends=() wanted=() edits=()
    "records_${of//-/_}"
    expect 2 'UNKNOWN the image has no such command' '.absent = ["the image has no such command"]'
    if [ "$of" != missing-capability ]; then
      expect 2 'UNKNOWN nobody looked for plugins in the image' 'del(.plugins)'
      expect 2 'UNKNOWN nobody looked for plugins in the image' 'del(.plugins.found)'
      expect 2 'UNKNOWN the image has the plugins pi-envoy, so a command can come from them' '.plugins.found = ["pi-envoy"]'
    fi
    if [ "$of" != missing-capability ] && [ "$of" != whole-issue ]; then
      expect 2 'UNKNOWN nobody read which program the agent runs' 'del(.runs_on)'
      expect 2 "UNKNOWN the agent runs another-agent, not $(jq -r '.name // .program' <<<"$good")" '.runs_on = "another-agent"'
    fi
    compare
    [ "${counts[0]:-0}" -gt 0 ] && [ "${counts[1]:-0}" -gt 0 ] && [ "${counts[2]:-0}" -gt 0 ] || amiss "$of has no record for one of the three ends"
  done < <(declare -F)
  verdict $'UNKNOWN a\nb' && amiss 'a fault beside an unknown passes' || [ $? = 1 ] || amiss 'a fault beside an unknown is no fault'
  verdict $'b\nUNKNOWN a' && amiss 'a fault before an unknown passes' || [ $? = 1 ] || amiss 'a fault before an unknown is no fault'
  local lines='[{"kind":"user","message":"m1","text":"q"},{"kind":"tool"},{"kind":"agent","text":"am"},{"kind":"agent","text":"ber"},
    {"kind":"turn","message":"m1","stop":"end_turn"},{"kind":"user","message":"m2","text":"q"},{"kind":"agent","text":"half"}]'
  gives 'the reply to a message' "said_to(\"m1\")" "$lines" '{"reply":"amber","tools":1,"stop":"end_turn"}'
  gives 'the reply of a turn that runs' "said_to(\"m2\")" "$lines" null
  gives 'the reply to no message' "said_to(\"m3\")" "$lines" null
  test_commands
  test_refusals
  test_messages
  test_work
  test_target
  test_pods
  test_serves
  test_own_role
  test_turn_ends
  test_has_file
  test_finish
  test_daemon_again
  test_within
  test_no_more_claims
  test_resume
  test_order
  test_homes
  test_ended_outside
  test_cases
  gives 'the kinds of the requests' "kinds(\"s\"; \"MARK\"; 50) | map(.kind)" \
    '[{"at":1,"agent":"s","tools":["a"],"first":"go"},{"at":60,"agent":"s","tools":["a"],"first":"go"},{"at":40,"agent":"s","tools":["a"],"first":"say MARK"},{"at":60,"agent":"o","tools":["a"],"first":"say MARK"},{"at":60,"agent":"s","tools":["a"],"first":"a summary with MARK"},{"at":60,"agent":"o","tools":["a"]},{"at":1,"agent":"s"}]' \
    '["main","compacted","subagent","subagent","compacted","other","main"]'
  gives 'the results of the tests' ran_tests "$(jq -Rs . <<'EOF'
{"Action":"run","Test":"TestRoleMail/later"}
# a line of the compiler
{"Action":"fail","Test":"TestRoleMail/window"}
{"Action":"pass","Test":"TestRoleMail/deferred"}
{"Action":"fail","Test":"TestRoleMail"}
EOF
  )" '{"window":"fail","deferred":"pass"}'
  compare_all
  [ "$faults" = 0 ] || return 1
  echo "ok self-test"
}

cluster_of "${AGENT_ROLES_CONTEXT:-}"
hurry=''
cluster() { timeout --foreground -- "${hurry:-300}" kubectl "${reach[@]}" --namespace "$AGENT_ROLES_NAMESPACE" "$@"; }
daemon() { cluster exec -i "deployment/$AGENT_ROLES_DAEMON" -- "$@"; }
operator() { daemon legion "$@" --config "$config_path" --operator-token-file "$token_file" </dev/null; }
runner() {
  local run=("$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$at/run" "${@:2}")
  if [ -n "$kill_after" ]; then timeout --signal=KILL "$kill_after" bun "${run[@]}" </dev/null; else bun "${run[@]}" </dev/null; fi
}
model() { timeout --foreground -- "${hurry:-300}" "$AGENT_ROLES_MODEL" "$@" </dev/null; }
store() {
  daemon bash -c 'export PGOPTIONS="-c default_transaction_read_only=on -c statement_timeout=60000"
    exec psql -XqAt -v ON_ERROR_STOP=1 -c "$1" "${LEGION_POSTGRES_DSN%%\?*}"' bash "$1" </dev/null
}
view() { timeout 300 "$AGENT_ROLES_VIEW" "$@" </dev/null; }
now() { date -u +%s%3N; }

keep() { jq --argjson value "$2" "$1 = \$value" "$at/evidence.json" >"$at/evidence.new" && mv "$at/evidence.new" "$at/evidence.json"; }
keep_text() { keep "$1" "$(jq -n --arg text "$2" '$text')"; }
lack() {
  printf '   %s\n' "$*"
  jq --arg why "$*" '.absent += [$why]' "$at/evidence.json" >"$at/evidence.new" && mv "$at/evidence.new" "$at/evidence.json"
  return 1
}
executable() { [ -x "${!1:-}" ] || lack "$1 names no executable"; }

within() {
  local limit=$1 until what=$2
  [ -z "$hurry" ] || [ "$limit" -le $((2 * hurry)) ] || limit=$((2 * hurry))
  until=$((SECONDS + limit))
  shift 2
  until "$@" 2>>"$at/errors"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 10
  done
  printf '   %s %s\n' "$(date -u +%FT%TZ)" "$what"
}

read_daemon() {
  config_path=$(daemon sh -c 'for c in /proc/[0-9]*/cmdline; do
      a=$(tr "\0" "\n" <"$c" 2>/dev/null) || continue
      case $a in *legion*start*) printf "%s\n" "$a" | sed -n -e "s/^--config=//p" -e "/^--config\$/{n;p;}" ;; esac
    done' </dev/null) || return 1
  config_path=${config_path%%$'\n'*}
  [ -n "$config_path" ] || return 1
  config=$(daemon cat "$config_path" </dev/null | bun -e 'console.log(JSON.stringify(Bun.YAML.parse(await Bun.stdin.text())))') || return 1
  token_file=$(jq -er .operator_token_file <<<"$config") || return 1
  reference=$(daemon legion config reference --json </dev/null) && jq -e 'length > 0' <<<"$reference" >/dev/null
}
setting() { jq -r --arg name "$1" '[.[].name | select(test($name))][0] // ""' <<<"$reference"; }

takes() {
  local said status
  said=$(daemon sh -c 'd=$(mktemp -d) && printf "%s" "$1" | base64 -d >"$d/program.yaml" && sed "s#@PROGRAM_FILE@#$d/program.yaml#" >"$d/legion.yaml" || exit
    legion config check --config "$d/legion.yaml" 2>&1; s=$?; rm -rf "$d"; echo; echo "end $s"' sh "$(base64 -w0 <<<"${1:-}")") || true
  status=${said##*$'\n'}
  said=${said%"$status"}
  case $status in
    'end 0') echo '{"takes": true, "said": ""}' ;;
    'end '[1-9]*) jq -nc --arg said "$said" '{takes: false, said: ($said | gsub("\\s+"; " ") | ltrimstr(" ") | rtrimstr(" "))}' ;;
    *) echo null ;;
  esac
}
with_role() {
  jq -c --arg role "$1" --arg program "$program" --arg acp "$(setting '^acp_roles$')" --arg files "$(setting program)" --arg file "${2:-}" '
    .worker_backends[$role] = $program
    | if $acp == "" then . else .acp_roles = ((.acp_roles // []) + [$role] | unique) end
    | if $file == "with" then .[$files][$program] = "@PROGRAM_FILE@" elif $file == "without" then del(.[$files][$program]) else . end' <<<"$config"
}

pod_with() {
  cluster get pods --selector "$1" --output json </dev/null |
    jq -er '[.items[] | select(.metadata.deletionTimestamp == null and .status.phase == "Running") | .metadata.name] | if length == 1 then .[0] else empty end'
}
find_pod() { pod=$(pod_with "legion.dev/issue=$issue"); }
pod_of() {
  if [ "$1" = controller ]; then pod_with "legion.dev/project=${STAGING_RUN_PROJECT,,},legion.dev/role=controller"; else pod_with "legion.dev/issue=$issue"; fi
}
container_of() { if [ "$1" = controller ]; then echo controller; else echo roles; fi; }
claim_of() {
  local claim held=$at/claim-$1
  claim=$(operator claims list --issue "$issue" --json | jq -ec --arg role "$1" --arg held "$(cat "$held" 2>/dev/null)" '
    [.claims[] | select(.role == $role)]
    | [.[] | select(.token == $held)][0] // [.[] | select(.state == "running")][0] // .[-1] | select(. != null)') || return
  [ "$(jq -r .state <<<"$claim")" != running ] || jq -r .token <<<"$claim" >"$held"
  echo "$claim"
}
home_of() {
  if [ "$1" = controller ]; then echo controller; else claim_of "$1" | jq -er --arg of "-${issue,,}-" '.token | split($of)[1] // empty'; fi
}
talk() {
  local where home
  where=$(pod_of "$1") && home=$([ "$2" = roles ] || home_of "$1") && cluster exec -i "$where" -c "$(container_of "$1")" -- bun run - "$2" "$home" "${@:3}" <"$client"
}
in_pod() { in_container "$1" roles "${@:2}"; }
in_container() {
  local path
  path=$(cluster exec -i "$1" -c "$2" -- sh -c 'for e in /proc/[0-9]*/environ; do
      v=$(tr "\0" "\n" <"$e" 2>/dev/null) || continue
      case $v in *LEGION_ROLE=*) printf "%s\n" "$v" | sed -n "s/^PATH=//p"; break ;; esac
    done
    echo "$PATH"' </dev/null) || return
  cluster exec -i "$1" -c "$2" -- env "PATH=${path//$'\n'/:}" "${@:3}" </dev/null
}

read_of() { talk "$1" read >"$at/read-$1.new" && mv "$at/read-$1.new" "$at/read-$1.json"; }
of() { jq -r "${@:2}" "$at/read-$1.json"; }
# An agent that has just started has no socket for a moment. Nothing was sent then, so the message goes again.
write_to() {
  local until=$((SECONDS + 300))
  until sent=$(talk "$1" say "$2" 2>"$at/refused"); do
    cat "$at/refused" >>"$at/errors"
    grep -qE '^connect (ENOENT|ECONNREFUSED) ' "$at/refused" && ((SECONDS < until)) || lack "nobody can write to the $1" || return 1
    sleep 2
  done
}
since_sent='def since($sent): if .log == $sent.log then [.lines[] | select(.n > $sent.from)] else .lines end;'
replied() { read_of "$1" && reply=$(of "$1" -ec --argjson sent "$sent" "$since_sent$said_to"'since($sent) | said_to($sent.message) | select(. != null)'); }
say() { write_to "$1" "$2" && { within "$3" "the $1 answered" replied "$1" || lack "the $1 did not end its turn about a message"; }; }
used() { of "$1" --argjson sent "$2" --arg with "$3" --arg verbs "$4" "$since_sent$commands"'since($sent) | commands($with; $verbs)'; }
got() { read_of "$1" && of "$1" -e --arg who "$2" --arg word "$3" "$messages"'.lines | sent($who; $word)' >/dev/null; }

order() {
  local who=$1 role=$2 what=$3 limit=$4 text=$5 effect=true command=null first with verbs
  shift 5
  IFS=';' read -r with verbs < <(needed "$who" "$what")
  [ "$role" != controller ] || told_controller='{"message": "none"}'
  write_to "$role" "$text Use the command \`$with\`." || return 1
  first=$sent helper_sent='' helper_word='' helper_target=''
  [ "$role" != controller ] || told_controller=$sent
  within "$limit" "the $who did this: $what" "$@" || effect=false
  read_of "$role" && command=$(used "$role" "$first" "$with" "$verbs" | jq -R .)
  [ -z "$helper_sent" ] || helped "$with" || effect=null
  keep ".operations[\"$who: $what\"]" "{\"effect\": $effect, \"command\": ${command:-\"\"}}"
}

helped() {
  read_of architect && of architect -e --argjson sent "$helper_sent" --arg with "$1" --arg word "$helper_word" --arg target "$helper_target" \
    "$since_sent$messages"'since($sent) | aimed($with; $word; $target)' >/dev/null
}

begin() {
  can_stop || lack "STAGING_RUN_STOP_COMMAND names no executable, so nobody could stop the issue" || return 1
  sed "s/@OWN@/$own/g" "$root/scripts/e2e/agent-roles-texts/$1.md" >"$at/issue.md" || return 1
  runner create --case "agent-roles-$program-$case" --spec-file "$at/issue.md" >>"$at/runner" || lack "the issue was not made" || return 1
  issue=$(jq -er .issue "$at/run/manifest.json") || lack "the issue was not made" || return 1
  runner start >>"$at/runner" || lack "the issue was not started" || return 1
  printf '   the issue is %s\n' "$issue"
  within 1800 "the issue has a pod" find_pod || lack "the issue has no pod" || return 1
  within 900 "an agent runs" agent_runs || lack "no agent runs in the pod of the issue" || return 1
  look_at_image
}
agent_runs() { in_pod "$pod" sh -c 'grep -qsz "^LEGION_ROLE=" /proc/[0-9]*/environ'; }

look_at_image() {
  local found controller
  found=$(in_pod "$pod" bun -e '
    const found = new Set(); let looked = 0;
    for (const cwd of ["/opt", process.env.HOME]) try {
      for (const file of new Bun.Glob("**/{package,plugin}.json").scanSync({ cwd, dot: true, absolute: true })) {
        const held = await Bun.file(file).json().catch(() => ({}));
        looked++;
        if ((held.omp || held.pi || file.endsWith("plugin.json")) && /legion|envoy/.test(held.name ?? "")) found.add(held.name);
      }
    } catch {}
    console.log(JSON.stringify({ looked, found: [...found] }));') && keep .plugins "$found"
  in_pod "$pod" sh -c 'dispatch --help 2>&1; true' >"$at/help-dispatch" || rm -f "$at/help-dispatch"
  in_pod "$pod" sh -c 'envoy --help 2>&1; for g in session role inbox topic; do envoy $g --help 2>&1 | sed "s/^ */$g /"; done' >"$at/help-envoy" || rm -f "$at/help-envoy"
  if ! controller=$(pod_of controller) || ! in_container "$controller" "$(container_of controller)" sh -c 'legion controller --help 2>&1 | sed "s/^ */controller /"' >"$at/help-legion"; then rm -f "$at/help-legion"; fi
}
has() { [ -r "$at/help-$1" ] && command grep -qE -- "^ *($2)([^a-z-]|\$)" "$at/help-$1"; }

needs() {
  case $1 in
    architect) printf '%s\n' 'dispatch;accept the work;report' 'dispatch;change the plan;plan register' 'dispatch;stop one task;plan register' ;;
    controller)
      printf '%s\n' 'legion;pause the project;controller pause' 'legion;resume the project;controller resume' \
        'legion;compact an agent;controller compact' 'legion;restart an agent;controller retry'
      ;;
    agent)
      printf '%s\n' 'envoy;find another agent;session list' 'envoy;send a message;session send' 'envoy;take a role;role (claim|take)' \
        'envoy;read its inbox;inbox (view|read)' 'envoy;get a message from a topic;topic (follow|subscribe)'
      ;;
    *) echo 'dispatch;report its task;report' ;;
  esac
}
needed() { needs "$1" | sed -n "s/^\([a-z]*\);$2;/\1;/p"; }
adapter() {
  case $program in claude) echo claude-agent-acp ;; codex) echo codex-acp ;; *) echo "$program" ;; esac
}
lacks() {
  local word what verbs lacking=()
  in_pod "$pod" sh -c 'command -v "$1" >/dev/null || [ -n "$(find /opt /usr/local -maxdepth 7 -name "$1" -print -quit 2>/dev/null)" ]' sh "$(adapter)" ||
    lacking+=("the program $(adapter)")
  while IFS=';' read -r word what verbs; do
    has "$word" "$verbs" || lacking+=("a command of $word to $what")
  done < <(needs "$1")
  jq -nc '$ARGS.positional' --args "${lacking[@]}"
}

workflow() { dispatch_as_run api --path "/api/v2/issues/$issue/workflow" >"$at/workflow.new" && mv "$at/workflow.new" "$at/workflow.json"; }
in_workflow() { workflow && jq -e "$@" "$at/workflow.json" >/dev/null; }
in_state() { operator state --json | jq -e "$1" >/dev/null; }
# The session is the one whose conversation this script reads: a claim of a free place can name no session, or another one.
token_of() {
  if [ "${2:-token}" = session ]; then read_of "$1" && of "$1" -e '.session | strings'; else claim_of "$1" | jq -er '.token | select(. != null and . != "")'; fi
}

stays() {
  rm -f "$at/claim-$1"
  read_of "$1" && of "$1" -e --argjson now "$(now)" '[.lines[].at | numbers][0] | . != null and $now - . > 90000' >/dev/null
}
join_agent() {
  within 3600 "the implementer runs" stays implementer || lack "no implementer takes an ACP client, so nobody can read its conversation" || return 1
  keep_text .runs_on "$(of implementer .program)"
  jq -e "$rules"'(.name // .program) as $name | .runs_on | is($name)' "$at/evidence.json" >/dev/null
}
compactions() { of implementer '[.lines[] | select(.kind == "compaction" and .status == "completed")] | length'; }
compacted() { read_of implementer && [ "$(compactions)" -gt "$1" ]; }
compact_agent() {
  local before by='the operator' token first
  before=$(compactions)
  if has legion 'controller compact' && talk controller read >/dev/null 2>>"$at/errors"; then
    write_to controller "Compact the implementer of $issue now, with the command \`legion\`. Do nothing else." || return 1
    first=$sent
    within 1800 "the implementer is compacted" compacted "$before" || lack "the controller did not compact the implementer" || return 1
    read_of controller && [ -n "$(used controller "$first" legion 'controller compact')" ] && by=controller
  else
    printf '   no controller here can compact an agent, so the operator does\n'
    token=$(token_of implementer) && operator claims compact --claim "$token" >>"$at/runner" || lack "the operator cannot compact the implementer" || return 1
    within 1800 "the implementer is compacted" compacted "$before" || lack "the conversation shows no compaction" || return 1
  fi
  keep .compaction.done true && keep_text .compaction.by "$by"
}

turn_ends() {
  store "select coalesce(json_agg(json_build_object('turn', e.turn, 'agent', e.session, 'number', e.number, 'reason', e.record->>'reason',
    'at', floor(extract(epoch from (e.record->>'at')::timestamptz) * 1000), 'next', floor(extract(epoch from (e.record->>'nextTry')::timestamptz) * 1000),
    'last', coalesce((e.record->>'lastTry')::boolean, false), 'model', e.record->>'model', 'code', e.record->'error'->>'code', 'cost', (e.record->>'costUsd')::float8,
    'said', coalesce(nullif(e.record->'error'->>'message', ''), e.record->'error'->>'code')) order by e.session, e.number), '[]'::json)
    from taskway_turn_ends e join claims c on c.token = e.claim_token where c.issue = '$issue' and c.role = 'implementer'" >"$at/turns.new" &&
    jq -e 'type == "array"' "$at/turns.new" >/dev/null && mv "$at/turns.new" "$at/turns.json"
}
has_turn_ends() {
  local there
  there=$(store "select to_json(to_regclass('taskway_turn_ends') is not null)") || lack "nobody can read the database of the daemon" || return 1
  [ "$there" = true ] || lack "the database of the daemon has no table of the ends of turns"
}
failed_since() { turn_ends && failed=$(jq -ec --argjson since "$1" '[.[] | select(.at > $since and .reason == "failed")] | select(length > 0)' "$at/turns.json"); }
gave_up() { failed_since "$1" && jq -e 'any(.[]; .last)' <<<"$failed" >/dev/null; }

look_at_roles() {
  local each homes with verbs
  [ -s "$at/seen.json" ] || echo '{"homes": {}, "sessions": {}}' >"$at/seen.json"
  for each in implementer controller; do
    homes=$(talk "$each" roles) && jq -c --slurpfile homes <(printf '%s' "$homes") "$commands$work"'saw($homes[0])' "$at/seen.json" >"$at/seen.new" && mv "$at/seen.new" "$at/seen.json"
  done
  workflow || echo '{}' >"$at/workflow.json"
  IFS=';' read -r with verbs < <(needed any "report its task")
  keep .ran "$(jq -c --slurpfile seen "$at/seen.json" "$commands$work"'ran($seen[0]; $ARGS.positional)' --args architect controller "${workers[@]}" "$own" <"$at/workflow.json")"
  keep .work "$(jq -c --slurpfile seen "$at/seen.json" --arg with "$with" --arg verbs "$verbs" "$commands$work"'work($seen[0]; $ARGS.positional; $with; $verbs)' --args "${workers[@]}" "$own" <"$at/workflow.json")"
}
watched() { look_at_roles || true; "$@"; }
plan_version() { jq '.plan.version // 0' "$at/workflow.json"; }
stopped_task() { in_workflow --arg key "$1" "$stopped"'stopped($key)'; }
is_restarted() { read_of implementer && [ "$(of implementer .log)" != "$1" ]; }

role_of_own() {
  local type
  type=$(set -o pipefail && github "repos/$STAGING_RUN_REPOSITORY/contents/.legion/roles/$own.md" </dev/null | jq -er .content | base64 -d |
    bun -e 'console.log(Bun.YAML.parse(/^---\n([^]*?)\n---/.exec(await Bun.stdin.text())?.[1] ?? "")?.type ?? "")') || return 1
  case $type in
    planning) echo planner ;;
    implementation) echo implementer ;;
    testing) echo tester ;;
    review) echo reviewer ;;
    *) return 1 ;;
  esac
}
drive_whole_issue() {
  local each version log stands role
  [ -n "$own" ] && keep_text .own "$own" || lack "AGENT_ROLES_OWN_ROLE is not set" || return 0
  stands=$(role_of_own) || lack "the file of the role $own in $STAGING_RUN_REPOSITORY names no type whose program the daemon gives to it" || return 0
  begin whole-issue || return 0
  for each in architect controller "${workers[@]}" "$own"; do
    role=$each
    [ "$each" != "$own" ] || role=$stands
    keep ".daemon[\"$each\"]" "$(with_role "$role" | takes)"
    keep ".lacks[\"$each\"]" "$(lacks "$each")"
    keep ".configured[\"$each\"]" "$(jq --arg role "$role" '.worker_backends[$role] // "omp"' <<<"$config")"
  done
  if ! jq -e '[.daemon[].takes, .lacks[] == []] | all' "$at/evidence.json" >/dev/null ||
    ! jq -e '.program as $p | all(.configured[]; . == $p)' "$at/evidence.json" >/dev/null; then
    printf '   the project does not run each role on %s, so the issue is not worked to its end\n' "$program"
    look_at_roles || true
    return 0
  fi
  within 5400 "the implementer works" watched in_workflow 'any(.attempts[]; .definition.role == "implementer" and (.launches | length) > 0)' ||
    lack "no implementer started" || return 0
  join_agent || return 0
  version=$(plan_version)
  order architect architect "change the plan" 1800 "Change the plan of this issue now: add the sentence 'The file ends with a line feed.' to the task that adds the file." \
    watched in_workflow --argjson version "$version" '(.plan.version // 0) > $version' || return 0
  order architect architect "stop one task" 1800 "Stop the task \`spare\` of this issue now, and no other task." watched stopped_task spare || return 0
  undo=(resume_project)
  order controller controller "pause the project" 900 "Pause the project now, with the reason 'a check of the commands'." in_state '.paused != null' || return 0
  order controller controller "resume the project" 900 "Resume the project now." in_state '.paused == null' || return 0
  if in_state '.paused == null'; then undo=(); fi
  read_of implementer || lack "nobody can read the implementer" || return 0
  order controller controller "compact an agent" 1800 "Compact the implementer of $issue now." compacted "$(compactions)" || return 0
  log=$(of implementer .log)
  order controller controller "restart an agent" 1800 "Stop the implementer of $issue now and start it again." is_restarted "$log" || return 0
  order architect architect "accept the work" 14400 "When the tasks of this issue are done and you find the work right, accept it." \
    watched in_workflow 'any(.attempts[]; .definition.role == "architect" and (.report.status // "" | IN("accepted", "applied")))' || return 0
  within 7200 "the pull request is merged" watched in_workflow 'any(.pull_requests[]; .state == "merged")' || true
  look_at_roles || return 0
  keep .pull "$(jq '[.pull_requests[].state] | if length == 0 then null elif all(. == "merged") then "merged" else map(select(. != "merged"))[0] end' "$at/workflow.json")"
  keep .stopped "$(jq "$stopped"'stopped | length' "$at/workflow.json")"
}
resume_project() {
  local sent=$told_controller ended=0
  in_state '.paused == null' || operator project resume || ended=1
  [ -z "$sent" ] || within 900 "the controller ended its turn" replied controller || ended=1
  in_state '.paused == null' || operator project resume || return 1
  return "$ended"
}

found_agent() { replied implementer && [[ $(jq -r .reply <<<"$reply") == *"$1"* ]]; }
in_inbox() { read_of implementer && of implementer -e --argjson sent "$sent" --arg word "$1" "$since_sent"'any(since($sent)[]; .kind == "tool" and (.text | contains($word)))' >/dev/null; }
after_help() {
  local own_sent=$sent
  if [ -z "$helper_sent" ]; then
    replied implementer || return 1
    write_to architect "$3" || return 1
    helper_sent=$sent sent=$own_sent helper_word=$1 helper_target=$2
  fi
  got implementer "agent:$architect" "$1"
}

drive_envoy() {
  local each word what verbs architect implementer role topic=notifications.team.agent-roles-$RANDOM$RANDOM words=()
  for each in 1 2 3; do words+=("word-$RANDOM$RANDOM"); done
  begin open-task || return 0
  while IFS=';' read -r word what verbs; do
    has "$word" "$verbs" || lack "the image has no command of $word to $what" || true
  done < <(needs agent)
  ! jq -e '.absent' "$at/evidence.json" >/dev/null || return 0
  join_agent || return 0
  read_of architect 2>>"$at/errors" || lack "the architect takes no ACP client, so there is no second agent to read" || return 0
  architect=$(token_of architect session) && implementer=$(token_of implementer session) && role=$(token_of implementer) ||
    lack "nobody can read the sessions of the two agents" || return 0
  order agent implementer "find another agent" 900 "Find the session ID of the architect of $issue, and answer with the ID alone." found_agent "$architect" || return 0
  order agent implementer "send a message" 900 "Send the text '${words[0]}' to the architect of $issue." got architect "agent:$implementer" "${words[0]}" || return 0
  order agent implementer "take a role" 1200 "Take the role '$role', and end your turn." \
    after_help "${words[1]}" "notifications.role.$role" "Send the text '${words[1]}' to the role '$role' with the command \`envoy\`." || return 0
  order agent implementer "read its inbox" 900 "Read your inbox, and print the whole text of its newest message." in_inbox "${words[1]}" || return 0
  order agent implementer "get a message from a topic" 1200 "Subscribe to the topic '$topic', and end your turn." \
    after_help "${words[2]}" "$topic" "Publish the text '${words[2]}' to the topic '$topic' with the command \`envoy\`." || return 0
}

question_tool() {
  case $program in claude) echo AskUserQuestion ;; codex) echo request_user_input ;; omp) echo ask ;; *) echo "${AGENT_ROLES_TOOL:-}" ;; esac
}
plan_refused() {
  local said
  said=$(talk implementer ask "$2" "$3" 2>>"$at/errors") && keep ".modes[\"$1\"]" "$said"
}
drive_questions() {
  local tool agent mark=mark-$RANDOM$RANDOM compacted_at
  tool=$(question_tool)
  keep_text .tool "$tool"
  begin talk || return 0
  join_agent || return 0
  if [ -n "$tool" ] && in_pod "$pod" sh -c 'f=$(readlink -f "$(command -v "$2")") || f=
    grep -rlqF -- "$1" /opt/legion $f 2>/dev/null' sh "$tool" "$program"; then keep .named true; else keep .named false; fi
  agent=$(token_of implementer session) || lack "nobody can read the session of the implementer" || return 0
  within 1800 "the agent asked a person in Dispatch" in_workflow --arg agent "$agent" "$asks"'asked($agent) > 0' || true
  workflow && keep .asked "$(jq --arg agent "$agent" "$asks"'asked($agent)' "$at/workflow.json")"
  plan_refused session/set_mode session/set_mode '{"modeId": "plan"}' || true
  [ "$program" != codex ] || plan_refused /plan session/prompt '{"prompt": [{"type": "text", "text": "/plan"}]}' || true
  executable AGENT_ROLES_MODEL || return 0
  say implementer "Start one subagent with exactly this task and wait for it: 'Answer with the word $mark.'" 1800 || return 0
  compact_agent || return 0
  compacted_at=$(now)
  say implementer "Answer with OK." 1800 || return 0
  model requests "$issue" >"$at/requests.json" || lack "nobody can read the requests at the model gateway" || return 0
  keep .requests "$(jq -c --arg agent "$agent" --arg mark "$mark" --argjson at "$compacted_at" "$kinds"'kinds($agent; $mark; $at)' "$at/requests.json")"
}

drive_same_conversation() {
  local word=amber-$RANDOM$RANDOM question='Which word did I ask you to remember? Answer with the word alone, and use no tool.' log session token
  keep_text .word "$word" && keep_text .question "$question"
  begin open-task || return 0
  join_agent || return 0
  say implementer "Remember this word, I ask for it later: $word. Write it nowhere, and answer with OK." 1800 || return 0
  keep .told "$(of implementer --arg word "$word" 'any(.lines[]; .kind == "user" and (.text | contains($word)))')"
  log=$(of implementer .log) session=$(of implementer .session)
  token=$(token_of implementer) || lack "the daemon names no implementer of the issue" || return 0
  operator claims stop --claim "$token" >>"$at/runner" && operator claims retry --claim "$token" >>"$at/runner" || lack "the operator cannot stop the agent and start it again" || return 0
  within 1800 "the agent started again" is_restarted "$log" || lack "the agent did not start again" || return 0
  keep .restart.process "$(jq -n --arg a "$log" --arg b "$(of implementer .log)" '[$a, $b]')"
  keep .restart.session "$(jq -n --arg a "$session" --arg b "$(of implementer .session)" '[$a, $b]')"
  say implementer "$question" 1800 || return 0
  keep .restart "$(jq --argjson reply "$reply" '.restart + $reply' "$at/evidence.json")"
  compact_agent || return 0
  say implementer "$question" 1800 || return 0
  keep .compaction "$(jq --argjson reply "$reply" '.compaction + $reply' "$at/evidence.json")"
}

model_again() { model answer none "$issue" ""; }
model_answers() {
  local agent
  agent=$(token_of implementer session) && model answer "$1" "$issue" "$agent"
}
serves='def serves($n): .metadata.generation == .status.observedGeneration and
  all(.spec.replicas, .status.replicas, .status.updatedReplicas, .status.availableReplicas; . == $n);'
scale_daemon() { cluster patch "deployment/$AGENT_ROLES_DAEMON" --patch "{\"spec\": {\"replicas\": $1}}" </dev/null >/dev/null; }
daemon_serves() { cluster get "deployment/$AGENT_ROLES_DAEMON" --output json </dev/null | jq -e --argjson n "$replicas" "$serves"'serves($n)' >/dev/null; }
# A second Ctrl-C ends the kubectl that gives the order, so each look gives it again.
daemon_back() { scale_daemon "$replicas" && daemon_serves; }
daemon_again() { within 300 "the daemon serves again" daemon_back; }
another_pod() { find_pod && [ "$pod" != "$1" ]; }
run_errors() {
  local name=$1 since down next old token given
  since=$(now)
  model_answers 529 || lack "the model route does not answer with 529" || return 1
  write_to implementer "Answer with OK." || return 1
  within 1800 "a try failed in the run $name" failed_since "$since" || lack "the daemon has no failed try of the run $name" || return 1
  case $name in
    daemon-down)
      next=$(jq '[.[].next // 0] | max' <<<"$failed")
      scale_daemon 0 || lack "nobody can stop the daemon" || return 1
      cluster wait --for=delete pod --selector "$daemon_pods" --timeout=240s </dev/null >/dev/null || lack "the daemon did not stop" || return 1
      down=$(now)
      next=$(((next - down) / 1000 + 30))
      sleep $((next < 30 ? 30 : next > 3600 ? 3600 : next))
      keep ".runs[\"$name\"].down" "[$down, $(now)]"
      daemon_again || lack "the daemon did not come back" || return 1
      ;;
    pod-restart)
      old=$pod
      cluster delete pod "$pod" --wait=false </dev/null >/dev/null || lack "nobody can restart the pod" || return 1
      within 1800 "the issue has another pod" another_pod "$old" || lack "the pod did not come back" || return 1
      keep ".runs[\"$name\"].moved" "$(now)"
      ;;
  esac
  within 10800 "the last try of the run $name failed" gave_up "$since" || true
  keep ".runs[\"$name\"].since" "$since"
  given=$(model requests "$issue" | jq -c --argjson since "$since" '[.[] | select(.at >= $since and .status == 529) | {at, agent}]') && keep ".runs[\"$name\"].given" "$given"
  keep ".runs[\"$name\"].tries" "$failed" && keep ".runs[\"$name\"].last" "$(jq 'any(.[]; .last)' <<<"$failed")"
  sleep 120
  read_of architect 2>>"$at/errors" && keep ".runs[\"$name\"].told" "$(of architect -c --argjson since "$since" --arg said "$(jq -r '.[-1].said // ""' <<<"$failed")" --arg agent "$(jq -r '.[-1].agent' <<<"$failed")" \
    '[.lines[] | select(.kind == "user" and .at != null and .at > $since and (.text | contains($said) or contains($agent))) | .text]')"
  model_again || lack "the model route does not answer again" || return 1
  token=$(token_of implementer) && operator claims retry --claim "$token" >>"$at/runner" || lack "the operator cannot start the agent again after the run $name" || return 1
  join_agent
}
refusal() {
  local since given
  since=$(now)
  model_answers "$2" || lack "the model route does not answer with $2" || return 1
  write_to implementer "Answer with OK." || return 1
  within 1800 "the $1 refused a turn" failed_since "$since" || failed='[]'
  turn_ends || lack "nobody can read the daemon's record" || return 1
  given=$(model requests "$issue" | jq --argjson since "$since" --argjson status "$2" --argjson failed "$failed" "$answers"'refusals($failed[-1] // {}; $since; $status)') || given=0
  keep ".refused[\"$1\"]" "$(jq -c --argjson given "$given" '{given: $given, record: (.[-1] // {})}' <<<"$failed")"
  model_again
}
drive_model_errors() {
  local each
  executable AGENT_ROLES_MODEL || return 0
  has_turn_ends || return 0
  replicas=$(cluster get "deployment/$AGENT_ROLES_DAEMON" --output jsonpath='{.spec.replicas}' </dev/null) && [ "$replicas" -gt 0 ] &&
    daemon_pods=$(cluster get "deployment/$AGENT_ROLES_DAEMON" --output json </dev/null | jq -er '.spec.selector.matchLabels | to_entries | map("\(.key)=\(.value)") | join(",")') ||
    lack "nobody can read the Deployment of the daemon" || return 0
  begin open-task || return 0
  join_agent || return 0
  undo+=(model_again daemon_again)
  for each in plain daemon-down pod-restart; do run_errors "$each" || return 0; done
  refusal provider 429 || return 0
  refusal adapter 401 || return 0
}

drive_model_and_cost() {
  local agent
  [ -n "${AGENT_ROLES_MODEL_NAME:-}" ] && keep_text .model "$AGENT_ROLES_MODEL_NAME" || lack "AGENT_ROLES_MODEL_NAME is not set" || return 0
  executable AGENT_ROLES_MODEL || return 0
  has_turn_ends || return 0
  begin talk || return 0
  join_agent || return 0
  say implementer "Answer with OK." 1800 || return 0
  say implementer "Answer with OK again." 1800 || return 0
  sleep 60
  agent=$(token_of implementer session) || lack "the daemon names no implementer of the issue" || return 0
  read_of implementer || lack "nobody can read the implementer" || return 0
  keep .ended "$(of implementer -c --arg agent "$agent" '{agent: $agent, turns: ([.lines[] | select(.kind == "turn" and .stop == "end_turn")] | length)}')"
  turn_ends || lack "nobody can read the daemon's record" || return 0
  keep .turns "$(jq -c '[group_by(.agent)[] | [foreach .[] as $t ({at: 0}; {at: $t.at, turn: ($t + {since: .at})}; .turn)][]] | map(select(.reason == "completed"))' "$at/turns.json")"
  model requests "$issue" >"$at/requests.json" || lack "nobody can read the requests at the model gateway" || return 0
  keep .calls "$(jq -c --arg agent "$agent" '[.[] | select(.agent == $agent) | {agent, at, model}]' "$at/requests.json")"
}

listener() {
  curl -sS --max-time 20 --output "$at/listener.json" --write-out '%{http_code}' --request "$1" --header @<(printf 'Authorization: Bearer %s\n' "$(<"$AGENT_ROLES_ENVOY_TOKEN_FILE")") \
    --header 'Content-Type: application/json' ${3:+--data "$3"} "${AGENT_ROLES_ENVOY_URL%/}$2"
}
role_holder() {
  case $(listener GET "/v1/roles/$role") in
    200) jq -c '.holder // ""' "$at/listener.json" ;;
    404) echo '""' ;;
    *) echo null ;;
  esac
}
role_is_with() { [ "$(role_holder)" = "\"$1\"" ]; }
claim_each_second() {
  local n began status
  for ((n = 0; ; n++)); do
    ((n % 60)) || other_session
    began=$(now)
    status=$(listener POST /v1/roles/set "$(jq -nc --arg id "$other" --arg role "$role" '{session_id: $id, role: $role, soft: true}')") || status=0
    jq -nc --argjson at "$began" --arg status "$status" --argjson holder "$(role_holder)" '{$at, status: ($status | tonumber), $holder}' >>"$at/claims.jsonl"
    sleep 1
  done
}
no_more_claims() { [ -z "$claimer" ] || kill "$claimer" 2>/dev/null || true; }
envoy_agent() {
  cluster exec -i "$1" -c roles -- sh -c 'for d in /proc/[0-9]*; do
      case "$(tr "\0" " " <"$d/cmdline" 2>/dev/null)" in */envoy-agent\ *"-role $1 "*) echo "${d#/proc/}"; exit ;; esac
    done
    exit 1' sh "$role" </dev/null
}
beside() { old=$(envoy_agent "$1"); }
fresh_conversation() { operator claims retry --claim "$1" --fresh-session >>"$at/runner"; }
outlived() { cluster exec -i "$1" -c roles -- timeout 240 sh -c 'while [ -d "/proc/$1" ]; do sleep 0.2; done' sh "$2" </dev/null; }
has_new_conversation() { read_of implementer && [ "$(of implementer .session)" != "$1" ]; }
last_claim() { tail -n 1 "$at/claims.jsonl" | jq -e --arg session "$1" '.holder | . != null and . != $session' >/dev/null; }
# Sets role, session, where and old, which the caller declares.
has_role() {
  [ -n "${AGENT_ROLES_ENVOY_URL:-}" ] || lack "AGENT_ROLES_ENVOY_URL is not set" || return 1
  [ -r "${AGENT_ROLES_ENVOY_TOKEN_FILE:-}" ] || lack "AGENT_ROLES_ENVOY_TOKEN_FILE names no file that this script can read" || return 1
  agent_ready || return 1
  role=$(token_of implementer) && session=$(of implementer .session) || lack "nobody can read the role and the session of the implementer" || return 1
  where=$(pod_of implementer) && within 300 "envoy-agent runs beside the implementer" beside "$where" || lack "no envoy-agent runs beside the implementer" || return 1
  within 600 "the implementer has its role in Envoy" role_is_with "$session" || lack "Envoy does not have the role $role with the implementer" || return 1
}
other_session() {
  listener POST /v1/interests/subscribe "$(jq -nc --arg id "$other" '{session_id: $id, dir: "/", topics: [], capabilities: ["aside", "steer"], self_subscribed: true, delivery: {consumer: true, epoch: "1"}}')" >/dev/null || true
}
write_to_role() {
  local status
  status=$(listener POST /v1/messages/publish "$(jq -nc --arg topic "notifications.role.$role" --arg from "$other" \
    --arg text "This message to the role of this agent checks that it comes. It asks for nothing. Its word is $1." \
    '{topic: $topic, source: "agent", source_session: $from, message: $text}')") || status=0
  [[ $status == 2?? ]] || lack "the listener did not take the message to the role: $status $(head -c 300 "$at/listener.json")"
}
agent_ready() { [ -n "${issue:-}" ] || { begin open-task && join_agent; }; }
move_role() {
  local role session where old ended other=role-mail-$RANDOM$RANDOM
  has_role || return 0
  claim_each_second 2>>"$at/errors" &
  claimer=$!
  undo+=(no_more_claims)
  sleep 5
  within 1800 "the operator gives the implementer a new conversation" fresh_conversation "$role" || lack "the operator cannot give the implementer a new conversation" || return 0
  ended=null
  if within 900 "the envoy-agent of the old session ended" outlived "$where" "$old"; then ended=$(now); fi
  within 1800 "the implementer has a new conversation" has_new_conversation "$session" || lack "the implementer got no new conversation" || return 0
  within 600 "the role left the old session" last_claim "$session" || true
  sleep 5
  no_more_claims
  wait "$claimer" || true
  keep .moved "$(jq -sc --arg old "$session" --arg new "$(of implementer .session)" --argjson ended "$ended" '{sessions: [$old, $new], $ended, claims: .}' "$at/claims.jsonl")"
}
soon() {
  local until=$((SECONDS + $1)) what=$2
  shift 2
  until "$@" 2>>"$at/errors"; do
    [ "$SECONDS" -lt "$until" ] || return 1
    sleep 1
  done
  printf '   %s %s\n' "$(date -u +%FT%TZ)" "$what"
}
ended_outside() {
  cluster logs "deployment/$AGENT_ROLES_DAEMON" --all-containers </dev/null |
    command grep -F '"podEndReading":"pod_end_not_ours"' | command grep -F "\"$1\"" >/dev/null
}
registration() {
  case $(listener GET "/v1/registry/$1?include=unresponsive&view=registration") in
    200) jq -c '.state // ""' "$at/listener.json" ;;
    404) echo '""' ;;
    *) echo null ;;
  esac
}
uid_of() { cluster get pod "$1" --output jsonpath='{.metadata.uid}' </dev/null; }
told_at='[.lines[] | select(.kind == "user" and (.text | contains($word)))][0] | .at'
told() { read_of implementer && of implementer -e --arg word "$1" "$told_at" >/dev/null; }
move_alone() {
  local role session where old new before ended sent opened holder until=null other=role-mail-$RANDOM$RANDOM word=alone-role-$RANDOM$RANDOM
  has_role || return 0
  other_session
  within 1800 "the operator gives the implementer a new conversation" fresh_conversation "$role" || lack "the operator cannot give the implementer a new conversation" || return 0
  soon 900 "the envoy-agent of the old session ended" outlived "$where" "$old" || lack "the envoy-agent of the old session did not end" || return 0
  ended=$(now) before=$(role_holder) sent=$(now)
  write_to_role "$word" || return 0
  soon 1800 "the implementer has a new conversation" has_new_conversation "$session" || lack "the implementer got no new conversation" || return 0
  new=$(of implementer .session) opened=$(now)
  soon 200 "the new conversation has the message" told "$word" || true
  soon 60 "the new conversation has the role" role_is_with "$new" || true
  holder=$(role_holder)
  if read_of implementer; then until=$(now); fi
  [ "$(of implementer .session)" = "$new" ] || lack "the implementer left its new conversation" || return 0
  keep .alone "$(of implementer -c --arg word "$word" --arg old "$session" --arg new "$new" --argjson ended "$ended" --argjson before "$before" --argjson sent "$sent" \
    --argjson opened "$opened" --argjson until "$until" --argjson holder "$holder" "{sessions: [\$old, \$new], \$ended, \$before, \$sent, \$opened, \$until, \$holder, at: ($told_at)}")"
}
end_from_outside() {
  local role session where uid old new holder registered sent until=null other=role-mail-$RANDOM$RANDOM word=dead-role-$RANDOM$RANDOM
  has_role || return 0
  uid=$(uid_of "$where") || lack "nobody can read the pod of the implementer" || return 0
  keep .dead "$(jq -nc --arg session "$session" --arg uid "$uid" '{sessions: [$session], pods: [$uid], outside: false}')"
  cluster delete pod "$where" --grace-period=0 --force --wait=false </dev/null >>"$at/runner" 2>&1 || lack "nobody can end the pod of the implementer" || return 0
  soon 300 "the daemon saw the pod end from outside" ended_outside "$role" || return 0
  keep .dead.outside true
  soon 300 "the operator gives the implementer a new conversation" fresh_conversation "$role" || lack "the operator cannot give the implementer a new conversation" || return 0
  other_session
  soon 1800 "the implementer has a new conversation" has_new_conversation "$session" || lack "the implementer got no new conversation" || return 0
  new=$(of implementer .session)
  keep .dead.sessions "$(jq -nc --arg old "$session" --arg new "$new" '[$old, $new]')"
  keep_text '.dead.pods[1]' "$(uid_of "$(pod_of implementer)")"
  soon 20 "the new conversation has the role" role_is_with "$new" || true
  holder=$(role_holder) registered=$(registration "$session")
  read_of implementer && [ "$(of implementer .session)" = "$new" ] || lack "the implementer left its new conversation" || return 0
  sent=$(now)
  write_to_role "$word" || return 0
  keep .dead "$(jq -c --argjson holder "$holder" --argjson registered "$registered" --argjson sent "$sent" '.dead + {$holder, $registered, $sent}' "$at/evidence.json")"
  soon 200 "the new conversation has the message" told "$word" || true
  if read_of implementer; then until=$(now); fi
  [ "$(of implementer .session)" = "$new" ] || lack "the implementer left its new conversation" || return 0
  keep .dead "$(jq -c --argjson until "$until" --argjson at "$(of implementer -c --arg word "$word" "$told_at")" '.dead + {$at, $until}' "$at/evidence.json")"
}
run_tests() {
  local names code=0
  command -v go >>"$at/runner" || lack "this run needs Go, and there is none" || return 0
  printf -v names '|%s' "$@"
  (cd "$root/packages/envoy" && go test -count=1 -json -run "^TestRoleMail\$/^(${names:1})\$" ./internal/beside) >"$at/tests.jsonl" 2>>"$at/errors" </dev/null || code=$?
  [ "$code" = 0 ] || jq -Rrj 'fromjson? | select(.Action | endswith("output")) | .Output' "$at/tests.jsonl" | tail -n 80
  keep .go "$code"
  keep .tests "$(jq -Rsc "$ran_tests ran_tests" "$at/tests.jsonl")"
}
drive_role_mail() {
  local each tests=()
  keep .runs "$(jq -nc '$ARGS.positional' --args "${role_runs[@]}")"
  for each in "${role_runs[@]}"; do [[ $each =~ ^(alone|moved|dead)$ ]] || tests+=("$each"); done
  [ "${#tests[@]}" = 0 ] || run_tests "${tests[@]}"
  [[ " ${role_runs[*]} " != *" alone "* ]] || move_alone
  [[ " ${role_runs[*]} " != *" moved "* ]] || move_role
  [[ " ${role_runs[*]} " != *" dead "* ]] || end_from_outside
}

program_file() {
  [ -n "$(setting program)" ] || lack "the daemon has no setting for the configuration file of a program" || return 1
  [ -n "${AGENT_ROLES_FILE:-}" ] || lack "AGENT_ROLES_FILE is not set" || return 1
  file=$(daemon cat "$AGENT_ROLES_FILE" </dev/null | bun -e 'console.log(JSON.stringify(Bun.YAML.parse(await Bun.stdin.text())))') || lack "the daemon cannot read $AGENT_ROLES_FILE"
}
has_file() {
  local path text
  path=$(jq -r --arg files "$(setting program)" --arg program "$program" '.[$files][$program] // "" | strings' <<<"$config")
  text=$([ -n "$path" ] && daemon cat "$path" </dev/null | bun -e 'console.log(JSON.stringify(Bun.YAML.parse(await Bun.stdin.text())))') || text=null
  jq --argjson file "$file" '. == $file' <<<"$text"
}
drive_missing_capability() {
  local file entry less entries='.capabilities | if type == "array" then map(tostring) else keys end'
  program_file || return 0
  keep .whole "$(with_role implementer with | takes "$file")"
  jq -e "$entries | length > 0" <<<"$file" >/dev/null 2>&1 || lack "the configuration file of $program has no list of capabilities" || return 0
  while IFS= read -r entry; do
    less=$(jq -c --arg entry "$entry" '.capabilities |= if type == "array" then map(select(tostring != $entry)) else del(.[$entry]) end' <<<"$file")
    keep ".without[$(jq -n --arg entry "$entry" '$entry')]" "$(with_role implementer with | takes "$less")"
    case $entry in
      session/load | session_load | loadSession | load) keep .load "$(with_role architect with | takes "$less" | jq -c '. + {role: "architect"}')" ;;
    esac
  done < <(jq -r "$entries | .[]" <<<"$file")
}

said_by_a_person() { read_of implementer && of implementer -e --arg word "$1" 'any(.lines[]; .kind == "user" and (.who // "" | startswith("person:")) and (.text | contains($word)))' >/dev/null; }
turn_runs() { read_of implementer && of implementer -e --argjson sent "$sent" "$since_sent"'since($sent) | any(.[]; .kind == "tool")' >/dev/null; }
drive_fourth_program() {
  local file session word=word-$RANDOM$RANDOM rows
  program_file || return 0
  keep .file "$(jq -nc --argjson with "$(with_role implementer with | takes "$file")" --argjson without "$(with_role implementer without | takes)" \
    --argjson installed "$(has_file)" '$ARGS.named')"
  jq -e '.file | .with.takes and .installed' "$at/evidence.json" >/dev/null || return 0
  begin talk || return 0
  keep .ours "$(in_pod "$pod" sh -c 'n=$(find /opt/legion -type f | wc -l); grep -rlF -- "$1" /opt/legion 2>/dev/null; echo "$n"' sh "$program" | jq -Rsc 'rtrimstr("\n") | split("\n") | {looked: (.[-1] | tonumber), found: .[:-1]}')"
  join_agent || return 0
  within 5400 "the task has a report" in_workflow 'any(.attempts[]; .definition.role == "implementer" and .report != null)' || true
  workflow && keep .report "$(jq '[.attempts[] | select(.definition.role == "implementer" and .report != null) | .report.status][-1]' "$at/workflow.json")"
  executable AGENT_ROLES_VIEW || return 0
  session=$(token_of implementer session) || lack "the daemon names no implementer of the issue" || return 0
  rows=$(view rows "$session") && keep .view.rows "$rows" || lack "nobody can watch the live view" || return 0
  view say "$session" "The word is $word. Answer with OK." || lack "nobody can write in the live view" || return 0
  if within 900 "the message of the person is in the conversation" said_by_a_person "$word"; then keep .view.said true; else keep .view.said false; fi
  write_to implementer "Run the command \`sleep 600\`, and then answer with OK." || return 0
  within 900 "a turn runs" turn_runs || lack "no long turn ran that a person could stop" || return 0
  view stop "$session" || lack "nobody can stop a turn in the live view" || return 0
  within 900 "the turn ended" replied implementer || lack "the turn did not end" || return 0
  keep .view.stopped "$(jq .stop <<<"$reply")"
}

finish() {
  local status=$? each kill_after=300
  trap '' INT TERM HUP
  for each in "${undo[@]}"; do ("$each") >>"$at/runner" 2>&1 || lack "AFTER THE RUN: $each failed, see $at/runner" || true; done
  if [ -e "$at/run/manifest.json" ]; then
    [ -n "$hurry" ] || runner capture --label end >>"$at/runner" 2>&1 || true
    kill_after='' && runner cleanup --abort >>"$at/runner" 2>&1 || lack "AFTER THE RUN: the cleanup of the issue in $at/run/manifest.json failed" || true
  fi
  exit "$status"
}

run_cases() {
  local case at wrong got code ended=0 stopped=''
  trap 'stopped=yes' INT TERM HUP
  for case in "${cases[@]}"; do
    at=$dir/$case
    mkdir "$at"
    jq -n --arg program "$program" --arg name "${AGENT_ROLES_AGENT_NAME:-}" '{program: $program} + if $name == "" then {} else {name: $name} end' >"$at/evidence.json"
    printf '== %s on %s\n' "$case" "$program"
    code=0
    (
      issue='' pod='' sent='' reply='' failed='[]' helper_sent='' told_controller='' kill_after='' replicas='' daemon_pods='' claimer='' undo=()
      trap finish EXIT
      trap 'hurry=30; exit 130' INT TERM HUP
      "drive_${case//-/_}"
    ) || code=$?
    [ "$code" = 0 ] || lack "the run broke off" || true
    wrong=$("judge_${case//-/_}" "$at/evidence.json") || wrong='UNKNOWN nobody can read what the run recorded'
    got=0
    verdict "$wrong" || got=$?
    case $got in
      0) printf 'ok %s %s\n' "$program" "$case" ;;
      1) printf 'FAIL %s %s\n%s\n' "$program" "$case" "$wrong" ;;
      *) printf 'UNKNOWN %s %s\n%s\n' "$program" "$case" "$wrong" ;;
    esac
    [ "$got" = 0 ] || [ "$ended" = 1 ] || ended=$got
    [ -z "$stopped" ] || {
      [ "$ended" != 0 ] || ended=2
      break
    }
    [ "$code" != 130 ] || break
  done
  return "$ended"
}

targets='def origin: . // "" | tostring | ascii_downcase | capture("^(?<o>https?://[^/]+)/?$").o // "";
def targets($mode; $dispatch; $inside; $project; $repository):
  if $mode == "scratch" then
    must($dispatch | origin | test("^http://(127[.]0[.]0[.]1|localhost|\\[::1\\])(:[0-9]+)?$"); "STAGING_RUN_DISPATCH_URL is no address of this machine: \($dispatch)"),
    must(.dispatch_url | origin | startswith("http://"); "the daemon works for the Dispatch \(.dispatch_url), which is no copy")
  else
    must($mode == "staging"; "STAGING_RUN_TARGET is \($mode), and this script works on staging or on a copy only"),
    must($dispatch | origin | test("^https://([^/:]+[.])?staging[.][^/:]+$"); "STAGING_RUN_DISPATCH_URL is no address of staging: \($dispatch)"),
    must($repository | endswith("-staging-sandbox"); "STAGING_RUN_REPOSITORY is not the test repository of staging: \($repository)"),
    must((.dispatch_url | origin) as $own | $own != "" and $own == ($inside | origin); "the daemon works for the Dispatch \(.dispatch_url), not for \($inside)")
  end,
  must($project != "" and (.projects | type == "object" and keys == [$project]); "the daemon works for the projects \(.projects // {} | keys | join(" and ")), not for \($project) alone");'

new_dir() {
  dir=${dir:-$(mktemp -d)/run}
  [ ! -e "$dir" ] || unknown "$dir is there already"
  self_test >/dev/null || unknown "the judge does not see its own faults"
  mkdir -p "$dir"
  dir=$(cd "$dir" && pwd)
}

program='' only='' dir='' one='' role_runs=(alone dead replaced deferred refused window later)
while [ $# -gt 0 ]; do
  case $1 in
    --self-test)
      self_test
      exit
      ;;
    --program | --case | --run | --run-dir)
      [ $# -ge 2 ] || unknown "$1 needs a value"
      case $1 in --program) program=$2 ;; --case) only=$2 ;; --run) one=$2 ;; --run-dir) dir=$2 ;; esac
      shift 2
      ;;
    -h | --help)
      usage
      exit
      ;;
    *) unknown "argument $1" ;;
  esac
done

if [ -n "$one" ]; then
  [ "$only" = role-mail ] && [[ " ${role_runs[*]} moved " == *" $one "* ]] || unknown "run '$one' of case '$only'"
  role_runs=("$one")
fi
if [ -n "$one" ] && ! [[ $one =~ ^(alone|moved|dead)$ ]]; then
  cases=(role-mail) program=${program:-any}
  new_dir
  printf 'the launcher is a stand-in here, so no agent program takes part\n'
  run_cases
  exit
fi

[ -n "$program" ] || unknown "--program is needed"
if [ -n "$only" ]; then
  known "$only" || unknown "case '$only'"
  cases=("$only")
else
  case $program in
    claude | codex | omp) cases=(whole-issue envoy questions same-conversation model-errors model-and-cost missing-capability role-mail) ;;
    *) cases=(fourth-program) ;;
  esac
fi
is_set() { [ -n "${!1:-}" ] || unknown "$1 is not set"; }
if on_copy && [ -r "${AGENT_SYSTEM:-}" ]; then
  : "${AGENT_ROLES_NAMESPACE:=$(jq -r .kubernetes.namespace "$AGENT_SYSTEM")}" "${AGENT_ROLES_DAEMON:=$(jq -r .daemon.deployment "$AGENT_SYSTEM")}"
fi
is_set AGENT_ROLES_NAMESPACE
is_set AGENT_ROLES_DAEMON
is_set STAGING_RUN_DISPATCH_URL
is_set STAGING_RUN_DISPATCH_BIN
on_copy || is_set STAGING_RUN_BROKER_URL
new_dir

own=${AGENT_ROLES_OWN_ROLE:-}
[[ $own =~ ^[a-z0-9-]*$ ]] || unknown "AGENT_ROLES_OWN_ROLE is no name of a role"
read_daemon || unknown "nobody can read the configuration of the daemon $AGENT_ROLES_DAEMON in $AGENT_ROLES_NAMESPACE"
elsewhere=$(jq -r --arg mode "${STAGING_RUN_TARGET:-staging}" --arg dispatch "$STAGING_RUN_DISPATCH_URL" --arg inside "${AGENT_ROLES_DISPATCH_URL:-$STAGING_RUN_DISPATCH_URL}" --arg project "${STAGING_RUN_PROJECT:-}" --arg repository "${STAGING_RUN_REPOSITORY:-}" \
  "$rules$targets"'targets($mode; $dispatch; $inside; $project; $repository)' <<<"$config") || unknown "nobody can compare the daemon with the STAGING_RUN_* settings"
[ -z "$elsewhere" ] || unknown "${elsewhere//$'\n'/; }"
[ "$(takes <<<"$config" | jq -r '.takes?')" = true ] || unknown "the daemon does not take its own configuration in a check, so a refusal of it shows nothing"

[ -n "$only" ] || [ "${cases[0]}" = fourth-program ] || printf 'not run: fourth-program, which needs --program with a program that has no code of ours\n'
printf 'what the run reads goes to %s\n' "$dir"
run_cases
