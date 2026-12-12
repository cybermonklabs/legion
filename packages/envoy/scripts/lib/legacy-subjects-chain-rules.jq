# The rules of legacy-subjects-chain.sh: how a reading's output file reads back, what the gate's
# last line and exit status say, how each reading pairs with the one before it, where the clean
# interval starts, and the chain document. A pair is clean only when legacy-subjects-gate.sh, given
# the earlier reading's record with --since, printed GATE OPEN: the gate and its judge keep every
# rule of a reading, its inactive_threshold bound among them, and nothing here reads a record.
#
# It includes no module: jq 1.8.2 fails an assertion when an included module's function calls one
# its own module included (README.md, "The five facts").

def seven_days: 7 * 86400;

def record_name($n): "legacy-subjects-reading-\($n).json";

def output_name($n): "legacy-subjects-reading-\($n).txt";

# reading: one reading's output file as legacy-subjects-chain.sh writes it, read back: its header,
# a `key: value` line each up to the first blank line, then the gate's output as it printed it.
# Its gate verdict is the last line with the exit status that goes with it; any other pair of the
# two (a usage error, a gate that stopped) is none.
def reading:
  split("\n\n") as $parts
  | ([$parts[0] | split("\n")[] | capture("^(?<key>[a-z]+): (?<value>.*)$") | {(.key): .value}] | add // {}) as $h
  | ($parts[1:] | join("\n\n") | rtrimstr("\n") | split("\n") | last // "") as $last
  | ($h.exit // "" | tonumber? // null) as $rc
  | {started: $h.started, ended: $h.ended,
     started_at: (try ($h.started | fromdateiso8601) catch null),
     since: ($h.since // "none"), record: ($h.record // "none"), exit: $rc, last: $last,
     gate: (if $rc == 0 and $last == "GATE OPEN" then "open"
       elif $rc == 1 and $last == "GATE SHUT" then "shut"
       elif $rc == 3 and $last == "UNKNOWN" then "unknown"
       elif $rc == 4 and ($last | startswith("FIRST READING: ")) then "first"
       else "none" end)};

# complete: a reading the next one may be compared with, as the gate's judge takes a --since record:
# a first reading or an open one, its record on the issue.
def complete: (.missing | not) and (.gate == "first" or .gate == "open");

# readings($newest; $files; $texts): each reading from 1 to $newest as the issue holds it, from
# $files (each file's name on the issue to its slug) and $texts (each output file read back, by its
# reading's number). A reading whose output file, or the record that file names, is not on the
# issue is missing.
def readings($newest; $files; $texts):
  [range(1; $newest + 1) as $n
   | {number: $n, record_slug: $files[record_name($n)], output_slug: $files[output_name($n)]} as $on
   | $texts["\($n)"] as $text
   | if $text == null then
       $on + {missing: (if $on.record_slug == null then "not on the issue" else "its output is not on the issue" end)}
     else
       ($text | reading) as $r
       | $on + $r
         + (if $r.record != "none" and $files[$r.record] == null then {missing: "its record is not on the issue"} else {} end)
     end];

# pair($before): this reading's pair with $before, the reading before it (null for the first):
# clean only where the gate opened on --since $before and $before is complete; a gap where
# $before is missing and the gate opened, so this reading may begin a new interval; an old form
# where the gate shut; a first reading where it was given no --since.
def pair($before):
  if .missing then "missing"
  elif .gate == "shut" then "old form"
  elif .since == "none" then (if .gate == "first" then "first reading" else "UNKNOWN" end)
  elif $before != null and .since == record_name(.number - 1) then
    (if $before.missing then (if .gate == "open" then "gap" else "UNKNOWN" end)
     elif ($before | complete) and .gate == "open" then "clean"
     else "UNKNOWN" end)
  else "UNKNOWN" end;

# intervals($release): the readings in order, each with its pair and its place in the interval,
# and the interval the newest reading ends: it starts at the first reading at or after $release
# (seconds) of a run of clean pairs, and a missing reading, an UNKNOWN pair or an old form ends it.
def intervals($release):
  reduce .[] as $read ({rows: [], start: null, last: null, before: null};
    .before as $b
    | ($read + {pair: ($read | pair($b))}) as $r
    | if $r.pair == "clean" then
        if .start != null then .last = $r | .rows += [$r + {interval: "clean"}]
        elif $b.started_at >= $release then
          .start = $b | .last = $r
          | .rows[(.rows | length) - 1].interval = "starts here"
          | .rows += [$r + {interval: "clean"}]
        elif $r.started_at >= $release then .start = $r | .last = $r | .rows += [$r + {interval: "starts here"}]
        else .rows += [$r + {interval: "before the final release"}] end
      elif $r.pair == "first reading" or $r.pair == "gap" then
        .start = null | .last = null
        | .rows += [$r + {interval: (if $r.started_at >= $release then "not started" else "before the final release" end)}]
      else .start = null | .last = null | .rows += [$r + {interval: "restarts"}] end
    | .before = $r)
  | del(.before);

def span: "\(. / 86400 | floor) days \(. % 86400 / 3600 | floor) h";

def gate_text:
  if .missing and .exit == null then "unread"
  else ({open: "GATE OPEN", shut: "GATE SHUT", unknown: "UNKNOWN", first: "FIRST READING"}[.gate] // "no verdict")
    + " (exit \(.exit // "unread"))" end;

def compared_text:
  if .since == null then "unread"
  elif .since == "none" then "none"
  elif .since == record_name(.number - 1) then "reading \(.number - 1)"
  else "`\(.since)`" end;

def pair_text:
  if .pair == "missing" then "missing: \(.missing)"
  elif .pair == "gap" then "gap: reading \(.number - 1) is missing"
  else .pair end;

# chain($issue; $release_text; $newest; $files; $texts): the chain document and the verdict line
# legacy-subjects-chain.sh prints last.
def chain($issue; $release_text; $newest; $files; $texts):
  ($release_text | fromdateiso8601) as $release
  | (readings($newest; $files; $texts) | intervals($release)) as $w
  | ($w.rows | last) as $newest_row
  | (if $w.start == null then null else $w.last.started_at - $w.start.started_at end) as $clean
  | ($clean != null and $clean >= seven_days) as $seven
  | ([$w.rows[] | select(.interval == "restarts")] | last) as $restart
  | (if $w.start == null then "none"
     else "from reading \($w.start.number), started \($w.start.started), to reading \($w.last.number), started \($w.last.started): \($clean | span) clean" end) as $interval
  | def link($name; $slug): if $slug == null then empty else "[\($name)](dispatch://\($issue)/artifact/\($slug))" end;
  {seven: $seven,
   line: (if $seven then "SEVEN CLEAN DAYS: readings \($w.start.number) to \($w.last.number), \($clean | span) clean from \($w.start.started), at or after the final release \($release_text)"
     elif $w.start != null then "NOT YET: clean from reading \($w.start.number) (started \($w.start.started)) to reading \($w.last.number) (started \($w.last.started)), \($clean | span) of seven days"
     else "NOT YET: no clean interval at or after the final release \($release_text)"
       + (if $restart == null then "" else "; reading \($restart.number) restarted it (\($restart | pair_text))" end)
       + "; it starts at the next clean pair" end),
   markdown: ([
     "# Legacy-subject reading chain",
     "",
     "`legacy-subjects-chain.sh` (packages/envoy/scripts) rewrites this document after each reading, from the readings it reads back from this issue: each reading's record, `legacy-subjects-reading-<n>.json`, and the gate's complete output with its start and end times, `legacy-subjects-reading-<n>.txt`. A pair is clean only when `legacy-subjects-gate.sh`, given the earlier reading's record with `--since`, printed `GATE OPEN`, which it does only within its judge's `inactive_threshold` bound. A reading counted missing, an `UNKNOWN` pair and an old-form name each restart the clean interval, which starts only at a reading at or after the final producer release.",
     "",
     "- Final producer release: \($release_text)",
     "- Readings: \($newest), the newest started \($newest_row.started // "at an unread time")",
     "- Clean interval: \($interval)",
     "- Verdict: \(if $seven then "seven clean days" else "not yet seven clean days" end)",
     "",
     "| Reading | Started | Ended | Compared with | Gate | Pair | Interval | Files |",
     "| --- | --- | --- | --- | --- | --- | --- | --- |",
     ($w.rows[]
       | "| \(.number) | \(.started // "unread") | \(.ended // "unread") | \(compared_text) | \(gate_text) | \(pair_text) | \(.interval) | \([link("record"; .record_slug), link("output"; .output_slug)] | if length == 0 then "none" else join(", ") end) |")
   ] | join("\n") + "\n")};
