# The 60 spread uncounted samples of uncounted-60, and the sample of minute 1000 half-written:
# 1,379 counted minutes, so the minute-rule FAIL says that an unparsed line may fill one.
include "samples"; uncounted(60) | .[1000] |= (tojson | .[0:80])
