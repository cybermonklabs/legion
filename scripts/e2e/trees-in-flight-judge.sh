#!/usr/bin/env bash
# Judges a day of the daemon's `trees: facts in flight over the last minute` lines, as
# `gcloud logging read --format=json` prints them on stdin (INFRA-9065's c-production check):
#   trees-in-flight-judge.sh --revision R --from S --to E [--consumers NAME,NAME,...]
# E must be S + 24 h exactly (c-production's run line), else it refuses the window. It refuses a
# line with a missing field or a field of the wrong type, a line of another revision, a line whose
# minute ends at or before S (the minute the daemon booted in, which starts before S, is allowed) or
# starts at or after E, and a line that lacks a consumer: each of the --consumers names, else a name
# ending in -dispatch, -github and -wake. It passes a day of at least 1,380 distinct minutes in which
# every prefixLagSeconds is at most 300, every exclusive wait at most 5 s, and some peak is 2 or
# more. An empty log is UNKNOWN. It prints one verdict line and exits 0 for PASS, 1 otherwise.
set -euo pipefail
revision= from= to= consumers=
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || { echo 'FAIL: option requires a value' >&2; exit 2; }
  case "$1" in
    --revision) revision=$2 ;;
    --from) from=$2 ;;
    --to) to=$2 ;;
    --consumers) consumers=$2 ;;
    *) echo "FAIL: unknown option $1" >&2; exit 2 ;;
  esac
  shift 2
done
[ -n "$revision" ] && [ -n "$from" ] && [ -n "$to" ] || { echo 'FAIL: --revision, --from and --to are required' >&2; exit 2; }
# Each bound as whole seconds and nanoseconds: a minute's start and end are whole seconds, so
# "ends at or before S" is end <= S's seconds, and "starts at or after E" is start > E's seconds,
# or start = E's seconds when E has no nanoseconds.
from_s=$(date -u -d "$from" +%s) || { echo 'FAIL: invalid --from' >&2; exit 2; }
to_s=$(date -u -d "$to" +%s) || { echo 'FAIL: invalid --to' >&2; exit 2; }
to_ns=$((10#$(date -u -d "$to" +%N)))
from_ns=$((10#$(date -u -d "$from" +%N)))
[ "$((to_s - from_s))" -eq 86400 ] && [ "$to_ns" -eq "$from_ns" ] || { echo 'FAIL: the window must be exactly 24 hours: --to is not --from + 24 h' >&2; exit 2; }
result=$(jq -sr --arg revision "$revision" --argjson from_s "$from_s" --argjson to_s "$to_s" --argjson to_ns "$to_ns" --arg consumers "$consumers" '
  def nonnegative: type == "number" and . >= 0;
  def minute: type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:00Z$") and (try (fromdateiso8601 | true) catch false);
  def valid:
    type == "object" and (.minute | minute) and (.revision | type == "string") and
    (.peak | nonnegative and floor == .) and (.exclusiveWaits | nonnegative and floor == .) and
    (.exclusiveWaitMaxSeconds | nonnegative) and (.exclusiveWaitingOldestSeconds | nonnegative) and
    (.consumers | type == "object" and length > 0 and all(.[]; type == "object" and (.prefixLagSeconds | nonnegative)));
  def outside: (.minute | fromdateiso8601) as $start | $start + 60 <= $from_s or $start > $to_s or ($start == $to_s and $to_ns == 0);
  if length == 0 then "UNKNOWN: no minute lines"
  elif length != 1 or (.[0] | type != "array") then "FAIL: input must be one JSON array"
  elif .[0] | length == 0 then "UNKNOWN: no minute lines"
  else [.[0][].jsonPayload] |
    # The first consumer a line lacks: a --consumers name, else the -dispatch, -github or -wake one.
    def lacking: .consumers as $c | if $consumers == "" then
        ["dispatch", "github", "wake"] | map(select(. as $k | $c | keys | any(endswith("-" + $k)) | not) | "the \(.) consumer") | first
      else $consumers | split(",") | map(select($c[.] == null)) | first end;
    if any(.[]; valid | not) then "FAIL: missing or invalid minute-line field"
    elif any(.[]; .revision != $revision) then "FAIL: wrong revision"
    elif any(.[]; outside) then "FAIL: minute outside range"
    elif ([.[] | lacking | select(. != null)] | first) as $lacking | $lacking != null
      then "FAIL: a minute line lacks \([.[] | lacking | select(. != null)] | first)"
    elif ([.[].minute] | unique | length) < 1380 then "FAIL: fewer than 1380 distinct minutes"
    elif any(.[]; any(.consumers[]; .prefixLagSeconds > 300)) then "FAIL: prefix lag exceeds 300 seconds"
    elif any(.[]; .exclusiveWaitMaxSeconds > 5 or .exclusiveWaitingOldestSeconds > 5) then "FAIL: exclusive wait exceeds 5 seconds"
    elif all(.[]; .peak < 2) then "FAIL: no overlapping trees"
    else "PASS: \([.[].minute] | unique | length) distinct minutes" end
  end' ) || { echo 'FAIL: invalid JSON' >&2; exit 1; }
printf '%s\n' "$result"
case "$result" in PASS:*) exit 0 ;; *) exit 1 ;; esac
