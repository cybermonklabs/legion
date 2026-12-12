# 1,440 lines with 100 minutes duplicated and the last 100 missing: 1,340 distinct minutes.
include "day"; [range(0; 1440) | if . >= 1340 then . - 100 else . end | line(.)]
