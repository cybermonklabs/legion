#!/usr/bin/env bash
#
# Starts NATS, applies the topology table to it (fixturebuckets), then starts a development OIDC
# issuer and the listener. --binaries must hold executable listener, natsd, fixturebuckets and
# dev-oidc-issuer binaries.
set -euo pipefail

# fail names the first failed capture step.
fail() {
  printf 'capture: %s\n' "$*" >&2
  exit 1
}

binaries=
out=$(dirname -- "${BASH_SOURCE[0]}")
while (($#)); do
  case "$1" in
    --binaries|--out)
      if (($# < 2)) || [[ -z "$2" || "$2" == --* ]]; then fail "$1 needs a directory"; fi
      if [[ "$1" == --binaries ]]; then binaries=$2; else out=$2; fi
      shift 2
      ;;
    *) fail "usage: bash capture.sh --binaries <dir> [--out <dir>]" ;;
  esac
done
[[ -n "$binaries" ]] || fail "--binaries is required"
for binary in listener natsd fixturebuckets dev-oidc-issuer; do
  [[ -f "$binaries/$binary" && -x "$binaries/$binary" ]] || fail "not an executable: $binaries/$binary"
done

work=$(mktemp -d "${TMPDIR:?set TMPDIR}/envoy-capture.XXXXXX")
nats_pid='' issuer_pid='' listener_pid=''
# cleanup stops the listener before its dependencies and removes only this run's scratch.
cleanup() {
  local pid
  for pid in "$listener_pid" "$issuer_pid" "$nats_pid"; do
    [[ -n "$pid" ]] || continue
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# await prints the first value a probe reports, or names the process and unmet condition.
await() {
  local pid=$1 log=$2 what=$3 probe=$4 answer deadline=$((SECONDS + 60))
  shift 4
  while kill -0 "$pid" 2>/dev/null && ((SECONDS < deadline)); do
    if answer=$("$probe" "$@") && [[ -n "$answer" ]]; then
      printf '%s\n' "$answer"
      return
    fi
    sleep 0.1
  done
  cat -- "$log" >&2
  fail "did not see $what"
}

# reported_address reads the address named by a text process log.
reported_address() {
  jq -Rnr --arg pattern "$1" 'first(inputs | capture($pattern).address)' "$2"
}

# listener_address reads the address from the listener's JSON log.
listener_address() {
  jq -Rnr 'first(inputs | fromjson? | select(.msg == "envoy-listener listening") | .addr)' "$1"
}

# ready reports only once the listener can serve /v1.
ready() {
  curl -q -fsS --noproxy '*' --max-time 2 "$1/readyz" >/dev/null 2>&1 && printf 'ready\n'
}

# natsd listens on its own loopback address; the issuer binds a loopback port.
# The kernel chooses both ports.
env -i PATH="$PATH" "$binaries/natsd" -p -1 -store_dir "$work/nats-store" >"$work/nats.log" 2>&1 &
nats_pid=$!
nats_address=$(await "$nats_pid" "$work/nats.log" 'the NATS client address' reported_address \
  'Listening for client connections on (?<address>[^ ]+:[0-9]+)$' "$work/nats.log")
# No listener creates a bucket it copies: the topology table is applied to natsd before the
# listener starts, as a deployment's provisioning step applies it. natsd's file store holds the
# table's byte limits.
if ! env -i PATH="$PATH" "$binaries/fixturebuckets" -url "nats://$nats_address" >"$work/fixturebuckets.log" 2>&1; then
  cat -- "$work/fixturebuckets.log" >&2
  fail "fixturebuckets could not apply the topology table to natsd"
fi

audience=legion-envoy-listener
dispatch_account=system:serviceaccount:fixture:dispatch
env -i PATH="$PATH" "$binaries/dev-oidc-issuer" \
  --token "$audience=$dispatch_account=$work/dispatch.token" >"$work/issuer.log" 2>&1 &
issuer_pid=$!
issuer_url=$(await "$issuer_pid" "$work/issuer.log" 'the dev issuer URL' reported_address \
  'issuer listening url=(?<address>http://127\.0\.0\.1:[0-9]+)$' "$work/issuer.log")

shared_token=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
path=$PATH
# The listener starts with only its own settings, as env -i would start it, but from a subshell
# that exports them, so the shared token is in no process's arguments.
(
  while IFS= read -r name; do unset -v "$name" 2>/dev/null || true; done < <(compgen -e)
  export PATH="$path" ENVOY_LISTEN_HOST=127.0.0.1 PORT=0 \
    ENVOY_API_TOKEN="$shared_token" ENVOY_OIDC_ISSUER="$issuer_url" ENVOY_OIDC_AUDIENCE="$audience" \
    ENVOY_DISPATCH_PRINCIPAL="$dispatch_account" ENVOY_MACHINE_ID=fixture-listener NATS_URLS="nats://$nats_address"
  exec "$binaries/listener"
) >"$work/listener.log" 2>&1 &
listener_pid=$!
listener_addr=$(await "$listener_pid" "$work/listener.log" 'the listener address' listener_address "$work/listener.log")
listener_url="http://$listener_addr"
await "$listener_pid" "$work/listener.log" 'the listener ready to serve /v1' ready "$listener_url" >/dev/null
# Each request reads its bearer from a header file in this run's own directory (curl -H @file), so
# neither token is in a command line; printf is a shell builtin and starts no process.
printf 'Authorization: Bearer %s\n' "$shared_token" >"$work/shared.header"
printf 'Authorization: Bearer %s\n' "$(<"$work/dispatch.token")" >"$work/dispatch.header"

# register writes a session's topics through the same consumer registration route as clients.
register() {
  local session=$1 body
  shift
  body=$(jq -cn --arg id "$session" '{session_id:$id, topics:$ARGS.positional, delivery:{consumer:true, epoch:"capture"}}' --args "$@")
  curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" -H 'Content-Type: application/json' \
    --data "$body" "$listener_url/v1/interests/subscribe" >/dev/null || fail "register $session"
}

A=ses_fixture_a
B=ses_fixture_b
C=ses_fixture_c
subject=notifications.dispatch.issue.T-1.marker
a_topic='notifications.dispatch.issue.T-1.>'
# T is too short for a project key. B uses a different filter that still matches T-1.marker.
b_topic='notifications.dispatch.issue.*.marker'
a_unrelated_topic='notifications.team.fixture-a.>'
register "$A" "$a_topic" "$a_unrelated_topic"
register "$B" "$b_topic"
register "$C" 'notifications.team.fixture-c.>'

curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" \
  "$listener_url/v1/interests/$A" -o "$work/interest-of-session.json" || fail "read the whole interest for $A"
jq -e --arg a "$A" --arg topic "$a_unrelated_topic" '.session_id == $a and (.topics | index($topic) != null)' \
  "$work/interest-of-session.json" >/dev/null || fail "expected $A to also follow $a_unrelated_topic"

curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" \
  "$listener_url/v1/sessions?ids=$A,$B" -o "$work/sessions-by-ids.json" || fail 'capture sessions-by-ids.json'
jq -e --arg a "$A" --arg b "$B" 'map(.session_id) | sort == [$a, $b]' "$work/sessions-by-ids.json" >/dev/null \
  || fail "sessions-by-ids.json: expected exactly $A and $B"

curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" \
  "$listener_url/v1/interests/?subject=$subject" -o "$work/interests-by-subject.json" || fail 'capture interests-by-subject.json'
jq -e --arg a "$A" --arg b "$B" --arg at "$a_topic" --arg bt "$b_topic" \
  'map([.session_id, .topics]) | sort == [[$a, [$at]], [$b, [$bt]]]' "$work/interests-by-subject.json" >/dev/null \
  || fail "interests-by-subject.json: expected exactly $A and $B with only their matching topics"

curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" \
  "$listener_url/v1/interests/$A?subject=$subject" -o "$work/interest-of-session-by-subject.json" || fail 'capture interest-of-session-by-subject.json'
jq -e --arg a "$A" --arg topic "$a_topic" '.session_id == $a and .topics == [$topic]' \
  "$work/interest-of-session-by-subject.json" >/dev/null || fail "interest-of-session-by-subject.json: expected $A with only $a_topic"

publish='{"topic":"notifications.role.fixture-vacant","message":"For the next fixture role holder","source":"dispatch","idempotency_key":"fixture-keep","keep_for":"3h"}'
captured_at=$(jq -n 'now * 1000 | floor')
kept=$(curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/dispatch.header" -H 'Content-Type: application/json' \
  --data "$publish" "$listener_url/v1/messages/publish" -o "$work/publish-kept-for.json" -w '%{http_code}') || fail "publish-kept-for.json: expected 202, got $kept"
[[ "$kept" == 202 ]] || fail "publish-kept-for.json: expected 202, got $kept"
jq -e --argjson at "$captured_at" '.kept == true and ((.kept_until - $at) | . >= 10740000 and . <= 10860000)' \
  "$work/publish-kept-for.json" >/dev/null || fail 'publish-kept-for.json: expected kept_until between 2h59m and 3h01m after capture'

# --fail-with-body preserves the expected HTTP error's JSON, unlike -f.
refused=$(curl -q -sS --fail-with-body --noproxy '*' --max-time 10 -H @"$work/shared.header" -H 'Content-Type: application/json' \
  --data "$publish" "$listener_url/v1/messages/publish" -o "$work/publish-kept-for-refused.json" -w '%{http_code}') \
  || [[ $? == 22 ]] || fail 'capture publish-kept-for-refused.json'
[[ "$refused" == 403 ]] || fail "publish-kept-for-refused.json: expected 403, got $refused"
jq -e '.expected | index("keep_for") != null' "$work/publish-kept-for-refused.json" >/dev/null \
  || fail 'publish-kept-for-refused.json: expected keep_for in expected'

mkdir -p -- "$out"
cp -- "$work/sessions-by-ids.json" "$work/interests-by-subject.json" "$work/interest-of-session-by-subject.json" \
  "$work/publish-kept-for.json" "$work/publish-kept-for-refused.json" "$out/"
printf 'capture: wrote five verified listener responses to %s (publish %s, refusal %s)\n' "$out" "$kept" "$refused"
