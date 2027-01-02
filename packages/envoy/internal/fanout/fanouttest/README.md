# Fan-out pace harness

The harness runs one fan-out replica that owns all eight slices against three `nats-server` processes, or against [two sets of three](#two-sets-of-servers), and gives it mail.
It has two forms, which use the same program (`cmd/pace`), servers' part, loader and judge.
`pace:pace_test` is a smoke on one machine with Docker: it plays one minute of made-up mail against a replica in a container with 2 CPUs and 8 GiB, with each server in a container of its own, and asks that every copy is stored once.
`pace run` plays and judges the measured loads below, which are mail of 23 December 2026, on one machine or on [several](#on-several-machines).
`pace play` is a third form, which starts no server and no replica: it plays a load [beside services that run already](#beside-services-that-run-already) and judges their copies.
`pace run` takes `-job-ends=<time>`, the earliest time at which its Job may be ended. No load starts that could last longer than that.
Its `-short-play=<time>` cuts the window and the time before it to that length. Such a play shows that a run with the same other arguments starts and that its record can be read. It ends as `short play`, which is never a pass, and its summary and `result.json` hold no time of a copy, but for [one beside a driver's record](#when-a-message-is-at-its-host) and for the examples of copies that were stored too late, which say by how many seconds.

## Loads

`Arrangements` in `arrangement.go` holds each load.

| Name | Window of the day | Sets | Fault's events | Pace | Judged by |
| --- | --- | --- | --- | --- | --- |
| `busiest-15m` | 03:30:00, 15 min | 10 | left out | the day's | 290 messages/s read; copies within 2 s |
| `busiest-15m-one-set` | 03:30:00, 15 min | 1 | left out | the day's | copies within 2 s, those to quiet sessions too; at least half of the old blocks that they need are read |
| `busiest-1h` | 20:00:00, 60 min | 10 | left out | the day's | copies within 2 s, those to quiet sessions too; with the driver's record, messages at their host within 2 s |
| `before-return-4h` | 20:00:00, 4 h | 10 | left out | the day's | each copy once and under its session's rights; with the driver's record, all mail within 5 minutes of the return |
| `busiest-2m` | 06:12:00, 2 min | 16 | left out | the day's | 700 messages/s read; copies within 2 s |
| `burst` | 23:19:15, 2 min | 10 | kept | the day's | reads within 2 s; copies within 2 s to sessions outside the fault |
| `burst-2306` | 23:06:00, 2 min | 10 | kept | the day's | as `burst` |
| `one-session` | 23:06:00, 2 min, its busiest session alone | 1 | kept | the day's | reported only |
| `one-session-fast` | as `one-session` | 1 | kept | as fast as it can | reported only |
| `day` | the whole day | 1 | kept | as fast as it can | 290 messages/s read; ten times the day's copies/s |

- A set is the whole window once more, beside the others. Session `s` is `s-0` in the first set and `s-1` in the second. The token of each subject and topic that says whose mail it is takes the set's number too, so a set's mail reaches only its own sessions. A Dispatch project takes the number inside its key, since the listener makes both forms of an issue's topic from that key. A subagent's address takes it inside the name of its parent, whose mail it is.
- A load at the day's pace starts two minutes before its window, with the same sets and pace. Those two minutes are not judged, but for a play [beside services](#beside-services-that-run-already). Before them the loader writes the lists that are in force, and the writer is told when each session got its newest copy.
- The loader waits for no answer of the log before it sends the next message of such a load.
- A load in which two messages have one `Nats-Msg-Id` is refused, since the log would store only one of them.
- In every measured load but the `day`, each `Nats-Expected-*` header except the stream's keeps its name and has an empty value, which the log reads as no condition. With a condition, the log refuses a message whose forerunner on the subject it is still storing, and a loader that does not wait sends such messages. `TestTheLogRefusesAConditionOnAMessageThatItIsStillStoring` shows both.
- The `day` is in the log before the replica starts.
- A message on a topic of Dispatch holds an event that names the project, the issue and the type that its topic names, within the message's size on the day.
  Without one, nothing that reads it can tell whose project it is of.
- `busiest-1h` and `before-return-4h` are one check, played in that order: the day's busiest hour with its sessions there, and then four hours in which they are away, at whose end they all come back.
  Fan-out is stopped on purpose in the last of the four hours, so the copies of that hour come late.
  So `before-return-4h` has no bar for when a copy comes, and its summary says `NO TIME BAR` and the reason above its outcome: its pass says nothing of the 2 seconds.
  Its one time bar is [that of the return](#when-a-message-is-at-its-host).
  They are two loads, since four more hours after the busiest one do not fit into the day.
- A session that is away changes no list.
  So `before-return-4h` holds none of the day's list changes, and owes each copy by the lists as they stood when it begins, at 19:58:00 of the day.
  The result (`away`) and the summary give the number of list changes that it leaves out, and how many copies wait for the sessions at their return beside how many the day made with its own lists.
- `busiest-1h` asks for no rate of reading: ten sets of its hour bring 282 messages/s, fewer than the 290 that the other loads ask for.
- A fault's event is a message whose subject starts with `notifications.dispatch.` and ends with `.check.state_changed`.

## Judging

`Judge` reads each stored copy from `ENVOY_MAILBOXES` and compares it with the sessions that the staged day names for its message.
Those are the sessions that the listener had for it on the day. A session's own end ends its topics only, so its direct mail names it for 72 hours more.
A load holds no own end from before its first entry. So it owes nobody the direct mail of a session whose own end came before then, where there is no list between the own end and the message. The summary gives the number of these messages and names each, as `ended_before` in `result.json` does. Every other session that the day names stays owed, also where the load holds no entry of it.
Beside services that mail is owed in each set where a list of the session follows in the load, as [all its own mail from before its first list](#beside-services-that-run-already) is.
Every load is judged by this: each copy is stored once and in order, each stored copy is owed to the session whose mailbox holds it, and it is stored under that session's own rights, which the mailbox's name holds.
A record from before the judge kept these rights says in its summary that they are not recorded.
A copy of the two minutes before the window that is stored behind one of the window's is the window's fault.
The judge measures each message's text itself, as a JSON string. Above 1,000,000 bytes only the notice `too_large` is the message's copy, and otherwise only the ordinary copy is. The wrong one of the two is a copy that nobody is owed, and the owed one is then missing.
A copy that comes more than 5 minutes after the window's last message is missing. For the `day` it is one that comes more than 8,640 seconds after its slice had its first message.

- "Within 2 s" runs from when the log stored the message to when the mailbox stored the copy, or to when the slice has the message. The log's own time counts. Where a copy's header gives another one, the summary names it. It holds for 99% of a slice's copies or reads. A message that the slice never had is a late read.
- A copy is left out of the 2 s when its session got no mail on the day in the two minutes before the message. Mail that the load leaves out does not count. The copies behind such a copy are judged. `-judge-quiet` leaves none out. The summary gives the times of the window's copies to such sessions apart, also where they are judged.
- The summary also counts, for information, the judged copies that stood behind one which the program itself held as quiet, and the slices over 1% without them. It counts them by when the log stored the message and by when the slice had it. For each late copy of the others it says what took the longest: the slice's reading, the wait until the copy was sent, or the write.
- The messages a second run from the first message that the slice has to the last.

A run ends as `pass`, `miss`, `once more` or `no result` (`Settle` in `pace/result.go`).

- A record that lacks the servers' `sync_interval: always`, their leaders' wait, the replica's CPU or memory bound, or a process's number of cores gives no result.
- Otherwise these are a miss: a missing, doubled or misplaced copy, a copy that nobody is owed, a replica or a server that fails by itself, a message that the log refuses or takes for another, and a bar that is missed by a load whose loader was on time. No other reason for no result goes before a miss.
- A machine whose cgroup shows no `cpu.max` or no `cpu.stat` stops no play. The summary then says "not recorded", and a measured load that missed nothing gives no result.
- The loader is on time when it sent 99% of the window's messages within one second of their time. The time that its publish calls were blocked does not count against it.
- Where nothing was missed, a run gives no result when the loader was not on time, when something outside stopped it, when the replica stopped itself for its memory, or when the record lacks a figure: when a slice of a burst had the window's messages, the CPU of one of its machines in a minute of the window, who led the streams at one of its three readings, what a server's disk did in the window, or how far the machines' clocks differed.
- The log stores a message late when it stores it more than one second after the loader was ready to send it. That is when the loader sent it, less the time for which a server had blocked its publish calls. So a time in which a server holds up the loader counts as late storing. With more than 1% of the window's messages late, the CPU of the loader's machine decides; a server's machine excuses nothing. Above 80% in a minute, a run that missed nothing gives no result. At or below 80% in each minute, the 2 seconds run from when the loader was ready to send each message: a bar missed so is a miss, and a run that meets them all ends as `once more`. A second run of the window, with `-repeated`, that ends so again is a miss. A run that gives no result for another reason has its first time too: `again` in `result.json` and a line `once more` in the summary say so.
- Where the log has servers of its own, late storing gives no result and is never a miss, with or without room on a machine. The 2 seconds then always run from when the log stored the message.
- `busiest-15m-one-set` has no bar for its reading rate. It always judges the copies to quiet sessions, and is for [filled stores](#filled-stores). Where it missed nothing, it gives no result unless at least half of the old blocks that these copies need are in the file cache of the mailboxes' leader after the replica's end.
- A run with [slowed servers](#slowed-servers) that missed nothing gives no result unless their disks were slow each time: before the first message, in the window and after it.
- A run whose streams were to stay with one server (`-lead`) and that missed nothing gives no result where a lead moved during the play.
- Of a run that something stopped, only what was missed by then counts: a bar of 99% once the late ones are over 1% of the slice's whole window. A copy that is missing when its time is over is missed by then, whoever stops the run afterwards. For the log only the messages due more than one second before the stop count, and one that it had not stored by then is late. Where the replica left no record of when the log stored a message, the end of a load that the log took whole counts as that time.
- A load that ends because its replica had ended by itself stops nothing: the slices that did not pass the log's end are misses.
- A run that a signal to `pace run` stopped is held to its bars by what stands before the signal: the copies and reads whose messages were stored more than 2 seconds before it, stored and read or not, and the rate until the slice's end. Without a missed bar it gives no result.
- A replica whose container is killed by hand cannot be told from one that crashed, so it is a miss.

A run on several machines compares times that two of them made. `D` is the most by which two of the machines' clocks can have differed: the largest difference in any of the readings, taken every 10 seconds, with the time that the reading's answer took added.
A reading asks each server's machine five times and keeps the answer that came fastest, since that one tells the most.
A reading without an answer counts as none, and the summary gives their number.
Where nobody read the clocks for more than a minute of the load, its two ends among them, the record lacks how far they differed.
`D` is added to each such time before it is held to its limit, so it counts against the run. The times that the summary shows are as they were read.
Above 100 ms `D` is taken off instead, and a time that is late even so is late. Without `D` in the record no such time is. In both cases a run that missed nothing gives no result.
Where one server led the log and the mailboxes throughout, its clock alone made both times of each copy, so `D` does not touch the 2 seconds from when the log stored the message.
`pace run` prints `D` before it judges, and it is the summary's first line.

`-control` makes a run of `busiest-2m` on filled stores the control run, for servers that read an old block for each quiet copy. It has no bar and never misses one. It ends as one of these:

| Outcome | When |
| --- | --- |
| `the architects decide` | a copy is missing, doubled or misplaced, or nobody is owed it |
| `control again` | the loader was not on time, the run did not reach its end, `D` was above 100 ms, a lead moved, or the record lacks a figure that a run needs, the quiet copies' answers or the blocks that were read |
| `repair the filling` | the median of the time from a quiet copy's sending to its answer is below 31.6 ms, or the mailboxes' leader read fewer than half of the old blocks that the window's quiet copies need |
| `control shown` | none of these |

A quiet copy that got no answer counts with the time until the replica's end.

- `TestAQuietCopyKeepsItsNameWhereTheRunJudgesIt` fails under `faults/quiet-from-left-out.patch`.
- `TestARecordIsJudgedAgainAsItWasByABuildThatMakesItsLoad` fails under `pace/faults/record-loses-the-loads-quiet-rule.patch`.
- `TestAQuietCopyWithoutAnAnswerCountsWithTheTimeUntilTheProgramsEnd` fails under `faults/unanswered-quiet-copy-counts-nothing.patch`.
- `TestOnlyALateTimeThatTheClocksCannotHaveMadeIsLate` fails under `faults/clocks-far-apart-count-in-full.patch` and `faults/one-leaders-clock-taken-for-two.patch`.
- `TestJudgeOfARunStoppedByHandTakesTheMessagesWhoseTimeWasOverByThen` fails under `faults/stop-by-hand-counts-every-message.patch`.
- `TestAStoppedRunsLogIsLateOnlyWithTheMessagesDueASecondBeforeTheStop` fails under `faults/late-storing-before-a-stop-is-not-counted.patch`.
- `TestSettleGivesEachRunItsOutcome` fails under `pace/faults/moved-lead-excuses-a-missed-bar.patch`, `pace/faults/missing-disks-give-a-result.patch` and `pace/faults/server-without-room-excuses-late-storing.patch`.
- `TestLateStoringBesideAnotherReasonForNoResultIsNotedAsTheFirstTime` fails under `pace/faults/late-storing-is-noted-only-alone.patch`.
- `TestSettleGivesEachRunItsOutcome` fails under `pace/faults/burst-without-its-reads-passes.patch` too.
- `TestAWatchGoesOnWhereTheContainerShowsNoCPU` fails under `faults/missing-cpu-figure-ends-the-play.patch`.
- `TestALoadThatEndsWithItsReplicaStoppedNothing` fails under `pace/faults/own-end-counts-as-a-stop.patch`.
- `TestALeadCopyStoredBehindOneOfTheWindowIsTheWindowsFault` fails under `faults/disorder-in-the-window-is-the-leads.patch`.
- `TestJudgeNamesWhatEachRunMissed` fails under `faults/copy-under-another-context-passes.patch`.
- `TestAControlRunShowsWhatItsFillingDoesAndNeverMissesABar` fails under `pace/faults/control-with-fast-answers-is-shown.patch`.
- `TestATimeInWhichAServerHeldUpTheLoaderIsLateStoring` fails under `faults/held-up-loader-is-late-by-no-rule.patch`.
- `TestTheKindOfACopyIsThatOfItsTextsLength` fails under `faults/text-above-the-limit-counts-as-it-is.patch` and `faults/text-within-the-limit-counts-as-too-large.patch`.
- `TestACopyThatNobodyIsOwedFailsEachLoadThatAMissingOneFails` fails under `faults/unowed-copy-is-only-counted.patch`.
- `TestStageNamesASessionForItsDirectMailUntil72HoursAfterItsOwnEnd` fails under `faults/direct-mail-ends-early.patch`.
- `TestReadWindowOwesDirectMailToEachSessionButOneWhoseOwnEndCameBeforeTheLoad` fails under `faults/mail-without-an-own-end-left-out.patch`, `faults/own-end-in-the-window-leaves-mail-out.patch` and `faults/topic-counts-as-direct-mail.patch`.

The test writes `record.json.gz` to its outputs before it judges: the settings and every raw time.
In it, `reads`, `log_times`, `stopped_at` and each `at` of a slice or a write are nanoseconds after the replica's `started`, `Sent` is nanoseconds after the load's `Began`, and `known` is nanoseconds since 1970.
`pace judge -record <record> -replay <staged day> -out <directory>` judges such a record again by the rules of its own build.
Give it the staged day that `pace stage` of the same build makes, or for a record of `pace:pace_test` the `made-day.zst` beside it. It refuses any other file than the one that was played, whose sha256 `summary.txt` and `result.json` name.
The outputs also hold `summary.txt`, `result.json`, and two tables of times:

- `copies.tsv.gz` has a line for each copy. It says when the log stored its message (`message_stored_ns`), and when fan-out sent the copy (`sent_ns`), the mailbox stored it (`copy_stored_ns`) and fan-out had the answer (`answered_ns`). `quiet` says whether the session had rested, `ready_ns` when the loader was ready to send the message, and `host_ns` when the session's host had it by a driver's record, which is 0 where it never did or where no such record was given. `waited` marks [mail from before its session's first list](#beside-services-that-run-already), which no time from the log counts. On several machines `ready_ns` can lie after `message_stored_ns` by at most `D`, since two clocks give them.
- `messages.tsv.gz` says when each message was sent by the loader, stored, and had by each slice, in nanoseconds after the start of the replica's run. A time that the record lacks is empty.

`disks.tsv.gz` holds what each server's disk did in each second from before the servers' start on, where a disk that several servers write to counts once in `writes_of_all`, and `nats-n<i>.log` is server `i`'s log. The log's own servers have `log-disks.tsv.gz` and `nats-log-n<i>.log`.

## Servers

`pace:pace_test` runs the hub's build of `nats-server`, `pace run` the binary or the release archive that it is given; its `-server-commit=<commit>` refuses any other build.
Each member has `sync_interval: always`, as the hub's have, and the rig refuses a member that does not report it.
Before its first request the rig waits until each member has all its routes to the other two: a server sends an answer once, and without a route it is lost.
Two members that dial each other at once can each drop the other's route as a second one. The servers' votes and JetStream's answers take the route of the system account, which is beside the pool of the other accounts.
A measured run also refuses servers whose leaders do not wait 10 ms between two entries of a stream's Raft log: without the wait a write costs less than in production.
`-without-leader-wait` lets it use a build of the mailboxes' servers that has no such wait, and then refuses one that has it. `-without-newest-numbers` says that this build keeps no subject's newest number in memory; nothing checks that. The record (`lacks`) and the summary name both.

Each server is started by a `Member` (`member.go`), which the rig asks over HTTP: to start and stop the server, for its log, its CPU and its clock, and to watch and time its disk.
The rig starts three of them in its own process, or takes those that `pace server` runs elsewhere, as `pace:pace_test` does in its containers.

- Each start makes a new directory, and a member refuses one that is there already. So the servers of each run have empty stores.
- A member answers only a caller that knows its word. The word comes in the environment, so that no record and no list of arguments shows it.
- An answer may take 45 seconds more than the time that was asked for, since a server that is told to stop has 30.
- A watch reads its disk at whole seconds, so that the readings of several machines belong together. Ten times a second it also times a write of 4 KiB and its sync, beside the server's own.
- Of a Raft log's figures on three servers the furthest counts, since a follower's lag its leader's.
- `/proc/<pid>/stat` counts CPU time in hundredths of a second on every Linux that Go runs on.
- Members in different containers are on one machine where the kernel gives them the same boot id.
- Each rig makes a cluster name of its own, and refuses a server that belongs to another cluster.
- The record names each server's version and source commit, as the running server reports them, the sha256 of its program, and whether it restarted before the end of the run.

- `TestRigGivesEachMemberTheHubsSync` fails under `faults/server-without-sync.patch`.
- `TestRigRefusesServersWhoseLeadersDoNotWait` fails under `faults/server-without-wait.patch`.
- `TestABuildWithoutTheLeadersWaitIsTakenOnlyWhereTheRunAllowsIt` shows which builds a run takes.

## On several machines

1. Beside each server's disk, on a machine of its own: `PACE_WORD=<word> pace server -listen=<address>:<port> -dir=<directory on the disk> -server-archive=<file> -server-sha256=<sum>`. It stops its server and ends once nobody asked it for anything for the time that `-idle` gives.
2. In a container with 2 CPUs and 8 GiB as its bound: `pace replica -shared=<directory>`. It waits there for the run's plan, takes one run, and refuses to start without the bound. Each file in the directory is written beside its place and then renamed, so that no reader sees a part of it.
3. In a container beside the replica's, with the same directory: `PACE_WORD=<word> pace run -members=<address>,<address>,<address> -shared=<directory> -replay=<staged day> -out=<directory> -arrangement=<name> -job-ends=<time>`.

With `-steady-p99=<time>` the servers start only after one whole minute in which each disk took 300 synced writes of 4 KiB a second, 99% of them within that time, and after which the clocks can differ by at most 20 ms. `-steady-median=<time>` also holds half of the writes to a time of its own. `-steady-rate`, `-steady-window` and `-steady-clocks` change these figures. Without such a minute in 20 (`-steady-within`) nothing is played.

`-disk-writes=<number>:<name>` puts a figure beside the busiest second of each server's disk, and `-server-cores` with `-server-cores-high` one beside its CPU. They judge nothing.

`-lead=<server>` gives one server, `n1` to `n3`, the lead of the log, the mailboxes and fan-out's bucket before anything is written. Before the first message `pace run` looks again. It plays nothing where that server lacks a lead. With or without the flag it plays nothing where nobody leads one of the streams. A lead that moves during the play gives no result, but a lost or doubled copy stays a miss. With or without the flag the record says who led each stream and since when: once the streams were made, before the first message, at the window's start and after the replica's end. It also names the server of each slice's reader of the log.
Nor does it play anything where a server started again since the run began, since such a server reads the old blocks of filled stores anew.
Servers on other machines than the loader get no play either where their clocks can differ by more than `-steady-clocks` allows, 20 ms unless it is set, just before the first message.

- `TestNoPlayStartsWithoutItsLeads` fails under `faults/play-without-its-leads.patch` and `faults/play-without-any-leader.patch`.
- `TestNoPlayStartsOnceAServerRestarted` fails under `faults/play-after-a-restart.patch`.
- `TestNoPlayStartsWithClocksTooFarApart` fails under `faults/play-with-clocks-apart.patch`.

To stop a play by hand, send SIGTERM or SIGINT to `pace run` alone. It takes the eight slices from the replica, which then ends each of them with its next place, within a few seconds, and writes its whole record. The loader sends on until the replica has ended, since a slice that reads nothing new writes no place. `pace run` reads the stores and judges what stands before the signal. A second signal ends `pace run` at once. A signal that reaches the replica too, as when its pod is deleted, leaves no record of its reads: the copies are then judged from the stores, and the summary says that the reads are missing. Such an end is no failure of the replica.

A run without a filling plays nothing where the mailboxes hold a copy already.

- `TestARunThatASignalStopsKeepsItsWholeRecord` fails under `pace/faults/signal-takes-no-slices.patch`.
- `TestARunPlaysNothingOnMailboxesThatHoldACopy` fails under `pace/faults/mailboxes-with-a-copy-are-empty.patch`.

`pace run` exits with 0 for a pass and for a control run that showed what it must, 1 for anything else that it played, 2 for wrong arguments, and 3 where it played no message. A replica that ends without a word, as one does that is killed for its memory, is a miss.

### Sessions that take their mail

`pace run` has no sessions: it judges what stands in the mailboxes.
The [load driver](driver/README.md) holds thousands of sessions on servers where fan-out and the read service run already, and writes down when each of them had its mail. It does not run beside `pace run`, which starts and stops servers of its own.
It runs beside [`pace play`](#beside-services-that-run-already).

## Two sets of servers

`-log-members=<address>,<address>,<address>` names three more members for the log alone. `ENVOY_MAILBOXES` and fan-out's bucket then stand on the servers of `-members`. `topology.ServersOf` says which stream stands on which set, and a stream that it does not name is refused before a server starts.
Without members, `-log-nats-server`, or `-log-server-archive` with `-log-server-sha256`, makes this process run both sets. Without any of these options one set holds everything.

- The log's servers are `log-n1` to `log-n3` in the record, the summary and the files. The others stay `n1` to `n3`.
- Each set has a cluster name, a program and a source commit of its own (`-server-commit`, `-log-server-commit`).
- The loader writes to the log's servers only. The filling, the copies and the rows go to the others. The replica reads the log on one connection, and writes and reads the mailboxes on two others.
- `-lead`, `-steady-p99` and `-slow` are about the mailboxes' servers. The leads of the log and the times of its disks are only recorded: a lead of the log that moves voids nothing, and no run waits for its disks.
- Nothing is played where one of the six servers restarted. `D` is over the clocks of all machines.
- `-store-limit=<number>GiB` sets how much each of the mailboxes' servers may store (`max_file_store`). The log's servers keep 1 TiB, and so do the others without it. A limit below the sizes of `ENVOY_MAILBOXES` and fan-out's bucket together is refused. The record (`store_limit`) and the summary name each set's.
- The servers of both sets have to sync each write, and a measured run wants the leader's wait of the log's servers whatever `-without-leader-wait` says.

`TestTheLogAndTheMailboxesStandOnServersOfTheirOwn` looks for a message in the files of all six servers. It fails under `pace/faults/log-on-the-mailboxes-servers.patch`.

## Beside services that run already

`pace play` plays a load into the log of real servers, with the real fan-out and the real read service beside them, and judges the copies in the mailboxes.
It starts no server and no replica, and it writes nothing but the load.
The two minutes before its window count like the window, but for the 2 seconds: fan-out has run for long by then, while that of `pace run` has just started.

1. Start the services, and on the machine of `pace play` the [load driver](driver/README.md#hold-sessions-on-servers-of-your-own), with the same `-replay` and `-arrangement` as the play.
   Each play needs drivers of its own and empty stores, since a list that an earlier play left would still bring its session mail.
   Many sessions that [sign in at the auth service](driver/README.md#sign-in-at-the-auth-service) need its `-auth-proxy-header`.
   Tell it `come`, and wait until all sessions are in.

2. `NATS_NKEY_SEED_FILE=<file> pace play -servers=<address>,<address>,<address> -log-servers=<address>,<address>,<address> -replay=<staged day> -out=<new directory> -arrangement=busiest-1h -job-ends=<time>`

3. As soon as `began.txt` stands in that directory, tell the driver `-began=<the time in it> play`.
   Its sessions then change their topics, end and come when they did on the day.
   For `before-return-4h` tell it `leave` before the play instead, and `come` for the return.
   About 30 minutes into `busiest-1h`, stop one of the mailboxes' servers and start it again on its own store, for [`-server-stop`](#a-servers-stop-during-the-load).

4. When the play has ended and the sessions have their mail, tell the driver `end`, so that its record is whole.
   Mail that is still under way then is a miss.

5. `pace judge -record=<directory>/record.json.gz -replay=<staged day> -driver-record=<directory>,<directory> -server-stop=<name>,<time of its stop>,<time when it was back> -out=<directory>`, with the directory of each driver's record.
   `-server-stop` is for `busiest-1h` alone.

- `-log-servers=<address>,<address>,<address>` names the log's servers where it has [some of its own](#two-sets-of-servers).
  It has to have them in each play in which a server is stopped.

- The login comes from the environment, as that of each Envoy program that calls `bus.Dial`: `NATS_NKEY_SEED_FILE`, `NATS_NKEY_SEED`, `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`.
  An address that holds a login is refused, since the record keeps the arguments.
  The login has to be allowed to publish the day's subjects, and to read `ENVOY_NOTIFICATIONS` and `ENVOY_MAILBOXES` with consumers of its own and with `$JS.API.STREAM.MSG.GET`.

- It leaves the sessions' lists to the read service.

- Only a load at the day's pace can be played so, and only one without `Nats-Expected-*` conditions.
  A load that is judged by when fan-out read each message, or by old blocks, is refused, since nothing here tells them: `busiest-15m`, `busiest-15m-one-set`, `busiest-2m`, `burst` and `burst-2306`.
  `pace judge` refuses the record of a play of such a load too.

- Others write to the log too, so the loader writes down the number that the log gives each message, and the judge looks for the copies of these numbers.
  A refusal, no answer, or a message that the log takes for another ends the load as it does in `pace run`.
  The loader writes the numbers down in the order of its messages, so with one missing each later one would stand for the wrong message.
  After a missing answer it therefore leaves out `countRest`, which takes the answers that are still to come.
  The log knows each `Nats-Msg-Id` again for 72 hours, so those of a play end with the number that the log had reached when it began.

- A session's list stands in the log a little later than on the day, since the driver, the library and the read service have to write it first.
  The log's order decides who gets a message.
  So the judge looks up the read service's own entry for each of the day's list changes, and owes the copies by the day's lists from there on.
  The record holds these entries (`lists`), and `pace judge` looks them up in it anew.
  Nothing is excused: a copy that is lost right beside such an entry is missing.
  The result (`lists`) and the summary give the longest time from a change to its entry, and how many copies are owed or not owed only for that.
  An entry is that of a change where the log stored it after the change, it has the topics that the change took on, and it lacks those that the change took off.
  The topics that the change left as they were are not asked for, since the read service can leave one out.
  The two times come from two clocks, so an entry up to a second older than its change counts too.
  Where a change was undone and later made again, an entry from then on is that of the later one.
  A change without an entry, such as one that the read service did not write, counts from its time on the day, but for a new session from no earlier than its first entry.
  A list of the day with the same topics as the one before it is no change: the read service need not write it, so no entry would tell of it.

- A session that comes in the load gets the mail on its own names that the log took before its first entry, since fan-out looks for it then.
  So the judge owes each such copy, once and under the session's rights like any other, also where the day names nobody for the message.
  The wait was the session's own, so these copies are left out of the times from the log to the mailbox and to the host.
  It ends at the session's first entry after the load began, whatever topics that has: the read service can leave a topic out of it and write it later, and mail from in between has not waited.
  A session that had a list before the load is not new.
  The result (`lists`, `waited`) and the summary give their number.
  The replica of `pace run` does not look for such mail, so a load there owes none.

- `waited_times` and the summary give how long these copies took from when the log stored their session's first entry to when the mailbox stored them.
  No bar holds for that time, and it is not corrected: two clocks give it, which can differ by `D`.
  Where a record lacks the entries or the time of one, `unknown` counts the copies whose time it cannot tell, and the play is judged without them.

- Mail on a new session's topics, or to its subagents, from before its first entry is owed to nobody.
  Fan-out has a known fault here: from the session's first waiting direct message on, it copies that mail too.
  Such a copy is no miss for now, and `known_fault` and the summary give the number of these copies and name up to 20.
  That holds only for a message from before the session's first entry and not from before its first direct one, on a topic of that entry or to a subagent of the session, in a mailbox under the session's own rights.
  A second copy of it is a miss, and so is one out of the log's order.
  The fault's gap `subagent_mail_before_list` counts there too, once for a session, and only where the log has mail for a subagent of it from before its first entry.
  Any other copy or gap that nobody is owed is a miss.
  A record from before the judge read a gap's reason lacks it, so each of its gaps is a miss.
  A record without the lists' entries does not show that entry's topics, so each of its copies on a topic is a miss.
  Once fan-out is corrected, set `knownFaultStands` in `lists.go` to `false`: each such copy and gap is then a miss like any other that nobody is owed.

- The judge owes mail on each topic of the day's lists, where a `>` stands for one token or more, as in the router.
  It owes it also on a topic that the read service refuses (`native.FollowRefusal`).
  It also owes direct mail whose subject names a project, which the router sends to nobody once a set's number stands on that project.
  The day of 23 December has neither in `busiest-1h` and `before-return-4h`.
  Count both before another day is played.

- After the load it waits until each owed copy is stored and 2 seconds more, or until none of them came for 5 minutes.
  Then it reads the log's times, and at its end the lists and the mailboxes once more, for a list or a second copy that came meanwhile.
  That last reading begins 17 seconds after the first one's end (`SecondWithin`): a slice may take 15 seconds to change hands (`TakeoverWithin`), and the process that takes it has 2 seconds for its copies.
  Where that shows a list that did not stand before, it waits for the mail of that list as it did after the load, and reads the lists again, until no new one shows, for at most five minutes in all.
  A second copy of that mail has no 17 seconds of its own, and a list or a second copy that comes after all this is not seen.

- It reads the log and the mailboxes on any of their servers, and ends only where the stream's leader has nothing more.
  A server that gives no entry for 4 seconds is left for another one, also where it still sends heartbeats.
  Where the leader holds an entry that no server gives for a minute, that read fails.
  The NATS client would make a lost consumer again for as long as that fails, also after the read's own time is over.
  So the client may try once (`MaxResetAttempts: 1`), and the read makes the next consumer itself.

- Where the lists or the copies could not be read at first and the last reading gave them, they are whole, and the play is judged like any other.
  A play in which any other reading failed never passes, and says which one it was.
  It is still judged, and its misses are named, where only the log's times or the last reading failed.
  Only where that reading showed a new list and the copies could then not be read, it isn't, since the mail of that list would count as lost.

- The record holds all that the judge needs of the two streams, so they need not stand until it is judged.
  `lists` has the entries by which the read service wrote the day's list changes: number, subject, time, headers and body.

- The copies of messages that others wrote are only counted, as `of_others`.

- No replica reports when it read a message, its places or its writes, and nobody asks the servers for their settings, disks or CPU.
  No rule asks for these: `not_measured` and the summary name them, and a zero for one of them in `result.json` says nothing.

- `D` is over the clocks of this machine and of the two servers that lead the log and the mailboxes, which the loader reads from their answers.
  A server that stops in the play takes its lead along for some seconds.
  A reading that gets no answer then says so in the record (`failed`), and the next one comes ten seconds later.
  Without the first reading nothing is played.

- `pace play` judges its record at once, without the driver's.
  Such a judgement never passes: where it missed nothing it gives no result, since nobody then knows under which rights a session signed in.
  Only `pace judge` takes `-driver-record`, and only once the driver has ended with whole tables, which its `machine.json` shows.

- It exits as `pace run` does.

The judge reads three tables of [the driver's record](driver/README.md#read-its-record), and finds their columns by name:

- `sign-ins.tsv` tells with which rights each session signed in, and when.

- `messages.tsv` tells which messages each session's host got, by their numbers in the log, and when.

- `returns.tsv` tells when each session began to come back.

- A copy is under its session's rights where the session stood signed in with them less than 5 minutes before or after its message, or before or after the copy itself, since fan-out learns of a change only from the session's next list.
  A session's first line counts from the start of the play.

- A copy that stands in a mailbox and never reached its host is a miss.
  Only these are excused, and the result (`hosts`, `gone`) counts them apart:

  - that of a session that had ended by the day's lists, or that ended within 2 seconds of the copy, and that did not come again

  - that of a session of which the load holds no list, since no driver plays it

  - in `before-return-4h`, that of a session that had left and did not come back: the driver's record holds no return of it since the play began, and none of the load's messages

  An attempt to come back that failed is a return, and excuses nothing.
  The driver's record does not say when a session left, so in the other loads a `leave` excuses nothing either.
  The summary names the first 20 that are not excused, and `unreached.tsv.gz` names all.

- `TestAPlayBesideServicesThatRunNamesTheOneCopyThatIsGone` plays three seconds beside three servers, the harness's replica and another writer in the log, with a list that comes late, and then deletes the copy after it.

- `TestAPlayBesideServicesIsJudgedByItsStoresAndTheDriversRecord` shows what each play is judged by.

### When a message is at its host

With `-driver-record` the judge follows each message to the host of its session, which is when the driver's library hands it over (`got_ns`).
Without it the 2 seconds end at the mailbox, and the result and the summary say so.

**From the log to the host** (`host_times`): 99% of the window's messages have to be at their host within 2 seconds of when the log stored them.

- It counts each session that was there: signed in and with a list when the log stored the message, and by the day's lists still there 2 seconds later.
  Messages to quiet sessions count too.

- A session that still gets mail from before its sign-in is behind, and its messages do not count until it has that mail, or for 5 minutes at most.
  Fan-out's own marks for a session that is behind are not seen in a play, so such a session counts like the others.

- A message that never came counts as late.
  The median, the 99th percentile and the longest time are those of the messages that came.

- A lost connection excuses nothing.

- The summary says how many messages were left out, and why.

**After the return** (`returns`, `before-return-4h` alone): each session has to have all the mail that waited within 5 minutes.

- The time begins at its return, or when the mailbox stored the last copy for it where that came later.
  The return is the first one after the play began, and begins before the sign-in.

- A session that came back and never had all its mail is over the 5 minutes.

- The summary names the first 20 sessions that took too long, and gives the longest time and the number of sessions that did not come back.

**A short play** says what can be judged of both, and shows no time of it.
Its summary gives the number of copies or sessions that count, or why there would be no result.
In its `result.json`, `host_times` and `returns` hold the counts alone: their `late` and their times are 0 and say nothing.
One time does stand there, `soonest_seconds` in `hosts`: the shortest from when a mailbox stored a copy to when its host had it, by which the judge notices another clock.

**The clocks.**
Both times begin by a server's clock and end by the driver's.

- So the driver has to run on the machine of `pace play`: that one reads how the servers' clocks stand to its own, and its `D` then holds for the driver too.
  Neither record shows on which machine the driver ran.
  On another one, what its clock differs by is unknown, and both figures are worth nothing.
  The judge notices it only where a host had a message before its mailbox did, by more than `D`.

- No time is corrected.
  `D` counts against each of them, as against [the other times of two machines](#judging).
  Above 100 ms it is taken off instead, and a judgement that missed nothing gives no result.

- Where the record lacks `D`, or where the judge notices another clock, neither figure gives a result, nor does the judgement: it never passes.
  The same holds where no session was there, or none came back.

- The time after the return gives none either where a session came back before the load's end, or where its host got mail of the load though the driver's record holds no return of it since the play began.

- The driver's `clocks.jsonl` is not read.
  It compares only with the `pace server` programs of `-clocks`, and a play beside services has none.

`TestNinetyNineOfAHundredMessagesAreAtTheirHostWithinTwoSecondsOfTheLog`, `TestEachSessionHasAllItsMailWithinFiveMinutesOfItsReturnOrOfItsLastCopy` and `TestACopyThatNeverReachedItsHostIsAMissUnlessItsSessionHadEnded` show what each of them counts.

The check's other bar is the processor time and the memory of each service, at most at 60% while one of its copies is stopped.
The program does not ask the services for it, so whoever runs the check measures it.
The result names it under `not_measured`.

### A server's stop during the load

`pace judge … -server-stop=<name>,<time of its stop>,<time when it was back>` names a server that was stopped during the load and started again on its own store.
`pace play` stops no server.
Whoever does it notes both times, in RFC 3339: a server is back once it answers and its streams are current.

The result (`server_stop`) and the summary name the server and both times, and tell how many of the copies under way in the ten minutes after the stop were late.
These are copies of the judged number, by the same rule.
The stop excuses none of them, and changes nothing in that number.

Without `-server-stop`, or where the stop was before the window, the summary of any load but `before-return-4h` says so: such a judgement says nothing of a server that stops.

- Stop it about 30 minutes into `busiest-1h`.
  The sessions are there then, and nothing else is done to the services.
  The 2 seconds are not asked of `before-return-4h`, and its sessions come back only after its last message.
  A stop outside the load is refused.

- Let the log stand on servers of its own (`-log-servers`).
  Otherwise the loader can be connected to the server that stops.
  The client library then fails each message that had no answer yet, and the play ends at the first message that the log does not take: a miss, though fan-out did nothing wrong.

`TestAServersStopIsNamedWithTheCopiesThatWereLateAfterIt` shows which copies it counts, and that the judged number stays.

## Slowed servers

`-slow=<server>,<server> -slow-by=<time>` makes each synced write of these servers wait at least that long before it starts. The way through the kernel comes on top of it, about a tenth of a millisecond. The wait gives the disk nothing to do. The disk's own time comes after it, and can be shorter than without a wait, so a write of a slowed server takes at least the wait, but not always the wait more. The program checks each slowed disk against the option's value alone. How slow a disk was in a play is the median that the record gives for it.

1. Before the servers start, every disk of the mailboxes' servers has to meet `-steady-p99` and `-steady-median`, so one that will be slowed is fast.
2. Once the stores are filled, the waits begin. The disks are timed for another `-steady-window`. Nothing is played unless half of the writes on each slowed disk took at least the given time.
3. After the replica's end they are timed once more, and the waits end. A run that is stopped by a signal leaves this out.

`slowed` in the record names the servers, the wait, when it began and ended, and both checks with the median of each disk. The record's `disks` hold the median of the window.

The member starts such a server on a thread with a seccomp filter, which the server inherits. The kernel then asks the member about each `fsync` and `fdatasync` and each opening of a file for synced writes, and the member answers after the wait. Where it can't answer, the kernel fails every write that it holds, and the run ends with the reason. The member's timed writes on that disk run under the same filter from the start, so they show what the server's own writes meet, in the window too.
The member's container needs Linux 5.19, and a seccomp profile that allows the calls `seccomp` and `prctl` and has no listener of its own. It needs no capability, no privileged container and no root. On another kernel, such as gVisor's, the run ends at once with exit code 3 and the reason, before it starts a server.

- `TestAHeldWriteRunsOnceItWaitedAsLongAsItsServerIsSlowedBy` shows on any machine how long each held write waits. It fails under `faults/slowed-servers-do-not-wait.patch` and `faults/interrupted-answer-is-dropped.patch`.
- `TestAWriteThatCannotBeLetRunEndsTheHoldWithItsReason` fails under `faults/failed-hold-is-not-told.patch`.
- `TestARunWithSlowedServersHasToShowThemSlowThreeTimes` fails under `pace/faults/fast-window-counts-as-slow.patch`.
- `TestOnlyTheSyncedWritesOfASlowedServerWait` shows on the machine's own kernel which writes are held, and `TestAMessageWaitsForASlowedServerOfEachMajority` shows the effect on three real servers. Where the kernel can't hold a write, both are skipped, the first after it has seen the refusal.

## Filled stores

A server that stores a copy looks up the newest copy on the same subject. After some days that copy lies in an old block, which the server must read from its disk.
`pace run -mailboxes=filled` makes such stores before the replica starts. `-mailboxes=empty` is the default, and `pace:pace_test` starts on empty stores.

The steps, all without a restart of a server:

1. Make the streams, move the leads, and write the lists in force to the log.
2. Write the copies to `ENVOY_MAILBOXES`: about 1,700 blocks of 8 MiB. The body sizes are drawn from the staged day's. At most 8,192 copies or 8 MiB of them wait for an answer at a time: the leader puts what waits into one entry of its Raft log, up to 256 KiB, so the server syncs many copies at once. No copy is sent again, since that would change their order. Each names the log's number 1, which is a list, so that it covers no message of the run.
3. Write 170,440 rows to `envoy_fanout`, in another order: one for each session of the load, and the rest for made-up sessions. Then write half of them again, drawn at random. A made-up session's row names a list entry as large as the others', which no reader follows.
4. Wait until each server holds both streams whole, since a write is answered once two of the three have it. Then compare both streams with the plan: the counts and newest numbers, 200 drawn rows with the mailboxes, and the places of the newest copies with each server's real blocks. A difference ends the run. To read the first number of a block puts a page of its file into the cache.
5. Write and read nothing for 130 seconds. A server drops its own copy of a block 10 seconds after its last use, and the block's list of subjects after 2 minutes. While it has the list, a write to a quiet session reads nothing from the disk.
6. On the mailboxes' machines at once, write the block files out and drop all but the newest 64 MiB of each stream from the file cache. The kernel keeps a page that is not written out.
7. Start the replica, and read how much of the old bytes is in each machine's file cache. This maps the files and reads none of them, so it brings no page back.

`PlanFilling` in `fillplan.go` lays out the copies by when the session's first copy of the play comes. The lead-in counts as play.

| First copy of the play | Its newest filled copy lies |
| --- | --- |
| Quiet, before the window | in the oldest part, together with others of its kind |
| Quiet, in the window | in the part behind it, one to a block where there are enough blocks |
| Not quiet | in the newest 64 MiB |

- A session of the load gets as many filled copies as it got on the day, and at most as many as a row can name. The made-up sessions get the rest evenly.
- One seed and one window always give the same copies, rows, order and rows that are written again.
- The direct mail after a session's own end counts neither for the filling nor for when a session got its newest copy. So both are the same for a staged day that does not name the session for it.
- A short play gets the stores of its whole window.
- With `-lead`, a filling in which a lead moved is void, and ends at once: an answer that the move lost never comes. The run deletes the streams and fills new ones, and it ends after the second void filling.
- Nothing is played while a machine's file cache holds more than 1% of a stream's old bytes. The run drops them again, at most three times after the first.
- The replica takes longer to start on such stores. `-standing-within=<time>` sets how long the run waits until each slice has reached the end of the log (default 2 minutes).
- `envoy_fanout` holds at most 1,200 MiB and refuses a row beyond that. No old row is dropped for it, and a refusal during the filling ends the run.
- The judge leaves the filled copies out.
- `dropped`, `play` and `window` in the record say what the caches held after the last drop, before the first message and at the window's start. `after` says what the mailboxes' leader held after the replica's end.
- The limits `startWithin`, `readWithin`, `loadWithin`, `fillWithin`, `readAfterWithin`, `filesWithin`, `heldWithin` and `answerWithin` are far above what their steps take, so a run that reaches one has a fault.

The record's `filling` has the seed, the counts and sizes, how long each step took, the void fillings, and what each machine had in its file cache after the last drop, before the first message and at the window's start.
It also shows whether the window's quiet copies really read old blocks. `old_sessions` are the sessions whose first copy of the play is a quiet one in the window. `old_blocks` are the blocks that hold their newest filled copies, by the files of the server that led `ENVOY_MAILBOXES`. `old_blocks_read` are those of them of which more than half was in that server's file cache once the replica had ended.
Every run's record also says how many bytes each server and its disk read in the window.

- `TestTheSameSeedGivesTheSameFilling` fails under `faults/filling-forgets-its-seed.patch`.
- `TestDirectMailAfterAnOwnEndChangesNeitherTheFillingNorWhatTheReplicaKnows` fails under `faults/filling-counts-mail-after-an-own-end.patch`.
- `TestEachQuietSessionsLastCopyIsItsNewestAndLiesInItsPart` fails under `faults/last-copy-with-another-behind-it.patch`.
- `TestAFillingHasARowForEachSessionAndWritesHalfAgain` fails under `faults/no-row-written-again.patch`.
- `TestAFillingGivesTheStoresThatItPlanned` fails under `faults/filling-without-its-comparison.patch`, `faults/window-sessions-share-a-block.patch` and `faults/old-blocks-stay-in-memory.patch`. The last needs a kernel that drops a file from its cache when told to.
- `TestTheNeededOldBlocksAreThoseOfTheServerThatLedTheMailboxes` fails under `faults/needed-blocks-of-another-server.patch`.
- `TestAFillingIsVoidOnceALeadLeftItsServer` fails under `faults/lead-lost-in-the-filling.patch`.
- `TestARunOnFilledStoresKnowsThemAndReadsTheirOldBlocks` plays on filled stores. With `-filled-rest=130s` it also shows that the leader reads the window's old blocks from its disk. Its sessions that are first quiet in the window come more than a second into it, since a server's reads count from the first reading in the window, of one a second.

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
- After each wait the slice reads its owner's key at the leader, and writes only if its own process stands there. After a refused row, place or mark it does the same. A slice that lost its claim writes nothing more. A slice renews its own claim only between its writes under it, since the new number would refuse them.
- A refused row's number is read before the owner's key. So a new owner that takes the slice in between and writes the row makes the late write a refused one; if it has not written the row yet, its own next write is refused, and it reads the row again.
- After a place or a mark without an answer the slice first writes its owner's key anew. The old write then can no longer land on a later one.
- The record has each slice's `notes` with their times: each wait with its kind and length, each request that ended at its limit, each new start of a log reader and each unknown error. `owner_reads` counts the reads of the owner's key. The summary has one line of their numbers. The waits of the replica's start, before it reads the log, are in none of them: it asks again there too, for its streams, its bucket, its claims and its readers.

A copy that is late because of such a wait counts as late.

- `TestAReplicaGoesOnAfterAServerIsKilled` kills the server that leads the metadata, and the one that leads the three stores.
  Nobody else writes to its log, so a number that the log refuses shows that an earlier try is stored. Each store elects its new leader by itself, so which writes meet the gap differs from run to run.
- `TestAReplicaTakesASliceAndOpensItsLogOnceTheServersAnswer` fails under `faults/slice-asked-for-once.patch`.
- `TestAWriteIsSentAgainForAsLongAsNoServerAnswers` fails under `faults/missing-answer-counts.patch`.
- `TestALateWriteCannotUndoANewerOne` fails under `faults/mark-under-the-old-claim.patch`.
- `TestAnOldOwnerWritesNoRowOverTheNewOwners` fails under `faults/claim-not-looked-at.patch`.
- `TestASliceWhoseLastPlaceIsNotStoredIsNotDone` fails under `faults/last-place-error-not-told.patch`.
- `TestASliceIsJudgedByThePlaceThatItStored` fails under `faults/place-judged-by-the-entries-passed.patch`.

## Rows

The harness writes a session's newest mailbox entry from the copy writer's stored `Header` and `Answer`, not from the queued `Copy`.
A covered request can name a standing gap.
That result makes a gap row.
The request's source message still settles even when its result names an entry already in the row.
What each entry leaves in the row is `state.ApplyEntry` and `state.ApplyList`, which the program uses too.

The plan of a replica that starts on [filled stores](#filled-stores) names each session's row, its revision and the number of the newest copy in the session's mailbox (`StandingRow`).
Without them its first writes to such a session are refused, which no owner that read its rows meets.
A list that a standing row already holds is not written again.
The record says how many rows and numbers the replica knew, and of how many sessions the server refused the first copy.
In a run that starts on empty stores all three are 0.
`TestAReplicaReplacesTheRowsThatStandAtItsStart` and `TestAReplicaWithoutStandingRowsWritesAsOneWithoutTheField` hold both.

## Order of the load

The loader waits until the log takes a session's list before it writes the day.
It asks with a publish that names another stream, which the log refuses and does not store. A server that has not heard of the lists' subjects answers that nobody takes it, and the client library would send such a message again later, behind the ones that followed it.
`TestTheDayKeepsItsOrderInALogThatTakesTheListsLate` adds the lists' subjects to the log while a load waits, and `faults/day-before-the-lists-are-taken.patch` drops the wait; the test must fail.
The test flushes its connection before it changes the log, since a message that counts as sent can still wait in the client's buffer.
