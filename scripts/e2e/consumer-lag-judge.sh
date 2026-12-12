#!/usr/bin/env bash
# Judges a day of scripts/e2e/consumer-lag-sample.sh's samples of the daemon's durable consumers,
# one JSON object a line on stdin (INFRA-9065's c-production check, reading 4):
#   consumer-lag-judge.sh --from S --to E --started T [--consumers NAME,NAME,NAME]
# T is the daemon.startedAt of the first sample at or after S; it refuses a T before S. Of the
# samples in [S, E), every readable one must be of that boot (its startedAt and boots) and name the
# Dispatch, GitHub and wake consumers: those --consumers names, else a name ending in -dispatch,
# -github and -wake. A sample the sampler could not read, or in which a consumer reads unavailable
# or has a null oldestAgeSeconds while waiting is above 0, does not count. At every counted sample
# each consumer's oldestAgeSeconds is at most 300, and the counted samples cover at least 1,380
# distinct minutes; stalled is not judged. An empty input is UNKNOWN. It prints one verdict line and
# exits 0 for PASS, 1 otherwise.
set -euo pipefail
from= to= started= consumers=
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || { echo 'FAIL: option requires a value' >&2; exit 2; }
  case "$1" in
    --from) from=$2 ;;
    --to) to=$2 ;;
    --started) started=$2 ;;
    --consumers) consumers=$2 ;;
    *) echo "FAIL: unknown option $1" >&2; exit 2 ;;
  esac
  shift 2
done
[ -n "$from" ] && [ -n "$to" ] && [ -n "$started" ] || { echo 'FAIL: --from, --to and --started are required' >&2; exit 2; }
# Each instant as microseconds since the epoch: exact in jq's numbers, which are doubles.
micros() { local s ns; s=$(date -u -d "$1" +%s) && ns=$(date -u -d "$1" +%N) && echo $((s * 1000000 + 10#${ns:0:6})); }
from_us=$(micros "$from") || { echo 'FAIL: invalid --from' >&2; exit 2; }
to_us=$(micros "$to") || { echo 'FAIL: invalid --to' >&2; exit 2; }
started_us=$(micros "$started") || { echo 'FAIL: invalid --started' >&2; exit 2; }
[ "$from_us" -lt "$to_us" ] || { echo 'FAIL: empty or reversed interval' >&2; exit 2; }
if [ "$started_us" -lt "$from_us" ]; then
  echo 'FAIL: the boot started before --from'
  exit 1
fi
result=$(jq -sr --argjson from_us "$from_us" --argjson to_us "$to_us" --arg started "$started" --arg consumers "$consumers" '
  # An RFC 3339 UTC instant as microseconds since the epoch.
  def micros: capture("^(?<s>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\\.(?<f>[0-9]{1,9}))?Z$") |
    ((.s + "Z") | fromdateiso8601) * 1000000 + ((.f // "") + "000000" | .[0:6] | tonumber);
  def nonnegative: type == "number" and . >= 0;
  def consumer: type == "object" and (.name | type == "string") and (.waiting | nonnegative) and
    (.oldestAgeSeconds == null or (.oldestAgeSeconds | nonnegative)) and (.stalled | type == "boolean") and
    (.unavailable == null or (.unavailable | type == "string"));
  def readable: has("error") | not;
  def valid: type == "object" and (.at | type == "string" and test("Z$")) and (try (.at | micros | true) catch false) and
    (if readable then (.startedAt | type == "string") and (.boots | type == "number") and (.consumers | type == "array" and all(.[]; consumer))
     else .error | type == "string" end);
  def counted: readable and all(.consumers[]; (.unavailable // "") == "" and (.oldestAgeSeconds != null or .waiting == 0));
  def lacking: if $consumers == "" then
      . as $s | ["dispatch", "github", "wake"] | map(select(. as $k | $s.consumers | any(.name | endswith("-" + $k)) | not) | "the \(.) consumer") | first
    else . as $s | $consumers | split(",") | map(select(. as $n | $s.consumers | any(.name == $n) | not)) | first end;
  if length == 0 then "UNKNOWN: no samples"
  elif any(.[]; valid | not) then "FAIL: invalid sample"
  else [.[] | (.at | micros) as $at | select($at >= $from_us and $at < $to_us) | . + {minute: (($at / 60000000) | floor)}] |
    if length == 0 then "UNKNOWN: no samples in the range"
    else
      ([.[] | select(readable)] | first) as $first |
      if $first == null then "FAIL: fewer than 1380 distinct minutes"
      elif any(.[]; readable and (.startedAt != $started or .boots != $first.boots)) then "FAIL: a sample from another boot"
      elif ([.[] | select(readable) | lacking | select(. != null)] | first) as $l | $l != null
        then "FAIL: a sample lacks \([.[] | select(readable) | lacking | select(. != null)] | first)"
      elif ([.[] | select(counted) | .consumers[] | select((.oldestAgeSeconds // 0) > 300) | .name] | first) as $o | $o != null
        then "FAIL: \([.[] | select(counted) | .consumers[] | select((.oldestAgeSeconds // 0) > 300) | .name] | first)'"'"'s oldest message is over 300 s old"
      elif ([.[] | select(counted) | .minute] | unique | length) < 1380 then "FAIL: fewer than 1380 distinct minutes"
      else "PASS: \([.[] | select(counted) | .minute] | unique | length) distinct minutes" end
    end
  end') || { echo 'FAIL: invalid sample input' >&2; exit 1; }
printf '%s\n' "$result"
case "$result" in PASS:*) exit 0 ;; *) exit 1 ;; esac
