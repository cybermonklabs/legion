# The GitHub consumer is gone from the ten lines of minutes 500 to 509; the rest of that hour still
# applies GitHub facts.
include "day"; day | to_entries | map(.key as $n | .value | if $n >= 500 and $n < 510 then del(.jsonPayload.consumers["legion-go-ACME-github"]) else . end)
