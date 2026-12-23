# shellcheck shell=bash
# The model endpoint a key file's key is for: Anthropic's own, or the Anthropic-compatible gateway
# (a LiteLLM proxy, say) LEGION_E2E_MODEL_BASE_URL names. Sourced by claude-backend-tmux.sh,
# whose own note and fail model_key_preflight calls, by clean-session-stop-tmux.sh and
# envoy-session-states.sh, by dispatch-session-settings.sh, which checks each provider's base URL
# with model_base_url_refusal, by lib/install-key-file-model-route.sh, which checks its --base-url
# with model_base_url_refusal, by nats-callout-sessions.sh, which also holds Codex's OpenAI
# Responses-compatible endpoint to its key with responses_key_preflight, and by
# envoy-session-delivery.sh, which checks a Codex session's base URL with model_base_url_refusal
# and holds that endpoint to its key with one turn, responses_turn_preflight.

# anthropic_base_url is the endpoint when no base URL is named.
anthropic_base_url=https://api.anthropic.com

# model_base_url_refusal URL prints why URL cannot be a model base URL, and nothing when it can: an
# http:// or https:// URL of letters, digits and :/._~- alone, so it carries no user or password
# and stays a plain YAML scalar in an Oh My Pi models.yml and legion.yaml, ending in neither a colon
# (YAML reads that as a mapping key) nor a slash (every caller appends /v1/… to it).
model_base_url_refusal() {
  case "$1" in
  *[!A-Za-z0-9:/._~-]*) echo "holds a character other than letters, digits and :/._~- (so a URL carrying a user or password is refused)" ;;
  *:) echo "ends in a colon, which YAML reads as a mapping key" ;;
  */) echo "ends in a slash, which the /v1/… every caller appends would double" ;;
  http://?* | https://?*) ;;
  *) echo "is not an http:// or https:// URL" ;;
  esac
}

# model_get URL HEADER BODY prints the HTTP code GET URL answered, the response body going to BODY,
# sent with the key's header file HEADER (no key when HEADER is empty) and the anthropic-version
# header Anthropic's API requires; `unreachable (curl exited N)` when nothing answered. The key
# reaches curl by file, never in an argv.
model_get() {
  local code
  local -a args=(-sS --max-time 30 -o "$3" -w '%{http_code}' -H 'anthropic-version: 2023-06-01')
  [ -z "$2" ] || args+=(-H "@$2")
  code=$(curl "${args[@]}" "$1") || code="unreachable (curl exited $?)"
  printf '%s\n' "$code"
}

# model_key_preflight BASE KEY HEADER WHAT holds the model endpoint BASE (Anthropic's own when
# empty) to the key in KEY, the run's 0600 copy of the key file WHAT names, before anything is
# created: GET /v1/models with the key must answer 200. With BASE named, two more. GET /v1/models
# with no key must answer something else, or the endpoint checks no key and its 200 proves nothing
# about this one. GET /key/info with the key, which a LiteLLM proxy answers with the key's
# `key_alias`, notes that non-secret name, or that the endpoint names no alias, and never refuses.
# The key reaches curl in HEADER, a 0600 header file removed before this returns (a refusal is the
# caller's fail, an exit, so the caller's cleanup removes HEADER too); neither the key nor a
# response body is printed.
model_key_preflight() {
  local base=$1 key=$2 header=$3 what=$4 endpoint code alias
  endpoint=${base:-$anthropic_base_url}
  (umask 077 && printf 'x-api-key: %s\n' "$(cat "$key")" >"$header")
  code=$(model_get "$endpoint/v1/models" "$header" /dev/null)
  if [ "$code" != 200 ]; then
    rm -f "$header"
    fail "the model endpoint $endpoint refuses the key in $what: GET /v1/models answered $code"
  fi
  if [ -n "$base" ]; then
    code=$(model_get "$endpoint/v1/models" "" /dev/null)
    case "$code" in
    200)
      rm -f "$header"
      fail "the model endpoint $endpoint answered GET /v1/models with no key 200: it does not check keys, so its 200 to the key in $what proves nothing about that key"
      ;;
    [0-9][0-9][0-9]) note "the model endpoint $endpoint checks keys: GET /v1/models with no key answered $code" ;;
    *)
      rm -f "$header"
      fail "the model endpoint $endpoint did not answer GET /v1/models with no key ($code), so whether it checks keys is unknown"
      ;;
    esac
    # The body may echo the key back, so it is 0600 and read for key_alias alone.
    code=$(umask 077 && model_get "$endpoint/key/info" "$header" "$header.key-info")
    alias=
    [ "$code" != 200 ] || alias=$(jq -r '(.key_alias // .info.key_alias) | strings' "$header.key-info" 2>/dev/null) || alias=
    rm -f "$header.key-info"
    if [[ $alias =~ ^[[:graph:]][[:print:]]*$ ]]; then
      note "the model key is $alias: the endpoint's name for the key in $what (GET /key/info)"
    else
      note "the model endpoint $endpoint names no key alias for the key in $what: GET /key/info answered $code"
    fi
  fi
  rm -f "$header"
}

# responses_key_preflight BASE KEY HEADER WHAT MODEL holds the OpenAI Responses-compatible endpoint
# BASE (what a Codex model provider's base_url names, its /v1 included) to the key in KEY, the run's
# 0600 copy of the key file WHAT names, before anything is created: GET BASE/models with the key as
# a bearer must answer 200 and list MODEL, and GET BASE/models with no key must answer something
# else, or the endpoint checks no key and its 200 proves nothing about this one. The key reaches
# curl in HEADER, a 0600 header file removed before this returns (a refusal is the caller's fail,
# an exit, so the caller's cleanup removes HEADER too); neither the key nor a response body is
# printed.
responses_key_preflight() {
  local base=$1 key=$2 header=$3 what=$4 model=$5 code listed
  (umask 077 && printf 'Authorization: Bearer %s\n' "$(cat "$key")" >"$header")
  code=$(umask 077 && model_get "$base/models" "$header" "$header.models")
  listed=false
  [ "$code" != 200 ] ||
    listed=$(jq -r --arg m "$model" 'any(.data[]?; .id == $m)' "$header.models" 2>/dev/null) || listed=false
  rm -f "$header.models"
  if [ "$code" != 200 ]; then
    rm -f "$header"
    fail "the model endpoint $base refuses the key in $what: GET /models answered $code"
  fi
  if [ "$listed" != true ]; then
    rm -f "$header"
    fail "the model endpoint $base answers the key in $what but lists no model $model in GET /models"
  fi
  code=$(model_get "$base/models" "" /dev/null)
  case "$code" in
  200)
    rm -f "$header"
    fail "the model endpoint $base answered GET /models with no key 200: it does not check keys, so its 200 to the key in $what proves nothing about that key"
    ;;
  [0-9][0-9][0-9]) note "the model endpoint $base checks keys: GET /models with no key answered $code, and with the key in $what lists $model" ;;
  *)
    rm -f "$header"
    fail "the model endpoint $base did not answer GET /models with no key ($code), so whether it checks keys is unknown"
    ;;
  esac
  rm -f "$header"
}

# responses_call METHOD URL HEADER BODY OUT prints the HTTP code METHOD URL answered, its body going
# to OUT, a file its caller has made 0600, sent with the key's header file HEADER and, when BODY is
# not empty, BODY as JSON; `unreachable (curl exited N)` when nothing answered. Its caller reads it
# in a command substitution, where a fail would end that subshell alone, so the caller makes OUT
# first; curl runs under umask 077, so an OUT that is gone is made 0600 too. The key reaches curl
# by file, never in an argv.
responses_call() {
  local code
  local -a args=(-sS --max-time 120 -X "$1" -o "$5" -w '%{http_code}' -H "@$3")
  [ -z "$4" ] || args+=(-H 'Content-Type: application/json' --data-binary "$4")
  code=$(umask 077 && curl "${args[@]}" "$2") || code="unreachable (curl exited $?)"
  printf '%s\n' "$code"
}

# responses_turn_preflight BASE HEADER MODEL DIR holds the OpenAI Responses-compatible endpoint BASE
# (what a Codex model provider's base_url names, its /v1 included) to the key in HEADER, a 0600
# header file `Authorization: Bearer <key>` its caller wrote, before anything is started, with one
# turn: GET BASE/models must answer 200 and list MODEL, and then one non-streaming POST
# BASE/responses of MODEL must answer 200 with a result whose status is completed, whose error is
# null or absent, and whose output holds an assistant message with non-empty output_text. Unlike
# responses_key_preflight it keeps each call in DIR as evidence: <call>.request.json (the method,
# the URL, the names of the headers it sets and the body, never a header's value), <call>.status
# (the HTTP status, or `unreachable (curl exited N)`) and <call>.body (the answer, 0600), for the
# calls `models` and `responses`. A response body is kept there alone and never printed, since an
# endpoint may quote the key in it: a wrong answer fails naming the method, the URL, the HTTP
# status, what the run needed and the body's file, and the note on success names the model and
# the completed status alone. The key reaches curl in HEADER, which is removed before this returns
# or fails (the caller's cleanup removes it too). Each body file is made 0600 here, before any call,
# and outside the command substitution each call runs in, so a failure to make one fails the run.
responses_turn_preflight() {
  local base=$1 header=$2 model=$3 dir=$4 code listed body call
  mkdir -p "$dir"
  for call in models responses; do
    if ! (umask 077 && : >"$dir/$call.body"); then
      rm -f "$header"
      fail "could not create the response body file $dir/$call.body"
    fi
  done
  jq -n --arg url "$base/models" '{method: "GET", url: $url, header_names: ["Authorization"], body: null}' \
    >"$dir/models.request.json"
  code=$(responses_call GET "$base/models" "$header" "" "$dir/models.body")
  printf '%s\n' "$code" >"$dir/models.status"
  listed=false
  [ "$code" != 200 ] ||
    listed=$(jq -r --arg m "$model" 'any(.data[]?; .id == $m)' "$dir/models.body" 2>/dev/null) || listed=false
  if [ "$code" != 200 ]; then
    rm -f "$header"
    fail "the model endpoint $base refuses the key: GET $base/models answered $code; its body, never printed, is kept in $dir/models.body"
  fi
  if [ "$listed" != true ]; then
    rm -f "$header"
    fail "the model endpoint $base answers the key but lists no model $model: GET $base/models answered 200; its body, never printed, is kept in $dir/models.body"
  fi
  body=$(jq -cn --arg model "$model" '{model: $model, input: "Reply with the one word: ready.", stream: false}')
  jq -n --arg url "$base/responses" --argjson body "$body" \
    '{method: "POST", url: $url, header_names: ["Authorization", "Content-Type"], body: $body}' >"$dir/responses.request.json"
  code=$(responses_call POST "$base/responses" "$header" "$body" "$dir/responses.body")
  rm -f "$header"
  printf '%s\n' "$code" >"$dir/responses.status"
  if [ "$code" != 200 ] || ! jq -e '.status == "completed" and .error == null and
    any(.output[]?; .type == "message" and .role == "assistant" and
      any(.content[]?; .type == "output_text" and ((.text | strings | length) > 0)))' "$dir/responses.body" >/dev/null 2>&1; then
    fail "the model endpoint $base gives the key no turn of $model: POST $base/responses answered $code, not 200 with a completed result, no error and assistant output_text; its body, never printed, is kept in $dir/responses.body"
  fi
  note "the model endpoint $base gives the key a turn of $model: GET /models lists it, and POST /responses answered 200 with a completed result holding assistant text (each call kept in $dir)"
}
