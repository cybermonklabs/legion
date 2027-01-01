#!/usr/bin/env bash
set -euo pipefail

[[ $# == 2 ]] || { echo "usage: $0 <script-log> <go-test.json>" >&2; exit 2; }
log=$1 events=$2

# Each failed package and each failed build in go test's -json events. A package fails with no failed
# test at "[setup failed]" (go could not load it), "[build failed]", and a test binary that exits
# nonzero with no "--- FAIL" ("FAIL <package> <time>"). A package counts as failed by its fail event,
# or, when the stream holds no terminal event of the package, by go's summary line "FAIL\t<package>"
# in its output. go writes build errors as build-output events, which carry the import path of the
# package whose build failed. $part "summary" prints one line for each; "blocks" prints each with
# go's output.
read -r -d '' program <<'JQ' || true
  # go's package summary line: "FAIL", a tab, the package, then a space, a tab or the end of the line.
  def summary_line: ("FAIL\t" + .Package) as $summary | (.Output // "") as $output
    | ($output | startswith($summary)) and ($output[($summary | length):] | test("^([ \t\n]|$)"));
  [splits("\n") | fromjson? | select(type == "object")] as $events
  | ($events | map(select(.Test == null and .Package != null and (.Action == "pass" or .Action == "fail" or .Action == "skip"))
      | {key: .Package, value: .Action}) | from_entries) as $terminal
  | ($events | map(select(.Test == null and .Package != null
      and (.Action == "fail" or ($terminal[.Package] == null and .Action == "output" and summary_line))))
      | map(.Package) | unique) as $packages
  | ($events | map(select(.Action == "build-fail") | .ImportPath // "") | unique) as $builds
  | def failed_build($package):
      ($events | map(select(.Action == "fail" and .Test == null and .Package == $package)) | .[0] // {}).FailedBuild;
    if $part == "accounted" then
      (($terminal | keys) + $packages | unique)[]
    elif $part == "summary" then
      ($packages[] | "FAILED package \(.)\(if failed_build(.) then ", at the build of \(failed_build(.))" else "" end)"),
      ($builds[] | "FAILED build of \(.)")
    else
      ($packages[] as $package
        | "=== package \($package) failed\(if failed_build($package) then ", at the build of \(failed_build($package))" else "" end)",
          ($events[] | select(.Action == "output" and .Test == null and .Package == $package) | .Output | rtrimstr("\n")),
          "=== end of package \($package)"),
      ($builds[] as $build
        | "=== build of \($build) failed",
          ($events[] | select(.Action == "build-output" and (.ImportPath // "") == $build) | .Output | rtrimstr("\n")),
          "=== end of build of \($build)")
    end
JQ

# First one line for each failure: each RESULT line of daemon-dispatch-skew.sh's log, then each failed
# package and build in the events. Then, unless the log says "go test exited 0", each of go's package
# summary lines in the log, which the skew script copies there from go's package output as text, for a
# package that the events do not account for: one with no terminal event and no failure in them, as
# when there is no events file, or the stream stopped early or lost its JSON. Only go's own formats
# count: "FAIL\t<package> [setup failed]", "FAIL\t<package> [build failed]" and
# "FAIL\t<package>\t<seconds>s". Each package gets one line.
accounted=''
awk '/^RESULT /' "$log"
if [[ -e $events ]]; then
  accounted=$(jq -Rrs --arg part accounted "$program" "$events")
  jq -Rrs --arg part summary "$program" "$events"
fi
# The skew script writes "go test exited <status>" after go test ends, so its last such line is go's.
go_status=$(awk '/^go test exited [0-9]+$/ {status = $4} END {print status}' "$log")
if [[ $go_status != 0 ]]; then
  ACCOUNTED=$accounted awk '
    BEGIN {n = split(ENVIRON["ACCOUNTED"], list, "\n"); for (i = 1; i <= n; i++) seen[list[i]] = 1}
    /^FAIL\t[^ \t]+( \[(setup|build) failed\]|\t[0-9.]+s)$/ {
      split($0, field, /[ \t]/)
      if (!(field[2] in seen)) {print; seen[field[2]] = 1}
    }
  ' "$log"
fi
# Then each failure's block: each failed package and build from the events, and each failed test's
# block from the log, "=== output of failed <test>" to "=== end of <test>". Each block keeps the first
# and the last 30 lines of its body, and says how many lines it left out between them.
{
  if [[ -e $events ]]; then jq -Rrs --arg part blocks "$program" "$events"; fi
  awk '/^=== output of failed / {on = 1} on {print} /^=== end of / {on = 0}' "$log"
} | awk -v keep=30 '
  /^=== (output of failed|package|build of) / {on = 1; n = 0; print; next}
  on && /^=== end of / {
    first = n > 2 * keep ? n - keep + 1 : keep + 1
    if (n > 2 * keep) print "… " n - 2 * keep " lines left out"
    for (i = first; i <= n; i++) print ring[i % keep]
    on = 0; print; next
  }
  on {n++; if (n <= keep) print; else ring[n % keep] = $0; next}
  {print}
'
