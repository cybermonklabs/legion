# The GitHub consumer applied one fact in minute 30 of each hour and none in every other minute.
include "day"; day | to_entries | map(.key as $n | .value | .jsonPayload.consumers["legion-go-ACME-github"].applied = (if $n % 60 == 30 then 1 else 0 end))
