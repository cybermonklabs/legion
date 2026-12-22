# The daemon's minute line of minute $i of 2026-01-01 (UTC), as `gcloud logging read --format=json`
# prints it, from a daemon of revision `fixture` whose consumers keep up: two trees overlap, no
# exclusive operation waits or commits (exclusiveByType is {}), no message is behind, and each
# consumer applied one fact. The line's msg is the one c-production's query filters on
# (jsonPayload.msg).
def line($i): {jsonPayload: {
  msg: "trees: facts in flight over the last minute",
  minute: (1767225600 + $i * 60 | strftime("%Y-%m-%dT%H:%M:%SZ")),
  revision: "fixture",
  peak: 2,
  exclusiveWaits: 0,
  exclusiveWaitMaxSeconds: 0,
  exclusiveWaitingOldestSeconds: 0,
  exclusiveByType: {},
  consumers: {
    "legion-go-ACME-dispatch": {prefixLagSeconds: 0, applied: 1},
    "legion-go-ACME-github": {prefixLagSeconds: 0, applied: 1},
    "legion-go-ACME-wake": {prefixLagSeconds: 0, applied: 1}
  }
}};

# Every minute line of that day, oldest first.
def day: [range(0; 1440) | line(.)];
