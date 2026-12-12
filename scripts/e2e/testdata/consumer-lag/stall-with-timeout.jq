# For 60 minutes the GitHub consumer is 900 s behind while the wake consumer's read times out:
# those samples do not count toward coverage, but the GitHub age the daemon read still fails.
include "samples"; day | to_entries | map(if .key >= 600 and .key < 660 then .value | .consumers[1].waiting = 3000 | .consumers[1].oldestAgeSeconds = 900 | .consumers[2].unavailable = "consumer info: context deadline exceeded" else .value end)
