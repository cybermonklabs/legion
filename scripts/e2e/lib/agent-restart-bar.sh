# shellcheck shell=bash
bars='worker-fails architect-fails child-architect-fails'

# shellcheck disable=SC2016
bar_reading() {
  jq -n --arg program "$program" --arg issue "$issue" --arg parent "$parent" --argjson from "$down_at" --slurpfile setting "$1/setting.json" \
    --slurpfile looks "$1/looks.jsonl" --slurpfile barred "$1/barred.json" --slurpfile published "$1/published.json" "$notices"'
    def who: (.to | ascii_downcase) as $to | if $to | endswith("-controller") then "controller"
      elif $to | endswith("-\($issue | ascii_downcase)-architect") then "architect"
      elif $parent != "" and ($to | endswith("-\($parent | ascii_downcase)-architect")) then "parent" else .to end;
    def starts($until): [$barred[0][] | select(.at <= $until) | .start] | unique | length;
    [[$published[0][] | select(.at >= $from) | . + {who: who, kind: (.payload.kind? // null), text: "\(.text): \(.payload.reason? // "")"} |
        select(.kind == "worker-died" or (.who == "controller" and .kind != "architect-escalation"))] | sendings] as $notices |
    {issue: $issue, messages: ($published[0] | length), limit: ($setting[0].launch_failure_limit // 3),
      starts: starts(infinite), quiet: (([$looks[].at] | max // 0) - ([$barred[0][].at] | max // 0) >= 120), pods: ([$looks[].pods[] | {uid, restarts}] | unique | length),
      foreign: ([$barred[0][].program] - [{"claude-code": "claude"}[$program] // $program] | first),
      unanswered: ([$notices[] | select(any(.[]; took) | not) | .[] | select(.status == null) | "\(.who): \(.text)"] | first),
      told: [$notices[] | [.[] | select(took)] | select(. != []) | first |
        {at, starts: starts(.at + 2), who, role: (.payload.role? // null), text}] | sort_by(.at)}'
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
    elif $r.pods > 1 then "UNKNOWN the pod was replaced or its container started again"
    elif $r.foreign != null then "UNKNOWN the program that was ended is \($r.foreign)"
    elif $r.unanswered != null then "UNKNOWN a notice has no answer yet: \($r.unanswered)"
    elif $others != [] then "\($others[0].who) was told: \($others[0].text)"
    elif $right == [] and $r.starts < $r.limit then "UNKNOWN only \($r.starts) starts were ended, want \($r.limit)"
    elif $right == [] then "the \($owner) was not told after \($r.starts) starts"
    elif $right[0].starts < $r.limit then "the \($owner) was told after \($right[0].starts) starts, want \($r.limit)"
    elif ($right | length) > 1 and $owner == "controller" then "the \($owner) was told \($right | length) times"
    elif any(range($right | length); $right[.].starts < (. + 1) * $r.limit)
      then "the \($owner) was told \($right | length) times after \($right[-1].starts) starts, want once for each \($r.limit)"
    elif any($right[]; .role != $role) then "the notice is about the \([$right[].role | select(. != $role)] | first), not the \($role)"
    elif any($right[]; .text | contains($r.issue) | not) then "the notice does not name \($r.issue)"
    elif $owner == "controller" and ($right[0].text | test("The last error: (?!none)\\S") | not) then "the notice has no last error"
    elif $r.starts < 2 * $r.limit and ($r.quiet | not) then "UNKNOWN the daemon still started it after \($r.starts) starts" else empty end;'

judge_bar() { jq -r --arg run "$1" "$bar_judge"' wrong($run)' "$2"; }

self_test_bar() {
  local program=claude-code issue=X-2 parent=X-1 down_at=100 work
  # shellcheck disable=SC2016
  jq -rn --arg runs "$bars" "$bar_judge"'
    def good($run): {"worker-fails": ["implementer", "architect"], "architect-fails": ["architect", "controller"],
        "child-architect-fails": ["architect", "parent"]}[$run] as [$role, $owner] |
      {issue: "X-2", messages: 4, limit: 3, starts: 3, quiet: true, pods: 1, told: [{at: 200, starts: 3, who: $owner, role: $role, text: "The architect of X-2 cannot start. The last error: it ended"}]};
    def says($want; $run; change): [good($run) | change | wrong($run)] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] |
      says(""; .; .), says("UNKNOWN nobody saw a message"; .; .messages = 0), says("UNKNOWN nobody saw the pod"; .; .pods = 0),
      says("UNKNOWN the pod was replaced"; .; .pods = 2), says("UNKNOWN the program that was ended is omp"; .; .foreign = "omp"), says("UNKNOWN only 2 starts were ended, want 3"; .; .starts = 2 | .told = []),
      says("UNKNOWN a notice has no answer yet: parent: no"; .; .unanswered = "parent: no"),
      says("was not told after"; .; .told = []), says("was told 2 times"; .; .told += .told),
      says("was told after 1 starts, want 3"; .; .told[0].starts = 1),
      says("does not name X-2"; .; .told[0].text |= sub("X-2"; "X-1")), says("the notice is about the tester"; .; .told[0].role = "tester")),
    (("architect-fails", "child-architect-fails") | says("UNKNOWN the daemon still started it after 5 starts"; .; .starts = 5 | .quiet = false), says(""; .; .starts = 7 | .quiet = false)),
    says("was told 2 times"; "architect-fails"; .starts = 6 | .told += [.told[0] | .starts = 6]),
    (("worker-fails", "child-architect-fails") | says(""; .; .starts = 6 | .told += [.told[0] | .starts = 6]),
      says("was told 2 times after 5 starts, want once for each 3"; .; .starts = 5 | .told += [.told[0] | .starts = 5]),
      says("the notice is about the tester"; .; .starts = 6 | .told += [.told[0] | .starts = 6 | .role = "tester"]),
      says("does not name X-2"; .; .starts = 6 | .told += [.told[0] | .starts = 6 | .text = "the architect of X-1"])),
    says("controller was told"; "worker-fails"; .told += [{who: "controller", text: "no"}]),
    says("controller was told"; "child-architect-fails"; .told[0].who = "controller"),
    says("parent was told"; "architect-fails"; .told += [{who: "parent", text: "no"}]),
    says(""; "architect-fails"; .told += [{who: "architect", role: "architect", text: "X-2"}]),
    says("has no last error"; "architect-fails"; .told[0].text = "The architect of X-2 cannot start. The last error: none")'
  work=$(mktemp -d)
  echo '{"launch_failure_limit":3}' >"$work/setting.json"
  echo '{"at":101,"pods":[{"uid":"P","restarts":0}]}' >"$work/looks.jsonl"
  echo '[{"at":110,"start":1},{"at":120,"start":2},{"at":120.1,"start":2},{"at":130,"start":3},{"at":145,"start":4}]' | jq 'map(.program = "claude")' >"$work/barred.json"
  jq -cn '{at: 140, to: "notifications.role.legion-x-x-1-architect", key: "k", status: 200, text: "worker-died on X-2", payload: {kind: "worker-died", role: "architect", reason: "The architect of X-2 cannot start"}} |
    [., .at = 150, (.key = "l" | .status = 503), (.key = "" | .at = 151, .at = 152),
      ({at: 153, to: "notifications.role.legion-x-controller", status: 200, text: "no", payload: "no"} | ., .payload = {kind: "architect-escalation"}), {at: 90, to: "notifications.role.legion-x-x-2-architect", status: 200, text: "a task", payload: "a task"}]' >"$work/published.json"
  bar_reading "$work" >"$work/run.json"
  jq -e '"worker-died on X-2: The architect of X-2 cannot start" as $died | .starts == 4 and (.quiet | not) and .messages == 8 and .foreign == null and
    [.told[] | [.who, .starts, .text]] == [["parent", 3, $died], ["parent", 4, $died], ["parent", 4, $died], ["controller", 4, "no: "]]' \
    "$work/run.json" >/dev/null || cat "$work/run.json"
  jq -e '.unanswered == null' "$work/run.json" >/dev/null || echo "a notice that Envoy refused, or took later, counts as one without an answer"
  jq -c '. + [.[0] | (.key = "w" | .at = 154), (.at = 155) | .status = null]' "$work/published.json" >"$work/waits.json"
  mv "$work/waits.json" "$work/published.json"
  bar_reading "$work" | jq -e '.unanswered == "parent: worker-died on X-2: The architect of X-2 cannot start" and (.told | length) == 4' >/dev/null ||
    echo "a notice without an answer is not seen"
  program=omp
  bar_reading "$work" | jq -e '.foreign == "claude"' >/dev/null || echo "the end of another program is not seen"
  parent=''
  bar_reading "$work" | jq '.foreign = null | .unanswered = null' >"$work/run.json"
  echo '{"at":295,"pods":[{"uid":"P","restarts":0}]}' >>"$work/looks.jsonl"
  bar_reading "$work" | jq -e '.quiet' >/dev/null || echo "150 seconds without a start are no end of the starts"
  [[ $(judge_bar worker-fails "$work/run.json") == *"x-1-architect was told"* ]] || echo "another architect is taken for the one of the issue"
  rm -r "$work"
}

# shellcheck disable=SC2016
bars_agent() {
  local end further='' owner=architect told='[.told[] | select(.who == $owner) | .at]'
  case $what in
    architect-fails) owner=controller ;;
    child-architect-fails) owner=parent ;;
  esac
  if [ "$what" = child-architect-fails ]; then
    parent=$issue place=$dir/child
    runner create --case "agent-restart-$program-$what" --spec-file "$spec" --parent "$parent" "${planned[@]}" || unknown "the child was not made"
    issue=$(jq -er .issue "$place/manifest.json") || unknown "the child was not made"
    runner start || unknown "the child was not started"
  fi
  : >"$dir/looks.jsonl"
  down_at=$(date +%s)
  barred=$role
  end=$((SECONDS + 1800))
  until staging read pod >"$dir/pod.json" && jq -e '.phase == "Running"' "$dir/pod.json" >/dev/null && staging "do" bar "$role"; do
    [ "$SECONDS" -lt "$end" ] || unknown "no pod of the issue runs"
    sleep 1
  done
  end=$((SECONDS + 1500))
  until [ "$SECONDS" -ge "$end" ]; do
    ! staging read pods >"$dir/pods.json" || jq -c --argjson at "$(date +%s)" '{at: $at, pods: .}' "$dir/pods.json" >>"$dir/looks.jsonl"
    if staging read barred "$role" >"$dir/barred.json" && staging read published >"$dir/published.json" && bar_reading "$dir" >"$dir/run.json"; then
      [ -n "$further" ] || ! jq -e --arg owner "$owner" --argjson now "$(date +%s)" "$told"' as $told | $told != [] and .quiet and $now - $told[-1] >= 150' \
        "$dir/run.json" >/dev/null || break
      if [ -z "$further" ] && jq -e --arg owner "$owner" "$told"' != [] and .starts >= 2 * .limit' "$dir/run.json" >/dev/null; then
        further=yes
        end=$((SECONDS + 150))
      fi
    fi
    sleep 5
  done
  staging read barred "$role" >"$dir/barred.json" || unknown "nobody can read which starts were ended"
  take published
  bar_reading "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
}
