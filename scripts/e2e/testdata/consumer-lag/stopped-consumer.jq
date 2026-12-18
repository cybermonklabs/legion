# The GitHub consumer stops fetching for 40 minutes from minute 300, less than one whole hour: waiting
# rises from 0 to 3,000 while its oldest message ages past 300 s, and its lastHandledAt stays at the
# message it handled in minute 299. It handles again from minute 340, inside the same hour. Its minute
# lines would still read prefixLagSeconds 0, since nothing is delivered: only JetStream's view sees it.
include "samples"; day | to_entries | map(
  .key as $n | .value |
  if $n >= 300 and $n < 340 then
    .consumers[1].waiting = ([3000, ($n - 300 + 1) * 100] | min) | .consumers[1].oldestAgeSeconds = ($n - 300) * 60 + 30 |
    .consumers[1].lastHandledAt = handled(299)
  else . end)
