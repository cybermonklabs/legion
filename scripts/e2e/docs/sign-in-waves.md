# sign-in-waves.sh

Tools: `go`, `git`, `python3`, `tar`, `sha256sum`.

After a restart of the NATS hub, every agent session signs in again at once.
This script measures such a wave: how late the last session is in, and how many the auth service (`cipherd`) refuses at first.
It compares the checkout with the commit that `--baseline` names, on one PostgreSQL server whose commits it can make stand still.

It is no script step of [`daemon-go-job.sh`](daemon-go-job.md) and writes no receipt.

## Run it

Run it on the build service, not in a shared pod.
A full load needs 16 processors for the driver and the auth services, 8 for PostgreSQL, and the kind of disk that you want to know about.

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

- `--compile-only` builds everything and measures nothing.

- `LEGION_WAVES_MORE="<name>=<commit> ..."` adds sides.
  A name that begins with `legacy` makes a side that offers the old path alone.

- `LEGION_WAVES_PLAN` is `stops`, the default, or `alone`.

## The sides

Each side has a real NATS server, databases of its own, a stand-in for Dispatch and two processes of the auth service in one queue group.
Its sessions belong to 40 people, all of them full members.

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

- In every wave, with a hang or without, the candidate's median wave refuses no more than that of `main`.

- No connection of the candidate is cut after it got in, and no session is without a stored path.

- In the plan `alone`, a hang of up to 500 ms refuses no session of the candidate.

A wave is not measured, and the run fails, where a process did not log `NATS connection cut` with the `state` `on`, or where a table did not hold the ended rows right before the wave.

A wave in which a process lost its connection to the hub, or the kernel dropped a connection, is not measured, and the run fails.
The same holds for a wave with a hang that was over before the commits stopped, as a wave of a few hundred sessions is.
The driver makes a small commit of its own every 10 ms.
The longest of them shows that the commits stood still, and it can be 10 ms shorter than the hang.
Where those of 10 ms and more took over 500 ms together in a wave's first three seconds, without the hang itself, the disk had a slow stretch.
The table shows the ratio also without these waves.
Where the two ratios fall on different sides of 1.2, nothing is decided, and the run fails.

Only a run of `stops` with 21,700 sessions and at least five rounds qualifies.

The judge also takes the events of an earlier run, without a new one:

```sh
python3 scripts/e2e/lib/sign-in-waves-judge.py /work/waves/events.jsonl /work/waves/summary.json
```

It writes the verdict into the second file, prints the table and each missed limit, and ends with 1 where the run fails.

## The evidence

- `events.jsonl` has one line for each wave, with the refusals by what the client was told and by the auth service's own reason.
  `connection_cut` is the state of the cut that each process logged, and `ended_rows` the rows of each table of ended pods and accounts right before the wave.
  The script prints each of these lines at once, after the word `WAVES`, so the output of a run that was cut off still has its finished waves.

- `summary.json` is the verdict with its table.

- `commits` and `binaries` name what was measured.

- `driver.log` and one log for each process say the rest.
  The requests that give the sessions their tokens are not in it.
