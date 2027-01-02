# shellcheck shell=bash
# shellcheck disable=SC2154,SC2034 # agent-restart.sh and lib/agent-restart-kind.sh, which it sources first, share these.

microvms='microvm-hypervisor microvm-sandbox'

microvm_reading() {
  jq --slurpfile talk "$1/conversation.json" --slurpfile looks "$1/looks.jsonl" "$talk"'
    .from as $from | .before.pod as $pod | [$looks[].pods[] | select(.uid == $pod) | .restarts] as $restarts |
    . + {restarts: {before: $restarts[0], after: $restarts[-1]},
      acted: ([$talk[0][] | select(.at > $from and acts) | .at] | first)}' "$1/run.json"
}

# shellcheck disable=SC2016
microvm_judge='
  def started_again:
    . as $r | [missing] as $missing | if $missing != [] then $missing[]
    elif .replaced then "the pod was replaced" else
      [running, unseen, (if .restarts.before == null then "UNKNOWN nobody read how often the container had started" else empty end)] as $cannot |
      if $cannot != [] then $cannot[] else
        (if .restarts.after <= .restarts.before then "the container did not start again" else empty end),
        kept("pod", "task", "conversation"),
        (if .wrote != [] then "somebody wrote to the agent: \(.wrote[0])" else empty end),
        (if .told != [] then "somebody was told: \(.told[0])" else empty end),
        resumed,
        (if .acted != null and .acted > .from + 120 then "the agent went on \(.acted - .from | floor) seconds after the fault, want at most 120" else empty end)
      end
    end;'

judge_microvm() {
  case $1 in
    microvm-hypervisor) jq -r "$resumed$kind_judge$microvm_judge started_again" "$2" ;;
    microvm-sandbox) judge_kind sandbox "$2" ;;
  esac
}

self_test_microvm() {
  jq -rn "$resumed$kind_judge$microvm_judge"'
    def good:
      {pod: "O", process: [7], launch: 1, task: "T", conversation: "C"} as $agent |
      {from: 1000, unseen: 7, before: $agent, after: ($agent + {process: [9], launch: 2}), goes_on: true, acted: 1071.5,
        prompts: ["A turn of yours was interrupted: no answer for\n- `: agent-restart-call; for"], wrote: [], told: [], messages: 4,
        call: {name: "bash", began: 940, answered: null, cancelled: null}, restarts: {before: 0, after: 1}, replaced: false};
    def says($want; change):
      [good | change | started_again] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "want \"\($want)\", got \"\(.)\"";
    says(""; .),
    says("UNKNOWN the agent before the fault"; .before.task = null),
    says("UNKNOWN the fault did not begin"; .from = null),
    says("UNKNOWN no call of the agent ran"; .call.began = null),
    says("UNKNOWN nobody looked at the pod for 61 seconds"; .unseen = 61),
    says("UNKNOWN nobody saw a message"; .messages = 0),
    says("UNKNOWN nobody read how often"; .restarts = {before: null, after: null}),
    says("the pod was replaced"; .replaced = true),
    says("the container did not start again"; .restarts.after = 0),
    says("the pod of the agent was O and is N"; .after.pod = "N"),
    says("the task of the agent was T and is null"; .after.task = null),
    says("the conversation of the agent was C and is D"; .after.conversation = "D"),
    says("somebody wrote to the agent: go on"; .wrote = ["go on"]),
    says("somebody was told: controller: look"; .told = ["controller: look"]),
    says("does not say that a turn was interrupted"; .prompts = ["go on: agent-restart-call"]),
    says("the agent did nothing"; .goes_on = false | .acted = null),
    says("the agent went on 121 seconds after the fault, want at most 120"; .acted = 1121.5)'
  local recorded said
  recorded=$(mktemp -d)
  jq -nc '{from: 1000, before: {pod: "O"}}' >"$recorded/run.json"
  jq -nc '{at: 1000, pods: [{uid: "O", restarts: 0}]}, {at: 1030, pods: [{uid: "N", restarts: 5}]}, {at: 1060, pods: [{uid: "O", restarts: 1}]}' \
    >"$recorded/looks.jsonl"
  jq -nc '[{at: 940, kind: "call"}, {at: 1050, kind: "message", text: "x"}, {at: 1071.5, kind: "call"}, {at: 1080, kind: "answer"}]' \
    >"$recorded/conversation.json"
  said=$(microvm_reading "$recorded" | jq -c '[.restarts.before, .restarts.after, .acted]') || said='the readings cannot be joined'
  rm -rf "$recorded"
  [ "$said" = '[0,1,1071.5]' ] || printf 'the reading of a container that started again is %s\n' "$said"
}

microvm_restarts() {
  local end=$((SECONDS + 900))
  kind_faulty=yes
  kind_fault "$what" on "$(jq -r .name "$dir/pod-before.json")" >"$dir/fault.json" || unknown "the fault did not act"
  while [ "$SECONDS" -lt "$end" ]; do
    watches 0 'last.pods | any(.uid != $before[0].pod or .restarts > 0)' && kind_faulty=''
    [ -n "$kind_faulty" ] || ! talks 0 'any(.[]; .at > $from and acts)' || break
    sleep 3
  done
  watches 60 false || true
  take conversation published work agents pod claims
}

microvm_run() {
  kind_run
  microvm_reading "$dir" >"$dir/joined.json" || unknown "the readings cannot be joined"
  mv "$dir/joined.json" "$dir/run.json"
}
