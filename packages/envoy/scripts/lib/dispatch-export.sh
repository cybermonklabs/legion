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
  base="${DISPATCH_URL%/}/api/v2"
  workdir="$(mktemp -d "${TMPDIR:-/tmp}/$1.XXXXXX")"
  trap 'rm -rf "$workdir"' EXIT
  dispatch_bearer="$(tr -d '\r\n' <"$DISPATCH_TOKEN_FILE")"
}

get() {
  local _get_status
  _get_status="$(printf 'Authorization: Bearer %s\n' "$dispatch_bearer" |
    curl --silent --show-error --retry 12 --retry-delay 10 --retry-all-errors \
    --retry-connrefused --max-time 120 \
    -H @- -D "$workdir/headers" -o "$workdir/body" -w '%{http_code}' "${base}$1")" || {
    printf 'GET %s failed before its answer was whole\n' "$1" >&2
    return 1
  }
  case "$_get_status" in
    2??)
      if attachment "$workdir/headers"; then
        printf "GET %s answered %s with a stored file's bytes (Content-Disposition: attachment), not JSON\n" \
          "$1" "$_get_status" >&2
        return 1
      fi
      jq -e 'true' "$workdir/body" >/dev/null || {
        printf 'GET %s answered %s with no whole JSON\n' "$1" "$_get_status" >&2
        return 1
      }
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

list_rows() {
  local _rows_list="$1" _rows_id="$2" _rows_file="$3" _rows_join='?' _rows_total='' _rows_read=0 _rows_last=''
  local _rows_again _rows_facts _rows_now _rows_here _rows_first _rows_distinct
  [[ "$_rows_list" != *\?* ]] || _rows_join='&'
  : >"$_rows_file"
  while [[ -z "$_rows_total" ]] || ((_rows_read < _rows_total)); do
    _rows_again=$((_rows_read > 0))
    get "${_rows_list}${_rows_join}limit=200&offset=$((_rows_read - _rows_again))" >"$workdir/page" || return
    _rows_facts="$(jq -r --arg id "$_rows_id" '"\(.total | tonumber) \(.items | length) \(.items[0][$id])"' "$workdir/page")" || return
    read -r _rows_now _rows_here _rows_first <<<"$_rows_facts"
    if [[ "${_rows_total:=$_rows_now}" != "$_rows_now" ]]; then
      printf 'GET %s changed between its pages: its total was %s, then %s\n' "$_rows_list" "$_rows_total" "$_rows_now" >&2
      return 1
    fi
    if ((_rows_here <= _rows_again && _rows_read < _rows_total)); then
      printf 'GET %s ended after %s of its %s rows\n' "$_rows_list" "$_rows_read" "$_rows_total" >&2
      return 1
    fi
    if ((_rows_again)) && [[ "$_rows_first" != "$_rows_last" ]]; then
      printf 'GET %s changed between its pages: row %s was %s, then %s\n' "$_rows_list" "$_rows_read" "$_rows_last" "$_rows_first" >&2
      return 1
    fi
    jq -c --argjson again "$_rows_again" '.items[$again:][]' "$workdir/page" >>"$_rows_file" || return
    _rows_last="$(jq -r --arg id "$_rows_id" '.items[-1][$id]' "$workdir/page")" || return
    _rows_read=$((_rows_read + _rows_here - _rows_again))
  done
  _rows_distinct="$(jq -c --arg id "$_rows_id" '.[$id]' "$_rows_file" | sort -u | wc -l)" || return
  if ((_rows_distinct != _rows_total)); then
    printf 'GET %s changed between its pages: they hold %s different rows of its %s\n' "$_rows_list" "$_rows_distinct" "$_rows_total" >&2
    return 1
  fi
}

list_issue_keys() {
  list_rows "/issues?project=$(uri "$1")" key "$workdir/listed" || return
  jq -r .key "$workdir/listed" >"$2" || return
  if [[ ! -s "$2" ]]; then
    printf 'project %s has no issues\n' "$1" >&2
    exit 1
  fi
}

read_issue() {
  local _issue_spec
  get "/issues/$(uri "$1")" >"$workdir/issue" || return
  _issue_spec="$(jq -r '.primary_artifact_id as $id | .artifacts[]?.id | select(. == $id)' "$workdir/issue")" || return
  : >"$workdir/spec_versions"
  if [[ -n "$_issue_spec" ]]; then
    list_rows "/artifacts/$(uri "$_issue_spec")/versions" number "$workdir/spec_versions" || return
  fi
  # shellcheck disable=SC2016 # $versions is jq's variable, not a shell expansion
  jq --slurpfile versions "$workdir/spec_versions" "$times($2)"' + {last_seq, spec_artifact: .primary_artifact_id,
    versions: [$versions[] | {number, created_at: (.created_at | t)}]}' "$workdir/issue" >"$workdir/issues/$1.json"
}

list_events() {
  local _events_end
  _events_end="$(jq '(.last_seq | tonumber) + 1' "$workdir/issues/$1.json")" || return
  list_rows "/issues/$(uri "$1")/events?sort=seq&before=${_events_end}" seq "$2"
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
