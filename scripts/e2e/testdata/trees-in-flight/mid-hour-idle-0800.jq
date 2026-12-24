# The same window from 00:30, with the GitHub consumer applying nothing from 08:00 to 09:00: a whole
# clock hour, but across the window's hours 7 and 8, so the applied-hour rule passes it.
include "day"; [range(30; 1470) | line(.)] | to_entries |
  map(.key as $n | .value | if $n >= 450 and $n < 510 then .jsonPayload.consumers["legion-go-ACME-github"].applied = 0 else . end)
