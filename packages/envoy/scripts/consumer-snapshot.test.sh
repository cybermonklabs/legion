#!/usr/bin/env bash
# packages/envoy/scripts/consumer-snapshot.test.sh
#
# The negative control of `consumer-snapshot.sh check`. It runs check on the captured snapshot,
# testdata/consumer-snapshot/snapshot.json, which that directory's capture.sh makes with
# `consumer-snapshot.sh read`: check must pass it, naming the stream whose reads the identity was
# refused. Then it runs check on four copies, each with one part a snapshot must hold taken out:
# a consumer of ENVOY_NOTIFICATIONS, a consumer's ack floor, the start time, and a legion image's
# revision. check must fail each, naming the part. It reads no cluster and no bus.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
snapshot="$here/consumer-snapshot.sh"
fixture="$here/testdata/consumer-snapshot/snapshot.json"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
passed=0
failed=0

# judge NAME FILE runs check on FILE, its output in $work/NAME.out, and sets status to its exit.
judge() {
  status=0
  "$snapshot" check "$2" >"$work/$1.out" 2>&1 || status=$?
}

# expect NAME WHAT CONDITION... counts one assertion of case NAME.
expect() {
  local name=$1 what=$2
  shift 2
  if "$@"; then
    passed=$((passed + 1))
    echo "PASS: $name: $what"
  else
    failed=$((failed + 1))
    echo "FAIL: $name: $what; check printed:" >&2
    sed 's/^/  /' "$work/$name.out" >&2
  fi
}

# holds NAME LINE is whether check's output for NAME holds LINE whole.
holds() {
  grep -qxF -- "$2" "$work/$1.out"
}

last_line_is() {
  [ "$(tail -n 1 "$work/$1.out")" = "$2" ]
}

status_is() {
  [ "$status" = "$1" ]
}

# mutate NAME JQ writes the fixture with the jq program JQ applied to $work/NAME.json.
mutate() {
  jq "$2" "$fixture" >"$work/$1.json"
}

# The fixture's ENVOY_NOTIFICATIONS consumer list is read in more than one page, so its pass holds
# check's page arithmetic to pages the server cut.
notification_pages=$(jq '[.nats.lines[] | select(.leg == "consumers" and (.arg | startswith("ENVOY_NOTIFICATIONS ")))] | length' "$fixture")

judge fixture "$fixture"
expect fixture "check passes the captured snapshot" status_is 0
expect fixture "and says COMPLETE last" last_line_is fixture COMPLETE
expect fixture "the captured ENVOY_NOTIFICATIONS consumer list takes more than one page" [ "$notification_pages" -gt 1 ]
expect fixture "its 260 consumers are counted across the pages, 258 of them sessions'" \
  grep -qE "^STREAM: ENVOY_NOTIFICATIONS: id [0-9a-f]{16}, created .*, consumers 260, of them sessions' 258$" "$work/fixture.out"
# shellcheck disable=SC2016 # $JS.API is a NATS subject in the line, not an expansion
expect fixture "it names the stream whose info the identity was refused" \
  grep -qE '^REFUSED: stream ENVOY_REFUSED: its info \(\$JS\.API\.STREAM\.INFO\.ENVOY_REFUSED\): .*Permissions Violation for Publish to "\$JS\.API\.STREAM\.INFO\.ENVOY_REFUSED"' "$work/fixture.out"
# shellcheck disable=SC2016 # $JS.API is a NATS subject in the line, not an expansion
expect fixture "and the one whose consumer list it was refused" \
  grep -qE '^REFUSED: stream ENVOY_REFUSED: its consumer list \(\$JS\.API\.CONSUMER\.LIST\.ENVOY_REFUSED\): ' "$work/fixture.out"

# A consumer removed: the Legion daemon's durable, from ENVOY_NOTIFICATIONS' first page.
mutate consumer '.nats.lines |= map(if .leg == "consumers" and .arg == "ENVOY_NOTIFICATIONS 0"
  then .out |= (fromjson | .consumers |= map(select(.name != "legion-go-capture-issues")) | tojson) else . end)'
judge consumer "$work/consumer.json"
expect consumer "check fails a snapshot missing a consumer" status_is 1
expect consumer "naming the count its pages hold against the total" \
  holds consumer "INCOMPLETE: stream ENVOY_NOTIFICATIONS: its consumer list: its pages hold 259, and its first page a total of 260"
expect consumer "and says INCOMPLETE last" last_line_is consumer INCOMPLETE

# A consumer's ack floor removed: the listener's durable's.
mutate ack_floor '.nats.lines |= map(if .leg == "consumers" and .arg == "ENVOY_NOTIFICATIONS 0"
  then .out |= (fromjson | .consumers |= map(if .name == "listener-capture" then del(.ack_floor) else . end) | tojson) else . end)'
judge ack_floor "$work/ack_floor.json"
expect ack_floor "check fails a snapshot missing a consumer's ack floor" status_is 1
expect ack_floor "naming the consumer" holds ack_floor "INCOMPLETE: stream ENVOY_NOTIFICATIONS: consumer listener-capture has no ack floor"
expect ack_floor "and says INCOMPLETE last" last_line_is ack_floor INCOMPLETE

# The start time removed.
mutate start 'del(.started_at)'
judge start "$work/start.json"
expect start "check fails a snapshot missing its start time" status_is 1
expect start "naming it" holds start "INCOMPLETE: the snapshot holds no start time (started_at)"
expect start "and says INCOMPLETE last" last_line_is start INCOMPLETE

# A legion image's revision removed: the first image's.
image=$(jq -r '.revisions[0].image' "$fixture")
mutate revision 'del(.revisions[0].revision)'
judge revision "$work/revision.json"
expect revision "check fails a snapshot missing a legion image's revision" status_is 1
expect revision "naming the image" holds revision "INCOMPLETE: the image $image has no revision"
expect revision "and says INCOMPLETE last" last_line_is revision INCOMPLETE

echo "consumer-snapshot.test.sh: $passed passed, $failed failed"
[ "$failed" = 0 ]
