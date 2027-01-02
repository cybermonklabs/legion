#!/usr/bin/env bash
set -euo pipefail

usage='usage: go-test-report.sh <exit status of the run> <test2json events>...'
status=${1:?$usage}
shift
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
[ -n "${XML_OUTPUT_FILE:-}" ] || exit 0

report=$(mktemp "$XML_OUTPUT_FILE.XXXXXX")
trap 'rm -f -- "$report"' EXIT
jq -nRr --argjson status "$status" '
  def xml:
    explode
    | map(if (. < 32 and . != 9 and . != 10 and . != 13) or . == 65534 or . == 65535 then 65533 else . end)
    | implode | @html;

  def outcome:
    if .result == "pass" then ""
    elif .result == "skip" then "<skipped message=\"Skipped\">\(.output | xml)</skipped>"
    elif .result == "fail" then "<failure message=\"Failed\">\(.output | xml)</failure>"
    else "<error message=\"The test started and did not end\">\(.output | xml)</error>" end;

  [inputs | fromjson? | objects | select(.Test != null)]
  | group_by([.Package, .Test])
  | map(
      map(select(.Action | IN("pass", "fail", "skip"))) as $ends
      | {id: [.[0].Package, .[0].Test],
          result: (if any($ends[]; .Action == "fail") then "fail"
            elif (map(select(.Action == "run")) | length) > ($ends | length) then null
            elif any($ends[]; .Action == "skip") then "skip"
            else $ends | last | .Action end),
          elapsed: ($ends | map(.Elapsed // 0) | max // 0),
          output: (map(select(.Action == "output").Output) | add // "")})
  | if length == 0 or ($status != 0 and all(.[]; .result | IN("pass", "skip"))) then empty
    else
      "<testsuites>",
      (group_by([.id[0], (.id[1] | split("/")[0])])[]
       | "\t<testsuite errors=\"\(map(select(.result == null)) | length)\" failures=\"\(map(select(.result == "fail")) | length)\" skipped=\"\(map(select(.result == "skip")) | length)\" tests=\"\(length)\" time=\"\(map(.elapsed) | max)\" name=\"\("\(.[0].id[0]).\(.[0].id[1] | split("/")[0])" | xml)\">",
         (.[] | "\t\t<testcase classname=\"\(.id[0] | split("/")[-1] | xml)\" name=\"\(.id[1] | xml)\" time=\"\(.elapsed)\">\(outcome)</testcase>"),
         "\t</testsuite>"),
      "</testsuites>"
    end
' "$@" > "$report"
[ ! -s "$report" ] || mv -- "$report" "$XML_OUTPUT_FILE"
