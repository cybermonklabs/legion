#!/usr/bin/env bash
set -euo pipefail
revision= from= to=
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || { echo 'FAIL: option requires a value' >&2; exit 2; }
  case "$1" in
    --revision) revision=$2 ;;
    --from) from=$2 ;;
    --to) to=$2 ;;
    *) echo "FAIL: unknown option $1" >&2; exit 2 ;;
  esac
  shift 2
done
[ -n "$revision" ] && [ -n "$from" ] && [ -n "$to" ] || { echo 'FAIL: --revision, --from and --to are required' >&2; exit 2; }
from=$(date -u -d "$from" +%Y-%m-%dT%H:%M:%S.%NZ) || { echo 'FAIL: invalid --from' >&2; exit 2; }
to=$(date -u -d "$to" +%Y-%m-%dT%H:%M:%S.%NZ) || { echo 'FAIL: invalid --to' >&2; exit 2; }
[[ $from < $to ]] || { echo 'FAIL: empty or reversed interval' >&2; exit 2; }
result=$(jq -sr --arg revision "$revision" --arg from "$from" --arg to "$to" '
  def nonnegative: type == "number" and . >= 0;
  def minute: type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:00Z$") and (try (fromdateiso8601 | true) catch false);
  def valid:
    type == "object" and (.minute | minute) and (.revision | type == "string") and
    (.peak | nonnegative and floor == .) and (.exclusiveWaits | nonnegative and floor == .) and
    (.exclusiveWaitMaxSeconds | nonnegative) and (.exclusiveWaitingOldestSeconds | nonnegative) and
    (.consumers | type == "object" and length > 0 and all(.[]; type == "object" and (.prefixLagSeconds | nonnegative)));
  if length == 0 then "UNKNOWN: no minute lines"
  elif length != 1 or (.[0] | type != "array") then "FAIL: input must be one JSON array"
  elif .[0] | length == 0 then "UNKNOWN: no minute lines"
  else [.[0][].jsonPayload] |
    if any(.[]; valid | not) then "FAIL: missing or invalid minute-line field"
    elif any(.[]; .revision != $revision) then "FAIL: wrong revision"
    elif any(.[]; (.minute | sub("Z$"; ".000000000Z")) as $minute | $minute < $from or $minute >= $to) then "FAIL: minute outside range"
    elif ([.[].minute] | unique | length) < 1380 then "FAIL: fewer than 1380 distinct minutes"
    elif any(.[]; any(.consumers[]; .prefixLagSeconds > 300)) then "FAIL: prefix lag exceeds 300 seconds"
    elif any(.[]; .exclusiveWaitMaxSeconds > 5 or .exclusiveWaitingOldestSeconds > 5) then "FAIL: exclusive wait exceeds 5 seconds"
    elif all(.[]; .peak < 2) then "FAIL: no overlapping trees"
    else "PASS: \([.[].minute] | unique | length) distinct minutes" end
  end' ) || { echo 'FAIL: invalid JSON' >&2; exit 1; }
printf '%s\n' "$result"
case "$result" in PASS:*) exit 0 ;; *) exit 1 ;; esac
