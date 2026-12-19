# daemon-wait-lost-ready-3.sh

This issue-pod entry selects only `^TestR1LostReadyEpisodesLive$` and sets `LEGION_E2E_R1_EPISODES_ISSUE_POD=1`.
It is an `elsewhere` entry, not a hosted row.
Eight real 50-minute outages and two-minute reporter-only recoveries require at least 416 minutes with one uninterrupted third claim.
GitHub Actions' six-hour job ceiling cannot contain that timeline.

Use an isolated final-head checkout under `TMPDIR` with the [shared rig inputs](lib/daemon-wait-row.md).
Run alone with nothing else compiling and pinned Oh My Pi, head plugins, the pinned listener/grants and loopback test PostgreSQL.
The scripted model needs no gateway key.

```sh
GOGC=20 GOMAXPROCS=2 LIVE_RIG_TEST_TIMEOUT=9h \
  DAEMON_WAIT_EVIDENCE_DIR="$EVIDENCE_DIR/real-time" \
  bash scripts/e2e/daemon-wait-lost-ready-3.sh

GOGC=20 GOMAXPROCS=2 LIVE_RIG_TEST_TIMEOUT=2h \
  DAEMON_WAIT_EVIDENCE_DIR="$EVIDENCE_DIR/control" \
  bash scripts/e2e/daemon-wait-lost-ready-3.sh --control
```

The positive uses lease mode `full` and a 9h driver guard by default.
`--control` stages only `count-inside-episodes`, selects lease mode `control` and defaults to a 2h guard.
That mutant must stop and charge the original process during the confirmed second outage.
A generic failed run is not this result.

`--smoke` and `--control-smoke` retain all eight cycles with short test-only intervals and a 30m driver guard.
They never shorten production lease, contact or detector timers and are not real-time proof.
Unknown arguments exit 2.
The entry also accepts `DAEMON_WAIT_LOST_READY_3_EVIDENCE_DIR` before the common evidence fallback.

Start each full invocation as a tracked finite asynchronous job with the tool deadline disabled.
Use the host's completion mechanism, not a sleep/poll or keepalive loop.
Keep the parent claim observable through that host's background-work report until the job completes.
Retain actual exit status, original PIDs/start ticks/session/generation, all eight episode boundaries, proxy attempts, charge logs and the mutation manifest.
Parse the final bundle with the [daemon-wait reader](lib/daemon-wait-reading.md) at the same source head.
