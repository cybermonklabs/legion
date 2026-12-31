# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets here, tmp, ns and fake

intake_stand_ins() {
mkdir -p "$intake_bin"
cat >"$intake_bin/kubectl" <<'EOF'
#!/usr/bin/env bash
set -u
for ((at = 1; at <= $#; at++)); do
  case ${!at} in
  loadtest-exec-start)
    id=$((at + 1)) dir=$FAKE_DIR/execs/loadtest-exec-${!id}
    mkdir -p "$dir"
    "$0" "${@:1:at-4}" "${@:at+3}" >"$dir/out" 2>"$dir/err"
    echo "$?" >"$dir/rc"
    echo "/work/${dir##*/}"
    exit 0
    ;;
  loadtest-exec-look)
    set -- "${@:at+1}"
    dir=$FAKE_DIR/execs/${2##*/}
    case $1 in
    look) echo "ended $(<"$dir/rc") $(($(wc -c <"$dir/out"))) $(($(wc -c <"$dir/err")))" ;;
    read) cat -- "$dir/$3" ;;
    remove) rm -rf -- "$dir" ;;
    esac
    exit 0
    ;;
  esac
done
printf . >>"$FAKE_DIR/kubectl-count"
if [ "${1:-}" != -n ] || [ "${2:-}" != "$FAKE_NS" ]; then printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"; fi
shift 2
store=$FAKE_DIR/intake
printf '%s\n' "${*//$'\n'/ }" >>"$store/calls"
change() { jq "$2" "$1" >"$1.new" && mv -f -- "$1.new" "$1"; }
case "$1 ${2:-}" in
"get pods")
  selector=""
  [ "$3" != -l ] || selector=$4
  for file in "$store"/ending/*; do
    [ -f "$file" ] || continue
    left=$(cat "$file")
    if ((left > 0)); then
      echo $((left - 1)) >"$file"
    else
      rm -f -- "$file"
      change "$store/pod/${file##*/}.json" '.status.containerStatuses[0].restartCount += 1 | .status.conditions[0].status = "True"'
    fi
  done
  jq -s --arg selector "$selector" '{items: map(select(.metadata.labels as $have | $selector | split(",") | all(split("=") as [$key, $value] | $have[$key] == $value)))}' "$store"/pod/*.json
  ;;
"get "*)
  file=$store/$2/$3.json
  if [ ! -f "$file" ]; then
    if [[ $* == *--ignore-not-found* ]]; then exit 0; fi
    echo "Error from server (NotFound)" >&2
    exit 1
  fi
  case $* in
  *metadata.uid*) jq -r .metadata.uid "$file" ;;
  *jsonpath*) echo Running ;;
  *"-o name"*) echo "$2/$3" ;;
  *) cat -- "$file" ;;
  esac
  ;;
"delete pod")
  file=$store/pod/$3.json next=$3
  [[ $3 == *-nats-? ]] || next=${3}n
  jq --arg name "$next" '.metadata.name = $name | .metadata.uid += "n"' "$file" >"$store/next.json"
  rm -f -- "$file"
  mv -f -- "$store/next.json" "$store/pod/$next.json"
  [ "${FAKE_STUCK:-}" != "$3" ] || change "$store/pod/$next.json" '.status.conditions[0].status = "False"'
  [[ $3 != *-nats-? ]] || echo 2 >"$store/behind"
  ;;
"delete "*) rm -f -- "$store/$2/$3.json" ;;
"cp "*)
  mkdir -p -- "$store/files/$(dirname -- "${3#*:}")"
  cp -- "$2" "$store/files/${3#*:}"
  ;;
"exec "*)
  case $* in
  *intake-current*)
    left=$(cat "$store/behind")
    if ((left > 0)); then
      echo $((left - 1)) >"$store/behind"
      echo "current no" >>"$store/calls"
      exit 1
    fi
    echo "current yes" >>"$store/calls"
    ;;
  *"kill -QUIT 1"*)
    mkdir -p "$store/ending"
    echo 2 >"$store/ending/$2"
    change "$store/pod/$2.json" '.status.conditions[0].status = "False"'
    ;;
  *sha256sum*)
    path=$store/files/${*: -1}
    test "${*: -2:1}" "$path" && sha256sum "$path"
    ;;
  *"tar -C /work -czf - "*) tar -C "$store/files/work" -czf - "${*: -1}" ;;
  *"cat /work/logs/judge.rc") echo "$FAKE_JUDGE_RC" ;;
  *"cat /work/logs/judge.log") echo "the verdict's lines" ;;
  *"cat /work/logs/"*.rc) echo 0 ;;
  *"cat /work/verdict-"*) echo '{}' ;;
  *"cat /work/bad-events/bad.json") echo '{"refused": {"id": "id-refused"}, "failing": {"id": "id-failing"}}' ;;
  esac
  ;;
esac
EOF
cat >"$intake_bin/curl" <<'EOF'
#!/usr/bin/env bash
case $* in
*:pull*) if [ -f "$FAKE_DIR/intake/pull.json" ]; then cat -- "$FAKE_DIR/intake/pull.json"; else echo '{}'; fi ;;
*:publish*)
  printf '%s\n' "$*" >>"$FAKE_DIR/intake/calls"
  jq -c . >"$FAKE_DIR/published.json"
  echo '{"messageIds": ["1", "2"]}'
  ;;
*) echo '{"timeSeries": [{"points": [{"interval": {"endTime": "2027-01-02T03:10:00.5Z"}, "value": {"int64Value": "0"}}, {"interval": {"endTime": "2027-01-02T03:05:00Z"}, "value": {"int64Value": "0"}}]}]}' ;;
esac
EOF
printf '#!/usr/bin/env bash\necho token\n' >"$intake_bin/gcloud"
printf '#!/usr/bin/env bash\nexit 0\n' >"$intake_bin/sleep"
chmod +x "$intake_bin"/*
}

intake_object() {
  mkdir -p "$store/$1"
  jq -n --arg name "$2" --arg run "$3" '{metadata: {name: $name, labels: {"dispatch-loadtest/run": $run}}}' >"$store/$1/$2.json"
}

intake_pod() {
  mkdir -p "$store/pod"
  jq -n --arg name "$1" --arg run "$2" --arg role "$3" --arg account "$4" '{metadata: {name: $name, uid: "\($name)-u", labels: {"dispatch-loadtest/run": $run, "dispatch-loadtest/role": $role}},
    spec: {serviceAccountName: $account}, status: {phase: "Running", conditions: [{type: "Ready", status: "True"}], containerStatuses: [{restartCount: 0}]}}' >"$store/pod/$1.json"
}

intake_fresh() {
  local n
  rm -rf -- "$store" "$intake_root"
  mkdir -p "$store" "$intake_root/$ns.rig-a"
  : >"$store/calls"
  echo 0 >"$store/behind"
  intake_object job rig-a-loadgen "$intake_run"
  intake_object deployment rig-a-receiver "$intake_run"
  intake_object deployment rig-a-listener "$intake_run"
  intake_pod rig-a-loadgen-1 "$intake_run" runner default
  for n in 0 1 2; do intake_pod "rig-a-nats-$n" "$intake_run" nats default; done
  intake_pod rig-a-listener-1 "$intake_run" listener reads
  intake_pod rig-a-receiver-1 "$intake_run" receiver writes
  intake_pod rig-a-receiver-2 "$intake_run" receiver writes
  jq -n --arg run "$intake_run" '{run: $run, ci_records_held: 73000, options: {listener_account: "reads", receiver_account: "writes", heads: "3000", set_aside: "90m", region: "example-region1",
    read_ci: "pubsub://example-project/ci-read", read_other: "pubsub://example-project/other-read", queue_failed: "pubsub://example-project/failed", in_hand_ci: "128", in_hand_other: "4"}}' \
    >"$intake_root/$ns.rig-a/intake.json"
}

run_intake() {
  set +e
  PATH="$intake_bin:$PATH" FAKE_DIR=$fake FAKE_NS=$ns LOADTEST_INTAKE_ROOT=$intake_root LOADTEST_INTAKE_READY_SECONDS=${intake_limit:-60} \
    bash "$here/intake.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

changed_nothing() { ! grep -qE '^(create|apply|patch|set|scale|delete|cp) ' "$store/calls"; }

part_intake() {
local intake_bin=$tmp/intake-bin store=$fake/intake intake_root=$tmp/intake-root intake_run=lt-20270102t030405-abcd other=lt-20270102t030405-ffff intake_limit=60
local image want instants=$tmp/intake-root/$ns.rig-a/rounds/instants.jsonl ends before
image=registry.example.com/example/image@sha256:$(printf '0%.0s' {1..64})
local up_args=(--namespace "$ns" --listener-image "$image" --receiver-image "$image" --loadgen-image "$image" --queue-ci pubsub://example-project/ci-events --queue-other pubsub://example-project/other
  --queue-failed pubsub://example-project/failed --read-ci pubsub://example-project/ci-read --read-other pubsub://example-project/other-read --region example-region1
  --receiver-account writes --listener-account reads --google-address 192.0.2.1)
intake_stand_ins

intake_fresh
rm -rf -- "$store"/{job,deployment,pod} "$intake_root/$ns.rig-a/intake.json"
intake_pod elsewhere "$other" runner default
intake_object secret rig-a-secrets "$other"
run_intake up "${up_args[@]}" --prefix rig-a
{ ((RC != 0)) && grep -qF secret/rig-a-secrets "$tmp/out" && changed_nothing; } || fail "up did not refuse a prefix under which another run has a Secret: exit $RC: $(cat "$store/calls")"
intake_object job rig-a-loadgen "$intake_run"
run_intake down --namespace "$ns" --prefix rig-a --run "$intake_run"
{ ((RC == 0)) && [ -f "$store/secret/rig-a-secrets.json" ] && [ ! -e "$store/job/rig-a-loadgen.json" ] && ! grep -q '^delete secret' "$store/calls"; } ||
  fail "down did not delete the run's own Job alone: exit $RC: $(cat "$store/calls")"
pass "an object of another run under the prefix stops up before it makes anything, and down never deletes it"

intake_fresh
rm -rf -- "$store"/{job,deployment,pod}
intake_pod elsewhere "$other" runner default
run_intake up "${up_args[@]}" --prefix dispatch-scratch-a
{ ((RC != 0)) && changed_nothing; } || fail "up took a prefix whose pods nobody can exec into: exit $RC"
pass "up refuses a prefix that makes pods which the cluster's policy closes to exec"

intake_fresh
rm -rf -- "$store"/{job,deployment} "$intake_root/$ns.rig-a/intake.json"
intake_pod old-listener "$other" listener reads
run_intake up "${up_args[@]}" --prefix rig-a
{ ((RC != 0)) && grep -qF old-listener "$tmp/out" && changed_nothing; } || fail "up did not name the foreign pod with the listener's account: exit $RC"
intake_fresh
intake_pod old-listener "$other" listener reads
run_intake rounds --namespace "$ns" --prefix rig-a
{ ((RC != 0)) && grep -qF old-listener "$tmp/out" && ! grep -qF rig-a-listener-1 "$tmp/out" && changed_nothing; } ||
  fail "rounds did not name the foreign pod alone with the listener's account: exit $RC"
pass "up and rounds refuse to start while a pod outside the run uses the listener's account, and name it"

intake_fresh
run_intake rounds --namespace "$ns" --prefix rig-a
((RC == 0)) || fail "rounds exited $RC"
want="hub-0 deleted,hub-0 ready,hub-0 current,hub-1 deleted,hub-1 ready,hub-1 current,hub-2 deleted,hub-2 ready,hub-2 current,listener deleted,listener ready,receiver-1 deleted,receiver-1 ready,receiver-2 deleted,receiver-2 ready"
[ "$(jq -rs 'map("\(.what) \(.event)") | join(",")' "$instants")" = "$want" ] || fail "rounds wrote these instants: $(cat "$instants")"
awk '/^current / { last = $2 } /^delete pod rig-a-nats-[12] / && last != "yes" { bad = 1 } /^delete pod rig-a-(nats-[0-9]|listener)/ { if (/listener/ && last != "yes") bad = 1; last = "" } END { exit bad }' "$store/calls" ||
  fail "a server or the listener restarted before the hub was current again: $(grep -E '^(current|delete pod)' "$store/calls")"
pass "rounds restarts the next server only once the hub is current again, then the listener, then each receiver"

intake_fresh
intake_limit=1
FAKE_STUCK=rig-a-nats-0 run_intake rounds --namespace "$ns" --prefix rig-a
{ ((RC != 0)) && grep -qF rig-a-nats-0 "$tmp/out" && ! grep -qE '^delete pod rig-a-(nats-[12]|listener)' "$store/calls" && grep -qE 'kill -TERM .* rounds-load$' "$store/calls"; } ||
  fail "a server that did not come back did not end the run and its load: exit $RC: $(grep -E '^delete pod|kill -TERM' "$store/calls")"
intake_limit=60
pass "a limit that passes ends the run and its load and names the pod"

intake_fresh
run_intake end-listener 3 --namespace "$ns" --prefix rig-a
ends=$intake_root/$ns.rig-a/end-listener/instants.jsonl
{ ((RC == 0)) && [ "$(jq -rs 'map("\(.what) \(.event)") | join(",")' "$ends")" = "listener ended,listener ready,listener ended,listener ready,listener ended,listener ready" ] &&
  [ "$(jq '.status.containerStatuses[0].restartCount' "$store/pod/rig-a-listener-1.json")" = 3 ] && ! grep -q '^delete ' "$store/calls"; } ||
  fail "end-listener did not end the process 3 times in one pod: exit $RC: $(cat "$ends")"
pass "end-listener ends the process, not the pod, and waits for the restart each time"

intake_fresh
mkdir -p "$intake_root/$ns.rig-a/bad-events"
echo '{"check": "bad-events"}' >"$intake_root/$ns.rig-a/bad-events/load.json"
jq -n --arg secret "$(printf secret-body | base64)" '{receivedMessages: [["id-other", "http_400"], ["id-failing", "retry_time_exceeded"], ["id-refused", "http_400"]
  | {message: {data: $secret, publishTime: "2027-01-02T03:00:00Z", attributes: {id: .[0], failure: .[1], received: "2027-01-02T02:00:00Z", route: "github"}}}]}' >"$store/pull.json"
before=$EPOCHSECONDS
run_intake old-events --namespace "$ns" --prefix rig-a --failed-subscription pubsub://example-project/failed-read
{ ((RC == 0)) && grep -q 'projects/example-project/topics/failed:publish' "$store/calls" &&
  jq -e --slurpfile pulled "$store/pull.json" --argjson before "$before" --argjson after "$EPOCHSECONDS" '
    def age($hours): fromdateiso8601 + $hours * 3600 | . >= $before and . <= $after;
    def kept: {data, attributes: (.attributes | del(.received))};
    [$pulled[0].receivedMessages[2, 1].message | kept] == [.messages[] | kept]
      and (.messages[0].attributes.received | age(73)) and (.messages[1].attributes.received | age(71))' "$fake/published.json" >/dev/null; } ||
  fail "old-events did not publish the two bad events with only their arrival changed: exit $RC: $(cat "$tmp/out")"
grep -q 'intake-bad .*-repair /work/bad-events/bad.json' "$store/calls" || fail "old-events did not repair the failing event's state, so it would fail again after the resend"
! grep -rqF -e secret-body -e "$(printf secret-body | base64)" "$tmp/out" "$store/calls" "$intake_root" || fail "old-events left a body in its output, a call's arguments or a file"
{ jq -e --slurpfile sent "$fake/published.json" '[.older, .younger] == [$sent[0].messages[].attributes | {id, received}]' "$intake_root/$ns.rig-a/bad-events/old.json" >/dev/null &&
  grep -qF "id-refused that arrived at $(jq -r .older.received "$intake_root/$ns.rig-a/bad-events/old.json")" "$tmp/out"; } || fail "old-events did not keep and say the ids and times that it published"
pass "old-events copies both bad events with an arrival 73 and 71 hours ago, and leaves no body behind"

for want in 0 1; do
  intake_fresh
  mkdir -p "$intake_root/$ns.rig-a/control"
  echo '{"check": "rounds", "target": "listener", "started": "2027-01-02T03:00:00Z"}' >"$intake_root/$ns.rig-a/control/load.json"
  FAKE_JUDGE_RC=$want run_intake read control --namespace "$ns" --prefix rig-a --failed-subscription pubsub://example-project/failed-read
  { [ "$RC" = "$want" ] && grep -qF "the verdict's lines" "$tmp/out" && grep -qF 'intake-judge -check rounds -dir /work/control' "$store/calls"; } ||
    fail "read control exited $RC where the judge exited $want"
done
pass "read judges the control's own files, prints the verdict and exits as the judge does"
}
