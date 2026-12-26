#!/usr/bin/env bash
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
micros() { local s ns; s=$(date -u -d "$1" +%s) && ns=$(date -u -d "$1" +%N) && echo $((s * 1000000 + 10#${ns:0:6})); }
from_us=$(micros "$from") || { echo 'FAIL: invalid --from' >&2; exit 2; }
to_us=$(micros "$to") || { echo 'FAIL: invalid --to' >&2; exit 2; }
started_us=$(micros "$started") || { echo 'FAIL: invalid --started' >&2; exit 2; }
[ "$((to_us - from_us))" -eq 86400000000 ] || { echo 'FAIL: the window must be exactly 24 hours: --to is not --from + 24 h' >&2; exit 2; }
if [ "$started_us" -lt "$from_us" ]; then
  echo 'FAIL: the boot started before --from'
  exit 1
fi
result=$(jq -Rsr --argjson from_us "$from_us" --argjson to_us "$to_us" --arg started "$started" --arg project "$project" '
  def parse_micros: capture("^(?<s>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\\.(?<f>[0-9]{1,9}))?Z$") |
    ((.s + "Z") | fromdateiso8601) * 1000000 + ((.f // "") + "000000" | .[0:6] | tonumber);
  (split("\n") | if .[-1] == "" then .[:-1] else . end | to_entries |
    map(.key as $k | .value | (try {ok: true, v: fromjson} catch {ok: false}) + {line: ($k + 1)})) as $lines |
  [$lines[] | select(.ok | not) | .line] as $unparsed |
  [$lines[] | select(.ok) | .v] as $parsed |
  ([$parsed[] | objects | (.at, (.consumers | arrays[] | objects | .lastHandledAt)) | strings]
    | unique | map({key: ., value: (try parse_micros catch null)}) | from_entries) as $timestamps |
  def micros: if type == "string" then . as $value | $timestamps[$value] // ($value | parse_micros) else parse_micros end;
  def nonnegative: type == "number" and . >= 0;
  def instant: type == "string" and (try (micros | true) catch false);
  def consumer: type == "object" and (.name | type == "string") and (.waiting | nonnegative) and
    (.oldestAgeSeconds == null or (.oldestAgeSeconds | nonnegative)) and (.stalled | type == "boolean") and
    (.unavailable == null or (.unavailable | type == "string")) and (.lastHandledAt == null or (.lastHandledAt | instant));
  def readable: has("error") | not;
  def give_ups: type == "array" and all(.[]; type == "object" and (.name | type == "string") and (.open | nonnegative and floor == .));
  def valid: type == "object" and (.at | type == "string" and test("Z$")) and (try (.at | micros | true) catch false) and
    (if readable then (.project | type == "string") and (.startedAt | type == "string") and (.boots | type == "number") and
      (.consumers | type == "array" and all(.[]; consumer)) and (.intakeGiveUps == null or (.intakeGiveUps | give_ups))
     else .error | type == "string" end);
  def read_entry: (.unavailable // "") == "" and (.oldestAgeSeconds != null or .waiting == 0);
  def counted: readable and all(.consumers[]; read_entry);
  def expected: ["dispatch", "github", "wake"] | map("legion-go-\($project)-\(.)");
  def lacking: . as $s | expected | map(select(. as $n | $s.consumers | any(.name == $n) | not)) | first;
  def not_found: (.unavailable // "") | startswith("read the consumer'"'"'s info:") and test("err_code=(10014|10059)[^0-9]");
  def missing: [.[] | select(readable) | .consumers[] | select(not_found) | .name] | first;
  def over: [.[] | select(readable) | .consumers[] | select(.oldestAgeSeconds != null and .oldestAgeSeconds > 300) | .name] | first;
  def longest_gap: ([.[] | select(counted) | .minute] | unique) as $counted |
    (($from_us / 60000000) | floor) as $first_bucket | ((($to_us - 1) / 60000000) | floor) as $last_bucket |
    [$first_bucket - 1] + $counted + [$last_bucket + 1] |
    [range(1; length) as $i | {length: (.[$i] - .[$i - 1] - 1), start: (.[$i - 1] + 1)}] | max_by(.length);
  # that consumer'"'"'s lastHandledAt, in time order: {name, k}, or null.
  def silent_hour: ([.[] | select(readable) | .consumers[] | select(.lastHandledAt != null) |
      {name, k: ((((.lastHandledAt | micros) - $from_us) / 3600000000) | floor)}] | unique) as $handled |
    first(range(0; ((($to_us - $from_us) / 3600000000) | floor)) as $k | expected[] as $n |
      select($handled | index({name: $n, k: $k}) | not) | {name: $n, k: $k}) // null;
  def no_give_up_list: [.[] | select(readable and (.intakeGiveUps | type) != "array") | .at] | first;
  # The first consumer entry whose lastHandledAt is more than 120 s after its sample'"'"'s at:
  def handled_late: [.[] | select(readable) | .at as $at | ($at | micros) as $t | .consumers[] |
    select(.lastHandledAt != null and (.lastHandledAt | micros) > $t + 120000000) | {name, at: $at}] | first;
  # The first rise of more than 10 in a consumer'"'"'s open give-ups between two samples less than 60
  # minutes apart, by the later sample'"'"'s time: {name, from, to, earlier, later}, or null. Each
  def give_up_rise: [.[] | select(readable) | {t: (.at | micros), at, intakeGiveUps}] | sort_by(.t) as $samples |
    ($samples | map(.t)) as $times |
    [$samples[] | .intakeGiveUps[]? | .name] | unique |
    [.[] as $name | ($samples | map({t, at, open: (first(.intakeGiveUps[]? | select(.name == $name) | .open) // 0)})) as $series |
      range(1; $series | length) as $j | $series[$j] as $later |
      ($times | bsearch($later.t - 3600000000)) as $found |
      (if $found >= 0 then $found + 1 else -1 - $found end) as $low |
      select($low < $j) | ($series[$low:$j] | min_by(.open)) as $earlier |
      select($later.open - $earlier.open > 10) |
      {name: $name, from: $earlier.open, to: $later.open, earlier: $earlier.at, later: $later.at, t: $later.t}] |
    min_by(.t) // null;
  def in_range: [.[] | (.at | micros) as $at | select($at >= $from_us and $at < $to_us) | . + {minute: (($at / 60000000) | floor)}];
  [$lines[] | select(.ok) | {line, m: (.v | try (.at | micros / 60000000 | floor) catch null)} | select(.m != null)] as $placed |
  [$unparsed[] as $u | {lo: ([$placed[] | select(.line < $u) | .m] | max // -1), hi: ([$placed[] | select(.line > $u) | .m] | min // 1e18)}] as $brackets |
  def unparsed_in($a; $b): [$brackets[] | select(.lo <= $b and .hi >= $a)] | length;
  $parsed |
  (if length == 0 then "UNKNOWN: no samples"
  elif any(.[]; valid | not) then "FAIL: invalid sample"
  else in_range |
    if length == 0 then "UNKNOWN: no samples in the range"
    else
      ([.[] | select(readable)] | first) as $first |
      ([.[] | select(readable and .project != $project) | .project] | first) as $other |
      if $first != null and $other != null then "FAIL: a sample of another project: \($other)"
      elif $first != null and any(.[]; readable and (.startedAt != $started or .boots != $first.boots)) then "FAIL: a sample from another boot"
      elif ([.[] | select(readable) | lacking | select(. != null)] | first) as $l | $l != null
        then "FAIL: a sample lacks \([.[] | select(readable) | lacking | select(. != null)] | first)"
      elif no_give_up_list != null then "FAIL: the sample at \(no_give_up_list) carries no give-up list"
      elif handled_late != null then "FAIL: \(handled_late.name)'"'"'s lastHandledAt is more than 120 s after its sample at \(handled_late.at)"
      elif missing != null then "FAIL: NATS did not find \(missing)"
      elif over != null then "FAIL: \(over)'"'"'s oldest message is over 300 s old"
      elif longest_gap.length > 5 then "FAIL: \(longest_gap.length) minutes in a row with no counted sample, from \(longest_gap.start * 60 | todate)"
      else
        silent_hour as $hour |
        if $hour != null then "FAIL: \($hour.name) handled no message in hour \($hour.k) of the window, from \((($from_us / 1000000) | floor) + $hour.k * 3600 | todate)"
        else
          give_up_rise as $rise |
          if $rise != null then "FAIL: \($rise.name)'"'"'s open give-ups rose from \($rise.from) to \($rise.to) between the samples at \($rise.earlier) and \($rise.later)"
          else
            ([.[] | select(counted) | .minute] | unique | length) as $minutes |
            if $minutes < 1380 then "FAIL: fewer than 1380 distinct minutes"
            else "PASS: \($minutes) distinct minutes" end
          end
        end
      end
    end
  end) |
  if startswith("FAIL") then
    (if test(" minutes in a row with no counted sample, from ") then ($parsed | in_range | longest_gap) as $g | unparsed_in($g.start; $g.start + $g.length - 1)
     elif test(" handled no message in hour ") then ($parsed | in_range | silent_hour) as $h |
       unparsed_in((($from_us + $h.k * 3600000000) / 60000000 | floor); (($from_us + ($h.k + 1) * 3600000000 - 1) / 60000000 | floor))
     elif . == "FAIL: fewer than 1380 distinct minutes" then unparsed_in(($from_us / 60000000 | floor); (($to_us - 1) / 60000000 | floor))
     else 0 end) as $n |
    if $n > 0 then . + " (\($n) lines could not be parsed)" else . end
  elif ($unparsed | length) == 0 then .
  else "UNKNOWN: sample line \($unparsed[0]) could not be parsed (\($unparsed | length) in all)" end') || { echo 'FAIL: invalid sample input' >&2; exit 1; }
printf '%s\n' "$result"
case "$result" in PASS:*) exit 0 ;; *) exit 1 ;; esac
