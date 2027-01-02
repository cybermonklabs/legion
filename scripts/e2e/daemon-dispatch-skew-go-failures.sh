#!/usr/bin/env bash
set -euo pipefail

usage() { echo "usage: $0 --status <exit status|UNKNOWN> --package <import path> <script-log> <events>" >&2; exit 2; }
status='' package=''
while (($#)); do
  case $1 in
    --status | --package)
      (($# >= 2)) || usage
      if [[ $1 == --status ]]; then status=$2; else package=$2; fi
      shift 2 ;;
    -*) usage ;;
    *) break ;;
  esac
done
[[ $# == 2 && ($status =~ ^[0-9]+$ || $status == UNKNOWN) && $package =~ ^[^[:space:]]+$ ]] || usage
log=$1 events=$2

read -r -d '' program <<'JQ' || true
  def summary_line: ("FAIL\t" + .Package) as $summary | (.Output // "") as $output
    | ($output | startswith($summary)) and ($output[($summary | length):] | test("^([ \t\n]|$)"));
  [splits("\n") | fromjson? | select(type == "object")] as $events
  | ($events | map(select(.Test == null and .Package != null and (.Action == "pass" or .Action == "fail" or .Action == "skip"))
      | {key: .Package, value: .Action}) | from_entries) as $terminal
  | ($events | any(.Test == null and .Package == $package and .Action == "output" and summary_line)) as $tested_summary
  | (($events | map(select(.Test == null and .Package != null and .Action == "fail") | .Package))
      + (if $status != "0" and $terminal[$package] == null and $tested_summary then [$package] else [] end)
      | unique) as $packages
  | ($events | map(select(.Action == "build-fail") | .ImportPath // "") | unique) as $builds
  | def failed_build($name):
      ($events | map(select(.Action == "fail" and .Test == null and .Package == $name)) | .[0] // {}).FailedBuild;
    if $part == "tested" then
      "\(if ($packages | index($package)) != null then "failed" else ($terminal[$package] // "none") end) \($packages + $builds | length)"
    elif $part == "summary" then
      ($packages[] | "FAILED package \(.)\(if failed_build(.) then ", at the build of \(failed_build(.))" else "" end)"),
      ($builds[] | "FAILED build of \(.)")
    else
      ($packages[] as $name
        | "=== package \($name) failed\(if failed_build($name) then ", at the build of \(failed_build($name))" else "" end)",
          ($events[] | select(.Action == "output" and .Test == null and .Package == $name) | .Output | rtrimstr("\n")),
          "=== end of package \($name)"),
      ($builds[] as $build
        | "=== build of \($build) failed",
          ($events[] | select(.Action == "build-output" and (.ImportPath // "") == $build) | .Output | rtrimstr("\n")),
          "=== end of build of \($build)")
    end
JQ

tested=none failed=0
awk '/^RESULT /' "$log"
if [[ -e $events ]]; then
  found=$(jq -Rrs --arg part tested --arg status "$status" --arg package "$package" "$program" "$events")
  tested=${found% *} failed=${found##* }
  [[ $failed == 0 ]] || jq -Rrs --arg part summary --arg status "$status" --arg package "$package" "$program" "$events"
fi
if [[ $status != 0 && $tested != failed ]]; then
  line=$(PACKAGE=$package awk '
    BEGIN {package = ENVIRON["PACKAGE"]}
    /^FAIL\t[^ \t]+( \[(setup|build) failed\]|\t[0-9.]+s)$/ {
      split($0, field, /[ \t]/)
      if (field[2] == package) {print; exit}
    }
  ' "$log")
  if [[ -n $line ]]; then
    printf '%s\n' "$line"
  elif [[ $tested == none ]]; then
    printf 'FAILED package %s: exit %s, no terminal event\n' "$package" "$status"
  else
    printf 'FAILED package %s: exit %s, terminal event %s\n' "$package" "$status" "$tested"
  fi
fi
{
  if [[ $failed != 0 ]]; then jq -Rrs --arg part blocks --arg status "$status" --arg package "$package" "$program" "$events"; fi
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
