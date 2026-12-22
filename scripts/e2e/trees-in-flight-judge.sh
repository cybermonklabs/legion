#!/usr/bin/env bash
# Judges a day of the daemon's `trees: facts in flight over the last minute` lines, as
# `gcloud logging read --format=json` prints them on stdin (INFRA-9065's c-production check):
#   trees-in-flight-judge.sh --revision R --from S --to E [--consumers NAME,NAME,...]
# E must be S + 24 h exactly (c-production's run line), else it refuses the window. It refuses a
# line with a missing field or a field of the wrong type. Then it judges every rule and names each one
# the day breaks: a line of another revision; a line whose minute ends at or before S (the minute the
# daemon booted in, which starts before S, is allowed) or starts at or after E; a line that lacks a
# consumer, each of the --consumers names, else the legion-go-<project>-dispatch, -github and -wake
# groups of the one project the lines name; a consumer group with no whole-number applied, which is
# never read as 0; a line whose exclusiveByType is not an object of whole-number counts (`{}` when no
# fact committed as an exclusive operation that minute); fewer than 1,380 distinct minutes; a
# prefixLagSeconds above 300; an exclusive wait above 5 s; no peak of 2 or more; and a whole hour
# [S + k h, S + (k + 1) h) in which one of those consumers applied nothing (the sum of its applied
# over the hour's lines is 0). A line counts in the hour its minute starts in, so a fact applied in
# the first seconds of hour k + 1 can fill hour k, never more than one minute's line; the boot minute
# counts in hour 0. An empty log is UNKNOWN. It prints one verdict line and exits 0 for PASS, 1
# otherwise.
set -euo pipefail
revision='' from='' to='' consumers=''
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
result=$(jq -sr --arg revision "$revision" --argjson from_s "$from_s" --argjson from_ns "$from_ns" --argjson to_s "$to_s" --argjson to_ns "$to_ns" --arg consumers "$consumers" '
  def nonnegative: type == "number" and . >= 0;
  def whole: nonnegative and floor == .;
  def minute: type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:00Z$") and (try (fromdateiso8601 | true) catch false);
  def valid:
    type == "object" and (.minute | minute) and (.revision | type == "string") and
    (.peak | whole) and (.exclusiveWaits | whole) and
    (.exclusiveWaitMaxSeconds | nonnegative) and (.exclusiveWaitingOldestSeconds | nonnegative) and
    (.consumers | type == "object" and length > 0 and all(.[]; type == "object" and (.prefixLagSeconds | nonnegative)));
  def outside: (.minute | fromdateiso8601) as $start | $start + 60 <= $from_s or $start > $to_s or ($start == $to_s and $to_ns == 0);
  def matches($e): if $e.name then . == $e.name else endswith($e.suffix) end;
  # The whole hour of the window a line falls in, k from 0 to 23; the boot minute, which starts before
  # S, falls in hour 0.
  def hour: [(((.minute | fromdateiso8601) - $from_s - $from_ns / 1000000000) / 3600 | floor), 0] | max;
  if length == 0 then "UNKNOWN: no minute lines"
  elif length != 1 or (.[0] | type != "array") then "FAIL: input must be one JSON array"
  elif .[0] | length == 0 then "UNKNOWN: no minute lines"
  else [.[0][].jsonPayload] |
    if any(.[]; valid | not) then "FAIL: missing or invalid minute-line field"
    else
      . as $lines |
      # The consumers every line must carry: each --consumers name, else the three consumers of the one
      # project whose legion-go-<project>-dispatch, -github and -wake groups the lines name, so another
      # project'"'"'s group fills nothing; with no legion-go- group at all, one ending in each suffix.
      # Each is {label, name} or {label, suffix}, which matches tests a group name against.
      ([$lines[].consumers | keys[]] | unique | map(capture("^legion-go-(?<p>.+)-(?<k>dispatch|github|wake)$") // empty)) as $caps |
      ($caps | map(.p) | unique) as $projects |
      ([$projects[] as $p | select([$caps[] | select(.p == $p) | .k] | unique | length == 3) | $p]) as $complete |
      (if $consumers != "" then {list: ($consumers | split(",") | map({label: ., name: .}))}
       elif ($projects | length) == 0 then {list: (["dispatch", "github", "wake"] | map({label: "the \(.) consumer", suffix: ("-" + .)}))}
       elif ($projects | length) == 1 or ($complete | length) == 1 then
         (if ($projects | length) == 1 then $projects[0] else $complete[0] end) as $p |
         {list: (["dispatch", "github", "wake"] | map("legion-go-\($p)-\(.)" | {label: ., name: .}))}
       else {list: [], projects: $projects} end) as $expected |
      # The first expected consumer a line lacks.
      ([$lines[] | .consumers as $c | $expected.list[] | select(. as $e | $c | keys | any(matches($e)) | not) | .label] | first) as $lacking |
      # The first consumer group with no whole-number applied: {minute, name}.
      ([$lines[] | .minute as $m | .consumers | to_entries[] | select(.value.applied | whole | not) | {minute: $m, name: .key}] | first) as $no_applied |
      # The minute of the first line whose exclusiveByType is not an object of whole-number counts.
      ([$lines[] | select(.exclusiveByType | type == "object" and all(.[]; whole) | not) | .minute] | first) as $no_exclusive |
      # Each expected consumer'"'"'s applied summed by hour, over the lines inside the window, counting
      # only whole-number applied values; the first {label, k} whose sum is 0.
      ([$lines[] | select(outside | not) | {k: hour, consumers}]) as $inside |
      (first(range(0; 24) as $k | $expected.list[] as $e |
        select([$inside[] | select(.k == $k) | .consumers | to_entries[] | select(.key | matches($e)) | .value.applied | select(whole)] | add // 0 | . == 0) |
        {label: $e.label, k: $k}) // null) as $idle |
      [
        (if any($lines[]; .revision != $revision) then "wrong revision" else empty end),
        (if $expected.projects then "not exactly one project names all three: \($expected.projects | join(", "))" else empty end),
        (if any($lines[]; outside) then "minute outside range" else empty end),
        (if $lacking != null then "a minute line lacks \($lacking)" else empty end),
        (if $no_applied != null then "the minute line of \($no_applied.minute) has no whole-number applied for \($no_applied.name)" else empty end),
        (if $no_exclusive != null then "the minute line of \($no_exclusive) has no exclusiveByType object of whole-number counts" else empty end),
        (if ([$lines[].minute] | unique | length) < 1380 then "fewer than 1380 distinct minutes" else empty end),
        (if any($lines[]; any(.consumers[]; .prefixLagSeconds > 300)) then "prefix lag exceeds 300 seconds" else empty end),
        (if any($lines[]; .exclusiveWaitMaxSeconds > 5 or .exclusiveWaitingOldestSeconds > 5) then "exclusive wait exceeds 5 seconds" else empty end),
        (if all($lines[]; .peak < 2) then "no overlapping trees" else empty end),
        (if $idle != null then "\($idle.label) applied nothing in hour \($idle.k) of the window, from \($from_s + $idle.k * 3600 | todate)" else empty end)
      ] |
      if length > 0 then "FAIL: " + join("; ") else "PASS: \([$lines[].minute] | unique | length) distinct minutes" end
    end
  end' ) || { echo 'FAIL: invalid JSON' >&2; exit 1; }
printf '%s\n' "$result"
case "$result" in PASS:*) exit 0 ;; *) exit 1 ;; esac
