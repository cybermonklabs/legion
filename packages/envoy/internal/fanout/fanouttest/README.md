# Fan-out pace harness

The harness runs one fan-out replica that owns all eight slices against three `nats-server` processes, and gives it the mail of 23 December 2026.
It has two forms, which use the same program (`cmd/pace`), servers' part, loader and judge: `pace:pace_test` runs all of it on one machine with Docker, and `pace run` runs it on [several machines](#on-several-machines).
`pace:pace_test` runs the replica in a container with 2 CPUs and 8 GiB.
Without arguments it is a smoke: the day's first minute, with every copy stored once.
`-full-measurement -arrangement=<name>` runs and judges one of the measured loads below, at a commit that carries `pace/full-run-timeout.patch`.
Such a run also takes `-job-ends=<time>`, the earliest time at which its Job may be ended. No load starts that could last longer than that or than the test's own limit.
`-short-play=<time>` cuts the window and the time before it to that length. Such a play shows that a run with the same other arguments starts and that its record can be read. It ends as `short play` and the test fails, so it is never a pass, and its summary and `result.json` hold no time of a copy.

## Loads

`Arrangements` in `arrangement.go` holds each load.

| Name | Window of the day | Sets | Fault's events | Pace | Judged by |
| --- | --- | --- | --- | --- | --- |
| `busiest-15m` | 03:30:00, 15 min | 10 | left out | the day's | 290 messages/s read; copies within 2 s |
| `busiest-2m` | 06:12:00, 2 min | 16 | left out | the day's | 700 messages/s read; copies within 2 s |
| `burst` | 23:19:15, 2 min | 10 | kept | the day's | reads within 2 s; copies within 2 s to sessions outside the fault |
| `burst-2306` | 23:06:00, 2 min | 10 | kept | the day's | as `burst` |
| `one-session` | 23:06:00, 2 min, its busiest session alone | 1 | kept | the day's | reported only |
| `one-session-fast` | as `one-session` | 1 | kept | as fast as it can | reported only |
| `day` | the whole day | 1 | kept | as fast as it can | 290 messages/s read; ten times the day's copies/s |

- A set is the whole window once more, beside the others. Session `s` is `s-0` in the first set and `s-1` in the second. The token of each subject and topic that says whose mail it is takes the set's number too, so a set's mail reaches only its own sessions.
- A load at the day's pace starts two minutes before its window, with the same sets and pace. Those two minutes are not judged. Before them the loader writes the lists that are in force, and the writer is told when each session got its newest copy.
- The loader waits for no answer of the log before it sends the next message of such a load.
- In every measured load but the `day`, each `Nats-Expected-*` header except the stream's keeps its name and has an empty value, which the log reads as no condition. With a condition, the log refuses a message whose forerunner on the subject it is still storing, and a loader that does not wait sends such messages. `TestTheLogRefusesAConditionOnAMessageThatItIsStillStoring` shows both.
- The `day` is in the log before the replica starts.
- A fault's event is a message whose subject starts with `notifications.dispatch.` and ends with `.check.state_changed`.

## Judging

`Judge` reads each stored copy from `ENVOY_MAILBOXES` and compares it with the sessions that the listener had for its message on the day.
Every load is judged by this: each copy is stored once and in order.
A copy that comes more than 5 minutes after the window's last message is missing. For the `day` it is one that comes more than 8,640 seconds after its slice had its first message.

- "Within 2 s" runs from when the log stored the message to when the mailbox stored the copy, or to when the slice has the message. It holds for 99% of a slice's copies or reads.
- A copy is left out of the 2 s when its session got no mail on the day in the two minutes before the message. Mail that the load leaves out does not count. The copies behind such a copy are judged. `-judge-quiet` leaves none out.
- The summary also counts, for information, the judged copies that stood behind one which the program itself held as quiet, and the slices over 1% without them. It counts them by when the log stored the message and by when the slice had it. For each late copy of the others it says what took the longest: the slice's reading, the wait until the copy was sent, or the write.
- The messages a second run from the first message that the slice has to the last.

A run ends as `pass`, `miss`, `once more` or `no result` (`Settle` in `pace/result.go`).

- A record that lacks the servers' `sync_interval: always`, their leaders' wait, the replica's CPU or memory bound, or a process's number of cores gives no result.
- Otherwise these are a miss: a missing, doubled or misplaced copy, a replica or a server that fails by itself, a message that the log refuses or takes for another, and a bar that is missed by a load whose loader was on time.
- The loader is on time when it sent 99% of the window's messages within one second of their time. The time that its publish calls were blocked does not count against it.
- Where nothing was missed, a run gives no result when the loader was not on time, when the record lacks the test machine's CPU in a minute of the window, when something outside stopped it, or when the replica stopped itself for its memory.
- The log stores a message late when it stores it more than one second after the loader sent it. With more than 1% of the window's messages late, the machine's CPU decides. Above 80% in a minute, a run that missed nothing gives no result. At or below 80% in each minute, the 2 seconds run from when each message was sent: a bar missed so is a miss, and a run that meets them all ends as `once more`. A second run of the window, with `-repeated`, that ends so again is a miss.
- Of a run that was stopped, only what was missed by then counts. A copy that is missing when its time is over is missed by then, whoever stops the run afterwards.
- A replica whose container is killed by hand cannot be told from one that crashed, so it is a miss.

A run on several machines compares times that two of them made. `D` is the most by which two of the machines' clocks can have differed: the largest difference in any of the readings, taken every 10 seconds, with the time that the reading's answer took added.
`D` is taken off each limit that such a time must keep, so it counts against the run. The times that the summary shows are as they were read.
Above 100 ms such times decide nothing: the run is a miss where something else was missed, and gives no result otherwise.
`pace run` prints `D` before it judges, and it is the summary's first line.

The test writes `record.json.gz` to its outputs before it judges: the settings and every raw time.
`pace judge -record <record> -replay <staged day> -out <directory>` judges such a record again by the rules of its own build.
The outputs also hold `summary.txt`, `result.json`, `copies.tsv.gz` with when each copy was sent, stored and answered, and `messages.tsv.gz` with when each message was sent, stored and had by each slice.
`disks.tsv.gz` holds what each server's disk did in each second from before the servers' start on, and `nats-n<i>.log` is server `i`'s log.

## Servers

The rig runs the hub's build of `nats-server`, or the release archive that `-server-input=<input>` names; `-server-commit=<commit>` refuses any other build.
Each member has `sync_interval: always`, as the hub's have, and the rig refuses a member that does not report it.
Before its first request the rig waits until each member has all its routes to the other two: a server sends an answer once, and without a route it is lost.
A measured run also refuses servers whose leaders do not wait 10 ms between two entries of a stream's Raft log: without the wait a write costs less than in production.

Each server is started by a `Member` (`member.go`), which the rig asks over HTTP: to start and stop the server, for its log, its CPU and its clock, and to watch and time its disk.
The rig starts three of them in its own process, or takes those that `pace server` runs elsewhere.

- Each start makes a new directory, and a member refuses one that is there already. So the servers of each run have empty stores.
- A member answers only a caller that knows its word.
- Each rig makes a cluster name of its own, and refuses a server that belongs to another cluster.
- The record names each server's version and source commit, as the running server reports them, the sha256 of its program, and whether it restarted before the end of the run.

- `TestRigGivesEachMemberTheHubsSync` fails under `faults/server-without-sync.patch`.
- `TestRigRefusesServersWhoseLeadersDoNotWait` fails under `faults/server-without-wait.patch`.

## On several machines

1. Beside each server's disk, on a machine of its own: `PACE_WORD=<word> pace server -listen=<address>:<port> -dir=<directory on the disk> -server-archive=<file> -server-sha256=<sum>`. It stops its server and ends once nobody asked it for anything for the time that `-idle` gives.
2. In a container with 2 CPUs and 8 GiB as its bound: `pace replica -shared=<directory>`. It waits there for the run's plan, takes one run, and refuses to start without the bound.
3. In a container beside the replica's, with the same directory: `PACE_WORD=<word> pace run -members=<address>,<address>,<address> -shared=<directory> -replay=<staged day> -out=<directory> -arrangement=<name> -job-ends=<time>`.

With `-steady-p99=<time>` the servers start only after one whole minute in which each disk took 300 synced writes of 4 KiB a second, 99% of them within that time, and after which the clocks can differ by at most 20 ms. `-steady-rate`, `-steady-window` and `-steady-clocks` change these figures. Without such a minute in 20 (`-steady-within`) nothing is played.

`-disk-writes=<number>:<name>` puts a figure beside the busiest second of each server's disk, and `-server-cores` with `-server-cores-high` one beside its CPU. They judge nothing.

`pace run` exits with 0 for a pass, 1 for anything else that it played, 2 for wrong arguments, and 3 where it started no server. A replica that ends without a word, as one does that is killed for its memory, is a miss.

## Sessions that hold a slice's place

A slice reads at most 10,000 messages past its place.
When it can read no further, it marks behind each session with an unwritten copy in the first 5,000 of them, and its place passes those copies once the mark is stored.
The session's copies stay in memory in their order, and its mark ends after the last of them and its row.
At most 2 GiB of copies wait in memory. Beyond that, a slice of the `day` reads no further until fewer wait, and the replica stops itself in every other load.
`TestAReplicaPausesOrStopsWhereTheCopiesThatWaitFillItsMemory` shows both.

`TestASliceReadsPastASessionThatHoldsItsPlaceAndLosesNoneOfItsCopies` holds one session's first copy.
`faults/slice-waits-for-one-session.patch` drops the marks, so the slice stops; `faults/marked-session-loses-a-copy.patch` drops a copy of a session that is behind. The test must fail under each.

## Requests without an answer

A change of a stream's leader leaves requests without an answer for some seconds, also with three servers that run.
`unanswered.Is` names the errors that mean this, for every writer and the log's readers.
A slice waits them out: it asks again after a pause that grows from 10 to 250 ms, and these tries do not count against the 20 that a refused write has.

- No request waits longer than the client's own limit of five seconds, whatever deadline the run has.
- Meanwhile nothing passes: the slice's place stands, and the next copy and row of the session do not start.
- After each wait the slice reads its owner's key at the leader, and writes only if its own process stands there. After a refused row, place or mark it does the same. A slice that lost its claim writes nothing more.
- A refused row's number is read before the owner's key. So a new owner that takes the slice in between and writes the row makes the late write a refused one; if it has not written the row yet, its own next write is refused, and it reads the row again.
- After a place or a mark without an answer the slice first writes its owner's key anew. The old write then can no longer land on a later one.
- The record has each slice's `notes` with their times: each wait with its kind and length, each request that ended at its limit, each new start of a log reader and each unknown error. `owner_reads` counts the reads of the owner's key. The summary has one line of their numbers.

A copy that is late because of such a wait counts as late.

- `TestAReplicaGoesOnAfterAServerIsKilled` kills the server that leads the metadata, and the one that leads the three stores.
- `TestAWriteIsSentAgainForAsLongAsNoServerAnswers` fails under `faults/missing-answer-counts.patch`.
- `TestALateWriteCannotUndoANewerOne` fails under `faults/mark-under-the-old-claim.patch`.
- `TestAnOldOwnerWritesNoRowOverTheNewOwners` fails under `faults/claim-not-looked-at.patch`.

## Rows

The harness writes a session's newest mailbox entry from the copy writer's stored `Header` and `Answer`, not from the queued `Copy`.
A covered request can name a standing gap.
That result makes a gap row: its mailbox number, mailbox identity, message id, log identity and stay change are the gap's, and it has no source log time.
The request's source message still settles even when its result names an entry already in the row.
A result whose mailbox number is at or below the row's newest number changes neither the row nor its history.

A gap's last lost log number applies only when the gap's log identity and stay change match the row before the update.
An empty row accepts the gap's identity and number.
The new row always takes the gap's identity, whether or not its number applies.
`rowSession.apply` omits an inapplicable or absent number rather than writing `log_seq: 0`.

| Row before the update | Standing gap | New gap row's `log_seq` |
| --- | --- | --- |
| Same log identity and change | Last lost number 50 | 50 |
| Another log identity | Last lost number 50 | Omitted |
| Another stay change | Last lost number 50 | Omitted |
| No mailbox entry yet | Last lost number 50 | 50 |
| Same log identity and change | `subagent_mail_before_list`, with no lost number | Omitted |

`TestCoveredCopyMakesAStandingGapRow` exercises these five cases, ignores equal and older results, and then advances to an ordinary copy.
`faults/gap-result-as-copy.patch` makes the harness treat the standing gap as a copy; the test must fail.

A renewed list keeps each entry's own number, first-writing number and writer id.
`TestRenewedListRowKeepsOwnFirstWritingAndWriter` checks those stored fields without comparing a reader's progress.
`faults/renewal-first-number.patch` replaces the first-writing number with the entry's own number, and `faults/renewal-writer-id.patch` drops its writer id.
Both controls must fail that test.

A run can start on filled stores (`Config.Fill` in `pace/day.go`): the filling comes after the log took the lists in force and before the replica starts.
The replica's plan then names each session's row, its revision and the number of the newest copy in the session's mailbox (`StandingRow`).
Without them its first writes to such a session are refused, which no owner that read its rows meets.
A list that a standing row already holds is not written again.
The record says how many rows and numbers the replica knew, and of how many sessions the server refused the first copy.
Every measured load of `Arrangements` starts on empty stores, and all three are 0 there.
`TestAReplicaReplacesTheRowsThatStandAtItsStart` and `TestAReplicaWithoutStandingRowsWritesAsOneWithoutTheField` hold both.

## Order of the load

The loader waits until the log takes a session's list before it writes the day.
`TestTheDayKeepsItsOrderInALogThatTakesTheListsLate` adds the lists' subjects to the log while a load waits, and `faults/day-before-the-lists-are-taken.patch` drops the wait; the test must fail.
