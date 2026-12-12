#!/usr/bin/env bash
# Judges a day of scripts/e2e/consumer-lag-sample.sh's samples of the daemon's durable consumers,
# one JSON object a line on stdin (INFRA-9065's c-production check, reading 4):
#   consumer-lag-judge.sh --project P --from S --to E --started T
# E must be S + 24 h exactly (c-production's run line), else it refuses the window. T is the
# daemon.startedAt of the first sample at or after S; it refuses a T before S. Of the
# samples in [S, E), every readable one must be of project P, of that boot (its startedAt and boots),
# and name P's Dispatch, GitHub and wake consumers, legion-go-<P>-dispatch, -github and -wake. A
# consumer NATS does not find fails at once: its unavailable begins "read the consumer's info:" and
# carries err_code=10014 (consumer not found) or err_code=10059 (stream not found) followed by a
# character that is not a digit. In every readable sample, counted or not, each consumer entry that
# reads an oldestAgeSeconds must have it at most 300. A sample the sampler could not read, or in
# which a consumer reads unavailable or has a null oldestAgeSeconds while waiting is above 0, does
# not count: a run of more than 5 minute buckets in a row with no counted sample fails, the spans
# from S to the first counted sample and from the last one to E included, and the counted samples
# must cover at least 1,380 distinct minutes. Each of the three consumers must handle a message in
# every whole hour [S + k h, S + (k + 1) h) of the window: some sample reads its lastHandledAt within
# that hour. stalled is not judged. An empty input is UNKNOWN. It prints one verdict line and exits 0
# for PASS, 1 otherwise.
set -euo pipefail
project= from= to= started=
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || { echo 'FAIL: option requires a value' >&2; exit 2; }
  case "$1" in
    --project) project=$2 ;;
    --from) from=$2 ;;
    --to) to=$2 ;;
    --started) started=$2 ;;
    *) echo "FAIL: unknown option $1" >&2; exit 2 ;;
  esac
  shift 2
done
[ -n "$project" ] && [ -n "$from" ] && [ -n "$to" ] && [ -n "$started" ] || { echo 'FAIL: --project, --from, --to and --started are required' >&2; exit 2; }
# Each instant as microseconds since the epoch: exact in jq's numbers, which are doubles.
micros() { local s ns; s=$(date -u -d "$1" +%s) && ns=$(date -u -d "$1" +%N) && echo $((s * 1000000 + 10#${ns:0:6})); }
from_us=$(micros "$from") || { echo 'FAIL: invalid --from' >&2; exit 2; }
to_us=$(micros "$to") || { echo 'FAIL: invalid --to' >&2; exit 2; }
started_us=$(micros "$started") || { echo 'FAIL: invalid --started' >&2; exit 2; }
[ "$((to_us - from_us))" -eq 86400000000 ] || { echo 'FAIL: the window must be exactly 24 hours: --to is not --from + 24 h' >&2; exit 2; }
if [ "$started_us" -lt "$from_us" ]; then
  echo 'FAIL: the boot started before --from'
  exit 1
fi
result=$(jq -sr --argjson from_us "$from_us" --argjson to_us "$to_us" --arg started "$started" --arg project "$project" '
  # An RFC 3339 UTC instant as microseconds since the epoch.
  def micros: capture("^(?<s>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\\.(?<f>[0-9]{1,9}))?Z$") |
    ((.s + "Z") | fromdateiso8601) * 1000000 + ((.f // "") + "000000" | .[0:6] | tonumber);
  def nonnegative: type == "number" and . >= 0;
  def instant: type == "string" and (try (micros | true) catch false);
  def consumer: type == "object" and (.name | type == "string") and (.waiting | nonnegative) and
    (.oldestAgeSeconds == null or (.oldestAgeSeconds | nonnegative)) and (.stalled | type == "boolean") and
    (.unavailable == null or (.unavailable | type == "string")) and (.lastHandledAt == null or (.lastHandledAt | instant));
  def readable: has("error") | not;
  def valid: type == "object" and (.at | type == "string" and test("Z$")) and (try (.at | micros | true) catch false) and
    (if readable then (.project | type == "string") and (.startedAt | type == "string") and (.boots | type == "number") and
      (.consumers | type == "array" and all(.[]; consumer))
     else .error | type == "string" end);
  # An entry whose numbers the daemon read: not unavailable, and an age wherever messages wait.
  def read_entry: (.unavailable // "") == "" and (.oldestAgeSeconds != null or .waiting == 0);
  def counted: readable and all(.consumers[]; read_entry);
  def expected: ["dispatch", "github", "wake"] | map("legion-go-\($project)-\(.)");
  def lacking: . as $s | expected | map(select(. as $n | $s.consumers | any(.name == $n) | not)) | first;
  # NATS found no such consumer or stream: the error code, not the free-text description.
  def not_found: (.unavailable // "") | startswith("read the consumer'"'"'s info:") and test("err_code=(10014|10059)[^0-9]");
  def missing: [.[] | select(readable) | .consumers[] | select(not_found) | .name] | first;
  def over: [.[] | select(readable) | .consumers[] | select(.oldestAgeSeconds != null and .oldestAgeSeconds > 300) | .name] | first;
  # The longest run of minute buckets of [S, E) with no counted sample, the two ends included:
  # {length, start} where start is its first bucket.
  def longest_gap: ([.[] | select(counted) | .minute] | unique) as $counted |
    (($from_us / 60000000) | floor) as $first_bucket | ((($to_us - 1) / 60000000) | floor) as $last_bucket |
    [$first_bucket - 1] + $counted + [$last_bucket + 1] |
    [range(1; length) as $i | {length: (.[$i] - .[$i - 1] - 1), start: (.[$i - 1] + 1)}] | max_by(.length);
  # The first consumer and whole hour [S + k h, S + (k + 1) h) of the window in which no sample reads
  # that consumer'"'"'s lastHandledAt, in time order: {name, k}, or null.
  def silent_hour: ([.[] | select(readable) | .consumers[] | select(.lastHandledAt != null) |
      {name, k: ((((.lastHandledAt | micros) - $from_us) / 3600000000) | floor)}] | unique) as $handled |
    first(range(0; ((($to_us - $from_us) / 3600000000) | floor)) as $k | expected[] as $n |
      select($handled | index({name: $n, k: $k}) | not) | {name: $n, k: $k}) // null;
  if length == 0 then "UNKNOWN: no samples"
  elif any(.[]; valid | not) then "FAIL: invalid sample"
  else [.[] | (.at | micros) as $at | select($at >= $from_us and $at < $to_us) | . + {minute: (($at / 60000000) | floor)}] |
    if length == 0 then "UNKNOWN: no samples in the range"
    else
      ([.[] | select(readable)] | first) as $first |
      ([.[] | select(readable and .project != $project) | .project] | first) as $other |
      if $first != null and $other != null then "FAIL: a sample of another project: \($other)"
      elif $first != null and any(.[]; readable and (.startedAt != $started or .boots != $first.boots)) then "FAIL: a sample from another boot"
      elif ([.[] | select(readable) | lacking | select(. != null)] | first) as $l | $l != null
        then "FAIL: a sample lacks \([.[] | select(readable) | lacking | select(. != null)] | first)"
      elif missing != null then "FAIL: NATS did not find \(missing)"
      elif over != null then "FAIL: \(over)'"'"'s oldest message is over 300 s old"
      elif longest_gap.length > 5 then "FAIL: \(longest_gap.length) minutes in a row with no counted sample, from \(longest_gap.start * 60 | todate)"
      elif silent_hour != null then "FAIL: \(silent_hour.name) handled no message in hour \(silent_hour.k) of the window, from \((($from_us / 1000000) | floor) + silent_hour.k * 3600 | todate)"
      elif ([.[] | select(counted) | .minute] | unique | length) < 1380 then "FAIL: fewer than 1380 distinct minutes"
      else "PASS: \([.[] | select(counted) | .minute] | unique | length) distinct minutes" end
    end
  end') || { echo 'FAIL: invalid sample input' >&2; exit 1; }
printf '%s\n' "$result"
case "$result" in PASS:*) exit 0 ;; *) exit 1 ;; esac
