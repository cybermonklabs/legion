# sign-in-waves.sh

Tools: `go`, `git`, `python3`, `tar`, `sha256sum`, and with `--commit-us` also `cc` and `taskset`, and `curl` where `PGBIN` is not set.

After a restart of the NATS hub, every agent session signs in again at once.
This script measures such a wave: how late the last session is in, and how many the auth service (`cipherd`) refuses at first.
It compares the checkout with the commit that `--baseline` names, on one PostgreSQL server whose commits it can make stand still.

It is no script step of [`daemon-go-job.sh`](daemon-go-job.md) and writes no receipt.

## Run it

Run it on the build service, not in a shared pod.
A full load needs 16 processors for the driver and the auth services, 8 for PostgreSQL, and the kind of disk that you want to know about.
Where the processes have a limit, give the driver and the hubs 16 beside what the processes of one side may use together.

`LEGION_TEST_PG_DSN` must name an isolated PostgreSQL server on the loopback address, with a superuser.
The script stops the commits of the whole server, so nothing else may use it.
The server must run with `fsync`, `full_page_writes` and `synchronous_commit` on; the driver refuses another one.

```sh
bash scripts/e2e/sign-in-waves.sh --baseline <40-character-commit> --evidence-dir /work/waves
```

- `--sessions` is the size of a wave, 21,700 by default and at most.

- `--rounds` is how many waves of each kind every side gets, five by default.

- `--hangs` are the times in milliseconds for which the commits stand still, `0,200,500,1000` by default.

- `--ended-rows` is how many ended pods and Google accounts, half of each, every side holds in its databases, from 0 to 200,000.
  The default is 0.
  None of them belongs to a session of the wave.

- `--copies` is how many processes of the auth service each side has, from 1 to 9.

- `--processors` is how many processors each of these processes may use, by `GOMAXPROCS`, from 1 to 99.
  Go takes the same number by itself in a pod with that limit.

- `--pool-connections` is how many connections a process holds at most in each of its pools, from 1 to 64.
  It sets `pool_max_conns` for the two databases, and `BROKER_NATS_PATH_POOL_SIZE` for the pool in which a sign-in reads and stores its path.
  The pools for the hold and for the ended rights keep their own sizes.
  With `--processors` the default is 8, which is what a pool takes by itself on a machine with eight processors.
  A limit on a process's processors does not change that number.
  The run ends before the first wave where all processes together can open more connections than the PostgreSQL server takes.

- `--commit-us` is how many microseconds one commit takes on production's database server, or 0 where nobody knows it.
  Measure it as the driver does: the middle one of 1,000 inserts of one row, one after another.
  Leave out what the network adds, since the run has none.
  With it the script starts a PostgreSQL server of its own ("The disk").

- `--projects` is over how many projects the 40 people are spread, from 1, the default, to 40.

- `--judge` adds the side `judged`.
  It runs the candidate's program, and beside each of its processes `envoy-login` as the judge.
  The judge decides about each sign-in too, answers none, and asks that process about the tokens.

- `--compile-only` builds everything and measures nothing.

- `LEGION_WAVES_MORE="<name>=<commit> ..."` adds sides.
  A name that begins with `legacy` makes a side that offers the old path alone.

- `LEGION_WAVES_PLAN` is `stops`, the default, or `alone`.

## At an installation's size

With `--copies` and `--processors` the run has the size of an installation, such as three processes with two processors each:

```sh
bash scripts/e2e/sign-in-waves.sh --baseline <40-character-commit> --evidence-dir /work/waves --copies 3 --processors 2
```

- Without `--processors` no process has a limit, and the run says nothing about an installation.

- Every side gets the same size, so the sides stay comparable.

- Each new connection for token requests goes to the next process of the side, as a Service shares them out in a cluster.
  It waits while 256 others wait until that process takes them, so the kernel drops none.
  Nothing holds connections back from a real process in that way.
  Without the three options every token request goes to the first process.

- Each round of the plan `stops` also has a wave `again`, on `main` alone.
  A run without one of the three options has none.

Without the three options each side has two processes without a limit.

## The disk

How long a wave takes depends on how long the disk takes for one commit, and a build machine's disk can be faster than production's, and change from run to run.
With `--commit-us` the script starts a PostgreSQL server of its own, in which one commit takes at least the named time, and never less than 600 µs:

- A write of the log that the disk ends sooner waits until its shortest time is over.
  A write that takes longer waits no more.

- The shortest time is not lowered where the disk itself is slower than that, since it can be fast again in the same round.
  With the shortest rest of a commit that the run has measured so far it makes at least 30 µs more than the named time.
  So a commit takes that time also where the disk ends its write at once, and where the rest gets a little shorter later.

- The driver measures a commit before each round, and sets that shortest time until a commit takes 30 to 90 µs more than wanted.
  So the time holds where the disk gets a little faster during a round.
  It measures once more at the end.
  A commit is an insert of one row, 1,000 of them one after another, and the middle one of their times counts.

- The server has eight processors of its own, in whole cores, and the driver, the hubs and the processes have all others, up to the limit of the pod.
  So the run needs as many processors more, and no other server:
  `LEGION_TEST_PG_DSN` is not read.

- The server runs with the settings of the test service and with safe writes.
  Its programs are those in the directory `PGBIN`, or else the ones that `//bazel/postgres` pins, which the script downloads.

Without `--commit-us` the run takes the server of `LEGION_TEST_PG_DSN` with the disk that it has.

## The sides

Each side has a real NATS server, databases of its own, a stand-in for Dispatch and its processes of the auth service in one queue group.
Its sessions belong to 40 people, all of them full members, in one project or in as many as `--projects` names.

Every side cuts the connections of ended rights, since only such an auth service asks for the ended pods and accounts at a sign-in.
So the baseline and each further side must know `BROKER_NATS_SERVER_NAMES` and a `connection-cut` entry of `BROKER_NATS_SERVICES`.
The ended rows stand in `nats_ended` of the login's database, and on a side that has the table also in `service_ends` of the broker's database.

- `legacy` is the baseline commit where it offers the mail path `legacy` alone.

- `main` is the baseline commit with the path `native`.

- `candidate` is the checkout with the path `native`.

## The waves

All sessions of a side sign in at once.
One that is refused tries again after two to three seconds, as a client does, until it is in.
At most 512 connections wait for the hub's greeting at the same moment, equally on each side.

The plan `stops` has three kinds of wave:

- `new`: no session has a stored path or a list of projects.

- `known`: each session has both.

- `over`: each session has a path, but its list has ended, as after a long outage.
  The side `legacy` has no lists, so its wave is one of `known`.

A wave `again` shows how long a real return takes, where the others compare two builds:

- It stands for a long outage, the harder case: no session's list stands any more, and each path was last used two days ago.
  So each sign-in stores its list and that its path is in use.

- Nobody can name a path while the sessions fetch their tokens, as in an outage of the login's database, so each token says `try_again`.
  The driver locks the table `session_paths` for that time.

- It begins harder than a real return, so its times are rather too long.
  Every session dials and asks for a token at the same moment and with its shortest waits.
  After a real outage most sessions are at their longer waits, and so they come spread over time.

- Then the paths are there again, and the wave begins.
  Each session asks the auth service for a second token and dials the hub beside that.
  The hub refuses it until it has that token, and then it dials at once.

- One more person, in a project of their own, loses it in second 3.
  Each process gave ten of their sessions a token, and all of these are in before the wave.
  The loss goes to the first process alone, as Dispatch sends it (`POST /v1/access-losses`), and again each second until that one says yes.
  These sessions, and the one of somebody else who stays, count in no other number.

- A session that the hub refuses waits as the TypeScript client does: 2 to 4 seconds, twice as long each time, and 10 to 20 at most.
  The wait counts from the start of its last try.
  So does a connection that stood before (`brokerRedialDelays`).
  A session that only starts then waits in another way (`connectNats`, `MailDial`): after each failure, and with `MailDial` for up to 30 seconds.

- At the second "Authorization Violation" a session drops its token, gets another one from the auth service, and dials again at once.
  It does that once.

- A token request that brings no usable token is repeated after 30 seconds while the session holds a token that still stands.
  Without one it is repeated after 7.5 to 15 seconds, then twice as long each time, and after 30 to 60 at most.
  It waits longer where the auth service asks for that.

- Every token stands for an hour, so no session needs another one because its own is about to end.
  Where a token stands for a shorter time than the return takes, real sessions ask for more tokens than here.

- The wave may take ten minutes and always leaves its record, also where sessions are still out.
  Any other wave ends the run after five minutes.

Beside each of these waves a service signs in every 200 milliseconds, each time on a connection of its own and with a Kubernetes token.
The next one begins also where the one before still waits.
So the run shows whether the rush of the sessions keeps a service out.

In a wave with a hang, the commits stop one second after its start.
They wait for a standby server that does not exist, after their own flush, and reads go on.
That is how a disk that does not answer looks to the auth service.
The sides take turns, and each turn begins with another one.

The plan `alone` signs in with one session after another while the commits stand still.
It shows what a hang does to a sign-in that shares its commit with nobody.

## The verdict

`sign-in-waves-judge.py` compares each wave's last sign-in with the one of `legacy` in the same turn, and takes the median of these ratios.

- Without a hang and up to 500 ms, the candidate's ratio is at most 1.2.

- Above 500 ms, the candidate's ratio is at most 0.1 higher than that of `main`.

- No connection of the candidate is cut after it got in, and no session is without a stored path.

- In the plan `alone`, a hang of up to 500 ms refuses no session of the candidate.

- A wave `again` runs on `main` alone, and only with `--copies`, `--processors` or `--pool-connections`.
  So its two limits below hold the baseline, and a run can qualify that never tried them on the candidate.
  To hold a build to them, name its commit as the baseline.

- In each wave `again`, all sessions are in after five minutes, and no connection is cut after it got in.
  The wave is not measured where the sessions that were in are not as many as the paths that were stored as in use.

- In each wave `again`, all connections of the person who loses a project are gone within ten seconds, and the connection of somebody who lost nothing stays.
  The wave is not measured where its record tells of no loss, where the first process never took it, or where the last session was in before it.

- The time without a beat and the time without a look in such a wave are told and not judged, but the wave is not measured where one of them could not be read.

The refusals of the sessions are told and not judged: the table has the median of each side, and its ratio to that of `main` (`refused_to_main`).
What counts is when the last session is in, and a better build can refuse more, since a session that is refused sooner also asks again sooner.
Two equal builds differ by a third from wave to wave.

The sign-ins of the service are told and not judged yet, so a run that passes does not show that services get in.
`services_judged` in `summary.json` says so too.
`service_sign_ins` and `service_refused` count over all rounds, and `service_ms` is the slowest one that got in, in the median wave.
With `SERVICES_JUDGED` in the judge, a run fails where a service is refused beside a wave of the candidate or a wave `again`.

The judge takes the number of processes from the record of the run.
A wave is not measured, and the run fails, where a process did not log `NATS connection cut` with the `state` `on`, or where a table did not hold the ended rows right before the wave.

A wave in which a process lost its connection to the hub, or the kernel dropped a connection, is not measured, and the run fails.
The same holds for a wave with a hang that was over before the commits stopped, as a wave of a few hundred sessions is.
The driver makes a small commit of its own every 10 ms.
The longest of them shows that the commits stood still, and it can be 10 ms shorter than the hang.
Where those of 10 ms and more took over 500 ms together in a wave's first three seconds, without the hang itself, the disk had a slow stretch.
The table shows the ratio also without these waves.
Where the two ratios fall on different sides of 1.2, nothing is decided, and the run fails.

The second table says what the processes used, and it judges nothing.
For each process, and for the pod that holds the driver, the hubs and the processes, without a PostgreSQL server of the script's own, it counts two kinds of seconds in which sessions were still out.
In `full_s` it used nine tenths of its processors or more, and in `idle_s` less than a quarter.
`refused_full` and `refused_idle` are the refusals of the whole side in these seconds.
`highest` is the largest share of its processors that it used in one second, and shows a process that was nearly full.
A last part of less than half a second does not count there.
Processes that are full at first and idle later are the limit all the same, since whoever they refuse at first waits up to 20 seconds.
A pod that is full takes processors from the processes, so its run needs more of them.

Only a run of `stops` with 21,700 sessions and at least five rounds qualifies, and only where its commits are like production's:

- `--commit-us` named production's time.

- A commit was measured before each round and at the end, each round has its shortest time of a write, and none took less than the wanted time, at the start or the end of a round.

- The lowest of these times and the shortest rest of a commit beside its write (`rest_us`, `beside_us`) in the whole run are together no less than the wanted time, also where the disk was slower at that moment.

- No rest is longer than the write it stands beside.
  From about 5 ms for a write, half of the driver's commits first wait for another connection's write, and the rest no longer says what a commit itself takes.

Where the disk is slower than wanted, the run still counts, and a line says how long its commits took.

The judge also takes the events of an earlier run, without a new one:

```sh
python3 scripts/e2e/lib/sign-in-waves-judge.py /work/waves/events.jsonl /work/waves/summary.json
```

It writes the verdict into the second file, prints the table and each missed limit, and ends with 1 where the run fails.

## The evidence

- `events.jsonl` has one line for each wave, with the refusals by what the client was told and by the auth service's own reason.
  `connection_cut` is the state of the cut that each process logged, and `ended_rows` the rows of each table of ended pods and accounts right before the wave.
  `seconds` has one entry for each second from the start of the wave until the last session was in: how many were in, how many were refused in it, and the processor time in ms of each process and of the pod.
  A wave `again` also says how many sessions were in after five minutes, how many dropped their token (`refused_twice`), how many refusals met a session whose token named no path (`refused_without_a_path`), how many paths were stored as in use (`renewed`), what came of the token requests that brought no usable token (`tokens`, a refused one by its status and the last sentence of its answer), and when the last token came.
  `longest_without_beat_ms` is the longest time in the wave that one of the processes went without a beat, and `longest_without_look_ms` the longest time in which none of them was done with a look for ended rights.
  A process beats every 5 seconds and looks every 2, and both times are read from the databases five times a second.
  Each can be too long by the time from one question to the next answer, but never too short.
  Where one of them could not be read, or not within ten seconds, it is `null`.
  `longest_without_own_look_ms` is for each process the longest time in which its counter of the last look stood still.
  It can be about a second too long, and longer where the process answers late, but never too short.
  A process reads that counter at the start of each look, and it says when any process last finished one.
  So it stands still where this process begins no look, and also where none finishes one.
  `loss` tells of the person who lost a project: when each connection was gone after the loss was first sent, by the process that gave its token (`gone_ms`), and what the first process answered (`answers`).
  `service` tells of the service beside the wave: how often it signed in and was refused, what it was told then, and how long the slowest of its other sign-ins took.
  `refused_at_ms` has for each refusal when that sign-in began, from the start of the wave, and how long it waited for its answer.
  `judged` says for the side `judged` how many sign-ins its judges would have let in, and how many not, by their reason.
  A wave there is not measured where its judges took fewer sign-ins than it has sessions.
  In `seconds` its judges come after its processes of the auth service.
  `service_reasons` has the auth service's own reasons for refusing services.
  It also counts its own sign-in for the cut of connections.
  A sign-in that it dropped unread stands with the sessions in `reasons`, since it does not know whose that was, so a refused service can lack its reason.
  A line `broken_wave` is a wave whose record is not whole, since the driver ended after it, as where a process died.
  A line `tokens` says which requests were sent again while the sessions got their tokens between the waves.
  The script prints each of these lines at once, after the word `WAVES`, so the output of a run that was cut off still has its finished waves.

  The first lines are the database's settings and the configuration, with the number of processes and projects, the processors of each process and of the pod, the connections of a pool, the time between two sign-ins of the service, and the client's waits at the hub and for a token.

- The lines `commit` in `events.jsonl` come with `--commit-us`.
  One before each round says how long a commit took before (`before_us`), the shortest time of a write that was set then (`floor_us`), and how long a commit, the write in it and the rest of it take since (`one_commit_us`, `write_us`, `beside_us`).
  The rest is the time of a commit less its own write, and the middle one of all commits that made one write of their own.
  `rest_us` is the shortest such rest that the run has measured up to there, also before a round and in each try.
  `settled` says whether a commit takes 30 to 90 µs more than wanted.
  Where it is not and a write takes clearly longer than `floor_us`, the disk was the slow part.
  Else the rest has become longer since the shortest one, and a commit takes more than that by the difference.
  The last one stands at the end of the run.

- `summary.json` is the verdict with its tables.

- `commits` and `binaries` name what was measured.

- `driver.log`, one log for each process, and `postgres.log` of the script's own server say the rest.
  The requests that give the sessions their tokens are not in it.
