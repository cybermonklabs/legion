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
  _dispatch_guard_port=""
  _dispatch_guard_server=""
  _dispatch_guard_pid=""
  _dispatch_guard_fd=""
  _dispatch_requests_log=""
  trap 'rm -rf "$workdir"' EXIT
  printf 'Authorization: Bearer %s\n' "$(tr -d '\r\n' <"$DISPATCH_TOKEN_FILE")" >"$_dispatch_export_auth"
}

# dispatch_guard_open starts the split replay's load guard, one process
# (dispatch_replay_guard.py serve) that admits, makes and logs every GET the export sends while it
# is open, so that no request starts a process, and waits until it listens. Call
# dispatch_requests_log first: the guard logs its requests to that file. The guard logs to the
# stderr this function has, the export's, even when a caller captures get's stderr to inspect an
# HTTP refusal. All parts share the guard and the token header; each keeps the response bodies in
# its own workdir.
dispatch_guard_open() {
  local _open_dir="$workdir/guard" _open_tries _open_status=0
  mkdir "$_open_dir"
  python3 "$(dirname "${BASH_SOURCE[0]}")/dispatch_replay_guard.py" serve "$_open_dir" \
    "$_dispatch_requests_log" "$base" "$_dispatch_export_auth" </dev/null &
  _dispatch_guard_server="$!"
  for ((_open_tries = 0; _open_tries < 100; _open_tries++)); do
    if [[ -s "$_open_dir/port" ]]; then
      _dispatch_guard_port="$(<"$_open_dir/port")"
      return 0
    fi
    if ! kill -0 "$_dispatch_guard_server" 2>/dev/null; then
      wait "$_dispatch_guard_server" || _open_status=$?
      _dispatch_guard_server=""
      printf 'replay load guard: it exited %d before it listened\n' "$_open_status" >&2
      return 1
    fi
    sleep 0.05
  done
  kill -TERM "$_dispatch_guard_server" 2>/dev/null || true
  wait "$_dispatch_guard_server" 2>/dev/null || true
  _dispatch_guard_server=""
  printf 'replay load guard: it did not listen within 5 s\n' >&2
  return 1
}

# dispatch_guard_finish has the guard log its request count and median and exit, and fails with the
# first error any request met; it does nothing where no guard runs, as after an earlier finish.
# A guard that does not answer within a minute is stopped.
dispatch_guard_finish() {
  local _finish_fd _finish_answer="" _finish_status=0
  [[ -n "$_dispatch_guard_server" ]] || return 0
  if kill -0 "$_dispatch_guard_server" 2>/dev/null &&
    exec {_finish_fd}<>"/dev/tcp/127.0.0.1/$_dispatch_guard_port"; then
    printf 'finish\n' >&"$_finish_fd"
    IFS= read -r -t 60 -u "$_finish_fd" _finish_answer || true
    exec {_finish_fd}>&-
  fi
  [[ -n "$_finish_answer" ]] || kill -TERM "$_dispatch_guard_server" 2>/dev/null || true
  wait "$_dispatch_guard_server" || _finish_status=$?
  _dispatch_guard_server=""
  case "$_finish_answer" in
    ok$'\t'*) return "$_finish_status" ;;
    error$'\t'*) printf 'replay load guard: %s\n' "${_finish_answer#error$'\t'}" >&2 ;;
    *) printf 'replay load guard: no answer to finish; it exited %d\n' "$_finish_status" >&2 ;;
  esac
  return 1
}

# dispatch_requests_log FILE has every GET written to FILE, one line each,
# "<time>\t<status>\t<seconds>\t<path>", appended to what it holds: by the guard, one line for each
# attempt, where it is open, and else here, one line for each GET, which curl may have retried.
dispatch_requests_log() {
  _dispatch_requests_log="$1"
  : >>"$_dispatch_requests_log"
}

# dispatch_requests_measure prints how many requests dispatch_requests_log's file holds and their
# median time in seconds, "<count> <median>" (the median null where it holds none).
dispatch_requests_measure() {
  LC_ALL=C sort -t $'\t' -k3,3g "$_dispatch_requests_log" | LC_ALL=C awk -F'\t' '{ seconds[NR] = $3 }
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
# `pipefail`. A request the guard refuses returns 1 too, with the guard's reason.
#
# An optional second argument names a variable that receives the HTTP status. It stays empty if
# curl fails, since the response file can still hold an earlier request's body.
get() {
  local _get_status _get_answer
  if (($# > 1)); then printf -v "$2" '%s' ''; fi
  if [[ -n "$_dispatch_guard_port" ]]; then
    # A request is one line, so a tab or a newline in a path would put the answers out of step.
    if [[ "$1" == *[$'\t\n']* ]]; then
      printf 'GET %q: a path holds no tab and no newline\n' "$1" >&2
      return 1
    fi
    # Each process opens its own connection to the guard the first time it sends a request, so a
    # worker's subshell never reads an answer its parent's request is owed.
    if [[ "$_dispatch_guard_pid" != "$BASHPID" ]]; then
      [[ -z "$_dispatch_guard_fd" ]] || exec {_dispatch_guard_fd}>&-
      _dispatch_guard_fd=""
      exec {_dispatch_guard_fd}<>"/dev/tcp/127.0.0.1/$_dispatch_guard_port" || return 1
      _dispatch_guard_pid="$BASHPID"
    fi
    _get_answer=""
    printf 'get\t%s\t%s\n' "$1" "$workdir/body" >&"$_dispatch_guard_fd"
    IFS= read -r -u "$_dispatch_guard_fd" _get_answer || true
    case "$_get_answer" in
      [0-9][0-9][0-9]) _get_status="$_get_answer" ;;
      error$'\t'*)
        printf 'replay load guard: %s\n' "${_get_answer#error$'\t'}" >&2
        return 1
        ;;
      *)
        printf 'replay load guard: no answer to GET %s\n' "$1" >&2
        return 1
        ;;
    esac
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
