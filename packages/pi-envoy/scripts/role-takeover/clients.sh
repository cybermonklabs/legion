# shellcheck shell=bash disable=SC2154 # the variables named below are the caller's to set

declare -A client_fd client_out
next_command_id=0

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
