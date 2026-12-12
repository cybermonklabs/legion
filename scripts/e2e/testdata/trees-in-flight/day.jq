# The daemon's minute line of minute $i of 2026-01-01 (UTC), as `gcloud logging read --format=json`
# prints it, from a daemon of revision `fixture` whose GitHub consumer keeps up: two trees overlap,
# no exclusive operation waits and no message is behind.
def line($i): {jsonPayload: {
  message: "trees: facts in flight over the last minute",
  minute: (1767225600 + $i * 60 | strftime("%Y-%m-%dT%H:%M:%SZ")),
  revision: "fixture",
  peak: 2,
  exclusiveWaits: 0,
  exclusiveWaitMaxSeconds: 0,
  exclusiveWaitingOldestSeconds: 0,
  consumers: {"legion-go-ACME-github": {prefixLagSeconds: 0}}
}};

# Every minute line of that day, oldest first.
def day: [range(0; 1440) | line(.)];
