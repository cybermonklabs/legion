# shellcheck shell=bash disable=SC2154 # the variables named below are the caller's to set

declare -A proxy_url proxy_log client_fd client_out client_pid
next_command_id=0

proxy_port() {
  local line
  line=$(grep -m1 -E "^listener-proxy $1 ready on [1-9][0-9]*\$" "${work}/logs/proxy-${1}.log" 2>/dev/null) || return 1
  printf '%s\n' "${line##* }"
}

start_proxy() {
  local label="$1"
  proxy_log["$label"]="${work}/proxies/${label}.jsonl"
  : >"${proxy_log[$label]}"
  : >"${work}/logs/proxy-${label}.log"
  (exec env -i PATH="$PATH" HOME="${work}/bun-home" TMPDIR="${TMPDIR:-/tmp}" \
    bun "${drivers}/listener-proxy.ts" --upstream "$envoy_url" \
    --log "${proxy_log[$label]}" --label "$label") >>"${work}/logs/proxy-${label}.log" 2>&1 &
  scenario_pids+=($!)
  wait_for 30 proxy_port "$label" ||
    refuse "the ${label} proxy reported no port it serves on: $(tail -n 5 "${work}/logs/proxy-${label}.log")"
  proxy_url["$label"]="http://127.0.0.1:$(proxy_port "$label")"
}

client_fifo() {
  local label="$1" fifo="${work}/${1}.stdin" fd
  mkfifo "$fifo"
  exec {fd}<>"$fifo"
  client_fd["$label"]="$fd"
  scenario_fds+=("$fd")
  client_out["$label"]="${work}/${label}.out"
  : >"${client_out[$label]}"
}

client_ready() {
  grep -q '"ready":true' "${client_out[$1]}" 2>/dev/null
}

start_omp() {
  local label="$1" home="${work}/${1}-home"
  start_proxy "$label"
  mkdir -p "${home}/cwd"
  jq -n --arg url "${proxy_url[$label]}" --arg nats "$nats_url" \
    '{envoy: {url: $url, natsUrls: [$nats]}, dispatch: {enabled: false}}' \
    >"${home}/envoy.json"
  client_fifo "$label"
  (cd -- "${repo_root}/packages/pi-envoy" &&
    exec env -i PATH="$PATH" HOME="$home" TMPDIR="${TMPDIR:-/tmp}" \
      ENVOY_CONFIG_FILE="${home}/envoy.json" ENVOY_HEARTBEAT_MS="$omp_heartbeat_ms" \
      ENVOY_PASS_DEADLINE_MS="$omp_pass_deadline_ms" ROLE_TAKEOVER_CWD="${home}/cwd" \
      ROLE_TAKEOVER_CLIENT_LOG="${work}/logs/${label}-notices.log" \
      bun --preload "${repo_root}/packages/pi-shared/test/host-stub.ts" "${drivers}/omp-client.ts") \
    <"${work}/${label}.stdin" >"${client_out[$label]}" 2>"${work}/logs/${label}.err" &
  client_pid["$label"]=$!
  scenario_pids+=($!)
  wait_for 90 client_ready "$label" ||
    refuse "the ${label} Oh My Pi client did not start: $(tail -n 10 "${work}/logs/${label}.err")"
}

start_claude() {
  launch_claude "$@"
  claude_started "$1"
}

launch_claude() {
  local label="$1" session="$2" state="$3" heartbeat="$4" config="${work}/${1}-claude-config"
  start_proxy "$label"
  mkdir -p "$config" "$state"
  jq -n --arg url "${proxy_url[$label]}" --arg nats "$nats_url" \
    '{envoy: {enabled: true, url: $url, natsUrls: [$nats]}, dispatch: {enabled: false}}' \
    >"${config}/envoy.json"
  client_fifo "$label"
  (cd -- "${repo_root}/packages/claude-envoy" &&
    exec env -i PATH="$PATH" HOME="${work}/bun-home" TMPDIR="${TMPDIR:-/tmp}" \
      bun "${drivers}/claude-client.ts" --server "$channel_server" --session "$session" \
      --state-dir "$state" --config-dir "$config" --heartbeat-ms "$heartbeat" \
      --stderr "${work}/logs/${label}-channel.err") \
    <"${work}/${label}.stdin" >"${client_out[$label]}" 2>"${work}/logs/${label}.err" &
  client_pid["$label"]=$!
  scenario_pids+=($!)
}

claude_started() {
  local label="$1" seconds="${2:-120}"
  up_or_gone() {
    client_ready "$label" || ! kill -0 "${client_pid[$label]}" 2>/dev/null
  }
  { wait_for "$seconds" up_or_gone && client_ready "$label"; } ||
    refuse "the ${label} Claude Code channel server did not start: $(tail -n 10 "${work}/logs/${label}.err") $(tail -n 10 "${work}/logs/${label}-channel.err" 2>/dev/null)"
}

start_claude_held_off() {
  local label="$1" session="$2" holder="$5" deadline=$((SECONDS + 120))
  send "$holder" "$(jq -nc --arg t "notifications.team.smoke-takeover-${run_id}" \
    '{op:"repeat",name:"envoy_subscribe",args:{topics:[$t]},everyMs:250}')"
  launch_claude "$1" "$2" "$3" "$4"
  claimed_or_ended() {
    made_claim "$label" "$session" "$session" || client_ready "$label" ||
      ! kill -0 "${client_pid[$label]}" 2>/dev/null
  }
  wait_for "$((deadline > SECONDS ? deadline - SECONDS : 0))" claimed_or_ended || true
  claude_started "$label" "$((deadline > SECONDS ? deadline - SECONDS : 0))"
  send "$holder" '{"op":"repeat-stop"}'
  send "$holder" '{"op":"repeat-wait"}'
}

reply=""
send() {
  local label="$1" body="$2" id
  next_command_id=$((next_command_id + 1))
  id="c${next_command_id}"
  printf '%s\n' "$(jq -c --arg id "$id" '. + {id: $id}' <<<"$body")" >&"${client_fd[$label]}"
  local answered=()
  answered=(grep -q "\"id\":\"${id}\"" "${client_out[$label]}")
  wait_for "$client_reply_timeout" "${answered[@]}" ||
    refuse "the ${label} client did not answer ${body} within ${client_reply_timeout}s: $(tail -n 10 "${work}/logs/${label}.err")"
  reply="$(grep -F "\"id\":\"${id}\"" "${client_out[$label]}" | tail -n 1)"
  jq -e '.ok == true' <<<"$reply" >/dev/null ||
    refuse "the ${label} client refused ${body}: ${reply}"
}

claim_status() {
  jq -r --arg sid "$2" --arg previous "$3" \
    'select(.path == "/v1/roles/set" and .request.session_id == $sid
            and (.request.previous_session_id // "") == $previous) | .status' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

claim_holder() {
  jq -r --arg sid "$2" --arg previous "$3" \
    'select(.path == "/v1/roles/set" and .request.session_id == $sid
            and (.request.previous_session_id // "") == $previous) | .response.holder // ""' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

first_claim_status() {
  jq -rs --arg sid "$2" --arg previous "$3" \
    'map(select(.path == "/v1/roles/set" and .request.session_id == $sid
                and (.request.previous_session_id // "") == $previous))
     | if length == 0 then "" else (.[0].status | tostring) end' \
    "${proxy_log[$1]}" 2>/dev/null
}

first_claim_holder() {
  jq -rs --arg sid "$2" --arg previous "$3" \
    'map(select(.path == "/v1/roles/set" and .request.session_id == $sid
                and (.request.previous_session_id // "") == $previous))
     | .[0].response.holder // ""' \
    "${proxy_log[$1]}" 2>/dev/null
}

instance_id() {
  jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid)
     | .request.client_instance_id // ""' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

registered_at() {
  local at
  at="$(jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid) | .at' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1)"
  printf '%s' "${at:-0}"
}

registered_done_at() {
  local at
  at="$(jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid) | .at + .ms' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1)"
  printf '%s' "${at:-0}"
}

registered_taken_at() {
  local at
  at="$(jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid and .status == 200) | .at' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1)"
  printf '%s' "${at:-0}"
}

first_registered_at() {
  local at
  at="$(jq -rs --arg sid "$2" \
    'map(select(.path == "/v1/interests/subscribe" and .request.session_id == $sid))
     | if length == 0 then "" else (.[0].at | tostring) end' \
    "${proxy_log[$1]}" 2>/dev/null)"
  printf '%s' "${at:-0}"
}

claim_writes() {
  jq -rs --arg sid "$2" \
    'map(select((.path == "/v1/interests/subscribe" or .path == "/v1/roles/set")
                and .request.session_id == $sid)) | length' \
    "${proxy_log[$1]}" 2>/dev/null
}

delete_answer() {
  jq -r --arg sid "/v1/sessions/$2" --arg field "$3" \
    'select(.method == "DELETE" and .path == $sid)
     | (.response // {})
     | if type == "object" and has($field) then (.[$field] | tostring) else "" end' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

made_claim() {
  [[ -n "$(claim_status "$1" "$2" "$3")" ]]
}

claim_count() {
  jq -rs --arg sid "$2" --arg previous "$3" \
    'map(select(.path == "/v1/roles/set" and .request.session_id == $sid
                and (.request.previous_session_id // "") == $previous)) | length' \
    "${proxy_log[$1]}" 2>/dev/null
}

release_status() {
  jq -r --arg sid "$2" --arg topic "$3" \
    'select(.path == "/v1/interests/unsubscribe" and .request.session_id == $sid
            and ((.request.topics // []) | index($topic)) != null) | .status' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

release_instance() {
  jq -r --arg sid "$2" --arg topic "$3" \
    'select(.path == "/v1/interests/unsubscribe" and .request.session_id == $sid
            and ((.request.topics // []) | index($topic)) != null)
     | .request.client_instance_id // ""' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

released() {
  [[ -n "$(release_status "$1" "$2" "$3")" ]]
}


renew_omp() {
  local label="$1" session="$2" before
  before="$(registered_at "$label" "$session")"
  registered_again() {
    [[ "$(registered_at "$label" "$session")" -gt "$before" ]]
  }
  send "$label" '{"op":"heartbeat"}'
  wait_for "$listener_wait_timeout" registered_again ||
    refuse "the ${label} client did not re-register ${session} within ${listener_wait_timeout}s"
}

tick_omp() {
  local label="$1" session="$2" armed
  armed="$(date +%s%3N)"
  send "$label" '{"op":"heartbeats","everyMs":250}'
  ticked() {
    [[ "$(registered_taken_at "$label" "$session")" -gt "$armed" ]]
  }
  wait_for "$listener_wait_timeout" ticked ||
    refuse "the ${label} client did not re-register ${session} on its own timer within ${listener_wait_timeout}s"
}

tick_omp_stop() {
  send "$1" '{"op":"heartbeats-stop"}'
}

renew_claude() {
  send "$1" "$(jq -nc --arg t "notifications.team.smoke-takeover-${run_id}" \
    '{op:"tool",name:"envoy_subscribe",args:{topics:[$t]}}')"
}
