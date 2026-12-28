# shellcheck shell=bash disable=SC2154 # work, evidence, root, base_path, old_ref, old_commit, repair_commit, gh_bin, health_seconds, case_work, case_dir, rig_failure_file, d_db and the helpers named on the page are the driver's

oc_project=OLDC
oc_plugin='@sjawhar/pi-envoy'
oc_refused_version=14.0.2
oc_seq=0 oc_fd='' oc_bun='' oc_proxy_port=''

judge_rollout_world() {
  jq -n --argjson services "$1" --argjson daemon "$2" --arg old "$3" --arg rollout "$4" '
    if $services == null or $daemon == null or ($services.commit | type) != "string" then null
    else $services.commit == $rollout and $rollout != $old and $daemon.commit == $old
      and (($services.binaries["envoy-dispatch"] // "") != "") and (($services.binaries.listener // "") != "") end'
}

judge_old_report() {
  jq -n --arg code "$1" --arg answer "$2" --arg read "$3" --argjson latest "$4" --arg report "$5" --arg session "$6" \
    --arg actor "$7" --argjson list "$8" --argjson logged "${9:-null}" '
    if $code == "" or $code == "000" or ($read != "200" and $read != "404") then null
    elif $code != "200" then (if $answer == "DISPATCH_WRITE_FAILED" or $answer == "HANDOFF_RETRY_CHANGED" then false else null end)
    elif $read == "404" then (if $logged == "" then null else false end)
    elif ($latest | type) != "object" or ($list | type) != "array" then null
    else $latest.phase == "implement" and $latest.author.kind == "session" and $latest.author.id == $actor
      and $session != "" and ($latest.step_session // "") == $session and $latest.body == $report
      and ($logged == null or $logged == "" or $logged == $latest.id)
      and ([$list[] | select(.phase == "implement")] | length) == 1 end'
}

judge_old_client() {
  jq -n --argjson reg "$1" --argjson entry "$2" --arg holder "$3" --argjson delivered "$4" --arg session "$5" --arg version "$6" \
    --arg plugin "$oc_plugin" '
    if ($reg | type) != "object" or ($reg.status | type) != "number" or $reg.status == 0 then null
    elif $reg.status != 200 then false
    elif $entry == "unread" or $delivered == null then null
    else ($reg.response.delivery.mode? // "") == "consumer" and ($entry | type) == "object"
      and $entry.plugin == $plugin and $entry.plugin_version == $version and $entry.delivery == "consumer"
      and $holder == $session and $delivered == true end'
}

judge_refused() {
  jq -n --arg status "$1" --argjson answer "$2" --argjson entry "$3" '
    if $status == "" or $status == "000" or $entry == "unread" then null
    elif $status == "200" or $entry != null then false
    elif $status == "409" and ($answer.reason? // "") == "not_requested" then true
    else null end'
}

oc_gate() { jq -n --argjson control "$1" --argjson judge "$2" 'if $control == true then $judge else null end'; }

oc_json() { jq -c . "$1" 2>/dev/null || printf 'null\n'; }

oc_hex() { od -An -tx1 -N6 /dev/urandom | tr -d ' \n'; }

oc_logged_handoff() {
  local log=$evidence/logs/$1.log
  [ -f "$log" ] || { printf 'null\n'; return 0; }
  jq -Rn --arg i "$2" '[inputs | fromjson? | objects | select(.msg == "api: handoff completion answered" and .issue == $i) | (.handoffId // "")] | last // ""' "$log"
}

oc_session_entry() {
  local out code
  out=$(mktemp "$case_work/sessions.XXXXXX")
  code=$(curl -sS --max-time 30 -o "$out" -w '%{http_code}' -H @"$(workflow_dir)/envoy-auth-header" \
    "http://127.0.0.1:$(workflow_value listener)/v1/sessions") || code=000
  if [ "$code" = 200 ] && jq -e . "$out" >/dev/null 2>&1; then
    jq -c --arg s "$1" '[(if type == "array" then .[] else (.sessions // [])[] end) | select(.session_id == $s)] | .[0]' "$out"
  else
    printf '"unread"\n'
  fi
  rm -f "$out"
}

oc_listed() { [ "$(oc_session_entry "$1" | jq -r 'type')" = object ]; }

oc_registration() {
  jq -sc --arg s "$2" '[.[] | select(.path == "/v1/interests/subscribe" and ((.request | objects | .session_id) // "") == $s)] | last
    | if . == null then null else {status, response, request: (.request | {plugin, plugin_version, delivery, self_subscribed})} end' "$1" 2>/dev/null ||
    printf 'null\n'
}

oc_client_build() {
  local src=$1 log=$evidence/logs/old-clients-client-build.log
  mkdir -p "$src"
  note "unpacking $old_commit for its Envoy client and running bun install in it"
  git -C "$root" archive "$old_commit" | tar -x -C "$src" || fail "git archive $old_commit | tar -x for the old Envoy client failed"
  (cd "$src" && "$oc_bun" install --frozen-lockfile --ignore-scripts) >>"$log" 2>&1 ||
    fail "bun install --frozen-lockfile --ignore-scripts in the archived $old_commit failed; see $log"
}

oc_proxy_start() {
  local src=$1 log=$2 name=old_clients_proxy
  : >"$log"
  mkdir -p "$case_work/client-home/tmp"
  start_process "$name" env -i PATH="$(dirname "$oc_bun"):$base_path" HOME="$case_work/client-home" TMPDIR="$case_work/client-home/tmp" \
    LEGION_E2E_RUN="$work" "$oc_bun" "$src/packages/pi-envoy/scripts/role-takeover/listener-proxy.ts" \
    --upstream "http://127.0.0.1:$(workflow_value listener)" --log "$log" --label old-client
  workflow_record "$name"
  await_start "$name" "$(daemon_pid "$name")" 60 "the 6ca8f1c4 listener proxy to report its port" \
    grep -Eq '^listener-proxy old-client ready on [1-9][0-9]*$' "$evidence/logs/$name.log"
  oc_proxy_port=$(sed -n 's/^listener-proxy old-client ready on \([1-9][0-9]*\)$/\1/p' "$evidence/logs/$name.log" | head -n 1)
}

oc_client_start() {
  local src=$1 url=$2 home=$case_work/client-home name=old_clients_client
  mkdir -p "$home/cwd" "$home/tmp"
  (umask 077 && jq -n --arg url "$url" --arg nats "nats://127.0.0.1:$(workflow_value nats)" --rawfile token "$(workflow_dir)/envoy-token" \
    '{envoy: {url: $url, natsUrls: [$nats], token: ($token | rtrimstr("\n"))}, dispatch: {enabled: false}}' >"$home/envoy.json")
  rm -f "$home/stdin"
  mkfifo "$home/stdin"
  exec {oc_fd}<>"$home/stdin"
  : >"$home/out"
  # shellcheck disable=SC2016 # the expansions are the sh's own: its arguments
  start_process "$name" sh -c 'cd "$1" || exit 1; in=$2 out=$3; shift 3; exec "$@" <"$in" >"$out"' sh \
    "$src/packages/pi-envoy" "$home/stdin" "$home/out" \
    env -i PATH="$(dirname "$oc_bun"):$base_path" HOME="$home" TMPDIR="$home/tmp" LEGION_E2E_RUN="$work" \
    ENVOY_CONFIG_FILE="$home/envoy.json" ENVOY_HEARTBEAT_MS=600000 ENVOY_PASS_DEADLINE_MS=30000 \
    ROLE_TAKEOVER_CWD="$home/cwd" ROLE_TAKEOVER_CLIENT_LOG="$evidence/logs/$name-notices.log" \
    "$oc_bun" --preload ./scripts/role-takeover/host-stub.ts ./scripts/role-takeover/omp-client.ts
  workflow_record "$name"
  await_start "$name" "$(daemon_pid "$name")" 120 "the 6ca8f1c4 Envoy client to start" grep -q '"ready":true' "$home/out"
}

oc_send() {
  local body=$1 seconds=${2:-60} id out=$case_work/client-home/out
  oc_seq=$((oc_seq + 1))
  id=oc$oc_seq
  jq -c --arg id "$id" '. + {id: $id}' <<<"$body" >&"$oc_fd"
  if poll "$seconds" grep -q "\"id\":\"$id\"" "$out"; then
    grep -F "\"id\":\"$id\"" "$out" | tail -n 1
  else
    printf 'null\n'
  fi
}

oc_delivery_read() {
  oc_send '{"op":"deliveries"}' 30 | jq --arg t "$1" 'if (type != "object") or .ok != true then null else ([.deliveries, .turns] | tostring | contains($t)) end'
}

oc_delivered() { [ "$(oc_delivery_read "$1")" = true ]; }

oc_failure_lines() { if [ -f "$rig_failure_file" ]; then wc -l <"$rig_failure_file"; else echo 0; fi; }

oc_guard() {
  local leg=$1 status lines
  shift
  lines=$(oc_failure_lines)
  set +e
  (
    set -e
    "$@"
  )
  status=$?
  set -e
  if [ "$status" != 0 ] && [ "$(oc_failure_lines)" = "$lines" ]; then
    printf 'the %s leg stopped at status %s before it named why; see the run log\n' "$leg" "$status" >>"$rig_failure_file"
  fi
}

oc_dispatch_leg() {
  local name=$1 issue=$2 db token session before_code before_list report after_code list body code answer logged control judge
  local actor=legion-daemon:$oc_project latest
  db=${d_db[$name]}
  token=$(token_of "$oc_project" "$issue" implementer)
  workflow_open_step "$issue" "$name"
  session=$(claim_row "$db" "$token" | jq -r '.session // ""')
  jq -cn --arg s "$session" --arg t "$token" '{session: $s, token: $t}' >"$case_work/implementer.json"
  before_code=$(workflow_person GET "/api/v1/issues/$issue/handoffs/implement/latest" '' "$case_work/latest-before.json")
  before_list=$(workflow_handoffs "$issue")
  driven "Dispatch GET /api/v1/issues/$issue/handoffs/implement/latest as the person, before the report -> $before_code"
  report=$(workflow_report "$name" "$issue")
  after_code=$(workflow_person GET "/api/v1/issues/$issue/handoffs/implement/latest" '' "$case_work/latest-after.json")
  list=$(workflow_handoffs "$issue")
  driven "Dispatch GET /api/v1/issues/$issue/handoffs/implement/latest as the person, after the report -> $after_code"
  body=$(jq -r '.request.report // ""' <<<"$report")
  code=$(jq -r '.code // ""' <<<"$report")
  answer=$(jq -r 'if (.answer | type) == "object" then (.answer.code // "") else "" end' <<<"$report")
  logged=$(oc_logged_handoff "$name" "$issue")
  latest=$(oc_json "$case_work/latest-after.json")
  control=$(judge_old_report 200 '' "$before_code" "$(oc_json "$case_work/latest-before.json")" "$body" "$session" "$actor" "$before_list" null)
  judge=$(judge_old_report "$code" "$answer" "$after_code" "$latest" "$body" "$session" "$actor" "$list" "$logged")
  observe old_report "$(jq -cn --argjson report "$report" --argjson latest "$latest" --argjson list "$list" --argjson before "$before_list" \
    --arg beforeCode "$before_code" --arg afterCode "$after_code" --argjson logged "$logged" --arg session "$session" \
    '{completion: $report, stepSession: $session, latestBefore: $beforeCode, handoffsBefore: $before, latestAfter: $afterCode,
      latest: $latest, handoffs: $list, daemonLoggedHandoffId: $logged}')"
  check "old-report-control" "$(jq -n --argjson c "$control" 'if $c == false then true else null end')" \
    "before the 6ca8f1c4 implementer reported, the rollout's Dispatch answered $before_code for the newest implement handoff of $issue, and the report judge says $control on that read (it must say false, so the judge can fail)"
  check "old-daemon-report" "$(oc_gate "$(jq -n --argjson c "$control" 'if $c == false then true else null end')" "$judge")" \
    "the 6ca8f1c4 daemon answered handoff_complete $code${answer:+ ($answer)}; the rollout's Dispatch ($repair_commit) answered $after_code for the newest implement handoff of $issue: $(jq -c --arg body "$body" 'if type == "object" then {id, version, author, step_session, body_matches: (.body == $body)} else . end' <<<"$latest"), the report sent $(if [ "$(jq -r '.body // ""' <<<"$latest")" = "$body" ]; then echo is; else echo 'is not'; fi) its body, the claim's session is $session, the daemon logged handoff id $logged, implement handoffs $(jq -c 'if type == "array" then [.[] | select(.phase == "implement")] | length else . end' <<<"$list"); the judge says $judge" \
    "$(jq -cn --arg code "$code" --arg answer "$answer" --arg read "$after_code" --argjson latest "$latest" '{code: $code, answer: $answer, read: $read, latest: $latest}')"
}

oc_envoy_leg() {
  local src=$case_work/old-client session role version reply entry reg holder delivered text key code out judge
  local csession cbody ccode canswer centry refused blind control
  oc_bun=$(command -v bun) || fail 'the 6ca8f1c4 Envoy client runs under bun, and no bun is on PATH'
  session='' role=''
  if [ -s "$case_work/implementer.json" ]; then
    session=$(jq -r '.session // ""' "$case_work/implementer.json")
    role=$(jq -r '.token // ""' "$case_work/implementer.json")
  fi
  if [ -z "$session" ]; then
    session=v36-old-client-$(oc_hex)
    role=$session
  fi
  csession=v36-old-clients-control-$(oc_hex)
  cbody=$(jq -nc --arg s "$csession" --arg p "$oc_plugin" --arg v "$oc_refused_version" \
    '{session_id: $s, dir: "/", topics: [], title: "v36 old-clients control", self_subscribed: true, host: "v36-forward-repair", plugin: $p, plugin_version: $v}')
  out=$case_work/control-subscribe.json
  ccode=$(curl -sS --max-time 30 -o "$out" -w '%{http_code}' -H @"$(workflow_dir)/envoy-auth-header" -H 'Content-Type: application/json' \
    --data-binary "$cbody" "http://127.0.0.1:$(workflow_value listener)/v1/interests/subscribe") || ccode=000
  canswer=$(oc_json "$out")
  centry=$(oc_session_entry "$csession")
  driven "Envoy listener POST /v1/interests/subscribe $cbody (a $oc_plugin $oc_refused_version registration that asks for no consumer) -> $ccode $(head -c 400 "$out")"
  refused=$(judge_refused "$ccode" "$canswer" "$centry")
  blind=$(judge_old_client "$(jq -cn --argjson s "$((10#${ccode:-0}))" --argjson r "$canswer" '{status: $s, response: $r}')" "$centry" '' false "$csession" "$oc_refused_version")
  control=$(jq -n --argjson r "$refused" --argjson b "$blind" 'if $r == true and $b == false then true elif $r == false then false else null end')
  check "old-envoy-client-control" "$control" \
    "a $oc_plugin $oc_refused_version registration with no delivery field (session $csession) got $ccode $(jq -c 'if type == "object" then {reason, error: ((.error // "")[0:200])} else . end' <<<"$canswer") from the rollout's listener and is $(jq -r 'if . == null then "not listed" elif . == "unread" then "unread in /v1/sessions" else "listed" end' <<<"$centry"); the refusal judge says $refused and the old-client judge says $blind on it" \
    "$(jq -cn --arg code "$ccode" --argjson answer "$canswer" --argjson entry "$centry" --argjson request "$cbody" '{request: $request, code: $code, answer: $answer, listed: $entry}')"
  oc_client_build "$src"
  version=$(jq -r .version "$src/packages/pi-envoy/package.json")
  oc_proxy_start "$src" "$case_work/client-proxy.jsonl"
  oc_client_start "$src" "http://127.0.0.1:$oc_proxy_port"
  reply=$(oc_send "$(jq -nc --arg s "$session" '{op: "start", session: $s, roles: []}')" 120)
  driven "the $oc_plugin $version client of $old_commit: session_start as $session -> $(head -c 400 <<<"$reply")"
  reply=$(oc_send "$(jq -nc --arg r "$role" '{op: "tool", name: "envoy_role_set", args: {role: $r}}')" 120)
  driven "the same client: envoy_role_set {role: $role} -> $(head -c 400 <<<"$reply")"
  poll 60 oc_listed "$session" || true
  entry=$(oc_session_entry "$session")
  reg=$(oc_registration "$case_work/client-proxy.jsonl" "$session")
  key=v36-old-clients-$(oc_hex)
  text="v36 old-clients: a message on the role lane of $role, $key"
  out=$case_work/publish.json
  code=$(jq -cn --arg t "notifications.role.$role" --arg m "$text" --arg k "$key" \
    '{topic: $t, message: $m, source_session: "v36-forward-repair", dedupe_key: $k}' |
    curl -sS --max-time 60 -o "$out" -w '%{http_code}' -H @"$(workflow_dir)/envoy-auth-header" -H 'Content-Type: application/json' \
      --data-binary @- "http://127.0.0.1:$(workflow_value listener)/v1/messages/publish") || code=000
  holder=$(jq -r '.holder // ""' "$out" 2>/dev/null || true)
  driven "Envoy listener POST /v1/messages/publish {topic: notifications.role.$role, message: <text>, dedupe_key: $key} -> $code holder ${holder:-none}"
  if poll 60 oc_delivered "$text"; then delivered=true; else delivered=$(oc_delivery_read "$text"); fi
  judge=$(judge_old_client "$reg" "$entry" "$holder" "$delivered" "$session" "$version")
  observe old_envoy_client "$(jq -cn --arg version "$version" --arg session "$session" --arg role "$role" --argjson reg "$reg" \
    --argjson entry "$entry" --arg code "$code" --argjson publish "$(oc_json "$out")" --argjson delivered "$delivered" \
    '{plugin: {version: $version}, session: $session, role: $role, registration: $reg, listed: $entry, publish: {code: $code, answer: $publish}, delivered: $delivered}')"
  check "old-envoy-client" "$(oc_gate "$control" "$judge")" \
    "the $oc_plugin $version client of $old_commit registered through the rollout's listener ($repair_commit) as $session: $(jq -c 'if . == null then "no registration seen" else {status, mode: (.response.delivery.mode? // null)} end' <<<"$reg"); /v1/sessions lists it as $(jq -c 'if type == "object" then {plugin, plugin_version, delivery} else . end' <<<"$entry"); a publish to notifications.role.$role answered $code with holder ${holder:-none}; the message reached the client: $delivered; the judge says $judge"
  oc_send '{"op":"shutdown"}' 30 >/dev/null || true
  stop_pid "$(daemon_pid old_clients_client)"
  stop_pid "$(daemon_pid old_clients_proxy)"
}

case_old_clients() {
  local old_bin name db rollout daemon
  [ -n "$gh_bin" ] || fail 'old-clients runs the Dispatch workflow: give --workflow (or V36_FORWARD_REPAIR_WORKFLOW=true)'
  command_log=$case_dir/commands.log
  : >"$command_log"
  require_build "$old_ref" old
  old_bin=$built_dir
  workflow_rollout_build "$repair_commit"
  # shellcheck disable=SC2034 # lib/v36-workflow.sh reads both: workflow_dir and workflow_up
  workflow_home=$work/workflow-old-clients workflow_tag=v36oc
  mkdir -p "$workflow_home"
  workflow_up "$repair_commit"
  rollout=$(jq -c '{commit, binaries}' "$(workflow_build_dir)/build.json")
  daemon=$(jq -c '{commit}' "$old_bin/build.json")
  observe rollout_services "$rollout"
  check "rollout-services-built" "$(judge_rollout_world "$rollout" "$daemon" "$old_commit" "$repair_commit")" \
    "this world's Dispatch, Envoy listener, NATS and GitHub fixture are built from $(jq -r .commit <<<"$rollout") and the daemon from $(jq -r .commit <<<"$daemon"); the rollout commit is $repair_commit and the old commit $old_commit" \
    "$(jq -cn --argjson services "$rollout" --argjson daemon "$daemon" '{services: $services, daemon: $daemon}')"
  workflow_project "$oc_project"
  db=$(next_db old_clients)
  create_db "$db"
  name=$(next_name oc)
  daemon_start "$name" "$old_bin" "$db" "$oc_project" workflow
  daemon_await_health "$name" "$health_seconds" || fail "the $old_commit daemon on the rollout's Dispatch did not serve /healthz; see $evidence/logs/$name.log"
  oc_guard dispatch oc_dispatch_leg "$name" "$oc_project-1"
  oc_guard envoy oc_envoy_leg
}
