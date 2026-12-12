# The GitHub consumer not found for the last 60 minutes, its lastHandledAt frozen from minute 1380
# (an audit case: the run rule and the hour rule fail it too, since the last 60 minutes are the
# window's last hour).
include "samples"; day | to_entries | map(if .key >= 1380 then .value | .consumers[1].unavailable = not_found(10014; "consumer") | .consumers[1].lastHandledAt = handled(1379) else .value end)
