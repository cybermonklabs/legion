# 1,440 samples in which 100 minutes appear twice and the last 100 are missing: 1,340 minutes.
include "samples"; [range(0; 1440) | if . >= 1340 then . - 100 else . end | sample(.)]
