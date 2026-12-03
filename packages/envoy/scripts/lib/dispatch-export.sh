# shellcheck shell=bash
# What packages/envoy/scripts/near-copy-replay.sh and packages/envoy/scripts/related-recall.sh
# both do to read one Dispatch project over the API. The two exports write different records,
# from different reads, and each keeps its own; what they were doing the same way, byte for byte,
# is here, so a fix such as a longer retry reaches both at once instead of one of them.
#
# Sourced, never run. A caller sets `set -euo pipefail`, sources this file, and calls
# dispatch_export_open once before anything else; after that it has `base`, the API root, and
# `workdir`, its own directory, which the open removes on exit.
#
# Only GET requests are made here. Callers without the replay load guard send one at a time.

# dispatch_export_open checks what both exports need, makes a private work directory named after
# NAME, and writes the token into a header file curl reads, so it never sits on a command line.
# It sets `base` and `workdir`, and takes the EXIT trap that removes the directory before it
# writes the token into it: neither caller sets another EXIT trap.
#
# It exits 2 on an environment the caller cannot be run with and 1 on a missing command, which is
# what both exports did before.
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
  _dispatch_export_auth="$workdir/auth"
  _dispatch_guard_dir=""
  _dispatch_requests_log=""
  trap 'rm -rf "$workdir"' EXIT
  printf 'Authorization: Bearer %s\n' "$(tr -d '\r\n' <"$DISPATCH_TOKEN_FILE")" >"$_dispatch_export_auth"
}

# The split replay keeps curl's response body in the caller's workdir, but all parts share this
# guard and the token header. The guard logs to the export's stderr even when a caller captures
# get's stderr to inspect an HTTP refusal.
dispatch_guard_open() {
  _dispatch_guard_dir="$workdir/guard"
  _dispatch_guard_helper="$(dirname "${BASH_SOURCE[0]}")/dispatch_replay_guard.py"
  exec {_dispatch_guard_log_fd}>&2
  python3 "$_dispatch_guard_helper" init "$_dispatch_guard_dir" 3>&"$_dispatch_guard_log_fd"
}

dispatch_guard_finish() {
  python3 "$_dispatch_guard_helper" finish "$_dispatch_guard_dir" 3>&"$_dispatch_guard_log_fd"
}

# dispatch_requests_log FILE has every GET a caller without the load guard sends written to FILE,
# one line each, "<time>\t<status>\t<seconds>\t<path>", the columns the guard's own log of its
# attempts holds, so dispatch_requests_measure reads either. A GET curl retried is one line.
dispatch_requests_log() {
  _dispatch_requests_log="$1"
  : >"$_dispatch_requests_log"
}

# dispatch_requests_measure prints how many requests were made and their median time in seconds,
# "<count> <median>" (the median null where none was made), from the guard's log where it was
# opened and else from dispatch_requests_log's.
dispatch_requests_measure() {
  local log="$_dispatch_requests_log"
  [[ -z "$_dispatch_guard_dir" ]] || log="$_dispatch_guard_dir/requests.tsv"
  LC_ALL=C sort -t $'\t' -k3,3g "$log" | LC_ALL=C awk -F'\t' '{ seconds[NR] = $3 }
    END {
      if (NR == 0) print 0, "null"
      else if (NR % 2) printf "%d %.6f\n", NR, seconds[(NR + 1) / 2]
      else printf "%d %.6f\n", NR, (seconds[NR / 2] + seconds[NR / 2 + 1]) / 2
    }'
}

# get prints the JSON body of GET <path> under /api/v1, or fails naming the status. An export is
# thousands of reads, so a Dispatch that restarts in the middle of one must not end it. For
# sequential callers curl retries; for the split replay each retry passes through the load guard.
#
# Every non-2xx is named on stderr. A 404 returns 4 and every other status returns 1, because a
# caller reading an issue to find out whether it exists expects a 404 and counts it itself, while
# a caller that expects none still stops on it: both returns are nonzero under `set -e` and
# `pipefail`.
#
# An optional second argument names a variable that receives the HTTP status. It stays empty if
# curl fails, since the response file can still hold an earlier request's body.
get() {
  local _get_status _get_answer
  if (($# > 1)); then printf -v "$2" '%s' ''; fi
  if [[ -n "$_dispatch_guard_dir" ]]; then
    _get_status="$(python3 "$_dispatch_guard_helper" get "$_dispatch_guard_dir" "$1" \
      -H "@$_dispatch_export_auth" -o "$workdir/body" "${base}$1" \
      3>&"$_dispatch_guard_log_fd")" || return 1
  else
    _get_answer="$(curl --silent --show-error --retry 12 --retry-delay 10 --retry-all-errors \
      --retry-connrefused --max-time 120 \
      -H "@$_dispatch_export_auth" -o "$workdir/body" -w '%{http_code}\t%{time_total}' "${base}$1")" || return 1
    _get_status="${_get_answer%%$'\t'*}"
    if [[ -n "$_dispatch_requests_log" ]]; then
      printf '%s\t%s\t%s\t%s\n' "$EPOCHREALTIME" "$_get_status" "${_get_answer#*$'\t'}" "$1" >>"$_dispatch_requests_log"
    fi
  fi
  if (($# > 1)); then printf -v "$2" '%s' "$_get_status"; fi
  case "$_get_status" in
    2??) cat "$workdir/body" ;;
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

# uri escapes one value for a query string or a path segment.
uri() { jq -rn --arg value "$1" '$value | @uri'; }

# times is the jq prelude both exports read every time with. Dispatch writes times with as many
# fraction digits as they need; padded to six, two times compare as text, which every comparison
# in either script relies on.
# shellcheck disable=SC2034 # The callers interpolate the prelude into their jq programs.
readonly times='def t: if . == null then . else sub("Z$"; "") | split(".") | .[0] + "." + ((.[1] // "") + "000000")[0:6] + "Z" end;'

pad() { jq -rn --arg value "$1" "$times"'$value | t'; }

# list_issue_keys PROJECT FILE writes every issue key, whatever its status, one per line.
# A project with no issues ends the run: an export of nothing is a mistake, not a result.
list_issue_keys() {
  list_issue_rows "$1" "$2" '.issues[].key'
  if [[ ! -s "$2" ]]; then
    printf 'project %s has no issues\n' "$1" >&2
    exit 1
  fi
}

# list_issue_rows PROJECT FILE FILTER [JQ_ARGS...] applies FILTER to each page of issues.
list_issue_rows() {
  local _keys_project="$1" _keys_file="$2" _keys_filter="$3" _keys_offset=0 _keys_page _keys_count _keys_total
  shift 3
  : >"$_keys_file"
  while :; do
    _keys_page="$(get "/issues?project=$(uri "$_keys_project")&limit=250&offset=${_keys_offset}")"
    jq -r "$@" "$_keys_filter" <<<"$_keys_page" >>"$_keys_file"
    _keys_count="$(jq '.issues | length' <<<"$_keys_page")"
    _keys_total="$(jq '.total' <<<"$_keys_page")"
    _keys_offset=$((_keys_offset + _keys_count))
    if ((_keys_count == 0 || _keys_offset >= _keys_total)); then
      break
    fi
  done
}

# list_events KEY FILE writes every event of issue KEY, one JSON object per line, oldest first.
list_events() {
  list_owner_events "/issues/$(uri "$1")" "$2"
}

# list_owner_events PATH FILE does the same for an issue or artifact path.
list_owner_events() {
  local _events_after=0 _events_page
  : >"$2"
  while :; do
    _events_page="$(get "$1/events?after=${_events_after}&limit=200")"
    jq -c '.[]' <<<"$_events_page" >>"$2"
    (("$(jq length <<<"$_events_page")" == 200)) || break
    _events_after="$(jq '.[-1].seq' <<<"$_events_page")"
  done
}

# markdown writes one version of an issue's primary document to a file, byte for byte. The
# artifact id comes from "$workdir/issues/<key>.json", the per-issue summary each export writes
# there with a `spec_artifact` field.
markdown() {
  get "/artifacts/$(uri "$(jq -r .spec_artifact "$workdir/issues/$1.json")")/versions/$2" | jq -j .markdown >"$3"
}
