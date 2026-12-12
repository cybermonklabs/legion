# One sample of scripts/e2e/consumer-lag-sample.sh, 30 s into minute $i of 2026-01-01 (UTC): project
# ACME's daemon booted at the day's start, its third boot, and its three consumers are caught up.
def sample($i): {
  at: (1767225600 + $i * 60 + 30 | strftime("%Y-%m-%dT%H:%M:%SZ")),
  project: "ACME",
  startedAt: "2026-01-01T00:00:00Z",
  boots: 3,
  consumers: [
    {name: "legion-go-ACME-dispatch", waiting: 0, oldestAgeSeconds: null, stalled: false, unavailable: null},
    {name: "legion-go-ACME-github", waiting: 0, oldestAgeSeconds: null, stalled: false, unavailable: null},
    {name: "legion-go-ACME-wake", waiting: 0, oldestAgeSeconds: null, stalled: false, unavailable: null}
  ]
};

# Every sample of that day, oldest first.
def day: [range(0; 1440) | sample(.)];

# The day with its first $n samples made samples that do not count, in turn: the GitHub consumer
# reads unavailable, its oldestAgeSeconds is null while 5 messages wait, or the sampler could not
# read the state at all.
def uncounted($n): day | to_entries | map(
  if .key >= $n then .value
  elif .key % 3 == 0 then .value | .consumers[1].unavailable = "consumer info: context deadline exceeded"
  elif .key % 3 == 1 then .value | .consumers[1].waiting = 5 | .consumers[1].oldestAgeSeconds = null
  else {at: .value.at, error: "legion state: connection refused"} end);
