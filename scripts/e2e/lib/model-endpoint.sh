# shellcheck shell=bash

anthropic_base_url=https://api.anthropic.com

model_base_url_refusal() {
  case "$1" in
  *[!A-Za-z0-9:/._~-]*) echo "holds a character other than letters, digits and :/._~- (so a URL carrying a user or password is refused)" ;;
  *:) echo "ends in a colon, which YAML reads as a mapping key" ;;
  */) echo "ends in a slash, which the /v1/… every caller appends would double" ;;
  http://?* | https://?*) ;;
  *) echo "is not an http:// or https:// URL" ;;
  esac
}

model_get() {
  local code
  local -a args=(-sS --max-time 30 -o "$3" -w '%{http_code}' -H 'anthropic-version: 2023-06-01')
  [ -z "$2" ] || args+=(-H "@$2")
  code=$(curl "${args[@]}" "$1") || code="unreachable (curl exited $?)"
  printf '%s\n' "$code"
}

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
