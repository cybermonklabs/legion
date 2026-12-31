#!/usr/bin/env bash
# shellcheck disable=SC2016 # the sed patterns hold the smokes' own variables
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/sign-in-watch.sh
. "$root/bazel/sh/sign-in-watch.sh"
test_dir=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/sign-in-files.XXXXXXXX")
trap 'rm -rf -- "$test_dir"' EXIT

btw_ended_by_term() (
  eval "jq() {
    [[ \$* != *'.replies | length'* ]] || {
      $(end_by_term)
    }
    command jq \"\$@\"
  }"
  export -f jq
  btw
)

btw() {
  local plugin=$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy
  mkdir -p "$plugin/bin"
  echo '{"version": "1.0.0"}' >"$plugin/package.json"
  install -m 0755 /dev/null "$plugin/bin/dispatch"
  stand_in omp <<<''
  stand_in bun <<'STANDIN'
cat "$watch/given/token" >"$2"
echo '{"file": "envoy.json", "url": "http://dispatch.example.test"}'
STANDIN
  stand_in tmux <<'STANDIN'
case " $* " in
  *" new-session "*)
    words="$*" dir=${words##* -c } dir=${dir%% *}
    : >"$dir/sleep-started"
    jq -n --arg dir "$dir" '[{dir: $dir, session_id: "s1"}]' >"$watch/given/sessions"
    ;;
  *" kill-session "*) echo '[]' >"$watch/given/sessions" ;;
esac
STANDIN
  env -u DISPATCH_AUTH_HEADER DISPATCH_SMOKE_ISSUE=CORE-1 ENVOY_URL=http://listener.example.test bash "$here/smoke-btw.sh"
}

registration_stall() {
  {
    printf 'set -euo pipefail\nwatch=%q token_file=%q\n' "$watch" "$watch/given/token"
    echo 'arm=list envoy_url=http://listener.example.test curl_connect_timeout=1 curl_max_time=1'
    echo 'listener_gets=0 listener_deletes=0'
    sed -n '/^scratch="$(mktemp/,/^fi$/p; /^list_sessions() {$/,/^}$/p; /^delete_session() {$/,/^}$/p' "$here/smoke-registration-stall.sh"
    echo 'list_sessions; delete_session s1; [ "$http_code" = 200 ]'
  } >"$watch/requests.sh"
  bash "$watch/requests.sh"
}

for smoke in btw btw_ended_by_term registration_stall; do
  for code in 200 401; do
    [ "$smoke-$code" != btw_ended_by_term-401 ] || continue
    watch_also='/tmp/legion-smoke-*'
    watch_sign_in "$test_dir/$smoke-$code"
    echo '[]' >"$watch/given/sessions"
    echo "$code" >"$watch/given/status"
    stand_in curl <<'STANDIN'
code=$(<"$watch/given/status") out=/dev/stdout body='{}' args="$*"
while (($#)); do
  case $1 in
    -o) out=$2 ;;
    -H)
      header=$2
      [[ $header != @- ]] || header=$(cat)
      [[ $header != @* ]] || header=$(<"${header#@}")
      [[ $header != *"$sign_in"* ]] || echo signed >>"$watch/calls"
      ;;
  esac
  shift
done
case $args in
  */messages/m1) body='{"replies": [{"body": "ok"}]}' ;;
  */messages) body='{"id": "m1", "target": "session:s1"}' code=${code/200/201} ;;
  */v1/sessions*) body=$(<"$watch/given/sessions") ;;
esac
printf '%s' "$body" >"$out"
[[ $args != *'%{http_code}'* ]] || printf '%s' "$code"
STANDIN
    status=0
    "$smoke" >"$watch/output" 2>&1 || status=$?
    before=$FAIL
    check "$smoke, answered $code: it ended as the answer says" "$(is "$((status != 0))" "$([ "$smoke-$code" = btw_ended_by_term-200 ] && echo 1 || echo "$((code != 200))")")"
    [ "$smoke" != btw_ended_by_term ] || want_ended_by_term "$smoke"
    want_no_sign_in_kept "$smoke, answered $code" "$([ "$smoke" = registration_stall ] && echo none || echo folder)"
    [ "$FAIL" = "$before" ] || sed 's/^/    /' "$watch/output"
  done
done
summary "no smoke keeps a sign-in in a saved folder"
