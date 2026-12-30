# login-dispatch-follower.sh

Tools: `go`, `git`, `python3`, `sha256sum`.

Cases: `dispatch-outage`.

`dispatch-outage` shows over eleven real minutes what a loss of Dispatch does to logins at the NATS hub.
It is the one case that runs as a script step and the one that writes a receipt.

The native `wave` and `distance` commands compare the checkout with an explicit baseline commit.
They start real broker processes and a real NATS server, create isolated PostgreSQL databases, and apply lists signed with accesswire's fixture keys.
They write no script-step receipts.
They also need `tar` and `patch`.

## Run the outage

Run it as a script step of [`daemon-go-job.sh`](daemon-go-job.md), which gives it a database of its own and collects its evidence:

```sh
scripts/e2e/daemon-go-job.sh --ref <commit> --no-nats \
  --env LEGION_FOLLOWER_CASE=dispatch-outage \
  --step 'script:scripts/e2e/login-dispatch-follower.sh' \
  --out <directory>
```

The step takes the case from `LEGION_FOLLOWER_CASE` and the database from `DATABASE_URL`.
Its evidence is under the step's `TMPDIR`, in a directory whose name begins with `login-dispatch-follower-evidence`.
By hand, `LEGION_TEST_PG_DSN` names the database and `--evidence-dir` the directory:

```sh
bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --short --evidence-dir <directory>
```

`--short` runs the same code in about a minute after the build, and never qualifies.
The case takes no baseline and none of the options of a load.

## Run a load

Run on the build service, not in the shared issue pod.
`LEGION_TEST_PG_DSN` must name an isolated loopback PostgreSQL server whose role can create databases.
Never use the sessions database.
The server must use `fsync=on`, `full_page_writes=on` and `synchronous_commit=on`.
The driver records these settings and the duration of 1,000 serial commits.
Give a full load 8 processors for PostgreSQL and 16 for the driver and the auth services.
At its peak the load uses about 4 of PostgreSQL's.
With 2 processors for PostgreSQL the candidate refuses thousands of sign-ins, and the run then says that the database is too small, not that the candidate is slow.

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

## The outage

One run decides two losses side by side, each with a database, a NATS server and two auth services of its own:

- With `list` away, only the source of the signed list stops.
  Questions about people are still answered.

- With `everything` away, all of Dispatch stops: it answers no question at all.

The two auth services of a loss run in the test's process, on one database and in one queue group of one real NATS server.
The clock of one is a minute ahead and that of the other a minute behind.
A service that is further off refuses the proof of a client whose clock is right, so that would test another thing.
Even a minute ahead, a service refuses a proof that was signed at the end of a second, so the clients sign in the first half of one.

The driver stands in for Dispatch.
It answers signed lists and questions about people.
Each service asks through the ordinary Dispatch client, which keeps the answers about people in the database, and follows the list with the production follower.
Both login stores read the applied list through production composition.
The driver itself answers what a token says and whom a platform token belongs to, so the case shows nothing about those two checks.
Every session's token is from before the outage and lasts 15 minutes, the default, because nobody gets a new one while all of Dispatch is away.
The hub ends the logins by itself: no part of the case closes one.
The setting that cuts a login as soon as its right is gone is off.

Six clients sign in:

- `private` is a session of a full member with a private project that names the person.

- `preparing` is a session of the same person with a project on its way to private.

- `limited` is a session of a limited member, whom Dispatch answers as `restricted`, with a public project that names the person.

- `public` is a session of the full member with a public project alone.

- `colleague` is a session with a public project alone, of a person for whom Dispatch has no row and whose address is on the Workspace domain.

- `platform` is a platform service.

The first three depend on the contact with Dispatch, and the last three do not.
What each may do is the same in both losses:

| Minute since the contact | `private`, `preparing`, `limited` | `public`, `colleague`, `platform` |
| --- | --- | --- |
| 1 to 9 | keep their logins, and sign in again | keep their logins, and sign in again |
| 10 and 11 | are off, and refused as `access_contact_lost` | keep their logins, and sign in again |

At each point a client signs in until both services have decided about it.
The decision's service and reason come from that service's own `broker_nats_callout_decisions_total`.

1. Everybody signs in while Dispatch answers.

2. The source of the signed list stops, or all of Dispatch does.

3. At minute one, the contact that both services export is older than 60 seconds, which is the condition of the alarm.

4. In each minute from one to nine, every login of the first wave stands, and everybody signs in again at both services.

5. By minute ten, the hub has ended every login of the first three.

6. In minutes ten and eleven, both services refuse the first three with `access_contact_lost`.
   The other three still have their logins of minute nine, and sign in again at both.

7. After minute eleven, Dispatch answers again, and nobody does anything else.
   The first three sign in at both services.

The minutes count from the stored contact, by the database's clock.
The stored contact is never newer than the last answer that the source gave, by the same clock.
In every minute, each service exports the stored contact as `broker_nats_access_list_contact_timestamp_seconds`.
The outage itself is measured by the test's own monotonic clock.

The judge holds each loss to all of these conditions.
It fails the case for each one that does not hold, for a moment that is missing or repeated, and for a source that was away for less than eleven minutes.
With the list away, each service must have had its questions about people answered, and with everything away, none of them.
A single refusal with `path_try_again` is a slow read of the database, so the client tries again and it counts for neither side.
A service that cannot tell what kind of member a person is gives the same reason at every try, so that client never signs in and the case fails.
A hub ends a login on a whole second, some seconds before the contact is ten minutes old.
So the judge takes an end after 595 seconds and up to 600 for the logins of minute nine.

The short form moves the stored contact back in the database instead of waiting.
The client's clock for the answers about people moves with it, so that no young answer hides the loss.
It keeps only the last 35 seconds before minute ten.
The logins of the wave were signed before the contact was moved, so it cannot show their end.
Its verdict has `qualifying` false, says why under `not_shown`, and writes no receipt.
The judge also fails a full run in which the stored contact was moved.

## Binding and limits of a load

The candidate configures the production source-key setting and the ordinary Dispatch project-access client.
Both login stores receive the applied-list reader through production composition.
The baseline has no source-key setting.
The driver reads changed-list retries from `broker_nats_callout_reads_total`, with `read="project_list",result="changed"`.
There is no candidate source-binding overlay or separate observation endpoint.
The distance preparation control alone patches statement preparation in its separate control binary.

Every summary of a load records `binding=production`, and one of the outage `binding=test-process`.
A smaller run remains non-qualifying even when every condition passes.

The source changes an unrelated project's visibility during every candidate and capacity-control wave.
This exercises real `BeginRead` and `Apply` concurrently with admission without intentionally removing the workload's rights.
A separate controlled race requires the changed list to be judged again and admitted on the same connection, one changed read and no refusal.
A no-update wave requires zero changed reads.

All sessions of a load act for one person, and that person's one kept answer serves all of them.
So the figures do not show what questions about many different people at once cost.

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
The candidate must refuse no sign-in in any measured round, whatever the reason.
Its ten rounds in the measured full-size run had none.
The baseline and the control may refuse, and their refusals are evidence only: the baseline ran first, against services that had just started, and refused some with `waiting_bound` and `path_try_again`.

The candidate's median last-in time must be at most 1.2 times the baseline's, separately for first and stored waves.
In each phase, the one-connection control must exceed that ratio and show the shortage of its path pool.
An unanswered path read shows it, and so do more `waiting_bound` refusals than the candidate has in the same phase.
Decisions that wait for the one connection can fill the auth service's waiting places before a path read runs out of time.
No other error counts, even when it makes the control's last-in time exceed the ratio.

## Distance

Only the distant broker's connections to its broker and login databases pass through the RTT relay.
The other broker remains undelayed.
The relay delays both directions and preserves stream order.
The driver records connection-open and open-connection `select 1` measurements separately.
It also measures `select 1` latency beside each wave.

The baseline and the candidate use path and hold pools of 64 on the distant process, so no difference between them comes from the number of connections.
The capacity control is the candidate with pools of eight and two there.
The near process keeps pools of eight and two.
The driver records these values.

Before the waves, the baseline and candidate each admit 12 new sessions five seconds apart, on the distant process alone.
Every session must succeed on its first or second try.
A candidate control removes preparation at connection-open and at startup.
At least one new session must then miss both tries.
This control changes no admission budget.

Distance keeps the candidate's ratio and the shortage that the control must show.
It does not hold the candidate to zero refusals.
At full size a database 50 ms away fills the distant process's waiting places on every side, so the baseline and the candidate both refuse thousands of first tries.
The candidate can have `waiting_bound` refusals of its own there, so the control must have more of them.
The distant candidate must also admit at least half the baseline's count, and the control must admit less than half of it.
The control has no condition on its last-in time, because the near process carries most of the wave.
The five-round, full-size comparison is required for qualification.

## Evidence and verdict

`events.jsonl` contains configuration, database settings, pool settings, token preparation, controls and every round.
For the outage it contains the configuration, the moments, every sign-in, every login that ended or stood, and what the source answered.
`summary.json` records the verdict, ratios, binding and failures.
The command returns nonzero when the driver fails, evidence is missing, or the evidence judge rejects a condition.
The judge is `scripts/e2e/lib/login-dispatch-judge.py`.
Its focused regression suite is:

```sh
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
```

The outage writes its receipt once the judge has read its evidence, whether it passed or failed.
Without evidence there is no receipt, and the script step has no result.

The evidence directory also retains the candidate commit, binary build information, generated driver sources and `driver.log`.
A load adds the baseline commit, the distance control patch where used and process logs for every completed round.
Fixture tokens and private keys stay in the test's temporary directories.
The command removes only its own scratch directory.
