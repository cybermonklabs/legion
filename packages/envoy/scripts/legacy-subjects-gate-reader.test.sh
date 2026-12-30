#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

usage() {
  echo "legacy-subjects-gate-reader.test.sh: $1" >&2
  echo "usage: legacy-subjects-gate-reader.test.sh <lib/legacy-subjects-gate-publishers.jq> <authorization-*.golden>..." >&2
  echo "  runs auth_conf, the legacy-subjects gate's reader of a hub's auth.conf, on each golden of infra/core's render and on goldens changed in one line" >&2
  exit 2
}

[ "$#" -ge 2 ] || usage "it takes the reader and the goldens"
reader=$1
shift
if [ "$(basename -- "$reader")" != legacy-subjects-gate-publishers.jq ] || [ ! -f "$reader" ]; then
  usage "$reader is not the reader legacy-subjects-gate-publishers.jq"
fi
lib=$(dirname -- "$reader")

rows=(
  authorization-callout-before-timeout.golden
  authorization-callout-private-before-timeout.golden
  authorization-callout-private.golden
  authorization-callout.golden
  authorization-no-callout-before-timeout.golden
  authorization-session.golden
)
declare -A goldens=()
for path; do
  [ -f "$path" ] || usage "$path is no file"
  goldens[$(basename -- "$path")]=$path
done
given=$(printf '%s\n' "${!goldens[@]}" | LC_ALL=C sort)
wanted=$(printf '%s\n' "${rows[@]}" | LC_ALL=C sort)
[ "$given" = "$wanted" ] || usage "the goldens given are not those this test has rows for: given
$given
rows
$wanted"

failed=0
check() {
  if [ "$2" = "$3" ]; then
    echo "PASS: $1"
  else
    printf 'FAIL: %s\n  want: %s\n  got:  %s\n' "$1" "$2" "$3"
    failed=1
  fi
}

auth_conf() {
  local status=0
  jq -c -Rs -L "$lib" 'include "legacy-subjects-gate-publishers"; auth_conf' || status=$?
  [ "$status" = 0 ] || echo "jq exited $status"
}

reading() {
  local out
  out=$(auth_conf)
  jq -c 'if .error then . else {callout, users: [.users[].name]} end' <<<"$out" 2>/dev/null || echo "$out"
}

varied() {
  local golden=$1 from=$2
  shift 2
  FROM=$from TO=$(printf '%s\n' "$@") awk '
    $0 == ENVIRON["FROM"] { print ENVIRON["TO"]; n++; next }
    { print }
    END { exit n != 1 }' "${goldens[$golden]}" ||
    { echo "legacy-subjects-gate-reader.test.sh: $golden holds the line '$from' not once" >&2; exit 1; }
}

public='{"callout":true,"users":["example-hub","example-dispatch","example-daemon","example-sessions","example-auth"]}'
private='{"callout":true,"users":["example-auth"]}'
session='{"callout":true,"users":["example-listener","example-listener-host","example-webhook","example-dispatch","example-host","example-daemon","example-edge","example-sessions","example-auth"]}'

echo "case: the renders before the timeout line read as they read at the base"
check "authorization-no-callout-before-timeout.golden reads its four users and no callout" \
  '{"callout":false,"users":["example-hub","example-dispatch","example-daemon","example-sessions"]}' \
  "$(reading <"${goldens[authorization-no-callout-before-timeout.golden]}")"
check "authorization-callout-before-timeout.golden reads its five users and a callout" \
  "$public" "$(reading <"${goldens[authorization-callout-before-timeout.golden]}")"

echo "case: a callout render with its timeout line reads with callout: true"
check "authorization-callout.golden reads its five users and a callout" \
  "$public" "$(reading <"${goldens[authorization-callout.golden]}")"
check "authorization-callout.golden reads as authorization-callout-before-timeout.golden does" \
  "$(auth_conf <"${goldens[authorization-callout-before-timeout.golden]}")" \
  "$(auth_conf <"${goldens[authorization-callout.golden]}")"

echo "case: a private-projects callout render with its server_tags line reads with callout: true"
check "authorization-callout-private-before-timeout.golden reads its one user and a callout" \
  "$private" "$(reading <"${goldens[authorization-callout-private-before-timeout.golden]}")"
check "authorization-callout-private.golden reads its one user and a callout" \
  "$private" "$(reading <"${goldens[authorization-callout-private.golden]}")"
check "authorization-callout-private.golden reads as authorization-callout-private-before-timeout.golden does" \
  "$(auth_conf <"${goldens[authorization-callout-private-before-timeout.golden]}")" \
  "$(auth_conf <"${goldens[authorization-callout-private.golden]}")"

echo "case: a render with accounts, which opens with accounts {, reads its users"
check "authorization-session.golden reads its nine users and a callout" \
  "$session" "$(reading <"${goldens[authorization-session.golden]}")"
check "authorization-session.golden's listeners and Dispatch may publish a notification, and its sessions may not" \
  '["example-listener","example-listener-host","example-webhook","example-dispatch","example-host","example-edge"]' \
  "$(auth_conf <"${goldens[authorization-session.golden]}" | jq -c -L "$lib" 'include "legacy-subjects-gate-publishers"; [.users[] | select(.permissions | can_publish_notifications) | .name]')"
check "authorization-session.golden with both tags reads as with its own" \
  "$session" "$(varied authorization-session.golden 'server_tags: ["envoy-layout-session"]' \
    'server_tags: ["envoy-private-projects", "envoy-layout-session"]' | reading)"

echo "case: a render with accounts and a line that the rendering does not write is refused there"
refused_line() { jq -r 'if .error then "\(.error.text // "") - \(.error.why)" else "read" end'; }
check "authorization-session.golden with a user in \$G's entry is refused at its users list" \
  '    users: [ { nkey: U } ] - is no line of an account as the rendering writes it, which names no user there' \
  "$(varied authorization-session.golden '  "$G" {' '  "$G" {' '    users: [ { nkey: U } ]' | auth_conf | refused_line)"
check "authorization-session.golden with an account under another name is refused there" \
  '  "$SYS" { - is no account of its accounts block' \
  "$(varied authorization-session.golden '  "$G" {' '  "$SYS" {' | auth_conf | refused_line)"
check "authorization-session.golden with a line between its blocks is refused there" \
  'system_account: "$SYS" - follows its accounts block' \
  "$(varied authorization-session.golden 'authorization {' 'system_account: "$SYS"' 'authorization {' | auth_conf | refused_line)"
check "authorization-session.golden without its tag is refused" \
  ' - it declares accounts and no server_tags line names their step' \
  "$(varied authorization-session.golden 'server_tags: ["envoy-layout-session"]' '' | auth_conf | refused_line)"

echo "case: a callout render with another line in the timeout line's place is refused there"
check "authorization-callout.golden with timeout: 3 is refused at line 21" \
  '{"error":{"line":21,"text":"  timeout: 3","why":"follows its auth_callout block"}}' \
  "$(varied authorization-callout.golden '  timeout: 2' '  timeout: 3' | reading)"
check "authorization-callout.golden with write_deadline: \"10s\" is refused at line 21" \
  '{"error":{"line":21,"text":"  write_deadline: \"10s\"","why":"follows its auth_callout block"}}' \
  "$(varied authorization-callout.golden '  timeout: 2' '  write_deadline: "10s"' | reading)"
check "authorization-callout.golden with its timeout line twice is refused at line 22" \
  '{"error":{"line":22,"text":"  timeout: 2","why":"follows its authorization timeout"}}' \
  "$(varied authorization-callout.golden '  timeout: 2' '  timeout: 2' '  timeout: 2' | reading)"

echo "case: a render without a callout block is refused at a timeout line"
check "authorization-no-callout-before-timeout.golden with timeout: 2 after its users is refused at line 14" \
  '{"error":{"line":14,"text":"  timeout: 2","why":"follows its users list"}}' \
  "$(varied authorization-no-callout-before-timeout.golden '  ]' '  ]' '  timeout: 2' | reading)"

echo "case: a private-projects callout render whose server_tags line names another tag or list is refused there"
check "authorization-callout-private.golden tagged envoy-layout-session is refused at line 19" \
  '{"error":{"line":19,"text":"server_tags: [\"envoy-layout-session\"]","why":"follows its authorization block"}}' \
  "$(varied authorization-callout-private.golden 'server_tags: ["envoy-private-projects"]' \
    'server_tags: ["envoy-layout-session"]' | reading)"
check "authorization-callout-private.golden tagged with a list of two is refused at line 19" \
  '{"error":{"line":19,"text":"server_tags: [\"envoy-private-projects\", \"envoy-layout-session\"]","why":"follows its authorization block"}}' \
  "$(varied authorization-callout-private.golden 'server_tags: ["envoy-private-projects"]' \
    'server_tags: ["envoy-private-projects", "envoy-layout-session"]' | reading)"

[ "$failed" = 0 ] || exit 1
echo "PASS: the legacy-subjects gate reads each render it is given and refuses each other line"
