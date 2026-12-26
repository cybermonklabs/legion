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
  base="${DISPATCH_URL%/}/api/v1"
  workdir="$(mktemp -d "${TMPDIR:-/tmp}/$1.XXXXXX")"
  trap 'dispatch_export_cleanup "$?"' EXIT
  dispatch_export_auth_line="Authorization: Bearer $(tr -d '\r\n' <"$DISPATCH_TOKEN_FILE")"
}

dispatch_export_cleanup() {
  unset dispatch_export_auth_line
  rm -rf "$workdir"
}

get_file() {
  local _get_status _get_exit=0
  if declare -F dispatch_export_progress >/dev/null; then
    export_requests=$((export_requests + 1))
    case "$1" in
      /issues\?*) export_request_kind=issue_list ;;
      /projects) export_request_kind=projects ;;
      /issues/*/messages) export_request_kind=messages ;;
      /issues/*/events\?*) export_request_kind=events ;;
      /artifacts/*/versions/*) export_request_kind=markdown ;;
      /issues/*) export_request_kind=issue ;;
      *) export_request_kind=other ;;
    esac
    export_http_status=""
    export_curl_exit=0
    export_response_bytes=0
    dispatch_export_progress || return
  fi
  rm -f -- "$workdir/body" "$workdir/headers"
  _get_status="$(printf '%s\n' "$dispatch_export_auth_line" |
    curl --silent --show-error --retry 12 --retry-delay 10 --retry-all-errors \
      --retry-connrefused --max-time 120 \
      -H @- -D "$workdir/headers" -o "$workdir/body" -w '%{http_code}' "${base}$1")" || _get_exit=$?
  if declare -F dispatch_export_progress >/dev/null; then
    export_http_status="$_get_status"
    export_curl_exit="$_get_exit"
    if [[ -f "$workdir/body" ]]; then
      export_response_bytes="$(wc -c <"$workdir/body")"
    fi
    dispatch_export_progress || return
  fi
  ((_get_exit == 0)) || return 1
  case "$_get_status" in
    2??)
      if attachment "$workdir/headers"; then
        printf "GET %s answered %s with a stored file's bytes (Content-Disposition: attachment), not JSON\n" \
          "$1" "$_get_status" >&2
        return 1
      fi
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

get() {
  get_file "$1" || return
  cat "$workdir/body"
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

readonly metadata_projection='
def project(keep):
  reduce inputs as $s (null;
    if ($s | length) == 2 and ($s[0] | keep)
    then setpath($s[0]; $s[1]) else . end);
'

list_issue_keys() {
  local _keys_project="$1" _keys_file="$2" _keys_offset=0 _keys_count _keys_total
  : >"$_keys_file"
  while :; do
    get_file "/issues?project=$(uri "$_keys_project")&limit=250&offset=${_keys_offset}"
    jq --stream -nc "$metadata_projection"'
      project((length == 1 and (.[0] == "total" or .[0] == "issues"))
        or (.[0] == "issues" and (length == 2 or (length == 3 and .[2] == "key"))))
      | . // {}' "$workdir/body" >"$workdir/keys-page.json"
    jq -r '.issues[].key' "$workdir/keys-page.json" >>"$_keys_file"
    _keys_count="$(jq '.issues | length' "$workdir/keys-page.json")"
    _keys_total="$(jq '.total' "$workdir/keys-page.json")"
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

list_title_events() {
  local _events_after=0 _events_count
  : >"$2"
  while :; do
    get_file "/issues/$(uri "$1")/events?after=${_events_after}&limit=200"
    jq --stream -nc "$metadata_projection"'
      project(length == 0 or length == 1
        or (length == 2 and (.[1] == "seq" or .[1] == "type" or .[1] == "created_at" or .[1] == "payload"))
        or (length == 3 and .[1] == "payload" and .[2] == "title"))
      | . // []' "$workdir/body" >"$workdir/events-page.json"
    jq -c '.[] | select(.type == "issue.created" or .type == "issue.updated")
      | {created_at, payload: {title: .payload.title}, type}' "$workdir/events-page.json" >>"$2"
    if declare -F dispatch_export_progress >/dev/null; then
      export_event_pages=$((export_event_pages + 1))
      dispatch_export_progress
    fi
    _events_count="$(jq length "$workdir/events-page.json")"
    ((_events_count == 200)) || break
    _events_after="$(jq '.[-1].seq' "$workdir/events-page.json")"
  done
}

markdown() {
  local _markdown_path
  rm -f "$3"
  _markdown_path="/artifacts/$(uri "$(jq -r .spec_artifact "$workdir/issues/$1.json")")/versions/$2"
  get_file "$_markdown_path" || return
  jq --stream -nje 'reduce inputs as $s (null;
    if ($s | length) == 2 and $s[0] == ["markdown"] then {markdown: $s[1]} else . end)
    | .markdown | strings' "$workdir/body" >"$3" || {
    rm -f "$3"
    printf 'GET %s answered no markdown\n' "$_markdown_path" >&2
    return 1
  }
  if declare -F dispatch_export_progress >/dev/null; then
    export_spec_reads=$((export_spec_reads + 1))
    dispatch_export_progress
  fi
}
