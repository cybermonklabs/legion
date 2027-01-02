#!/usr/bin/env bash
# shellcheck disable=SC2016 # the sed patterns hold the smokes' own variables
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/sign-in-watch.sh
. "$root/bazel/sh/sign-in-watch.sh"
watch_also='/tmp/legion-smoke-*'
test_dir=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/sign-in-files.XXXXXXXX")
trap 'rm -rf -- "$test_dir"' EXIT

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
  if [ -n "$term" ]; then
    eval "jq() {
      [[ \$* != *'.replies | length'* ]] || {
        $(end_by_term)
      }
      command jq \"\$@\"
    }"
    export -f jq
  fi
  env -u DISPATCH_AUTH_HEADER DISPATCH_SMOKE_ISSUE=CORE-1 ENVOY_URL=http://listener.example.test bash "$here/smoke-btw.sh"
}

prepare() {
  echo '[]' >"$watch/given/sessions"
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
}

for answer in 200 401 TERM; do count watched_run btw "$answer" folder btw; done
summary "no smoke keeps a sign-in in a saved folder"
