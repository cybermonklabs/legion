# shellcheck shell=bash

dispatch_export_open() {
  : "${DISPATCH_URL:?DISPATCH_URL must name the Dispatch server to read}"
  : "${DISPATCH_TOKEN_FILE:?DISPATCH_TOKEN_FILE must name a file holding a Dispatch token}"
  [[ -r "$DISPATCH_TOKEN_FILE" ]] || {
    printf 'DISPATCH_TOKEN_FILE is not readable: %s\n' "$DISPATCH_TOKEN_FILE" >&2
    exit 2
  }
  local _open_needed
  for _open_needed in curl jq; do
    command -v "$_open_needed" >/dev/null || {
      printf '%s is required\n' "$_open_needed" >&2
      exit 1
    }
  done
  umask 077
  base="${DISPATCH_URL%/}/api"
  workdir="$(mktemp -d "${TMPDIR:-/tmp}/$1.XXXXXX")"
  trap 'rm -rf "$workdir"' EXIT
  printf 'Authorization: Bearer %s\n' "$(tr -d '\r\n' <"$DISPATCH_TOKEN_FILE")" >"$workdir/auth"
}

get() {
  local _get_status _get_path="$1"
  [[ "$_get_path" == /v2/* ]] || _get_path="/v1${_get_path}"
  _get_status="$(curl --silent --show-error --retry 12 --retry-delay 10 --retry-all-errors \
    --retry-connrefused --max-time 120 \
    -H "@$workdir/auth" -D "$workdir/headers" -o "$workdir/body" -w '%{http_code}' "${base}${_get_path}")"
  case "$_get_status" in
    2??)
      if attachment "$workdir/headers"; then
        printf "GET %s answered %s with a stored file's bytes (Content-Disposition: attachment), not JSON\n" \
          "$1" "$_get_status" >&2
        return 1
      fi
      cat "$workdir/body"
      ;;
    404)
      printf 'GET %s answered %s\n' "$1" "$_get_status" >&2
      return 4
      ;;
    *)
      printf 'GET %s answered %s\n' "$1" "$_get_status" >&2
      return 1
      ;;
  esac
}

attachment() {
  awk '
    { sub(/\r$/, "") }
    /^HTTP\// { found = 0; next }
    {
      line = tolower($0)
      if (line !~ /^content-disposition:/) next
      sub(/^content-disposition:[ \t]*/, "", line)
      sub(/[ \t]*;.*$/, "", line)
      sub(/[ \t]+$/, "", line)
      found = (line == "attachment")
    }
    END { exit found ? 0 : 1 }' "$1"
}

uri() { jq -rn --arg value "$1" '$value | @uri'; }

readonly times='def t: if . == null then . else sub("Z$"; "") | split(".") | .[0] + "." + ((.[1] // "") + "000000")[0:6] + "Z" end;'

list_issue_keys() {
  local _keys_project="$1" _keys_file="$2" _keys_offset=0 _keys_page _keys_count _keys_total
  : >"$_keys_file"
  while :; do
    _keys_page="$(get "/issues?project=$(uri "$_keys_project")&limit=250&offset=${_keys_offset}")"
    jq -r '.issues[].key' <<<"$_keys_page" >>"$_keys_file"
    _keys_count="$(jq '.issues | length' <<<"$_keys_page")"
    _keys_total="$(jq '.total' <<<"$_keys_page")"
    _keys_offset=$((_keys_offset + _keys_count))
    if ((_keys_count == 0 || _keys_offset >= _keys_total)); then
      break
    fi
  done
  if [[ ! -s "$_keys_file" ]]; then
    printf 'project %s has no issues\n' "$_keys_project" >&2
    exit 1
  fi
}

list_messages() {
  local _messages_offset=0 _messages_page _messages_count _messages_total
  : >"$2"
  while :; do
    _messages_page="$(get "/v2/issues/$(uri "$1")/messages?limit=200&offset=${_messages_offset}")"
    jq -c '.items[]?' <<<"$_messages_page" >>"$2"
    _messages_count="$(jq '.items | length' <<<"$_messages_page")"
    _messages_total="$(jq '.total' <<<"$_messages_page")"
    _messages_offset=$((_messages_offset + _messages_count))
    ((_messages_offset < _messages_total)) || break
    if ((_messages_count == 0)); then
      printf 'the messages of %s ended after %s of %s\n' "$1" "$_messages_offset" "$_messages_total" >&2
      return 1
    fi
  done
}

list_events() {
  local _events_after=0 _events_page
  : >"$2"
  while :; do
    _events_page="$(get "/issues/$(uri "$1")/events?after=${_events_after}&limit=200")"
    jq -c '.[]' <<<"$_events_page" >>"$2"
    (("$(jq length <<<"$_events_page")" == 200)) || break
    _events_after="$(jq '.[-1].seq' <<<"$_events_page")"
  done
}

markdown() {
  local _markdown_path _markdown_body
  rm -f "$3"
  _markdown_path="/artifacts/$(uri "$(jq -r .spec_artifact "$workdir/issues/$1.json")")/versions/$2"
  _markdown_body="$(get "$_markdown_path")" || return
  jq -je '.markdown | strings' <<<"$_markdown_body" >"$3" || {
    rm -f "$3"
    printf 'GET %s answered no markdown\n' "$_markdown_path" >&2
    return 1
  }
}
