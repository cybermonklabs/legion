# login-dispatch-follower.sh

Tools: `go`, `git`, `python3`, `patch`, `tar`, `sha256sum`.

The native `wave` and `distance` commands compare the checkout with an explicit baseline commit.
They start real broker processes and a real NATS server, create isolated PostgreSQL databases, and apply lists signed with accesswire's fixture keys.
They write no script-step receipts.

## Run

Run on the build service, not in the shared issue pod.
`LEGION_TEST_PG_DSN` must name an isolated loopback PostgreSQL server whose role can create databases.
Never use the sessions database.
The server must use `fsync=on`, `full_page_writes=on` and `synchronous_commit=on`.
The driver records these settings and the duration of 1,000 serial commits.

```sh
bash scripts/e2e/login-dispatch-follower.sh \
  --case wave \
  --baseline <40-character-commit> \
  --evidence-dir /work/follower-evidence
```

Use `--case distance` for the distant-database comparison.
`--sessions` defaults to 21,700 and `--rounds` defaults to five.
A smaller run tests the driver but cannot qualify the sign-in workload.
Distance requires at least 12 sessions.
`--rtt-ms` defaults to 50 and refuses a smaller value.
Use the longer production RTT when measured.
`--compile-only` builds both brokers and the driver without reporting a load result.
The evidence directory must not contain an earlier `events.jsonl`.

## Binding and limits

The candidate configures the production source-key setting and the ordinary Dispatch project-access client.
Both login stores receive the applied-list reader through production composition.
The baseline has no source-key setting.
The driver reads changed-list retries from `broker_nats_callout_reads_total`, with `read="project_list",result="changed"`.
There is no candidate source-binding overlay or separate observation endpoint.
The distance preparation control alone patches statement preparation in its separate control binary.

Every summary records `binding=production`.
A smaller run remains non-qualifying even when every condition passes.
The eleven-minute `dispatch-outage` script-step case is not implemented by this command.

The source changes an unrelated project's visibility during every candidate and capacity-control wave.
This exercises real `BeginRead` and `Apply` concurrently with admission without intentionally removing the workload's rights.
A separate controlled race requires the changed list to be judged again and admitted on the same connection, one changed read and no refusal.
A no-update wave requires zero changed reads.

## Wave

Each round admits every session on three separate fixtures:

- The baseline broker uses its ordinary legacy grant.

- The candidate uses native grants, held lists and the signed-list binding.

- The capacity control uses the candidate with one path-pool connection per process.

Every side runs a first-path wave and a stored-path wave.
The first wave removes fixture path and held-list rows before timing starts.
Each wave starts all sessions together and retries failed connections with the preserved two-to-three-second delay.
At most 512 TCP connections wait for the server's initial `INFO` at once, equally for every arm.
The dialer releases that slot before proof creation or `CONNECT`, so it does not limit concurrent sign-in requests.
Waiting for a dial slot remains part of the timed wave.
The driver retains the time of each successful admission, its median, p99 and last-in time.
It also records Apply completion, client errors, process refusal reasons, dropped requests and unanswered path reads.
Each round also records the network namespace's `ListenOverflows`, `ListenDrops` and `RetransSegs` deltas, and one client error per cause.
The resources record includes the kernel's `somaxconn` limit.
A round with a positive listen-drop or overflow delta is `not_measured`, not a pass or failure of the auth service.
The judge retains that round's evidence but compares no phase with an unmeasured round.
Missing or malformed counters fail the evidence check.
An unmeasured round makes the command exit nonzero and prevents qualification; it is never silently replaced.
All sessions must eventually be admitted.

The candidate's median last-in time must be at most 1.2 times the baseline's, separately for first and stored waves.
In each phase, the one-connection control must exceed that ratio and show the shortage of its path pool.
An unanswered path read shows it, and so do more `waiting_bound` refusals than the candidate has in the same phase.
Decisions that wait for the one connection can fill the auth service's waiting places before a path read runs out of time.
The candidate can have `waiting_bound` refusals of its own at full size, so the control must have more of them.
No other error counts, even when it makes the control's last-in time exceed the ratio.

## Distance

Only the distant broker's connections to its broker and login databases pass through the RTT relay.
The other broker remains undelayed.
The relay delays both directions and preserves stream order.
The driver records connection-open and open-connection `select 1` measurements separately.
It also measures `select 1` latency beside each wave.

The candidate uses path and hold pools of 64 on the distant process.
The capacity control uses pools of eight and two there.
The near process keeps pools of eight and two.
The driver records these values.

Before the waves, the baseline and candidate each admit 12 new sessions five seconds apart, on the distant process alone.
Every session must succeed on its first or second try.
A candidate control removes preparation at connection-open and at startup.
At least one new session must then miss both tries.
This control changes no admission budget.

Distance keeps the wave ratio and capacity conditions.
The distant candidate must also admit at least half the baseline's count.
The five-round, full-size comparison is required for qualification.

## Evidence and verdict

`events.jsonl` contains configuration, database settings, pool settings, token preparation, controls and every round.
`summary.json` records the verdict, ratios, binding and failures.
The command returns nonzero when the driver fails, evidence is missing, or the evidence judge rejects a condition.
The judge is `scripts/e2e/lib/login-dispatch-judge.py`.
Its focused regression suite is:

```sh
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
```

The evidence directory also retains candidate and baseline commits, binary build information, generated driver sources, the distance control patch where used, `driver.log` and process logs for every completed round.
Fixture tokens and private keys stay in the test's temporary directories.
The command removes only its own scratch directory.
