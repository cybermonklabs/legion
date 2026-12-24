# In 60 spread samples the GitHub consumer is 900 s behind while the wake consumer's read times
# out: those samples do not count, but the GitHub age the daemon read still fails, and 60 spread
# uncounted samples break no other rule.
include "samples"; spread(60) as $at | day | to_entries | map(if (.key as $k | $at | index($k)) != null then .value | .consumers[1].waiting = 3000 | .consumers[1].oldestAgeSeconds = 900 | .consumers[2].unavailable = "read the consumer's info: context deadline exceeded" else .value end)
