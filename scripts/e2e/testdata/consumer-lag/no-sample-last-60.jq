# A state route that answers no sample for the last 60 minutes (an audit case).
include "samples"; day | to_entries | map(if .key >= 1380 then {at: .value.at, error: "legion state: context deadline exceeded"} else .value end)
