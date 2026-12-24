# Read one report from $report and the corresponding Go events from inputs.
include "daemon-go-events";

def valid_detail:
  .disposition as $d |
  ((["allowed", "rejected", "unverified", "opt-in", "opt-in-skip"] | index($d)) != null) and
  (.test | type == "string" and length > 0) and
  (.package | type == "string" and length > 0) and (.reason | type == "string") and
  (if ($d == "opt-in" or $d == "opt-in-skip") then (.target | type == "string" and length > 0)
   else .target == null end);

def describe:
  if .disposition == "opt-in" then "NOT RUN BY CI \(.test) (opt-in target \(.target))"
  elif .disposition == "opt-in-skip" then "NOT RUN BY CI \(.test) (opt-in target \(.target)): \(.reason)"
  elif .disposition == "rejected" then "SKIP \(.test) packages=\(.package): \(.reason)"
  elif .disposition == "unverified" then "UNVERIFIED SKIP \(.test) packages=\(.package): \(.reason)"
  elif .disposition == "allowed" then "ALLOWED SKIP \(.test) packages=\(.package): \(.reason)"
  else error("malformed Envoy skip detail") end;

def project($missing_helper):
  if $missing_helper then
    . + {message: "NOT RUN \(.test) packages=\(.package): needs an image helper.", blocking: false}
  else . + {
    message: describe,
    blocking: (.disposition == "rejected" or .disposition == "unverified" or
      (.disposition == "opt-in-skip" and ($whole | not) and (.test | contains("/") | not)))
  } end;

$report[0] as $check |
if ($report | length) != 1 or (($check.status != 0 and $check.status != 1) or ($check.tests | type) != "array")
then error("no database skip verdict for Envoy step")
elif any($check.tests[]; valid_detail | not) then error("malformed Envoy skip detail")
else
  ([$check.tests[] | select(.disposition != "opt-in") | [.package, .test]]) as $reported |
  [classify_go_events(inputs) |
    select((.event | type) == "object" and .event.Action == "skip" and (.event.Test | type) == "string") |
    {id: [.event.Package, .event.Test], missing_helper}
  ] as $skips |
  if $reported != [$skips[].id] then error("no Envoy skip detail matching the Go log")
  else $check | .tests |= (reduce .[] as $row ({index: 0, rows: []};
    ($row.disposition != "opt-in") as $is_skip |
    ($is_skip and $skips[.index].missing_helper) as $missing_helper |
    .rows += [$row | project($missing_helper)] |
    if $is_skip then .index += 1 else . end
  ) | .rows) end
end
