# The overload check

`overload.sh` runs INFRA-7287's checks `c-overload` and `c-live` on one machine.
It starts two Dispatch servers of one build behind one address and a worker of the same build beside them, loads them with production's mix, and judges what the clients and the servers saw.

It needs Linux without gVisor, since it pins each part to CPUs of its own and reads the machine's counters.
`OVERLOAD_CPUS` says how many CPUs each part gets; the default needs 45.
Postgres gets 8, a quarter of production's, so that the highest load uses it up and twice that load is an overload.
With 32 a single slow read ends the search long before the database is full.

## Run it

```bash
export OVERLOAD_BASE_SRC=/path/to/base OVERLOAD_HEAD_SRC=/path/to/head
packages/envoy/loadtest/overload.sh all
```

`overload.sh --help` lists the parts, which can also run one by one, and the settings.
The report is *overload/report.md* under `LOADTEST_ROOT`.

## What each part does

| Part | What it does |
| --- | --- |
| `prepare` | Builds both servers, writes and copies the made-up rows with the rig's own build, takes them to the head's schema, waits until the background work is quiet and keeps the result as a template. A second `prepare` goes on at the stage at which the first one stopped. |
| `install` | Makes the database again from the template, starts two servers of one build and waits until they are quiet. |
| `restart` | Starts the servers and the worker of the installed build again, on the rows and the database cache as they are. |
| `rebuild` | Builds `base` or `head` at another commit, on the rows that `prepare` made: a first look at a repair. |
| `lab` | Runs the lines of `testdata/overload-lab.txt` that it has not run yet, then fails, so that a Job with `OVERLOAD_FIX_REF` stays up and takes the next commit with its new lines. |
| `search` | Finds the highest load at which the limits hold for five minutes, on the base alone. Its last steps are of 5 %. |
| `series` | The check itself, in one run of one build: the highest load for five minutes, twice it for three, that load again, and six minutes later the way to Postgres frozen for 90 s. On the base it comes first: where the base misses at the first load, that load drops by 5 % and the series starts again. Before it each build runs two thirds of the load for five minutes on its fresh copy. Without a search the first load is the one in `testdata/overload-load.txt`. |
| `page` | `c-live`, on one build without load: a live page is open while the connections that requests use on its server are held for 20 s. Its person sends requests meanwhile, the page resumes from an earlier event, and the other server stores a new one. |
| `four` | Runs base, head, head and base at 90 % of that load. If the base misses in one, the load drops a step and the four run again. |
| `burst` | Holds the burst's multiple of the mean rate for ten minutes. The rate is chosen so that the burst is the reference load. With a seed after the build, the arrivals are others, for a second reading of one build. |
| `overload` | Sends twice the highest load for three minutes between two steps at the reference load, and more until 5 % of the answers are refusals. |
| `stalls` | Stalls the commits for 60 s, then freezes the way to Postgres for 90 s, without live pages. |
| `live` | R8 with 150 live pages open, at the load of the series or at the one given: closes every page's socket at once, and seven minutes later freezes the way to Postgres for 90 s. Every page must come back, no login may be called expired, and only from the freeze to a minute after it may a check go without an answer. |
| `listener` | Ends the listener without a warning two minutes into a steady rate of GitHub's deliveries, starts it again, and reports how long and how many deliveries were refused. It belongs to the test at ten times. |

`all` runs `prepare`, `search`, `series base`, `series head`, `page base`, `page head` and `report`.
The other parts are for questions beside the check.

## Whose Inbox the copies fill

Every question and every thread of the made-up rows waits on one person, so each copy makes that person's Inbox longer.
Autovacuum analyzes a table once a tenth of its rows have changed, and each session then plans its statements on that table again.
The large tables are a small part of production's, so `prepare` gives each the count of changes that its size in production asks for (`testdata/overload-rows.tsv`).
`prepare` therefore shares the questions and the threads out among several people, so that one person has those of one copy; `OVERLOAD_INBOX_COPIES` sets another number of copies.
The load reads the Inbox of each of them equally often.
A read still takes 0.5 to 0.6 s, and production's takes 0.2 s.

## How large the issues are

`seed-large` adds 20 issues to the seed, in a project of their own, with the sizes of the issues that production's readers open: 538 comments and 184 documents at the median, up to about 3,800 comments.
Each has one document of up to about 2,600 blocks, sized as the documents that production edits, and three of their specs are edited too.
`overload-mix` then writes a mix of its own for the runs, in which every read of an issue, every upload and comment on one, and every edit goes to these issues and their copies.
A share of 5.8 % of the edits goes to the specs, so that specs take 2.6 % of all new versions.
The page of each run ends with the texts that the server reads again for a new version; production read 510 for a spec, 17.2 for another document and 30.1 on average in hour 0 of 29 December 2026, and 574 for a spec over that whole day.
Most of those other documents have no text at all, and a few have hundreds.
All other issues stay small, so the tables are smaller than production's.
`OVERLOAD_LARGE_ISSUES=off` leaves the large issues out.
`OVERLOAD_UNSENT` names the entries that no run sends, by default the recording of a deploy: it writes an event to each issue with an open production check, a fifth of the made-up ones, and the events then come to about eight times production's.

## What the searches look for

With an empty `OVERLOAD_SEARCH_PROFILE` each search is for two common words, which costs the database a fifth of production's search.
The default, `search-profile.json`, draws the number of words, how common they are and the projects from production's searches of 29 December 2026.
Where the made-up rows hold no word of a class, the nearest class takes its place, and `search-plan.json` counts how often.

## How the pools are held

Each pool of a server gives its connections a name, and the shared pool gives none.
For the part `page`, the page's server reaches Postgres through a `loadgen proxy` of its own, which passes nothing on for the connections of the named pools, the new ones too, and closes nothing.
It holds the shared pool and the pool of the safe horizon.
A build that gives requests another pool needs its name in `-pools`.
The run is void if a read of the page's person got an answer from the database meanwhile, since the pools were then not held.

## The overload step against another installation

The overload step needs no part of this script.
It runs against any installation that is already up, such as a copy on a cluster:

```bash
loadgen run -source mix -allow-foreign <the endpoints and credentials of a replay> \
  -mix-hour 22 -rate-multiple "$reference" -warmup 5m -repeats clients \
  -steps reference=5m@1,overload=3m@2.2223,after=5m@1 -out "$run"
loadgen overload-judge -run "$run" -pods-events pods.jsonl -samples samples.jsonl -logs server-0.log,server-1.log
```

On a cluster, the pods' events and the readings come from its own records, in the form that `loadgen pods` and `loadgen overload-sample` write.

## How the verdict is reached

- **One table.** Each try of a request carries a `User-Agent` of its own, so the judge joins what the client saw with the server's own request line.
- **Response times** are the server's own. A try without a request line counts as slower than the limit.
- **Failures** are counted for each try: a 5xx answer, a refusal, an answer that was cut, or no answer.
- **A read that a second ask overtook** counts with its whole time.
  In a family that is judged on failures alone, it counts as a failure.
- **Successful answers** are counted in the minute in which they arrive.
- **The waits for a connection** of one request are added up, as `db_wait_ms` of its request line gives them.
  Each run's page counts, for each step, the requests that waited longer than 0.5, 1, 1.5 and 2 s.
  A request without a request line may have waited longer than each of them, so the page gives each share a second time with all of these requests in it.
  Beside the sum stand the first wait of each request, its longest later wait before a commit and its longest wait after one, each where a line of the run has it (`db_first_wait_ms`, `db_later_wait_ms`, `db_wait_after_commit_ms`).
  A line leaves one out where it is 0, and the first two hold only waits that a bound judges.
- **The waits for a connection by pool** come from the gauges of each server's pools, read twice a second.
  A caller queues only while every connection of the pool is in use, so no wait was longer than the time between two readings that found one free.
  This holds for each pool and for work that no request asked for, and it names the longest wait for a room's own connections.
- **A void run** is named with its reason, kept beside the others and made again once.
- **The time after the overload** counts from one minute after it up to the freeze, and the time after the freeze from one minute after that to the end.
- **A write that is stored twice** is found by its marker: each write carries its own, and after the run the database is asked how often it stands there.
  This covers the writes that got a successful answer in the end, with all their earlier tries.
- **The control** is the same series on the base.
  It has to fail line (e) after the overload, or the half of (c) that asks for 90 % of the answers.

## What stands in for production

- **The pass that packs stored versions** is off on both builds. The copy cannot repeat a packed version, and the pass would keep the background busy for hours.

- **The roles:** as in production, the two servers run `api,rooms` and the worker runs `worker`, so each has production's pools.
  The address hands the worker no connection.
  Production runs two workers.
- **CPUs:** a run in which the worker, the generator, the address or the proxy uses more than 80 % of its CPUs is void, and every run has to be made again with more of them.
  So begin with enough.
  A worker with production's 9 CPUs voids nothing.
- **Kubernetes:** `loadgen pods` asks production's three probes, takes a server that is not ready out of the address, and starts one again that is not alive, has ended or uses more memory than its limit.
- **The front door:** while no server is ready, the address answers 503 at once.
- **A disk that stalls:** each commit waits for a standby that does not exist. PostgreSQL would end that wait for a cancel request, which a stalled disk does not do, so the proxy holds the cancel requests back.
- **A database that nobody reaches:** the proxy before Postgres passes nothing on and closes nothing.
