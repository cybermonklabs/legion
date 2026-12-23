# shellcheck shell=bash disable=SC2154 # the variables named below are the caller's to set

listener_get() {
  curl -sS -o "${answer_file:-${work}/answer.json}" -w '%{http_code}' --max-time "$curl_max_time" "${envoy_url}$1" 2>/dev/null ||
    printf '000'
}

listener_post() {
  curl -sS -o "${answer_file:-${work}/answer.json}" -w '%{http_code}' --max-time "$curl_max_time" \
    -H 'Content-Type: application/json' --data "$2" "${envoy_url}$1" 2>/dev/null ||
    printf '000'
}

old_register() {
  listener_post /v1/interests/subscribe "$(jq -nc --arg s "$1" --arg i "$2" \
    '{session_id: $s, self_subscribed: true, topics: [], delivery: {consumer: true, epoch: "smoke"}}
     + (if $i == "" then {} else {client_instance_id: $i} end)')"
}

old_claim() {
  listener_post /v1/roles/set "$(jq -nc --arg s "$1" --arg r "$2" --arg i "$3" \
    '{session_id: $s, role: $r}
     + (if $i == "" then {} else {client_instance_id: $i} end)')"
}

old_handback() {
  listener_post /v1/interests/unsubscribe "$(jq -nc --arg s "$1" --arg t "$2" \
    '{session_id: $s, topics: [$t]}')"
}

role_field() {
  local code
  code="$(listener_get "/v1/roles/$1")"
  [[ " $2 " == *" ${code} "* ]] || return 0
  jq -r "$3" "${work}/answer.json"
}

role_holder() {
  role_field "$1" 200 '.holder // ""'
}

role_instance() {
  role_field "$1" 200 '.client_instance_id // ""'
}

role_claim_holder() {
  role_claim_field "$1" holder
}

role_claim_instance() {
  role_claim_field "$1" client_instance_id
}

role_claim_field() {
  local code
  code="$(listener_get "/v1/roles/$1")"
  case "$code" in
    200) jq -r --arg field "$2" '.[$field] // ""' "${work}/answer.json" ;;
    404) jq -r --arg field "$2" \
      'if .reason == "holder_lapsed" and .claim_released == false and .holder_state == "unresponsive"
       then .[$field] // "" else "" end' "${work}/answer.json" ;;
  esac
}

role_handed_back() {
  role_field "$1" "200 404" 'if .handed_back == true then "true" else "" end'
}

role_reason() {
  role_field "$1" 404 '.reason // ""'
}

role_unrenewed() {
  [[ "$(listener_get "/v1/roles/$1")" == 404 ]]
}

registered() {
  [[ "$(listener_get "/v1/registry/$1")" == 200 ]]
}

unregistered() {
  [[ "$(listener_get "/v1/registry/$1")" == 404 ]]
}
