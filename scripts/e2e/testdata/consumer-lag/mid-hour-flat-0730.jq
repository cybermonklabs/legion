# A window from 00:30, so its hours run from half past. The GitHub consumer's lastHandledAt stays
# at one value from 07:30 to 08:30, the whole hour 7 of the window.
include "samples"; [range(0; 1470) | sample(.)] | map(.startedAt = "2026-01-01T00:30:00Z") | to_entries |
  map(.key as $n | .value | if $n >= 450 and $n < 510 then .consumers[1].lastHandledAt = handled(449) else . end)
