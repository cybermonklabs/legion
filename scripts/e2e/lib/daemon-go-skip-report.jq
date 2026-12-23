# Read one report from $report and the corresponding Go events from inputs.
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

$report[0] as $check |
if ($report | length) != 1 or (($check.status != 0 and $check.status != 1) or ($check.tests | type) != "array")
then error("no database skip verdict for Envoy step")
elif any($check.tests[]; valid_detail | not) then error("malformed Envoy skip detail")
else
  ([$check.tests[] | select(.disposition != "opt-in") | [.package, .test]] | sort) as $reported |
  ([inputs | select(type == "object" and .Action == "skip" and (.Test | type == "string")) | [.Package, .Test]] | sort) as $observed |
  if $reported != $observed then error("no Envoy skip detail matching the Go log")
  else $check | .tests |= map(. + {
    message: describe,
    blocking: (.disposition == "rejected" or .disposition == "unverified" or
      (.disposition == "opt-in-skip" and ($whole | not) and (.test | contains("/") | not)))
  }) end
end
