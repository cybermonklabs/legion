# A healthy ACME day whose lines also name project OTHER's three consumers: with the consumers named,
# the extra groups decide nothing; with none named, no one project can be chosen.
include "day"; day | map(.jsonPayload.consumers += {"legion-go-OTHER-dispatch": {prefixLagSeconds: 0, applied: 1}, "legion-go-OTHER-github": {prefixLagSeconds: 0, applied: 1}, "legion-go-OTHER-wake": {prefixLagSeconds: 0, applied: 1}})
