# shellcheck shell=bash disable=SC2154,SC2034 # the caller sets repo, work, evidence, airlock_bundle, daemon_pid and ptoken; airlock_run, guard_pid and airlock_end are the caller's to read

airlock_ttl() {
  printf '%ss\n' "$((21599 - $(date +%s) / 3600 % 8))"
}

airlock_run=()
airlock_daemon_run() {
  # shellcheck disable=SC2016 # the expansions are the sh's own, inside the proxy run
  airlock_run=(agent-secrets "$app_proxy_write_profile" --target "$repo" --ttl "$(airlock_ttl)" --reason "$1" --
    sh -c '[ -n "${GIT_SSL_CAINFO-}" ] || { echo "the airlock run gave the daemon no GIT_SSL_CAINFO to copy to $1" >&2; exit 1; }
grant=${GIT_SSL_CAINFO%/*} && grant=${grant##*/} && printf "%s\n" "${grant%.*}" >"$2" &&
cp -- "$GIT_SSL_CAINFO" "$1" && shift 2 && exec "$@"' sh "$airlock_bundle" "$work/airlock-grant")
}

airlock_grant_end() {
  local grant ends
  grant=$(<"$work/airlock-grant") || { echo "the daemon's airlock run wrote no grant to $work/airlock-grant"; return 1; }
  [[ $grant =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]] ||
    { echo "the daemon's airlock run's bundle directory names no grant id ($grant)"; return 1; }
  ends=$(agent-secrets self --json | jq -er --arg grant "$grant" '.grants[] | select(.grant_id == $grant) | .expires_at') ||
    { echo "the daemon's airlock grant $grant is not among this session's live grants (agent-secrets self)"; return 1; }
  date -d "$ends" +%s || { echo "the daemon's airlock grant $grant ends at $ends, which date cannot read"; return 1; }
}

airlock_guard() {
  local end=$1 why refusal
  set +e
  trap - ERR
  while :; do
    if (($(date +%s) >= end - 300)); then
      why="the daemon's airlock grant ends at $(date -u -d "@$end" +%FT%TZ), so the run ended its daemon and panes five minutes before it"
      break
    fi
    refusal=$(grep -m 1 -E 'airlock: .*\(answer [^)]+\)|placeholder after the swap|Proxy Authentication Required|CONNECT tunnel failed, response 407' "$evidence/logs/daemon.log")
    if [ -n "$refusal" ]; then
      why="the airlock refused a GitHub call of the daemon's, so the run ended its daemon and panes: ${refusal:0:600}"
      break
    fi
    sleep 10
  done
  printf '%s\n' "$why" >"$evidence/pane-endpoint-violation.txt"
  stop_pid "$daemon_pid"
  TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" kill-server >/dev/null 2>&1
}

guard_pid=
airlock_end=

retire_airlock_guard() {
  [ -n "${guard_pid:-}" ] || return 0
  kill -TERM -- "-$guard_pid" 2>/dev/null || :
  wait "$guard_pid" 2>/dev/null || :
  guard_pid=
}

guard_airlock_grant() {
  local end
  retire_airlock_guard
  end=$(airlock_grant_end) || fail "$end"
  note "the daemon's airlock grant $(<"$work/airlock-grant") ends at $(date -u -d "@$end" +%FT%TZ)"
  [ -z "${airlock_end:-}" ] || [ "$airlock_end" -gt "$end" ] || end=$airlock_end
  airlock_end=$end
  note "the run ends its daemon and panes five minutes before $(date -u -d "@$end" +%FT%TZ), the earliest end of its daemons' airlock grants, or at the airlock's first refusal"
  set -m
  airlock_guard "$end" </dev/null &
  guard_pid=$!
  set +m
}
