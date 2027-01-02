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
"create "*)
  mkdir -p "$store/created"
  made=$(cat) made_file=$store/created/$(find "$store/created" -type f | wc -l).json
  printf '%s\n' "$made" >"$made_file"
  if jq -e '.kind == "Job" and (.metadata.name | endswith("-operator"))' "$made_file" >/dev/null 2>&1; then
    mkdir -p "$store/job"
    cp -- "$made_file" "$store/job/$(jq -r .metadata.name "$made_file").json"
    jq '{metadata: (.spec.template.metadata + {name: "\(.metadata.name)-1", uid: "u"}), spec: {}, status: {phase: "Running", conditions: [{type: "Ready", status: "True"}]}}' "$made_file" >"$store/pod/operator.json"
  fi
  ;;
"logs "*)
  [ -f "$store/began" ] || date +%s >"$store/began"
  began=$(cat "$store/began")
  line() { printf '{"time": "%s", "level": "INFO", "msg": "intake %s", "lane": "%s"}\n' "$(date -u -d "@$((began + $1))" +%Y-%m-%dT%H:%M:%S.5Z)" "$2" "$3"; }
  echo . >>"$store/reads"
  read=$(wc -l <"$store/reads")
  echo "a line that is no JSON"
  if [ -n "${FAKE_STILL_READS:-}" ]; then
    line "$read" "handling started" ci
    line "$read" "handling started" other
  elif ! jq -e '.bindings[0].members | any(endswith("/sa/reads"))' "$store/policy.json" >/dev/null; then
    line 0 "handling started" ci
    line 1 "take failed" ci
    line 2 "handling started" other
    if ((read > 1)); then line 5 "handling started" ci && line 6 "take failed" ci && line 30 "handling started" other; fi
    if ((read > 2)); then line 40 "handling started" ci && line 41 "take failed" ci && line 42 "take failed" ci && line 100 "handling started" other; fi
    if ((read > 3)); then line 101 "handling started" other; fi
  elif [ ! -f "$store/again" ]; then
    : >"$store/again"
    line 200 "take failed" ci
    line 200 "handling started" other
  else
    line 201 "handling started" other
    line 202 "handling started" ci
    line 203 "handling started" ci
  fi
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
policy=$FAKE_DIR/intake/policy.json url=${*: -1}
refused() {
  echo "curl: (22) The requested URL returned error: $1" >&2
  exit 22
}
for arg; do
  case $arg in @/dev/fd/* | @/proc/*) cat -- "${arg#@}" >"$FAKE_DIR/authorization" ;; esac
done
case $* in
*metadata.google.internal*)
  [[ $* == *"Metadata-Flavor: Google"* ]] || refused 403
  echo '{"access_token": "token-of-the-pod", "expires_in": 3000, "token_type": "Bearer"}'
  ;;
*:getIamPolicy*) cat -- "$policy" ;;
*:setIamPolicy*)
  body=$(cat) change=take
  if jq -e 'any(.policy.bindings[] | select(.role == "roles/pubsub.subscriber") | .members[]; endswith("/sa/reads"))' <<<"$body" >/dev/null; then change=give; fi
  echo "iam $change $url" >>"$FAKE_DIR/intake/calls"
  if [ "$change" = give ] && [ -n "${FAKE_NO_RIGHT_BACK:-}" ]; then refused 409; fi
  [ "$(jq .policy.etag <<<"$body")" = "$(jq .etag "$policy")" ] || refused 409
  jq '.policy | .etag += "x"' <<<"$body" >"$policy"
  ;;
*:pull*) if [ -f "$FAKE_DIR/intake/pull.json" ]; then cat -- "$FAKE_DIR/intake/pull.json"; else echo '{}'; fi ;;
*:publish*)
  printf '%s\n' "$*" >>"$FAKE_DIR/intake/calls"
  jq -c . >"$FAKE_DIR/published.json"
  echo '{"messageIds": ["1", "2"]}'
  ;;
*) echo '{"timeSeries": [{"points": [{"interval": {"endTime": "2027-01-02T03:10:00.5Z"}, "value": {"int64Value": "0"}}, {"interval": {"endTime": "2027-01-02T03:05:00Z"}, "value": {"int64Value": "0"}}]}]}' ;;
esac
EOF
mkdir -p "$intake_bin/login" "$intake_bin/bare"
printf '#!/usr/bin/env bash\necho token-of-gcloud\n' >"$intake_bin/login/gcloud"
cat >"$intake_bin/sleep" <<'EOF'
#!/usr/bin/env bash
[ "$1" = "${FAKE_TERM_IN_SLEEP:-}" ] || exit 0
kill -TERM "$PPID"
PATH=/usr/bin:/bin sleep 20
echo "sleep ended" >>"$FAKE_DIR/intake/calls"
EOF
chmod +x "$intake_bin"/{kubectl,curl,sleep,login/gcloud}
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
    read_ci: "pubsub://example-project/ci-read", read_other: "pubsub://example-project/other-read", queue_failed: "pubsub://example-project/failed",
    queue_ci: "pubsub://example-project/ci-events", queue_other: "pubsub://example-project/other", google_address: "192.0.2.1", in_hand_ci: "128", in_hand_other: "4"}}' \
    >"$intake_root/$ns.rig-a/intake.json"
  intake_object serviceaccount reads "$other"
  jq -n --arg member "$reads_member" '{etag: "BwX", bindings: [{role: "roles/pubsub.subscriber", members: [$member, "serviceAccount:backup@example-project.iam.gserviceaccount.com"]},
    {role: "roles/pubsub.viewer", members: [$member]}]}' >"$store/policy.json"
  cp -- "$store/policy.json" "$store/policy-before.json"
}

right_is_back() { jq -e --slurpfile before "$store/policy-before.json" 'def sets: .bindings | map(.members |= sort) | sort_by(.role); sets == ($before[0] | sets)' "$store/policy.json" >/dev/null; }

run_intake() {
  set +e
  PATH=$intake_path FAKE_DIR=$fake FAKE_NS=$ns LOADTEST_INTAKE_ROOT=$intake_root LOADTEST_INTAKE_READY_SECONDS=${intake_limit:-60} LOADTEST_INTAKE_RIGHT_SECONDS=${intake_right:-60} \
    bash "$here/intake.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

changed_nothing() { ! grep -qE '^(create|apply|patch|set|scale|delete|cp|iam) ' "$store/calls"; }

part_intake() {
local intake_bin=$tmp/intake-bin store=$fake/intake intake_root=$tmp/intake-root intake_run=lt-20270102t030405-abcd other=lt-20270102t030405-ffff intake_limit=60
local image want instants=$tmp/intake-root/$ns.rig-a/rounds/instants.jsonl ends before intake_right=60 began stopped dir
local intake_path=$intake_bin/login:$intake_bin:$PATH
local reads_member=principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/example-project.svc.id.goog/subject/ns/$ns/sa/reads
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

for want in 90m 12h; do
  intake_fresh
  jq --arg want "$want" '.options.set_aside = $want' "$intake_root/$ns.rig-a/intake.json" >"$store/intake.json"
  # shellcheck disable=SC2016 # expanded by the inner bash
  bash -c 'source "$1/intake.sh" && PREFIX=rig-a INTAKE=$2 && listener_patch' bash "$here" "$store/intake.json" >"$store/patch.json" 2>"$tmp/out" || fail "the listener's settings could not be made for a set-aside time of $want"
  jq -e --arg want "$want" '[.spec.template.spec.containers[0].env[] | select(.name == "ENVOY_INTAKE_FAILURE_LIMIT") | .value] == (if $want == "12h" then [] else [$want] end)' "$store/patch.json" >/dev/null ||
    fail "a set-aside time of $want gave the listener these settings: $(cat "$store/patch.json")"
done
pass "a set-aside time other than 12h, and only that, sets the listener's failure limit"

# shellcheck disable=SC2016
for want in '.bindings[0].members -= [$member]' '.bindings += [{role: "roles/pubsub.editor", members: [$member]}]' '.bindings[0].condition = {title: "until noon"}'; do
  intake_fresh
  jq --arg member "$reads_member" "$want" "$store/policy-before.json" >"$store/policy.json"
  run_intake stop ci 1m --namespace "$ns" --prefix rig-a
  { ((RC != 0)) && grep -qF "must hold roles/pubsub.subscriber on pubsub://example-project/ci-read itself" "$tmp/out" && changed_nothing; } ||
    fail "stop did not refuse the policy after $want: exit $RC: $(cat "$store/calls")"
done
pass "stop refuses before it changes anything where the listener's right is not alone on the subscription itself"

intake_fresh
run_intake stop ci 1m --namespace "$ns" --prefix rig-a
((RC == 0)) || fail "stop ci exited $RC"
ends=$intake_root/$ns.rig-a/stop-ci/instants.jsonl
[ "$(jq -rs 'map("\(.what) \(.event)") | join(",")' "$ends")" = "ci stopping,ci stopped,ci starting,ci started" ] || fail "stop ci wrote these instants: $(cat "$ends")"
began=$(cat "$store/began") stopped=$(jq -r 'select(.event == "stopped").at' "$ends")
[ "$stopped" = "$(date -u -d "@$((began + 41))" +%Y-%m-%dT%H:%M:%S.5Z)" ] || fail "stop ci says that the lane stopped at $stopped, while it still took events until $((began + 40))"
[ "$(jq -r 'select(.event == "started").at' "$ends")" = "$(date -u -d "@$((began + 202))" +%Y-%m-%dT%H:%M:%S.5Z)" ] || fail "stop ci did not take the lane's first event as the start: $(cat "$ends")"
{ right_is_back && [ "$(grep '^iam ' "$store/calls")" = "$(printf 'iam %s https://pubsub.googleapis.com/v1/projects/example-project/subscriptions/ci-read:setIamPolicy\n' take give)" ] &&
  ! grep -q '^set env .*stopped' "$store/calls"; } || fail "stop ci did not take and give back the one right: $(grep '^iam' "$store/calls")"
pass "stop ci counts from the denied read after which the lane took nothing for a minute, to the lane's next event"

intake_fresh
intake_right=1
FAKE_STILL_READS=1 run_intake stop ci 1m --namespace "$ns" --prefix rig-a
{ ((RC != 0)) && right_is_back && grep -q '^iam take' "$store/calls" && ! grep -q '"stopped"' "$intake_root/$ns.rig-a/stop-ci/instants.jsonl" &&
  awk '/^iam give/ { back = 1 } /kill -TERM .* stop-ci-load$/ { ended = back } END { exit !ended }' "$store/calls"; } ||
  fail "a lane that never stopped did not end the run with the right back: exit $RC: $(grep -E '^iam|kill -TERM' "$store/calls")"
intake_right=60
intake_fresh
FAKE_TERM_IN_SLEEP=60 run_intake stop ci 1m --namespace "$ns" --prefix rig-a
{ ((RC == 143)) && right_is_back && grep -q '^iam take' "$store/calls" && ! grep -q '^sleep ended' "$store/calls"; } || fail "a TERM in the stop did not give the right back at once: exit $RC: $(grep -E '^(iam|sleep)' "$store/calls")"
pass "the right goes back after a wait that failed and after TERM"

intake_fresh
FAKE_TERM_IN_SLEEP=60 FAKE_NO_RIGHT_BACK=1 run_intake stop ci 1m --namespace "$ns" --prefix rig-a
want=$(tail -n 1 "$tmp/out")
{ ((RC == 143)) && ! right_is_back && PATH=$intake_path FAKE_DIR=$fake bash -c "$want" >>"$tmp/out" 2>&1 && right_is_back; } || fail "the last line is not a command that puts the right back: $want"
pass "a right that could not be put back is named last, with the command that puts it back"

intake_fresh
mkdir -p "$intake_root/$ns.rig-a/bad-events"
echo '{"check": "bad-events"}' >"$intake_root/$ns.rig-a/bad-events/load.json"
jq -n --arg secret "$(printf secret-body | base64)" '{receivedMessages: [["id-other", "http_400"], ["id-failing", "retry_time_exceeded"], ["id-refused", "http_400"]
  | {message: {data: $secret, publishTime: "2027-01-02T03:00:00Z", attributes: {id: .[0], failure: .[1], received: "2027-01-02T02:00:00Z", route: "github"}}}]}' >"$store/pull.json"
before=$EPOCHSECONDS
while read -r -d : dir; do ln -s -t "$intake_bin/bare" "$dir"/* 2>/dev/null || true; done <<<"$PATH:"
rm -f -- "$intake_bin/bare/gcloud"
intake_path=$intake_bin:$intake_bin/bare
run_intake old-events --namespace "$ns" --prefix rig-a --failed-subscription pubsub://example-project/failed-read
intake_path=$intake_bin/login:$intake_bin:$PATH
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
[ "$(tail -n 1 "$tmp/out")" = "ENVOY_INTAKE_FAILED=pubsub://example-project/failed-read ENVOY_INTAKE_QUEUE_CI=pubsub://example-project/ci-events ENVOY_INTAKE_QUEUE_OTHER=pubsub://example-project/other envoy-infra intake resend >>$intake_root/$ns.rig-a/resend.txt 2>&1" ] ||
  fail "old-events did not end with the operator's command: $(tail -n 1 "$tmp/out")"
{ [ "$(cat "$fake/authorization")" = "Authorization: Bearer token-of-the-pod" ] && grep -q -- '--resolve pubsub.googleapis.com:443:192.0.2.1 .*:publish' "$store/calls" &&
  ! grep -rqF token-of-the-pod "$tmp/out" "$store/calls" "$intake_root"; } || fail "without gcloud the call did not go to the run's Google address with the metadata server's token, or the token leaked: $(cat "$fake/authorization")"
pass "without gcloud the token comes from the metadata server, and Google's host from the run's address"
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

intake_fresh
rm -rf -- "$store"/{job,deployment,pod}
intake_pod elsewhere "$other" runner default
run_intake operator --namespace "$ns" --prefix rig-a --image "$image" --hours 5 --google-address 192.0.2.1 --region example-region1
{ ((RC == 0)) && jq -e --arg image "$image" '.spec.activeDeadlineSeconds == 18000 and .spec.backoffLimit == 0 and (.spec.template.spec | .restartPolicy == "Never" and .serviceAccountName == "dispatch-scratch-runner" and .containers[0].image == $image
    and .hostAliases == [{ip: "192.0.2.1", hostnames: ["pubsub.googleapis.com", "example-region1-pubsub.googleapis.com", "monitoring.googleapis.com"]}])' "$store/job/rig-a-operator.json" >/dev/null &&
  grep -qF "kubectl -n $ns exec rig-a-operator-1 -- sh -c 'setsid \"\$@\" >>\"/work/\$2.log\" 2>&1 </dev/null &' sh intake.sh STEP --namespace $ns --prefix rig-a" "$tmp/out"; } || fail "operator did not make its Job and say how to start a step there: exit $RC"
want=$(jq -r '.metadata.labels["dispatch-loadtest/run"]' "$store/job/rig-a-operator.json")
rm -f -- "$intake_root/$ns.rig-a/intake.json"
intake_limit=1
LOADTEST_INTAKE_RUN=$want run_intake up "${up_args[@]}" --prefix rig-a
intake_limit=60
[ "$(jq -r .run "$intake_root/$ns.rig-a/intake.json")" = "$want" ] || fail "up in the operator's pod did not take the operator's run id: $(tail -n 2 "$tmp/out")"
intake_object secret rig-a-secrets "$want"
LOADTEST_INTAKE_RUN=$want run_intake down --namespace "$ns" --prefix rig-a
{ ((RC == 0)) && [ -f "$store/job/rig-a-operator.json" ] && [ ! -e "$store/secret/rig-a-secrets.json" ] && grep -qF -- "rig-a-operator is left in $ns, because this command runs in it" "$tmp/out" && grep -qF -- "--run $want" "$tmp/out"; } ||
  fail "down in the operator's pod did not delete all but its own Job and say so: exit $RC: $(grep '^delete' "$store/calls")"
run_intake down --namespace "$ns" --prefix rig-a --run "$want"
{ ((RC == 0)) && [ ! -e "$store/job/rig-a-operator.json" ]; } || fail "down from elsewhere did not delete the operator's Job: exit $RC"
pass "the operator's Job starts the run, outlives down inside it, and goes with down from elsewhere"

intake_fresh
mkdir -p "$intake_root/$ns.rig-a/end-listener"
echo '{"check": "end-listener"}' >"$intake_root/$ns.rig-a/end-listener/load.json"
jq -n --arg data "$(jq -nc '{incident: {policy_name: "p", state: "open", started_at: 1}}' | base64 -w0)" '{receivedMessages: [{message: {data: $data, publishTime: "2027-01-02T03:00:00Z"}}]}' >"$store/pull.json"
FAKE_JUDGE_RC=0 run_intake read delay --namespace "$ns" --prefix rig-a --failed-subscription pubsub://example-project/failed-read --page-notices pubsub://example-project/pages --quiet-notices pubsub://example-project/quiet
{ ((RC == 0)) && [ "$(jq -rs 'map(.subscription) | sort | join(",")' "$intake_root/$ns.rig-a/notices.jsonl")" = "pubsub://example-project/pages,pubsub://example-project/quiet" ] &&
  grep -qF -- '-notice-source page=pubsub://example-project/pages -notice-source quiet=pubsub://example-project/quiet' "$store/calls"; } || fail "read did not keep each notice's subscription and name both to the judge: exit $RC: $(cat "$intake_root/$ns.rig-a/notices.jsonl")"
pass "read keeps the subscription that each notice came from"
}
