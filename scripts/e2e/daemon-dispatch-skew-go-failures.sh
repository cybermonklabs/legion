#!/usr/bin/env bash
set -euo pipefail

[[ $# == 2 ]] || { echo "usage: $0 <script-log> <go-test.json>" >&2; exit 2; }
log=$1 events=$2

# The output block of each failed test and each RESULT line, as daemon-dispatch-skew.sh writes them.
awk '/^=== output of failed / {on = 1} on || /^RESULT / {print} /^=== end of / {on = 0}' "$log"
[[ -e $events ]] || exit 0
# Each failed build and each failed package in go test's -json events. A package fails with no failed
# test at "[setup failed]" (go could not load it), "[build failed]", and a test binary that exits
# nonzero with no "--- FAIL" ("FAIL <package>"); go writes build errors as build-output events, which
# carry the import path of the package whose build failed, not the package under test. A package
# counts as failed by its fail event, or by a package-level "FAIL\t" output line when the stream
# stopped before that event.
jq -Rrs '
  [splits("\n") | fromjson? | select(type == "object")] as $events
  | ($events | map(select(.Action == "build-fail") | .ImportPath // "") | unique) as $builds
  | ($events | map(select(.Test == null and .Package != null and (.Action == "fail"
      or (.Action == "output" and ((.Output // "") | startswith("FAIL\t")))))) | map(.Package) | unique) as $packages
  | ($builds[] as $build
      | "=== build of \($build) failed",
        ($events[] | select(.Action == "build-output" and (.ImportPath // "") == $build) | .Output | rtrimstr("\n")),
        "=== end of build of \($build)"),
    ($packages[] as $package
      | ($events | map(select(.Action == "fail" and .Test == null and .Package == $package)) | .[0]) as $failed
      | "=== package \($package) failed\(if ($failed // {}).FailedBuild then ", at the build of \($failed.FailedBuild)" else "" end)",
        ($events[] | select(.Action == "output" and .Test == null and .Package == $package) | .Output | rtrimstr("\n")),
        "=== end of package \($package)")
' "$events"
