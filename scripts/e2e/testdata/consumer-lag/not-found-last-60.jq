# The GitHub consumer not found for the last 60 minutes (an audit case: the run rule fails it too).
include "samples"; day | to_entries | map(if .key >= 1380 then .value | .consumers[1].unavailable = not_found(10014; "consumer") else .value end)
