# shellcheck shell=bash disable=SC2154 # the variables named below are the caller's to set
# clients.sh — the client processes smoke-role-takeover.sh drives its rows with, and what each
# one sent: a recording proxy and a process per client (start_proxy, client_fifo, client_ready,
# start_omp, start_claude, which is launch_claude then claude_started), one command answered on a
# client's stdout (send), the readers of that client's proxy log — the claims it made
# (claim_status, claim_holder, first_claim_status, first_claim_holder, made_claim, claim_count),
# the registrations it sent (instance_id, registered_at, registered_done_at, registered_taken_at,
# first_registered_at), the requests of either kind (claim_writes), its deregistration
# (delete_answer) and its hand-backs (release_status, release_instance, released) — and the ways a
# row makes a holder answer for its claim (renew_omp, renew_claude, start_claude_held_off, which
# renews through a second server's boot, and tick_omp and tick_omp_stop, which keep an Oh My Pi
# holder registering on its own timer through a call).
#
# smoke-role-takeover.sh sources it, as it sources local-stack.sh and listener-api.sh beside it:
# what that smoke knows about the stack is in the first file, what it knows about the listener's
# answers is in the second, and what it knows about the clients themselves is in this one.
#
# Sourced, never run: it defines functions and the tables they keep, and starts no process of
# its own.
#
# The caller sets
#   work                   the scratch directory the proxy logs, fifos and client output live in
#   drivers                the directory of the Bun drivers (role-takeover/*.ts)
#   repo_root              this checkout, which every client runs out of
#   channel_server         packages/claude-envoy/bin/envoy-channel.ts
#   envoy_url              the listener each proxy forwards to
#   nats_url               natsd, which each client subscribes through
#   omp_heartbeat_ms       the Oh My Pi client's heartbeat period
#   omp_pass_deadline_ms   how long one of its passes may take
#   client_reply_timeout   how long a client may take to answer one command
#   listener_wait_timeout  how long a renewal may take to reach the listener
#   run_id                 this run's id, which renew_claude's topic carries
# and defines refuse and wait_for, and the scenario_pids and scenario_fds
# its teardown kills and closes, which every process and descriptor started here is added to.

# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)/.github/scripts/ci-log-guard.sh"

# ---- the clients ---------------------------------------------------------------------------------
declare -A proxy_url proxy_log client_fd client_out client_pid
next_command_id=0

# proxy_port LABEL: the port the LABEL proxy reports it serves on, the number its log line
# "listener-proxy LABEL ready on <port>" ends with. Non-zero, printing nothing, before that line.
proxy_port() {
  local line
  line=$(grep -m1 -E "^listener-proxy $1 ready on [1-9][0-9]*\$" "${work}/logs/proxy-${1}.log" 2>/dev/null) || return 1
  printf '%s\n' "${line##* }"
}

# start_proxy LABEL: this client's own HTTP path to the listener, recording every request. The
# proxy binds a port the kernel chooses and reports it, so no port of its is one this script picked
# and another process could have taken first.
start_proxy() {
  local label="$1"
  proxy_log["$label"]="${work}/proxies/${label}.jsonl"
  : >"${proxy_log[$label]}"
  : >"${work}/logs/proxy-${label}.log"
  (exec env -i PATH="$PATH" HOME="${work}/bun-home" TMPDIR="${TMPDIR:-/tmp}" \
    bun "${drivers}/listener-proxy.ts" --upstream "$envoy_url" \
    --log "${proxy_log[$label]}" --label "$label") >>"${work}/logs/proxy-${label}.log" 2>&1 &
  scenario_pids+=($!)
  wait_for 30 proxy_port "$label" || {
    ci_log_guard tail -n 5 "${work}/logs/proxy-${label}.log" || :
    refuse "the ${label} proxy reported no port it serves on (the last lines of its log are above)"
  }
  proxy_url["$label"]="http://127.0.0.1:$(proxy_port "$label")"
}

# client_fifo LABEL: the stdin this shell holds open for the client, so it never sees end of input.
client_fifo() {
  local label="$1" fifo="${work}/${1}.stdin" fd
  mkfifo "$fifo"
  exec {fd}<>"$fifo"
  client_fd["$label"]="$fd"
  scenario_fds+=("$fd")
  client_out["$label"]="${work}/${label}.out"
  : >"${client_out[$label]}"
}

# client_ready LABEL: the client's first line, which it writes once it is up.
client_ready() {
  grep -q '"ready":true' "${client_out[$1]}" 2>/dev/null
}

# start_omp LABEL: one Oh My Pi Envoy extension instance in a process of its own, pointed at this
# label's proxy and at natsd. `env -i` keeps the operator's own ENVOY_*, NATS_* and DISPATCH_*
# variables out of it, so the configuration is this script's alone.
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
      bun --preload "${drivers}/host-stub.ts" "${drivers}/omp-client.ts") \
    <"${work}/${label}.stdin" >"${client_out[$label]}" 2>"${work}/logs/${label}.err" &
  client_pid["$label"]=$!
  scenario_pids+=($!)
  wait_for 90 client_ready "$label" || {
    ci_log_guard tail -n 10 "${work}/logs/${label}.err" || :
    refuse "the ${label} Oh My Pi client did not start (the last lines of its log are above)"
  }
}

# start_claude LABEL SESSION STATE_DIR HEARTBEAT_MS: one `claude` process and the real channel
# server under it. Two labels given one STATE_DIR are two `claude` processes of one user, which
# share one plugin data directory, as they do on a real machine.
start_claude() {
  launch_claude "$@"
  claude_started "$1"
}

# launch_claude LABEL SESSION STATE_DIR HEARTBEAT_MS: start_claude up to its process, without the
# wait for its ready line, for a row that acts while the channel server boots.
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

# claude_started LABEL [SECONDS]: the client's ready line, which it writes once its channel server
# is up and the server's identity is admitted, within SECONDS (120 unless given). A client that
# exits without one is refused at once.
claude_started() {
  local label="$1" seconds="${2:-120}"
  up_or_gone() {
    client_ready "$label" || ! kill -0 "${client_pid[$label]}" 2>/dev/null
  }
  { wait_for "$seconds" up_or_gone && client_ready "$label"; } || {
    ci_log_guard tail -n 10 "${work}/logs/${label}.err" "${work}/logs/${label}-channel.err" || :
    refuse "the ${label} Claude Code channel server did not start (the last lines of its logs are above)"
  }
}

# start_claude_held_off LABEL SESSION STATE_DIR HEARTBEAT_MS HOLDER: start_claude for a second
# `claude` of SESSION that shares HOLDER's plugin data directory, whose record of SESSION names the
# role HOLDER's channel server holds. The new server claims that role back under SESSION, naming
# SESSION, as it boots (`restoreRole` in packages/claude-envoy/src/envoy-channel-server.ts), before
# its ready line, so the moment of that claim is the boot's to decide. HOLDER answers for its claim
# from before LABEL starts until LABEL is up, that first claim answered: its client repeats
# renew_claude's registration a quarter second after each one is answered, on timers of its own
# (`repeat` in claude-client.ts), so the renewals go on whatever the boot costs and whenever this
# script stalls; only a stall of the holder's own client or server, or of the listener, can let the
# claim land past the window now. One renewal before the boot left the claim a whole boot after
# it, and a boot under load can take longer than the live window: 12 s against 10 s in run
# 49836644360, where the claim was granted (dispatch://INFRA-7852). Renewals this script sent one
# by one left a gap whenever the script itself stalled: one of 10.8 s on a loaded dev box. The
# repeat ends, its last registration answered, before the row reads anything, and the ready line
# is awaited inside the same 120 s as start_claude's.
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
  # Readiness is decided inside the one deadline, with nothing between, and only then does the
  # holder stop and this wait for its last registration to be answered, so the drain cannot turn a
  # startup that ran out into one that came up.
  claude_started "$label" "$((deadline > SECONDS ? deadline - SECONDS : 0))"
  send "$holder" '{"op":"repeat-stop"}'
  send "$holder" '{"op":"repeat-wait"}'
}

reply=""
# send LABEL JSON: one command, answered on the client's stdout. The answer is left in `reply`.
send() {
  local label="$1" body="$2" id
  next_command_id=$((next_command_id + 1))
  id="c${next_command_id}"
  printf '%s\n' "$(jq -c --arg id "$id" '. + {id: $id}' <<<"$body")" >&"${client_fd[$label]}"
  local answered=()
  answered=(grep -q "\"id\":\"${id}\"" "${client_out[$label]}")
  wait_for "$client_reply_timeout" "${answered[@]}" || {
    ci_log_guard tail -n 10 "${work}/logs/${label}.err" || :
    refuse "the ${label} client did not answer ${body} within ${client_reply_timeout}s (the last lines of its log are above)"
  }
  reply="$(grep -F "\"id\":\"${id}\"" "${client_out[$label]}" | tail -n 1)"
  jq -e '.ok == true' <<<"$reply" >/dev/null ||
    refuse "the ${label} client refused ${body}: ${reply}"
}

# ---- reading what a client sent ------------------------------------------------------------------
# claim_status LABEL SESSION PREVIOUS: the status the listener answered that client's last soft
# claim for SESSION naming PREVIOUS (empty PREVIOUS: a claim naming none), empty when it made none.
claim_status() {
  jq -r --arg sid "$2" --arg previous "$3" \
    'select(.path == "/v1/roles/set" and .request.session_id == $sid
            and (.request.previous_session_id // "") == $previous) | .status' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

# claim_holder LABEL SESSION PREVIOUS: the holder the listener named in refusing that claim.
claim_holder() {
  jq -r --arg sid "$2" --arg previous "$3" \
    'select(.path == "/v1/roles/set" and .request.session_id == $sid
            and (.request.previous_session_id // "") == $previous) | .response.holder // ""' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

# first_claim_status LABEL SESSION PREVIOUS: the status the listener answered that client's
# *first* such claim, empty when it made none. A row where one claim is refused and a later one
# granted reads the refusal here and the grant in `claim_status`. Slurped rather than piped
# through `head`, which would leave jq writing into a closed pipe.
first_claim_status() {
  jq -rs --arg sid "$2" --arg previous "$3" \
    'map(select(.path == "/v1/roles/set" and .request.session_id == $sid
                and (.request.previous_session_id // "") == $previous))
     | if length == 0 then "" else (.[0].status | tostring) end' \
    "${proxy_log[$1]}" 2>/dev/null
}

# first_claim_holder LABEL SESSION PREVIOUS: the holder the listener named in refusing that
# first claim.
first_claim_holder() {
  jq -rs --arg sid "$2" --arg previous "$3" \
    'map(select(.path == "/v1/roles/set" and .request.session_id == $sid
                and (.request.previous_session_id // "") == $previous))
     | .[0].response.holder // ""' \
    "${proxy_log[$1]}" 2>/dev/null
}

# instance_id LABEL SESSION: the client instance id that client last registered SESSION with.
instance_id() {
  jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid)
     | .request.client_instance_id // ""' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

# registered_at LABEL SESSION: when that client last registered SESSION, 0 for never.
registered_at() {
  local at
  at="$(jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid) | .at' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1)"
  printf '%s' "${at:-0}"
}

# registered_done_at LABEL SESSION: when the listener's answer to that client's last registration
# of SESSION reached the proxy, 0 for never. `at` is when a request reached the proxy, so of two
# clients' registrations in flight together the one sent later can be applied first; a
# registration sent after another's answer came back was applied after it.
registered_done_at() {
  local at
  at="$(jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid) | .at + .ms' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1)"
  printf '%s' "${at:-0}"
}

# registered_taken_at LABEL SESSION: when that client's last registration of SESSION the listener
# took (200) reached the proxy, 0 for never. A 503 renews nothing, so a row that needs the client
# to have answered for its claims reads this one.
registered_taken_at() {
  local at
  at="$(jq -r --arg sid "$2" \
    'select(.path == "/v1/interests/subscribe" and .request.session_id == $sid and .status == 200) | .at' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1)"
  printf '%s' "${at:-0}"
}

# first_registered_at LABEL SESSION: when that client first registered SESSION, 0 for never. A
# row that times something from a process's first registration reads it here, since every later
# pass of that process registers again.
first_registered_at() {
  local at
  at="$(jq -rs --arg sid "$2" \
    'map(select(.path == "/v1/interests/subscribe" and .request.session_id == $sid))
     | if length == 0 then "" else (.[0].at | tostring) end' \
    "${proxy_log[$1]}" 2>/dev/null)"
  printf '%s' "${at:-0}"
}

# claim_writes LABEL SESSION: how many of that client's requests for SESSION wrote the session's
# claims — its registrations, each of which renews the claims it holds, and its claims — so a
# row that must see none after some moment reads it there and again later. A request is logged
# once the listener has answered it, so one still in flight at the first reading is counted at
# the second.
claim_writes() {
  jq -rs --arg sid "$2" \
    'map(select((.path == "/v1/interests/subscribe" or .path == "/v1/roles/set")
                and .request.session_id == $sid)) | length' \
    "${proxy_log[$1]}" 2>/dev/null
}

# delete_answer LABEL SESSION FIELD: a field of the listener's answer to that client's
# deregistration of SESSION. `//` would read a false `deleted` as absent, so the field is taken
# by name and rendered whatever its type.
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

# claim_count LABEL SESSION PREVIOUS: how many such claims that client has made, so a row that
# must see one more claim reads this before the pass it drives and waits for it to rise.
claim_count() {
  jq -rs --arg sid "$2" --arg previous "$3" \
    'map(select(.path == "/v1/roles/set" and .request.session_id == $sid
                and (.request.previous_session_id // "") == $previous)) | length' \
    "${proxy_log[$1]}" 2>/dev/null
}

# release_status LABEL SESSION TOPIC: the status the listener answered that client's last
# hand-back of TOPIC for SESSION (POST /v1/interests/unsubscribe), empty when it made none.
release_status() {
  jq -r --arg sid "$2" --arg topic "$3" \
    'select(.path == "/v1/interests/unsubscribe" and .request.session_id == $sid
            and ((.request.topics // []) | index($topic)) != null) | .status' \
    "${proxy_log[$1]}" 2>/dev/null | tail -n 1
}

# release_instance LABEL SESSION TOPIC: the process that hand-back named as the one asking.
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

# ---- making a holder answer for its claim --------------------------------------------------------
# A claim is renewed by its holder's registrations, so a row where the holder must still hold the
# role makes it register, and one where it must lose the role simply stops.

# renew_omp LABEL SESSION: one heartbeat pass in that Oh My Pi process, waited out at its proxy.
# The pass re-registers SESSION, which renews every claim naming that session and that process.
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

# tick_omp LABEL SESSION: that Oh My Pi process's heartbeat pass on a timer of its own, every
# quarter second ({"op":"heartbeats"}), returning once the listener has taken (200) a
# registration of SESSION sent after the timer was armed. Until tick_omp_stop the holder answers
# for its claim on that timer, so a claim or a call that needs it live finds it live however long
# this script takes to reach it: renew_omp right before such a call still left this script's own
# next step between.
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

# tick_omp_stop LABEL: tick_omp's timer cleared; a pass already under way runs on.
tick_omp_stop() {
  send "$1" '{"op":"heartbeats-stop"}'
}

# renew_claude LABEL: one registration from that channel server, answered once it has landed. The
# subscribe tool follows a topic and registers the session on the way (`follow` in
# src/envoy-channel-server.ts), which is this script's way of making a server on the long
# heartbeat answer for its claim at a moment of the row's choosing.
renew_claude() {
  send "$1" "$(jq -nc --arg t "notifications.team.smoke-takeover-${run_id}" \
    '{op:"tool",name:"envoy_subscribe",args:{topics:[$t]}}')"
}
