# The GitHub consumer stops fetching at minute 300: waiting rises from 0 to 3,000 while its oldest
# message ages past 300 s. Its minute lines would still read prefixLagSeconds 0, since nothing is
# delivered: only JetStream's view sees it.
include "samples"; day | map(
  (((.at | fromdateiso8601) - 1767225630) / 60) as $n |
  if $n >= 300 then .consumers[1].waiting = ([3000, ($n - 300) * 10] | min) | .consumers[1].oldestAgeSeconds = ($n - 300) * 60 else . end)
