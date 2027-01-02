# shellcheck shell=bash
# The runs of `agent-restart.sh --case frozen-pod` in which the program of one agent ends at each start, while the
# launcher of its pod answers.

# BARS: whose program ends, and who must be told.
#   worker-fails           the implementer: the architect of its issue
#   architect-fails        the architect of a top issue: the controller
#   child-architect-fails  the architect of a child issue: the architect of the parent
bars='worker-fails architect-fails child-architect-fails'

# shellcheck disable=SC2016
bar_reading() {
  jq -n --arg issue "$issue" --arg parent "$parent" --argjson from "$down_at" --slurpfile setting "$1/setting.json" \
    --slurpfile looks "$1/looks.jsonl" --slurpfile barred "$1/barred.json" --slurpfile published "$1/published.json" '
    def who: (.to | ascii_downcase) as $to | if $to | endswith("-controller") then "controller"
      elif $to | endswith("-\($issue | ascii_downcase)-architect") then "architect"
      elif $parent != "" and ($to | endswith("-\($parent | ascii_downcase)-architect")) then "parent" else .to end;
    def starts($until): [$barred[0][] | select(.at <= $until) | .start] | unique | length;
    {issue: $issue, messages: ($published[0] | length), limit: ($setting[0].launch_failure_limit // 3),
      starts: starts(infinite), pods: ([$looks[].pods[] | {uid, restarts}] | unique | length),
      told: [[$published[0][] | select(.at >= $from and (.payload.kind? // null) == "worker-died" and .status != null and .status >= 200 and .status < 300)] |
        group_by([.to, .key // .at])[] | first | {at, starts: starts(.at + 2), who: who, role: (.payload.role? // null), text: (.payload.reason? // .text)}] | sort_by(.at)}'
}

# shellcheck disable=SC2016
bar_judge='
  def wrong($run):
    . as $r | {"worker-fails": ["implementer", "architect"], "architect-fails": ["architect", "controller"],
      "child-architect-fails": ["architect", "parent"]}[$run] as [$role, $owner] |
    (if $owner == "controller" then ["architect"] else [] end) as $also |
    [$r.told[] | select(.who == $owner)] as $right | [$r.told[] | select(.who | IN($owner, $also[]) | not)] as $others |
    if $r.messages == 0 then "UNKNOWN nobody saw a message about the issue"
    elif $r.pods == 0 then "UNKNOWN nobody saw the pod"
    elif $others != [] then "\($others[0].who) was told: \($others[0].text)"
    elif $r.pods > 1 then "UNKNOWN the pod was replaced or its container started again"
    elif $right == [] and $r.starts < $r.limit then "UNKNOWN only \($r.starts) starts were ended, want \($r.limit)"
    elif $right == [] then "the \($owner) was not told after \($r.starts) starts"
    elif ($right | length) > 1 then "the \($owner) was told \($right | length) times"
    elif $right[0].starts < $r.limit then "the \($owner) was told after \($right[0].starts) starts, want \($r.limit)"
    elif $right[0].role != $role then "the notice is about the \($right[0].role), not the \($role)"
    elif $right[0].text | contains($r.issue) | not then "the notice does not name \($r.issue)"
    elif $owner == "controller" and ($right[0].text | test("The last error: (?!none)\\S") | not) then "the notice has no last error" else empty end;'

judge_bar() { jq -r --arg run "$1" "$bar_judge"' wrong($run)' "$2"; }

self_test_bar() {
  local issue=X-2 parent=X-1 down_at=100 work
  # shellcheck disable=SC2016
  jq -rn --arg runs "$bars" "$bar_judge"'
    def good($run): {"worker-fails": ["implementer", "architect"], "architect-fails": ["architect", "controller"],
        "child-architect-fails": ["architect", "parent"]}[$run] as [$role, $owner] |
      {issue: "X-2", messages: 4, limit: 3, starts: 3, pods: 1, told: [{at: 200, starts: 3, who: $owner, role: $role, text: "The architect of X-2 cannot start. The last error: it ended"}]};
    def says($want; $run; change): [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] |
      says(""; .; .), says("UNKNOWN nobody saw a message"; .; .messages = 0), says("UNKNOWN nobody saw the pod"; .; .pods = 0),
      says("UNKNOWN the pod was replaced"; .; .pods = 2), says("UNKNOWN only 2 starts were ended, want 3"; .; .starts = 2 | .told = []),
      says("was not told after 3 starts"; .; .told = []), says("was told 2 times"; .; .told += .told),
      says("was told after 1 starts, want 3"; .; .told[0].starts = 1),
      says("does not name X-2"; .; .told[0].text |= sub("X-2"; "X-1")), says("the notice is about the tester"; .; .told[0].role = "tester")),
    says("controller was told"; "worker-fails"; .told += [{who: "controller", text: "no"}]),
    says("controller was told"; "child-architect-fails"; .told[0].who = "controller"),
    says("parent was told"; "architect-fails"; .told += [{who: "parent", text: "no"}]),
    says(""; "architect-fails"; .told += [{who: "architect", role: "architect", text: "X-2"}]),
    says("has no last error"; "architect-fails"; .told[0].text = "The architect of X-2 cannot start. The last error: none")'
  work=$(mktemp -d)
  echo '{"launch_failure_limit":3}' >"$work/setting.json"
  echo '{"at":101,"pods":[{"uid":"P","restarts":0}]}' >"$work/looks.jsonl"
  echo '[{"at":110,"start":1},{"at":120,"start":2},{"at":120.1,"start":2},{"at":130,"start":3},{"at":145,"start":4}]' >"$work/barred.json"
  jq -cn '{at: 140, to: "notifications.role.legion-x-x-1-architect", key: "k", status: 200, text: "worker-died on X-2", payload: {kind: "worker-died", role: "architect", reason: "The architect of X-2 cannot start"}} |
    [., .at = 150, (.key = "l" | .status = 503), {at: 90, to: "notifications.role.legion-x-x-2-architect", status: 200, text: "a task", payload: "a task"}]' >"$work/published.json"
  bar_reading "$work" >"$work/run.json" && judge_bar child-architect-fails "$work/run.json"
  jq -e '.starts == 4 and .messages == 4 and [.told[] | [.starts, .text]] == [[3, "The architect of X-2 cannot start"]]' "$work/run.json" >/dev/null || cat "$work/run.json"
  parent=''
  bar_reading "$work" >"$work/run.json"
  [[ $(judge_bar worker-fails "$work/run.json") == *"x-1-architect was told"* ]] || echo "another architect is taken for the one of the issue"
  rm -r "$work"
}

# bars_agent does the run of $what. The issue of a child is made when the architect of its parent runs.
# shellcheck disable=SC2016
bars_agent() {
  local end
  if [ "$what" = child-architect-fails ]; then
    parent=$issue place=$dir/child
    runner create --case "agent-restart-$program-$what" --spec-file "$spec" --parent "$parent" "${planned[@]}" || unknown "the child was not made"
    issue=$(jq -er .issue "$place/manifest.json") || unknown "the child was not made"
    runner start || unknown "the child was not started"
  fi
  : >"$dir/looks.jsonl"
  down_at=$(date +%s)
  end=$((SECONDS + 1800))
  until staging read pod >"$dir/pod.json" && jq -e '.phase == "Running"' "$dir/pod.json" >/dev/null && staging "do" bar "$role"; do
    [ "$SECONDS" -lt "$end" ] || unknown "no pod of the issue runs"
    sleep 1
  done
  barred=$role
  end=$((SECONDS + 1500))
  until [ "$SECONDS" -ge "$end" ]; do
    ! staging read pods >"$dir/pods.json" || jq -c --argjson at "$(date +%s)" '{at: $at, pods: .}' "$dir/pods.json" >>"$dir/looks.jsonl"
    if [ "$end" -gt $((SECONDS + 150)) ] && staging read published >"$dir/published.json" &&
      jq -e --argjson from "$down_at" 'any(.[]; .at >= $from and (.payload.kind? // null) == "worker-died" and .status == 200)' "$dir/published.json" >/dev/null; then
      end=$((SECONDS + 150))
    fi
    sleep 5
  done
  staging read barred "$role" >"$dir/barred.json" || unknown "nobody can read which starts were ended"
  take published
  bar_reading "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
}
