# Five samples in a row from minute 700 the sampler could not read: the longest run allowed.
include "samples"; day | to_entries | map(if .key >= 700 and .key < 705 then {at: .value.at, error: "legion state: connection refused"} else .value end)
