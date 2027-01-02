# shellcheck shell=bash
stops='cannot-start no-controller'

# shellcheck disable=SC2016
stopped='def stopped: (.text // "") | capture(" failed (?<n>[0-9]+) times in a row, so the daemon starts nothing of this issue").n // null | if . then tonumber else . end;'

# shellcheck disable=SC2016
stop_reading() {
  jq -n --arg run "$1" --argjson from "$down_at" --argjson gone "${gone_at:-null}" --argjson order "${order_at:-null}" \
    --argjson held "${held_at:-null}" --argjson back "${back_at:-null}" --arg word "$word" --rawfile ran "$2/exec.txt" \
    --slurpfile setting "$2/setting.json" --slurpfile looks "$2/looks.jsonl" --slurpfile paused "$2/paused.jsonl" \
    --slurpfile talk "$2/conversation.json" --slurpfile published "$2/published.json" --slurpfile work "$2/work.json" \
    --slurpfile agents "$2/agents.json" --slurpfile pod "$2/pod.json" --slurpfile before "$2/before.json" "$talk$state$stopped"'
    ([sent($published[0]; $agents[0]; $from)[] | select(.to == "controller")] | sort_by(.at)) as $sent | [$sent[] | select(.took)] as $told |
    (if $run == "no-controller" then $gone else ([$told[] | select(stopped != null) | .at] | first) end) as $stop |
    def uids: [.[].pods[].uid] | unique;
    ([$looks[] | select($stop == null or .at <= $stop)] | uids - [$before[0].pod]) as $tried |
    ([$from] + [$looks[] | select($order == null or .at < $order) | .at] + [$order // empty]) as $at |
    {messages: ($published[0] | length), limit: ($setting[0].launch_failure_limit // 3), before: $before[0], after: state($work[0]; $agents[0]; $pod[0]),
      paused: $paused, tried: ($tried | length), stop: $stop, held: $held, back: $back, order: $order, told: $told,
      unanswered: ([$sent[] | select(.waits) | .text] | first),
      unseen: ([range(1; $at | length) | $at[.] - $at[. - 1]] | max | if . == null then null else floor end),
      late: ([$looks[] | select($stop != null and .at > $stop and ($order == null or .at < $order)) |
        . as $look | .pods[] | select(.uid | IN($tried[], $before[0].pod) | not) | $look.at] | first),
      fresh: ([$looks[] | select($order != null and .at > $order) | . as $look | .pods[] |
        select(.uid | IN($tried[], $before[0].pod) | not) | $look.at] | first),
      word: $word, ran: ($ran | sub("\\s+$"; "")), goes_on: ($order != null and any($talk[0][]; .at > $order and acts))}'
}

# shellcheck disable=SC2016
stop_judge=$stopped'
  def wrong($run; $issue):
    . as $r | ($r.paused | last) as $last | ($r.told[0].text // "") as $text | ($r.told[0] // {} | stopped) as $failures |
    [
      (if any($r.before.pod, $r.before.task, $r.before.conversation; . == null) then "UNKNOWN the agent before the fault is missing" else empty end)
    ] as $missing |
    if $missing != [] then $missing[]
    elif $r.tried > $r.limit then "the daemon started \($r.tried) pods that froze, want at most \($r.limit)" else
    [
      (if ($r.unseen // 61) > 60 then "UNKNOWN nobody looked at the pods for \($r.unseen // "any") seconds" else empty end),
      (if $r.messages == 0 then "UNKNOWN nobody saw a message about the issue" else empty end),
      (if $r.unanswered != null then "UNKNOWN a message to the controller has no answer yet: \($r.unanswered)" else empty end),
      (if $r.stop == null and ($r.paused | length) < $r.limit then "UNKNOWN only \($r.paused | length) new pods froze, want \($r.limit)" else empty end),
      (if $run == "no-controller" and $r.told != [] and ($r.back == null or $r.told[0].at < $r.back)
        then "UNKNOWN a controller was there when the daemon stopped" else empty end),
      (if $r.late != null and $r.told != [] and $r.late > $r.told[0].at and $r.late < ($r.held // $r.late) + 10
        then "UNKNOWN the controller itself can have let the tries go on" else empty end)
    ] as $unseen |
    if $unseen != [] then $unseen[] else
    (if $r.told == [] then "the controller was not told"
      elif ($r.told | length) > 1 then "the controller was told \($r.told | length) times" else
        (if $r.order != null and $r.told[0].at > $r.order then "the controller was told \($r.told[0].at - $r.order | floor) seconds after its order" else empty end),
        (if $failures == null then "the notice does not say that the daemon stopped"
          elif $failures < $r.limit then "the daemon stopped after \($failures) failures, want \($r.limit)" else empty end),
        ({issue: $issue, pod: $last.name, UID: $last.uid, node: $last.node} | to_entries[] | .value as $value |
          select($value == null or ($text | contains($value) | not)) | "the notice does not name the \(.key) \($value)"),
        (if $text | test("The last error: (?!none)\\S") then empty else "the notice has no last error" end) end),
    (if $r.late != null then "the daemon started a pod \($r.late - $r.stop | floor) seconds after it stopped trying" else empty end),
    (if $r.order == null then "UNKNOWN the controller gave no order" elif $r.fresh == null then "no new pod came after the order of the controller" else
      (if $r.ran != $r.word then "the command of the controller in the new pod did not run: \($r.ran)" else empty end),
      (("task", "conversation") | select($r.after[.] != $r.before[.]) | "the \(.) of the agent was \($r.before[.]) and is \($r.after[.])"),
      (if $r.goes_on then empty else "the agent did nothing after the order of the controller" end) end)
    end end;'

judge_stop() { jq -r --arg run "$1" --arg issue "$2" "$stop_judge"' wrong($run; $issue)' "$3"; }

self_test_stop() {
  # shellcheck disable=SC2016
  jq -rn --arg runs "$stops" "$stop_judge"'
    def good($run):
      {task: "T", conversation: "C"} as $agent |
      {messages: 5, limit: 3, before: ($agent + {pod: "O"}), after: ($agent + {pod: "S"}), tried: 3, unseen: 7, late: null, fresh: 3410, word: "w", ran: "w", goes_on: true,
        paused: [{at: 1100, uid: "P", name: "p", node: "n"}, {at: 1500, uid: "Q", name: "p", node: "n"}, {at: 1900, uid: "R", name: "p", node: "node-m"}],
        stop: 2210, held: 2214, back: null, order: 3400,
        told: [{at: 2210, text: "The pod of X-1 failed 3 times in a row, so the daemon starts nothing of this issue any more, its architect included. Pod: p, UID R. Node: node-m. The last error: the launcher did not answer"}]} |
      if $run == "no-controller" then .stop = 2330 | .back = 2400 | .held = 2500 | .told[0].at = 2490 else . end;
    def says($want; $run; change):
      [good($run) | change | wrong($run; "X-1")] | join("; ") |
      select(if $want == "" then . != "" else contains($want) | not end) | "\($run), want \"\($want)\", got \"\(.)\"";
    ($runs / " " | .[] |
      says(""; .; .), says(""; .; .tried = 2),
      says("UNKNOWN the agent before the fault"; .; .before.task = null),
      says("UNKNOWN nobody looked at the pods for 61 seconds"; .; .unseen = 61), says("UNKNOWN nobody looked at the pods for any seconds"; .; .unseen = null),
      says("UNKNOWN only 2 new pods froze, want 3"; .; .stop = null | .told = [] | .paused |= .[:2]),
      says("the daemon started 4 pods that froze, want at most 3"; .; .tried = 4),
      says("the daemon started 9 pods that froze, want at most 3"; .; .tried = 9 | .messages = 0 | .told = []),
      says("the controller was not told"; .; .told = []),
      says("UNKNOWN nobody saw a message about the issue"; .; .messages = 0 | .told = []),
      says("the controller was told 2 times"; .; .told += [.told[0]]),
      says("does not say that the daemon stopped"; .; .told[0].text |= sub(", so the daemon starts nothing of this issue any more"; "")),
      says("the daemon stopped after 1 failures, want 3"; .; .told[0].text |= sub("failed 3 times"; "failed 1 times")),
      says(""; .; .told[0].text |= sub("failed 3 times"; "failed 4 times")),
      says("does not name the issue X-1"; .; .told[0].text |= sub("X-1"; "X-2")),
      says("does not name the UID R"; .; .told[0].text |= sub("UID R"; "UID Q")),
      says("does not name the node node-m"; .; .told[0].text |= sub("node-m"; "none")),
      says("has no last error"; .; .told[0].text |= sub("error: .*"; "error: none")),
      says("has no last error"; .; .told[0].text |= sub("error: .*"; "error: ")),
      says("started a pod 300 seconds after it stopped trying"; .; .late = .stop + 300),
      says("UNKNOWN the controller itself"; .; .late = .told[0].at + 2),
      says("UNKNOWN the controller itself"; .; .late = .told[0].at + 2 | .held = null),
      says("UNKNOWN the controller gave no order"; .; .order = null | .fresh = null),
      says("no new pod came after the order"; .; .fresh = null),
      says("the command of the controller in the new pod did not run: refused"; .; .ran = "refused"),
      says("the task of the agent was T and is null"; .; .after.task = null),
      says("the conversation of the agent was C and is D"; .; .after.conversation = "D"),
      says("the agent did nothing"; .; .goes_on = false)),
    says("started a pod 10 seconds after"; "no-controller"; .late = 2340),
    says("UNKNOWN a controller was there"; "no-controller"; .told[0].at = 2399),
    says("UNKNOWN a controller was there"; "no-controller"; .back = null)'
  self_test_stop_reading
}

self_test_stop_reading() {
  local work got word=w down_at=1000 gone_at order_at held_at back_at told run
  work=$(mktemp -d)
  reads() {
    jq -cn --argjson told "$told" "$1" >"$work/published.json"
    got=$(stop_reading "$run" "$work" >"$work/run.json" && judge_stop "$run" X-1 "$work/run.json")
    [ "$got" = "$2" ] || printf 'the readings of %s, want "%s", got "%s"\n' "$run" "$2" "$got"
  }
  echo w >"$work/exec.txt"
  echo '{"launch_failure_limit":3}' >"$work/setting.json"
  jq -cn 'range(1010; 3900; 50) | {at: ., pods: ([{uid: "P", from: 1050, to: 1500}, {uid: "Q", from: 1500, to: 1900}, {uid: "R", from: 1900, to: 2200}, {uid: "S", from: 3410, to: 9999}] as $pods |
    . as $at | [$pods[] | select(.from <= $at and $at < .to) | {uid}])}' >"$work/looks.jsonl"
  jq -cn '{at: 1100, uid: "P"}, {at: 1550, uid: "Q"}, {at: 1950, uid: "R"} | . + {name: "p", node: "node-m"}' >"$work/paused.jsonl"
  echo '{"task":"T","conversation":"C","pod":"O"}' >"$work/before.json"
  echo '{"attempts":[{"id":"T","definition":{"role":"implementer"},"launches":[{}],"report":null}]}' >"$work/work.json"
  echo '[{"role":"architect","conversation":"A"},{"role":"implementer","conversation":"C","pids":[7],"generation":4}]' >"$work/agents.json"
  echo '{"uid":"S","phase":"Running","restarts":0}' >"$work/pod.json"
  echo '[{"at":1005,"id":"1","kind":"call","name":"bash","text":"ls"},{"at":3500,"id":"2","kind":"call","name":"bash","text":"ls"}]' >"$work/conversation.json"
  for run in $stops; do
    gone_at='' order_at=3400 held_at=2214 back_at='' told=2210
    [ "$run" = cannot-start ] || gone_at=2330 back_at=2400 held_at=2500 told=2490
    # shellcheck disable=SC2016
    local notice='{at: $told, to: "notifications.role.legion-x-controller", key: "k", status: 200, text: "worker-died on X-1", payload: {kind: "worker-died",
      reason: "The pod of X-1 failed 3 times in a row, so the daemon starts nothing of this issue any more, its architect included. Pod: p, UID R. Node: node-m. The last error: the launcher did not answer"}} |'
    reads "$notice [.]" ''
    reads "$notice [., (.at += 9 | .status = 503)]" ''
    reads "$notice [., (.at = 3650 | .key = \"l\" | .status = null | .payload.reason = \"again\")]" 'UNKNOWN a message to the controller has no answer yet: again'
    reads "$notice [., (.at = 3650 | .key = \"l\")]" 'the controller was told 2 times'
    reads "$notice .key = \"\" | [., (.at = 3650)]" 'the controller was told 2 times'
  done
  told=3600
  reads "$notice [.]" 'the controller was told 200 seconds after its order'
  : >"$work/looks.jsonl"
  order_at=''
  reads "$notice [.]" 'UNKNOWN nobody looked at the pods for any seconds'
  rm -r "$work"
}

freezes_new() {
  local uid name node
  while IFS=$'\t' read -r uid name node; do
    if staging "do" pause-pod >/dev/null 2>"$dir/pause.err"; then
      jq -cn --argjson at "$(date +%s)" --arg uid "$uid" --arg name "$name" --arg node "$node" '$ARGS.named' >>"$dir/paused.jsonl"
    fi
  done < <(jq -r --slurpfile before "$dir/before.json" --slurpfile paused "$dir/paused.jsonl" '.[] |
    select(.phase == "Running" and .ending == null and (.uid | IN($before[0].pod, $paused[].uid) | not)) | [.uid, .name, .node] | @tsv' "$dir/pods.json")
}

# shellcheck disable=SC2016
controller_told() {
  staging read published >"$dir/published.json" &&
    jq -e --slurpfile agents "$dir/agents.json" --argjson from "$down_at" \
      "$talk$stopped"' told(.; $agents[0]; $from) | any(.[]; .to == "controller" and stopped != null)' "$dir/published.json" >/dev/null
}

stops_trying() {
  local boot end paused
  boot=$(jq '.worker_boot_timeout_seconds // 120' "$dir/setting.json")
  end=$((SECONDS + limit_of_starts * (boot + 900)))
  while [ "$SECONDS" -lt "$end" ]; do
    watches 0 true || true
    freezes_new
    paused=$(jq -s length "$dir/paused.jsonl")
    if [ "$what" = cannot-start ]; then
      ! controller_told || return 0
    else
      if [ -z "$silent" ] && [ "$paused" -ge $((limit_of_starts - 1)) ]; then
        silent=yes
        staging "do" controller pause-pod >/dev/null || unknown "the pod of the controller is not paused"
      fi
      if [ "$paused" -gt 1 ] && jq -es 'last.at as $now | ([.[] | select(.pods != []) | .at] | last) < $now - 120' "$dir/looks.jsonl" >/dev/null; then
        gone_at=$(date +%s)
        return 0
      fi
    fi
    sleep 5
  done
  return 1
}

# shellcheck disable=SC2016
stops_starting() {
  local end limit_of_starts
  limit_of_starts=$(jq '.launch_failure_limit // 3' "$dir/setting.json")
  talks 1800 'place($run) != null' || unknown "the agent did not begin its command"
  take_before
  : >"$dir/looks.jsonl"
  : >"$dir/paused.jsonl"
  : >"$dir/exec.txt"
  word="agent-restart-$RANDOM$RANDOM"
  down_at=$(date +%s)
  staging "do" end-pod || unknown "the pod was not deleted"
  if stops_trying; then
    if [ -n "$silent" ]; then
      staging "do" controller end-pod || unknown "the pod of the controller was not deleted"
      silent='' back_at=$(date +%s)
      end=$((SECONDS + 1200))
      until controller_told || [ "$SECONDS" -ge "$end" ]; do watches 5 false || true; done
    fi
    held=yes
    staging "do" controller hold || unknown "the controller was not held"
    held_at=$(date +%s)
    watches 120 false || true
    if [ "$what" = cannot-start ]; then
      down=yes
      staging "do" daemon restart &
      while kill -0 $! 2>/dev/null; do watches 5 false || true; done
      wait $! || unknown "the daemon did not restart"
      down=''
      watches 180 false || true
    fi
    order_at=$(date +%s)
    if [ "$what" = cannot-start ]; then staging "do" controller delete-pod; else staging "do" controller retry; fi >"$dir/order.json" ||
      unknown "the order of the controller was refused"
    if watches 900 'last.pods | any(.[]; .phase == "Running" and .ready and .ending == null)'; then
      staging "do" controller exec echo "$word" 2>&1 | jq -Rrs 'fromjson? // .' >"$dir/exec.txt" || true
      talks 1200 'any(.[]; .at > '"$order_at"' and acts)' || true
      take conversation agents
    fi
  fi
  take work pod
  if [ -n "$held" ]; then
    staging "do" controller go-on || unknown "the controller is still held"
    held=''
    sleep 180
  fi
  take published
  stop_reading "$what" "$dir" >"$dir/run.json" || unknown "the readings cannot be joined"
}
