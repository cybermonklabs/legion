# Dispatch load test

This package measures Dispatch and the Envoy listener under a known load on a stack of their own, and writes tables of what happened.
It changes no Dispatch, listener or outbox code: a change is measured by running the same step on the build before it and on the build after it, and comparing the two rows.

Never point a load-generating command at production or at a pod's live listener: a step writes comments and document versions at the rate it is given.

| Part | What it does | Start with |
| --- | --- | --- |
| [Local stack](#local-stack) | Postgres 18, a latency proxy, NATS JetStream, the listener and Dispatch on one Linux machine, and the seed every step starts from. | `stack.sh` |
| [A step](#run-a-step) | One measured window of writes, reads, sessions, dashboard streams and, on request, document editors. | `run-step.sh` |
| [The series](#the-series) | Six steps from 0.25x to 10x, each from a fresh reset. | `run-series.sh` |
| [The listener restart](#restarts) | A step whose listener is killed in the middle of its window. | `restart-step.sh` |
| [The polls run](#the-polls-run) | Dispatch's two polls at ten times production's mean rates, at a base and a head commit. | `polls-limits.sh` |
| [The read-limits run](#the-read-limits-run) | The ask, Inbox, comment-thread and references reads at one commit, each route judged on the read limits. | `read-limits.sh` |
| [Replay](#replay) | A project's real write log, re-sent on a restored copy of that project. | `run-step.sh --replay` |
| [Cluster copy](#cluster-copy) | The series, an hour, the replay and the open-documents drive on a full-size copy in a Kubernetes namespace. | `cluster/cluster.sh` |
| [VM deployment](#vm-deployment) | The spec loop's load on virtual machines and a Cloud SQL instance of their own. | `vm/vm.sh` |
| [Jobs](#steps-in-a-kubernetes-job) | The agents lists' read limits, the issue list's checks and the cost of the continued issue lists in a Kubernetes Job. | `job/` |

This guide says what each part is for, how the parts fit together and how to read what they write.
Each command and flag is described by its own help ([Command help](#command-help)).

## Requirements

- A Linux machine: the samplers read `/proc` and the cgroup files.
  The local stack's rates are sized for 2 vCPUs, the shape of a Legion issue pod.

- No other heavy work on the machine during a step, since it is in every reading the step takes ([CPU lists and the quiet box](#cpu-lists-and-the-quiet-box)).

- One run at a time on a `LOADTEST_ROOT` ([One run at a time](#one-run-at-a-time)).

- The Go toolchain: `stack.sh setup` builds the binaries and `nats-server`, and `loadgen tables` uses `go tool pprof`.

- A native PostgreSQL 18 installation with `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump` and `pg_restore` in one bin directory, whose extension directory supplies `vector`, contrib `btree_gin`, and `pg_textsearch` at default version 1.5.1.
  The default is `/usr/lib/postgresql/18/bin`, as in the worker image (`packages/daemon/docker/worker.Dockerfile`).
  `setup` checks the extensions through that installation's own `pg_config`; the local stack installs and changes none of these files, and needs no Docker, Python or `uv`.
  The read-limits run needs contrib `pg_stat_statements` there too, and GNU `dd` with `iflag=nocache`.

- `jq`, `curl` and `flock`; `taskset` when a CPU list is set; GNU `find` 4.9 or later.
  Without `git`, the build commit is recorded as `unknown`.

- `python3` 3.9 or later for `cluster.sh up --stored-order-source` and for `cluster.test.sh`'s `stored-order-overlays` part.

- Disk under `LOADTEST_ROOT` for the binaries, the Postgres data (the seed template and each step's copy of it) and the step directories.
  The `--corpus dispatch-seed` seed is about 15 GB and is held twice while a step runs, so that root needs about 40 GB.

### Existing roots

`setup`, `start` and the database commands refuse a data directory of another PostgreSQL major, recorded version or binary directory before they change anything, and delete nothing.
For a root made by PostgreSQL 16, run `stack.sh stop` on it, then `setup`, `start` and `seed` under a new `LOADTEST_ROOT`.
To keep its data, use PostgreSQL's logical dump and restore into a separate PostgreSQL 18 root with the new installation's clients, and keep the old root until the new one is checked.
Never copy a PostgreSQL 16 data directory, or its seed and replay records, into a new root.

### Environment

| Variable | What it sets |
| --- | --- |
| `LOADTEST_ROOT` | The directory of the stack's state, binaries and step output. Default `${TMPDIR:-/tmp}/dispatch-loadtest`. |
| `LOADTEST_SRC` | The checkout `setup` builds `loadgen`, the listener and, unless one of the next two names another, Dispatch from. Default: the script's own. |
| `LOADTEST_DISPATCH_SRC` | The checkout `setup` builds `envoy-dispatch` from; it need not hold this package. |
| `LOADTEST_DISPATCH_COMMIT` | A commit of `LOADTEST_SRC` that `setup` builds `envoy-dispatch` alone from, ahead of `LOADTEST_DISPATCH_SRC`. |
| `LOADTEST_PG_BINDIR`, `LOADTEST_PG_LOCALE` | The PostgreSQL 18 bin directory, and the libc locale of the cluster (`C` by default; production's is `en_US.UTF8`). `setup` records both, and later commands refuse another. |
| `LOADTEST_*_PORT` | Each port, in place of the root's default (below). |
| `LOADTEST_PROXY_RTT`, `LOADTEST_PG_DIRECT` | The round trip the Postgres latency proxy adds (default `1ms`), and `1` to connect Dispatch to Postgres without it. |
| `LOADTEST_DISPATCH_ENV` | A file of `NAME=value` lines added to Dispatch's environment, so a key never reaches an argument list; its line wins over the stack's. |
| `LOADTEST_GOMAXPROCS` | Dispatch's `GOMAXPROCS`. Default: the server list's CPU count, else the machine's; another value beside a server list is refused. |
| `LOADTEST_SERVER_CPUS`, `LOADTEST_GENERATOR_CPUS` | The CPU lists of the stack and of `loadgen`, as `taskset -c` reads them; the generator's may be `auto`. |
| `LOADTEST_MAX_BUSY_BEFORE`, `LOADTEST_QUIET_WAIT` | The busiest the machine may be for a step to start (default `0.10`; `1` lets every reading through), and the seconds a step waits for it (default `900`). |
| `LOADTEST_NO_RESUME` | `1` leaves the resume point out of every session's registration. |
| `LOADTEST_ISSUE_LIST_PROFILE` | `tenfold` seeds the issue list's corpus at ten times the data, `tenth` at a tenth, to try the harness. |
| `LOADTEST_LISTENER_CENSUS` | The default of `loadgen run -listener-census` under `stack.sh loadgen`. |
| `LOADTEST_REPLAY_ISSUE`, `DISPATCH_URL`, `DISPATCH_TOKEN_FILE` | The replay's inputs ([Replay](#replay)). |

`stack.sh --help` names each port's variable and describes the variables that this table leaves out.
Every process listens on `127.0.0.1`.
A hash of the root's physical path picks its block of ports below the machine's ephemeral range, so two roots on one machine almost always differ, and no outgoing connection takes a stack port before its process binds it.
`start` refuses a port another process holds; `setup` records the ports in `$LOADTEST_ROOT/stack.json`, and `stack.sh status` prints them.
Every stack process starts under `env -i`, so the caller's `DISPATCH_URL`, `ENVOY_URL`, `AWS_*` and `HOME` never reach it; its `HOME` is `$LOADTEST_ROOT/home`, which keeps Dispatch's signing key across steps.

## Local stack

The local stack runs these processes on one machine:

- **Postgres 18** with `max_connections 800`, `shared_buffers 1GB`, durable commits, `log_min_duration_statement 50ms`, `log_lock_waits`, `track_commit_timestamp` (for the delivery latency from commit), `track_wal_io_timing`, and TCP only; logs in `$LOADTEST_ROOT/pg/log`.
  Every start preloads `pg_textsearch` with `compress_segments` off, as production's Cloud SQL flag does, since `pg_textsearch` 1.5.1 cannot read a compressed posting block near a segment's end ([timescale/pg_textsearch#584](https://github.com/timescale/pg_textsearch/issues/584)).

- **The latency proxy** (`loadgen proxy`) between Dispatch and Postgres, which holds each chunk for half its round trip each way and counts the wire protocol; gVisor oversleeps short sleeps, so it adds more than its nominal round trip there.

- **NATS** with JetStream, on a fresh store at each start, and **the listener**, with a random API token.

- **Dispatch**, with a random agent token and header identity (`X-Dispatch-User`); with no cloud credentials it computes no embeddings, and search falls back to keywords.

`stack.json` (mode 600) records the stack's name, tokens, ports, pids, Postgres installation and how Dispatch was started; `loadgen` reads every endpoint and token from it.
A run goes `stack.sh setup`, `start`, `seed`, then `reset` and the load for each step, and `stop`.
`run-step.sh` runs the first three itself (an incremental build, then a `start` and a `seed` that do nothing once done), so it is the one command from a fresh checkout.
`stack.sh loadgen <command>` runs the built `loadgen` with the stack's environment from `$LOADTEST_ROOT`, so give it absolute paths.

### The seed

`stack.sh seed` makes the template `dispatch_seed` that every reset copies:

1. `loadgen seed`: 1,000 issues in 4 projects (`LGA` to `LGD`), a spec per issue (every fifth 40 to 50 KB, the rest 4 to 12 KB, each with a `Revision token r0` line and requirement cells), 8 comments per issue (half anchored), and issue i routed to session `ses-lg-<i>`.

2. `loadgen seed-refs`: 1,000 cited documents with 19,471 versions sized from [refs-sample-2026-10-27.json](refs-sample-2026-10-27.json), and 310 `references.md` documents citing them.

3. `loadgen seed-finish`: waits for the outbox and Dispatch's block-index backfill, deletes every idempotency key (`request_keys`), runs `vacuum analyze` and installs [commit-trigger.sql](commit-trigger.sql), which records each marked event in `public.loadtest_event_commits`.

4. Dispatch stops, `seed.meta.json` is written, and the database becomes the template.

On a 2-vCPU machine, `loadgen seed` with its block-index wait takes 14 to 27 minutes, and `seed-refs` about 23 more.
`seed.json` holds what a step draws from; `seed.meta.json` holds the seed's migrations, the build that made it, its counts and its corpus.
A kept seed is reused after a check of its migration ledger; `--force` seeds again.
Options add to it:

- `--corpus dispatch-seed` first fills the database with `cmd/dispatch-seed` at ten times production's rows, from the Dispatch build's own tree, and adds the list seed (`loadgen seed-lists`) and the people's agent tokens in `tokens.json`; `LOADTEST_CORPUS_DUMP_OUT` and `_IN` keep that database and use it again (`stack.sh --help`).

- `--corpus issue-lists` writes the issue list's corpus (`loadgen seed-issue-lists`) into `issue-list-corpus.json`, then the tokens (`loadgen seed-tokens`); reseed with `--force` when `LOADTEST_ISSUE_LIST_PROFILE` changes.

- `--corpus issue-list-scale` writes that corpus scaled to `LOADTEST_ISSUE_LIST_ISSUES` issues (`loadgen seed-issue-lists -issues`), on a database with no other seed.
  The continuation cost run seeds 178,440, ten times production's 17,844 issues of 2026-12-03: its largest list must hold exactly the corpus's issues, so that its last page lies in a known chunk.

- `--polls` adds the polls run's fixtures (`loadgen seed-polls`).

- `--asks-census FILE` adds the asks, threads and inbound references that a counts-only census such as [asks-census-2026-12-03.json](asks-census-2026-12-03.json) gives (`loadgen seed-asks`); another census needs `--force`.

- `--min-events N` clones comment events until the event log holds N rows; a stale socket needs 12,601.

`seed` asks the built `loadgen` for the commands a corpus needs before it drops anything, so the old seed stays when it cannot finish.

### The spec loop's seed and the stub embedder

The spec loop's seed is planned from [proposals-64796913-byid.tsv](proposals-64796913-byid.tsv): 891 proposals, each an issue whose requirement ids are comment threads on its part documents, with review pages.
`loop-seed-plan` (no stack), `loop-seed-write`, `loop-seed-check` and `loop-seed-export` run in that order; the last writes the `loopseed.seed.json` a step reads.
The plan keeps every record under Dispatch's caps, since a write past one is a refusal.
`loop-seed-write` records each object in `public.loadtest_loop_ids` as it is made, so a second run writes only what is missing.
The package's four tables live in `public`, and every statement names the schema: a schema named as the login stands before `public` in the default `search_path`, and Dispatch would build an empty copy of its schema there.

A step that starts while the deployment still embeds its seed measures that work, so `loadgen seed-finish` given a Dispatch URL waits until nothing lacks a vector, and refuses where waiting cannot help.
`loadgen stub-embed` stands in for the Azure embeddings endpoint: Dispatch's own client contract over https, each vector derived from its text alone; Dispatch's token budget sets the pace.
These lines in the `LOADTEST_DISPATCH_ENV` file point the local Dispatch at it:

```text
DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=https://127.0.0.1:8443
DISPATCH_AZURE_EMBED_KEY=<the key in the stub's key file>
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000
SSL_CERT_FILE=<the certificate the stub wrote>
```

### The reset

`stack.sh reset` checks the template's migration ledger against the build, stops Dispatch and the listener, makes database `dispatch` again from the template, restarts NATS on a fresh store and the listener, and starts Dispatch.
A build with `envoy-dispatch migrate` runs it first and is started with `DISPATCH_MIGRATE_STEP=on`; the reset waits for `/readyz`, then for `/healthz` to report `ok` and `nats`, and stops with the end of Dispatch's log when either fails.

### Before and after across commits

Run both builds on one seed with one `loadgen`: keep `LOADTEST_SRC` on this checkout and name the other Dispatch in `LOADTEST_DISPATCH_SRC` or `LOADTEST_DISPATCH_COMMIT`.
`stack.sh seed` builds nothing, so `setup` with the seeding checkout comes first.

Dispatch no longer runs ten one-time fills of earlier releases.
A build that does not descend from `fd07553d` still runs them, so it needs a seed of its own; on the seed of a build that has dropped the fills' tables it cannot start, and on another newer seed it would run them inside the window.
The stack, the cluster copy and the VM deployment refuse a seed that lacks a retired fill's creating migration that the build holds, and a build that lacks a migration the seed holds.
Nothing checks that an older build's fills ended on its own seed: run the query under "Migrations" in `docs/site/src/content/docs/dispatch/running-dispatch.md` on `dispatch_seed` first; it must answer `0`.
On another answer, run that Dispatch on the template itself: after `stack.sh reset`, run `stack.sh stop dispatch`, set `dispatch_db` to `dispatch_seed` in `stack.json`, and run `stack.sh start-dispatch`; once the query answers `0`, stop Dispatch again before the steps.

One step's committed rate varies from run to run, and the CPU readings see only this machine.
So interleave at least five runs of each build on one quiet machine in one session, and compare medians.

### The guard

`loadgen run`, `seed`, `seed-refs`, `refs-shape` and `refs-fetch` resolve endpoints and tokens from `stack.json` and refuse differing endpoint flags unless `-allow-foreign` is given; with it, endpoints and tokens come from their own flags.
`refs-census` instead sends the token in `--token-file` to the explicit HTTP(S) `--dispatch` endpoint without comparing it with the stack.
On another stack, a command using people's tokens needs `-tokens` or `-tokens-out`.
Before writing, `run` and `seed` check both tokens; with `-allow-foreign`, set `-nats-server-name` to check NATS too.
Use mode-600 credential files; modes are not checked.
Avoid credentials in foreign NATS URLs: they reach process arguments.

### Differences from production

- The generator and the server share one small machine; production's Dispatch has 16 CPUs and a 16-vCPU database, so Dispatch fails here at a lower load, by the same mechanism.

- Under gVisor each system call costs more, so Dispatch's CPU per operation is higher.

- Postgres is local and behind the latency proxy.

- People are a header identity and agents the stack's bearer, not cookies.

- No embeddings, and 1,000 synthetic issues; a replay starts on a project's real sizes.

- Only a step with editors opens document websockets, and the dashboard streams hold no query cache.

- One Dispatch, one NATS server and one listener.

## Run a step

```bash
packages/envoy/loadtest/run-step.sh <name> --events <writes/s> --sessions <n> --requests <reads/s> [flags]
packages/envoy/loadtest/run-step.sh step-1x --events 4 --sessions 400 --requests 60
```

The name holds at most 184 letters, digits, `.`, `_` and `-`; to run a name again, remove its step directory.
`run-step.sh --help` gives every flag.
A step runs, under the root's run lock:

1. `stack.sh setup`, incremental, so a step runs the checkout's current code.

2. `stack.sh start` and `seed`.

3. The migration check ([Before and after across commits](#before-and-after-across-commits)).

4. The quiet-box gate, then `stack.sh reset`.

5. A `--preflight` command and a `--before-window` script, then `loadgen probe` under `--probe`.

6. `loadgen run`, which runs a `--before-generators` command once its sessions are set up, and writes the step's files.

7. Dispatch stops; the rest of the stack runs until `stack.sh stop`.

8. The logs are copied in, and `loadgen tables` writes `TABLES.md`.

A step of a series skips steps 1 to 3.

### What a step sends

- **Sessions**: each works on one issue and watches four more, registers with the listener as the pi plugin does, receives only what its own consumer relays, and sends a heartbeat every 90 s.

- **Writes**, at `--events` a second: `comment`, `anchored`, `reply`, `edit` and `upload` on their real routes, in the event mix's shares (`production-2026-10-26` by default).
  Each carries a marker with the run's nonce, so a run counts only its own writes.
  With the loop seed, `verdict`, `requirement` and `status` (`spec-loop-2026-11-03`) run as a second population.

- **Reads**, at `--requests` a second, from a [route mix](#route-mixes).

- **Dashboard streams** on the event feed: `GET /ws/live` where the build serves it, else `GET /api/v1/events`.

- **Editors**, under `--editors`: Yjs peers on the document websocket, each typing into a seeded spec; every 50th update is a marker timed to the commit of the row that stores it, which needs `commit-trigger.sql` and `track_commit_timestamp`.
  The step waits up to 2 minutes for every editor to sync.

Writes, reads and editor updates are open-loop Poisson from the RNG seed, so two runs of a step offer the same arrivals.
A `--schedule` varies the load over the window; the recovery after its last drop is judged in 10 s windows (99% of reads 2xx, 95% of writes committed, read p99 at most twice the reference).

### Route mixes

A route-mix file holds one route a line; blank and `#` lines are skipped:

```text
<weight> <caller> <person|person:<login>|agent|token> GET <path template> [trees | identity|gzip [trees] [cycle-priority|cycle-advances] [whole]] [group=<n>|readers=<n>]
<weight> <caller> <person|person:<login>|agent|token> GET-IF <path template> [trees] [group=<n>]
```

Weights are relative.
`person` sends one of the `--readers` logins (`person-0` to `person-6` by default) in the identity header, `person:<login>` that one person, `agent` the stack's bearer, and `token` one of `person-0` to `person-6`'s agent tokens from `tokens.json`.
A line with an encoding is a form of the issue list, read to its last byte by a client of its own; `group=<n>` runs a line in its group's turn alone.
`trees` asks for display trees (`Dispatch-Trees: 1`).
`whole`, on a form of `GET /api/v1/issues`, checks each body's keys and count, and has the mix take its lines in turn, not at random; with `readers=<n>` and weight 0, n slow readers send the line through the window's last 5 minutes, at 1 MB a second each.
The ask, comment, document and reference placeholders need a seed made with `--asks-census`.
`{roster_middle}` and `{roster_end}` page the agents list from 45 s and about 415 s before each request.
`GET-IF` sends the reader's last ETag, and its 304s are answers; the validators are primed before the load, unmeasured.
`loadgen issue-list-forms` prints each line as the client renders it.

| File | What it drives |
| --- | --- |
| [routes-2026-10-26-1719Z.txt](routes-2026-10-26-1719Z.txt) | The default mix. |
| [routes-conditional.txt](routes-conditional.txt) | The default mix and two `GET-IF` reads; pass it to both sides of a comparison. |
| [routes-spec-loop-2026-11-03.txt](routes-spec-loop-2026-11-03.txt), [the sensitivity mix](routes-spec-loop-sensitivity-2026-11-07.txt) | The spec loop's driver reads, and the same with its meaning searches served by a cheaper route. |
| [routes-polls.txt](routes-polls.txt) | The two polls. |
| [routes-INFRA-7293.txt](routes-INFRA-7293.txt) | Every route of the read limits. |
| [routes-read-limits.txt](routes-read-limits.txt) | The read-limits run. |
| [routes-INFRA-7548.txt](routes-INFRA-7548.txt), [v1 tenfold](routes-INFRA-7548-v1-tenfold.txt), [v2 tenfold](routes-INFRA-7548-v2-tenfold.txt), [priority gate](routes-INFRA-7548-v2-priority-gate.txt) | The issue list's forms, its `/api/v1` and `/api/v2` forms at ten times the data with their counts ([v1](routes-INFRA-7548-v1-tenfold.counts.sql), [v2](routes-INFRA-7548-v2-tenfold.counts.sql)), and the query-plan gate's forms. |

A file whose weights are rates names their sum in its header: give that sum as `--requests`.

### When a step fails, is set aside or does not run

- **A stack process that exits fails the step**: `summary.json` still records it, and the tables mark the step `(dispatch exited)`.

- **Unreadable commit rows fail the step**: the committed counts and delivery latencies show `-` with `(commit rows not read)`.

- **A stream that gains more than twice as many consumers as the step registered sessions fails the step.**

- **A generator that broke its schedule sets the step aside**, neither a pass nor a failure: a stalled generator sends what it owes in one burst, and its failures measure the machine.
  That is a second of the window whose reads or writes sent exceed its schedule by more than a tenth (a second counts as at least 10 arrivals, and an arrival at most 100 ms late counts in its own second), or a kind that recorded nothing scheduled.
  The tables open with `SET ASIDE`; run it again where the generator keeps up.

- **A step that never opens its window** leaves `<step dir>.not-run.json` beside its directory, with the reason, the exit status and its last 40 lines.

### CPU lists and the quiet box

The generator and the server share one machine's CPUs, so a stall of one stalls the other; `LOADTEST_SERVER_CPUS` and `LOADTEST_GENERATOR_CPUS` give them lists of their own.
A run refuses a list `taskset` refuses, two lists that share a CPU, and a runtime that records a pin it does not enforce (gVisor; runc enforces it).
`taskset` reserves no CPU: under a pod's CFS quota the pinned server is throttled with the rest of the pod, so the generator may ask only for what the quota leaves, which `auto` takes.
Each step records the pod's throttling over its window; read a step only where it is zero or named.

Before the reset, `run-step.sh` reads how busy the machine is over 5 s while Dispatch is stopped, and waits for it to go quiet or refuses the step.
On gVisor `/proc/loadavg` reads 0, and other Legion roles of the pod show in `/proc/stat` but not in `ps`.

### One run at a time

A step resets the stack and measures the whole machine, so a root runs one step or series at a time.
The scripts take an exclusive `flock` on `$LOADTEST_ROOT/.run.lock` and refuse while another run holds it, naming the holder; a run's own children pass with its token.
Never remove `.run.lock`: the holder may be another role in its own PID namespace.

### Acting at a moment of the window

A script that acts at a moment of a step's window waits with `wait_for_window` from `common.sh`, which prints the window's start, or returns 1 with the reason once the step ends without one:

```bash
source packages/envoy/loadtest/common.sh && resolve_paths
packages/envoy/loadtest/run-step.sh m-stress-2 --events 4 --sessions 400 --requests 60 &
start=$(wait_for_window m-stress-2 $!) || exit 1
sleep $(($(date -d "$start" +%s) + 120 - $(date +%s)))
```

### Restarts

`restart-step.sh` gives each session a resume point, kills the listener in the middle of the window, publishes a backlog to every session while it is down (`loadgen backlog`), and starts it again with the same binary, arguments and environment.
`loadgen restart-report` times each session's last received backlog frame from the restart, and fails a relay frame a session would be shown twice because it carries no dedupe identity.
The step itself fails by design, since its listener exits; the script accepts that failure alone.

`run-step.sh` can also restart Dispatch at a moment of the window, with dashboard sockets that reconnect as the dashboard does (some an hour behind, after `seed --min-events`) and can refetch, and comments that mention live sessions through a slow listener.

### The series

`run-series.sh` runs six steps into `$LOADTEST_ROOT/runs/series-<UTC time>/` and writes one `TABLES.md` across them:

| Step | Writes/s | Sessions | Reads/s | Dashboard streams |
| --- | --- | --- | --- | --- |
| `step-0.25x` | 1 | 100 | 15 | 1 |
| `step-0.5x` | 2 | 200 | 30 | 1 |
| `step-1x` | 4 | 400 | 60 | 2 |
| `step-2x` | 8 | 467 | 120 | 4 |
| `step-5x` | 20 | 667 | 300 | 10 |
| `step-10x` | 40 | 1,000 | 600 | 20 |

Sessions are 400·f up to 1x and 400 + 600·(f − 1)/9 above (`loadgen series-sessions <f>`).
The series builds once, so every step runs one build; it passes other step flags to each step and stops at a failed step.
A step takes about 5 minutes, a series about 30.

### The polls run

`polls-limits.sh <base> <head> <out>`, from a checkout of the head, measures the question map and the answers poll at ten times production's mean rates, at both commits on one seed the base made.
`polls-check.sh` reads the poll fixtures back before each polls step's window, and `loadgen server-latency` judges the step; a writes step beside it gates nothing.
The negative control runs the head with its change uncommitted, and passes where the question map fails on p95 and the answers poll passes.
A set-aside polls step runs once more.
`LOADTEST_POLLS_DURATION` and `LOADTEST_WRITES_DURATION` set the steps' windows, `LOADTEST_REUSE_SEED=1` takes the kept seed, and `polls-limits.sh --help` lists its steps, files and verdicts.

### The read-limits run

`read-limits.sh <commit>` builds Dispatch at that commit, seeds the asks census, and runs one read-only 30-minute step of [routes-read-limits.txt](routes-read-limits.txt) from a cold page cache, while the listener holds the sessions of [listener-census-2026-12-03.json](listener-census-2026-12-03.json).
Each route runs at ten times its rate on the baseline day, or at 1 read a second where that gives fewer than 1,000 requests in 30 minutes.
Give each commit a `LOADTEST_ROOT` of its own.
`loadgen server-latency --window` reduces the request lines of the requests the step sent; `loadgen read-limits-verdict` checks that the load was delivered and judges each route, and `verdict.md` ends with the verdict.
`loadgen refs-census` and `loadgen listener-census` take a new census from a running Dispatch and listener, by counts alone.

### Reading the server's time

- `loadgen server-latency` reduces Dispatch's request lines by route and judges each at p95 ≤ 300 ms, p99 ≤ 1,000 ms and at most one 5xx in 1,000; with `summary.json` it holds each listed route's 200s to its schedule, and with `window-requests.txt` it reads the step's own requests alone and counts a 429 as an error.

- `loadgen route-cost` writes `route-cost.json`, the server's p95 and status counts of seven reads over the requests that started in the window; a row with no request is missing, never a pass ([fixtures](testdata/route-cost/README.md)).

- `loadgen accesslog` reports each route against what the generator offered; `-judge` holds each to p95 ≤ 300 ms, p99 ≤ 1,000 ms, one 5xx in 1,000 and 95% of its offer completed, and fails a route that served nothing or refused a request.
  `-v1-forms` judges a mix of `whole` lines rule by rule.

### The probe and the roster front

`--probe` runs `loadgen probe` on the copy the step will measure: one write of each kind the mix weighs, each of which must commit a marked event, and one read with each identity; a failure refuses the step.
It needs the `tokens.json` the `--corpus` seeds mint.

`loadgen roster-front` stands between Dispatch and the listener and pads the session list with copies of [testdata/rosterfront/sessions.json](testdata/rosterfront/sessions.json), so the agents lists read a large roster without as many JetStream consumers; Dispatch reaches it through an `ENVOY_URL` line of `LOADTEST_DISPATCH_ENV`.

### Steps in a Kubernetes Job

Runs too large for an issue pod run in a Job on the build cluster, from a pushed commit of the public repository:

- `job/lists-job.yaml` runs `job/lists-run.sh`: the ten-times corpus, the roster front at 22,890 sessions, a probed step of [routes-INFRA-7293.txt](routes-INFRA-7293.txt), and `loadgen accesslog -judge`.
  It exits 0 when every route meets the limits, 3 when one does not, 4 when the step was set aside or the harness or its log collection failed.

- `job/issue-list-job.yaml` runs `job/issue-list-run.sh` in one mode a run: the issue list's load at the base or the head, its lists at ten times the data, its query plans and its other heavy checks; `job/v2-tenfold-start-state.sh` is a `--before-window` script.
  No mode runs `TestTheSharedV1ReadsAnswerTheBaseBytes` (`cmd/dispatch`): its only proof input is `DISPATCH_BASE_SERVER`, an ordinary base build with `-tags testhooks`.

- `job/continuation-job.yaml` runs `job/continuation-run.sh`: `loadgen continuation-cost` on a seed of 178,440 issues, on a build that the judge must fail, or on a restored copy of production's data.
  The script's `--help` gives its modes, its exits, and its commands `render` and `bed`.

The submitter fills the manifests' placeholders at render, the image and the bucket among them, which never go in this public repository.

### The step directory

A step writes `$LOADTEST_ROOT/runs/<name>/`:

| File | What it holds |
| --- | --- |
| `summary.json`, `TABLES.md` | The results, and the tables made from them. |
| `meta.json` | Mode 600: the arguments without credentials, the window, the builds, `GOMAXPROCS`, the CPU lists and quota, the quiet-box readings. |
| `run.log` | The configuration, the guard, the window, failures, and each sampler's first failed reads. |
| `samples.json` | 5 s samples of each process's CPU and memory, Postgres connections, goroutines, pool waiters and metrics. |
| `window-requests.txt` | Each read sent in the window by the sequence number that its user agent, `loadgen/1 <step> <number> [<tag>]`, carries into Dispatch's request line. |
| `arrivals.json`, `accept-backlog.json` | What the generators scheduled and sent each second, and the accept queue. |
| `cpu.pprof`, `heap.pprof`, `heap.txt`, `goroutines.txt` | Dispatch's CPU over the window, and its heap and goroutines after it, so their cost falls outside the window. |
| `dispatch.log`, `listener.log`, `nats.log` | The step's logs. |
| `relay-frames.csv`, `envelope-*.json`, `lost-pairs.json` | Each relay frame, one envelope of each type, and each delivery owed and never made. |

A file a step could not take is absent, and `run.log` says why.
Heap samples in the window are off by default, since Dispatch's profile write is charged to the CPU the step measures.
`loadgen tables <step dir>...` puts steps side by side.

### The tables

Each table of `TABLES.md` has a row per step; "cores" are CPU-seconds a second; `-` is no value or a failed read, never a measured 0.
`loadgen tables --help` defines every column of each table; in short, each shows:

| Table | What it shows |
| --- | --- |
| Events, delivery and requests | Writes offered and committed against the target, delivery latency, reads and their failures. |
| Generator pacing and accept backlog | What the generators sent against their schedule, and the accept queue. |
| Write latency by kind | Each kind's latency from arrival to the end of its answer. |
| Resources | Each process's cores and memory, connections, pool waiters and the pod's throttling. |
| Pools and admission | Dispatch's pool metrics, empty on the local stack for a Dispatch that serves `/metrics` on its HTTP port rather than `LOADTEST_METRICS_PORT`. |
| Session delivery, listener and NATS | Consumers, relay frames and duplicates. |
| Commit-order lock | An advisory lock that this tree's Dispatch does not take, so 0. |
| Delivery from sending, and live socket frames | Delivery from the client's send, and the dashboard streams' frames. |
| Ungranted locks, Transaction ids, Transaction-id holds | Postgres lock waits, transaction ids a second, and how long Dispatch holds one. |
| Live reconnects, Restart, Comment mentions | The restart scenario. |
| Editors, Document rooms, Store wait parts, Hold check | The editors' latencies, the rooms' database work, and the store hold's judgments. |
| Requests by route, Recovery, Recovery windows, Replay | Each route's latency and refusals, the recovery after a drop, and a replay's CPU and saturation. |

The hold check judges each step with editors: (1) the hold's own part, and (2) delivery beyond the store, each p95 ≤ 50 ms and p99 ≤ 200 ms; (3) relay p95 ≤ 500 ms, p99 ≤ 2 s and the longest store wait under 10 s.
Its floors (editors under 90% of their rate, under 1,000 paired markers, no store wait) make a pass `UNKNOWN`, never a failure.

Delivery latency times a write's first event to each session that gets it: from the client's send, from its arrival in Dispatch's socket (so the queue before the commit counts), and from its commit (`pg_xact_commit_timestamp`), which needs `loadgen` and Postgres on one clock; `clock_anomalies` above 0 says they disagree.
A write that timed out but committed counts as committed.
Percentiles are the lower nearest rank; `server-latency` and `accesslog` take the nearest rank.
`loadgen step-check` judges one spec-loop step from its own files and exits 1 on a failed or set-aside step.

## Replay

`loadgen run -source replay` sends a bundle's logged writes in place of all generated load: the LINUX project's write log of 2026-10-26, 22:55:00Z to 23:34:00Z, re-sent at its offsets as the dispatch CLI sends each write, with read actions before each write at a stated assumption, since no read was logged.
It runs on a database that holds the restored replay seed, whose `public.loadtest_replay_ids` maps each logged id to its local one.

[The replay manifest](replay-2026-10-26.json) names the bundle's and the seed dump's parts, each a file artifact of a Dispatch issue, with their sizes and SHA-256, and names no issue.
Set `LOADTEST_REPLAY_ISSUE` to that issue (search Dispatch for `linux-replay-2026-10-26`), and `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` to a Dispatch and a token that may read it.

```bash
LOADTEST_REPLAY_ISSUE=<issue> packages/envoy/loadtest/run-step.sh replay-f0.05 --replay --rate 0.05 --manifest <finished-seed manifest>
packages/envoy/loadtest/stack.sh loadgen replay-plan -replay-inputs "${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}/replay/bundle" -replay-rate 0.05
```

A replay step runs `stack.sh setup`, `start`, `replay-get` (download, verify, unpack the bundle, restore the dump into `dispatch_replay_seed`), `replay-prepare` (this build's template, once a build: migrate, wait for the backfill and a quiet Dispatch, `vacuum analyze`), `reset --replay`, then `loadgen run -source replay` and `loadgen tables`.
`replay-plan` prints what a run would send, without a stack.

**The seed's one-time fills**: the default manifest's seed is at migration 114, older than the ten retired fills, so a current build refuses it before downloading it.
To make a seed that a current build takes:

1. On a separate stack with a Dispatch from before the ten creating migrations, run `replay-get` with the default manifest.

2. Migrate a disposable restored copy with `legion-envoy-v45.3.0`, or a later release that still runs the fills, until the query under "Migrations" in `docs/site/src/content/docs/dispatch/running-dispatch.md` answers 0.
   Start a current build on it only then: that build drops the fills' tables, and no release can finish a fill after that.
   On the 2026-10-26 dump, migration `20261111210103_projects_default_assignee_not_null` first needs `update projects set default_assignee = (select lower(email) from people order by email limit 1) where default_assignee is null;` after migration `0116_project_default_assignee`.

3. Move an id map held as `loadtest.replay_ids` and `loadtest.replay_anchors` into `public` as `public.loadtest_replay_ids` and `public.loadtest_replay_anchors`; `replay-prepare` does it in its template alone.

4. Once `loadgen replay-check-seed` passes against the unchanged bundle, dump it (`pg_dump -Fc`), upload the parts, and give a manifest whose `seed` names the new dump and its passed check with `--manifest`.

**Rebuilding the inputs** for another window: `loadgen replay-fetch` (as the bare binary, which reads `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` itself), `loadgen replay-pack`, `stack.sh replay-seed-patch-check` and `replay-seed` (which seeds through Dispatch's API with [replay-seed-len16.patch](replay-seed-len16.patch) and dumps only a seed whose check passed), the uploads, then `stack.sh replay-manifest`.

**Measuring a change**: run six steps of one bundle, flag set, `GOMAXPROCS` and RNG seed, interleaved base, head, base, head, base, head on one machine in one session, and compare `replay.dispatch_cpu_s`, since the cores figure belongs to the machine and the hour and other sessions do not compare.
Equal `replay.end_state.sha256` shows equal work.
A run with `replay.saturated` true measures the machine's limit: run it again in its place under a new name, and the whole comparison at a lower rate if more than one saturates.

The replay does not reproduce production's 16 processors, reads, the edit and upload split, historical version texts, the warm-up of the restart before the window, other projects' writes, browser tabs, embeddings or Cloud SQL; below a rate factor of 1, whole issues are kept or dropped, and the full rate is an extrapolation.
[cluster/replay-residual.md](cluster/replay-residual.md) lists what the copy's replay leaves out.

## Cluster copy

`cluster/cluster.sh` runs the load on a full-size copy in a Kubernetes namespace, from a Legion worker pod: Postgres in a pod at the Cloud SQL tier's size, Dispatch with production's 16 CPUs, the listener, a three-pod NATS hub, a token issuer of its own, and a runner pod for `loadgen`.
Every pod carries `dispatch-loadtest/run=<run id>`.
The copy takes no production credential, and no credential is an argument of a process.

### Prerequisites

- A namespace of its own with rights over `configmaps`, `secrets`, `services`, `deployments.apps` and its `scale`, `statefulsets.apps` and its `scale`, `pods`, `pods/exec`, `pods/log`, `persistentvolumeclaims`, `jobs.batch` and `replicasets.apps`.

- Quota: at the 16-vCPU tier the copy requests about 47 CPUs, 121Gi, 9 pods, 8 Services and four claims; the open-documents Job adds 4 CPUs and 8Gi.
  Each Dispatch pod after the first (`up --dispatch-replicas`) adds 16.05 CPUs, its `--dispatch-memory` and 64Mi.

- On the worker, the tools that `cluster.sh --help` names at its end.

- An image of the Dispatch commit (`ghcr.io/cybermonklabs/legion/envoy:<full sha>` or `envoy:test-<full sha>`); `gh workflow run release.yaml --ref main -f source_commit=<full sha>` publishes one.

- The Dispatch commit, and those `up` builds the stored-order checker and `browsertype` from, in this checkout's git store; `LOADTEST_CLUSTER_LOADGEN`, `_CHECKER` and `_FIXTUREBUCKETS` may name those binaries prebuilt.

- For the replay, the local stack's three variables; the worker downloads, and the copy never reaches production.

- `LOADTEST_BILLING_LABEL_KEY` where spend is attributed: each pod gets `<key>=<session>`.

One copy runs in a namespace at a time, under the ConfigMap `dispatch-loadtest-lock`, whose name and six keys other tools read.
Its heartbeat renews it every 60 s while a command of the run lives or a hold lasts, and only the PID namespace that ran `up` drives the run.

### Running it

```bash
LOADTEST_REPLAY_ISSUE=<issue> packages/envoy/loadtest/cluster/cluster.sh all --namespace "$ns" --storage-class "$storage_class" \
  --dispatch-commit "$sha" --pg-major "$pg_major" --production-repo "$deployment_repo" --profile quick
```

`all` runs `up`, `seed`, the series (1x to 10x and the reads-only `10x-reads`), the refinement under `full`, the hour `10x-hour`, `replay-prepare` and replay `r16`, Postgres at 4 vCPUs with `1x-db4` and replay `r4`, `collect` and `down`.
A manifest that names a seed, as the default does, needs `LOADTEST_REPLAY_ISSUE`; a null, failed or too old seed skips the replays, so give a finished one.
Every exit runs `down` unless the run is kept, held for a time that `cluster.sh hold` extends.
A full run takes hours: start it with `setsid`, its output in a file.

| Profile | Step window | Hour | Replays | Refinement |
| --- | --- | --- | --- | --- |
| `quick` | 2 min | 5 min | 0 to 5 min | none |
| `full` | 10 min | 60 min | 0 to 39 min | until `refine.txt` is empty |

By hand: `up`, `seed`, then `step`, `series`, `soak`, `replay-prepare` and `replay`, `open-docs`, `db-size`, `redeploy` or `roll`, then `collect` and `down`.
A step resets the copy, runs `loadgen run` in the runner, then the crash check, the stored-order check, `loadgen cgroup-merge` and `loadgen tables`.
A Postgres volume under 15% free (`LOADTEST_PG_DISK_MIN_FREE_PCT`) before or during a step stops its load and fails it, since a full volume crash-loops Postgres.

**The stored-order check**: after each step, `envoy-dispatch stored-order` folds each document's stored updates and compares them with every stored version; it reads only, and its checker is built from the Dispatch commit's own tree, so it renders markdown as the Dispatch under test does.
A non-zero exit is a correctness finding, not a failed step; the check's bound is 7,200 s unless `LOADTEST_STORED_ORDER_SECONDS` sets another.

**Browser typing**: `--typing` adds `browsertype` peers that type into the step's documents while its writes arrive, so the check sees agent writes race browser edits; they never type into the `Revision token` paragraph.
It needs a copy brought up with a `browsertype` commit, and typed steps stay out of the curves.

### Open documents

`loadgen open-docs` holds a multiple of production's peak of open documents on one Dispatch, each at its row's size with its row's sockets, every socket typing once a minute.
The peak is [open-docs-2026-11-30.json](open-docs-2026-11-30.json), which `loadgen` carries and `loadgen open-docs-day` makes from a production day.
`loadgen open-docs-series` turns a run into each Dispatch process's working set and the documents open every 15 s, and `loadgen open-docs-judge` fails an ended process (a day's inferred rollout passes), a missing reading, a working set at 80% of its limit, a socket with no access line, or documents under 95% of the target.
By default (`DISPATCH_MAX_LIVE_ROOMS`, `DISPATCH_MAX_DOC_CONNECTIONS`) a Dispatch process holds at most 1,000 rooms and 1,000 document connections, so at most a multiple of 20.
`cluster.sh open-docs` runs the drive in the Job of [cluster/manifests/drive.yaml](cluster/manifests/drive.yaml), and `step` and `replay` can run it beside their load; elsewhere, sample `cgroup.jsonl` from 15 s before the drive until its end.
[testdata/opendocs](testdata/opendocs/README.md) holds the capture fixtures.

`up --dispatch-replicas` runs 1 to 9 Dispatch pods.
Only `open-docs` runs on more than one: the other steps read profiles and metrics through a Service, which picks a pod for each connection.
`cluster.sh roll` replaces the pods one at a time while the copy runs, so two builds serve together on one database.
Let a roll end before its step does.

Three measures go with `open-docs`:

- `--markers` proves that no acknowledged edit is lost or stored twice.
  Each edit types a text of its own, and the sockets of a document spread over the Dispatch pods.
  At the end, while its pages are still open, the drive reads the copy that each serving process holds, through one more socket to that process, and the document's updates from PostgreSQL.
  Each acknowledged marker must be once in the stored text and in each copy, and all state vectors must be equal; a process that served a page and could not be read fails the run.
  A copy that lacked an edit counts until it is read again, also when its last page has left.
  The run uses the image of its commit as production runs it.
  `loadgen open-docs -recount` counts again from the files of an earlier run; as its control, delete one acknowledged marker from a copy of `stored-text.jsonl`, and the recount names it.
  A roll lowers single readings of the open documents, so a marker run reports their lowest share and does not fail on it.
  `--qualify-handover` also demands one document whose serving process ended and whose owner changed in the measured window, with acknowledged edits before and after: run `cluster.sh roll` beside it, so that the whole roll falls inside the window.

- `--nats-down` stops NATS for a time inside the window, and reports PostgreSQL's CPU and the awareness messages that Dispatch sent through PostgreSQL.
  It judges neither figure.
  If the command is killed with SIGKILL in its outage, NATS stays stopped: `kubectl -n <ns> scale statefulset nats --replicas 3` starts it.

- `--count-notifications` counts the PostgreSQL notifications of the document rooms' channels, and reads `pg_stat_statements`.
  `cluster.sh` refuses it beside `--nats-down`: the count is of a run with NATS up.
  A roll that the count is meant to cover must fall inside the count's time, which `notifications.json` gives as `began` and `ended`.
  Its `pg_stat_statements_dealloc` above 0 says that PostgreSQL dropped statements in the count, so their calls are a lower bound.

An outage or a count that did not begin and end inside the drive's measured window fails its run.
`loadgen open-docs --help` gives the files of a marker run, and `cluster.sh --help` those of each measure.

### What a run writes

The run directory is `${LOADTEST_CLUSTER_ROOT:-$TMPDIR/dispatch-loadtest-cluster}/<run id>/` on the worker: `state.json` (mode 600), the binaries, `cgroup.jsonl` (each container's CPU and memory every 5 s), `steps/<name>/`, `TABLES.md`, `STORED-ORDER.md`, `curves/` and `upload/`.
A step directory adds to a local step's files `copy-meta.json`, `reset.json`, `cgroup.json`, `pg-disk.json`, Postgres's write-out counters before and after, the stored-order output, `CODEPATHS.md` (Dispatch's CPU and memory by code path; from `replay` or `collect`), and `step-failed.json` when it failed.
`cgroup.json` fails a step for a time over its limit without a sample of a pod, but it takes a pod whose samples end for one that left, as a rolled pod does; the crash check fails a pod that ended otherwise.

`loadgen curves` (`-series cluster`, or `loop` for the VM deployment) writes `CURVES.md`, `curves.csv`, `KNEES.md`, `refine.txt` and, with an hour, `TREND.md`.
A step passes when each criterion of its series holds:
(a) committed writes ≥ 0.95 × offered;
(b) reads 2xx ≥ 0.99 × sent, and sent ≥ 0.95 × target;
(c) delivery p99 from arrival ≤ 1,000 ms;
(d) no container's mean cores ≥ 0.9 × its limit;
(e) Dispatch's pool waiters p50 0, measured;
(f) no failed step, and a `cgroup.json` holding Dispatch;
and in the loop series (g) no loop session's notification lost and (h) the Cloud SQL instance's mean cores < 0.9 × its vCPUs.
A knee is a failing step after a passing one, whose bracket refinement steps narrow, or a first step that fails.
A failed step is not judged, a set-aside step is neither pass nor fail, and in the loop series a step whose generator held 0.7 or more of its processors, or recorded none, is void: it measures the generator.

The copy has no cloud-sql-proxy, Postgres in a pod with JIT off on a claim whose IOPS differ from Cloud SQL's, a database of Dispatch alone, NATS without auth, header identity, a listener identity minted by its own issuer, and the synthetic seed.

**After a killed run** the copy and the lock stay; 15 minutes after its heartbeat stops, `up` calls it stale and gives the `down --run <id>` that clears it.
A kept run may still be in use: confirm with its issue's holder first.

## VM deployment

`vm/vm.sh` runs the spec loop's load on the virtual machines a deployment file names and a Cloud SQL instance of their own, from a Legion worker pod over ssh: `up`, `check`, `seed`, `reset`, `step`, `series`, `collect` and `down`, with `cluster.sh`'s run directory.
It creates, resizes and removes no machine and no instance.
[vm/deployment.example.json](vm/deployment.example.json) shows every key: the machines and their containers, the load machine, image digests, the database and template, credential sources, load parameters and the production addresses that must be unreachable.
Keep the filled file outside the repository, readable by its owner alone.

```bash
packages/envoy/loadtest/vm/vm.sh <command> --config "$deployment_file"
```

`check` reads back every container, the instance's settings, the machines' limits, and that every production address is refused; stop on any difference.
The run directory is `${LOADTEST_VM_ROOT:-$TMPDIR/dispatch-loadtest-vm}/<run id>`.

- The machines take no project ssh keys: each subcommand imports the run's own key for the deployment's login account through OS Login, for 24 hours.

- Each container's settings go in an environment file of mode 600 on its machine, written over ssh's standard input.

- To reseed, drop both databases and the load machine's `seed.json`, and keep one Dispatch image until the template exists.

- A machine stops itself 72 hours after it starts, so a step whose machine stopped is discarded and exits 3.

- Every profile of the window is `loadgen run`'s own, through one ssh tunnel: Go serves one CPU profile at a time, and a read by the driver would fall inside the window it measures.
  `profiles.txt` names each file's writer.

- Each step records the instance's CPU and memory (`loadgen cloudsql-cpu`), its slowest statements and lock waits (`loadgen pg-statements`), and the database's size (`loadgen pg-size`).

The worker needs `ssh`, `ssh-keygen`, `curl`, `jq`, `psql`, `tar`, `gzip`, `git`, `loadgen` and, beside it, `fixturebuckets`, and the machines need `nc`.

## Command help

Each program and script of this table, except `common.sh`, answers `--help` and `-h` on standard output with exit 0.
From `packages/envoy`:

| Program or script | Help |
| --- | --- |
| `loadgen` | `go run ./loadtest --help` lists every command; `go run ./loadtest <command> --help` describes one. After `stack.sh setup`: `loadtest/stack.sh loadgen <command> --help`. |
| `browsertype` | `go run ./loadtest/browsertype --help`: peers typing into documents over their rooms. |
| `cmd/webhook-corpus` | `go run ./loadtest/cmd/webhook-corpus --help`, `mix --help`, `scan --help`; [its README](cmd/webhook-corpus/README.md) gives its inputs. |
| `stack.sh`, `run-step.sh`, `run-series.sh`, `restart-step.sh`, `read-limits.sh`, `polls-limits.sh`, `polls-check.sh`, `replay.sh` | `loadtest/<script> --help` |
| `cluster/cluster.sh`, `cluster/render-nats.sh`, `vm/vm.sh`, `vm/sample.sh` | `loadtest/<path> --help` |
| `job/lists-run.sh`, `job/issue-list-run.sh`, `job/continuation-run.sh`, `job/v2-tenfold-start-state.sh` | `loadtest/<path> --help` |
| [common.sh](common.sh) | None: a library the scripts source. |

The CI webhook rig has [its own README](cievents/README.md).
`interestload` and `natsmem` are separate programs that print their flags on standard error.

## Tests

From `packages/envoy`:

```bash
go test -tags testhooks ./loadtest/...
bash loadtest/stack.test.sh
bash loadtest/cluster/cluster.test.sh <part>
bash loadtest/vm/vm.test.sh <part>
bash loadtest/job/lists-run.test.sh
```

The shell tests fake their outside tools and need no cluster, machine or network; each part runs alone, and `--parts` lists them.
Of `cluster.test.sh`'s parts, `render` uses the real `helm`, `module-archives` the real `git` and `go`, and `stored-order-overlays` those two and `python3`; `stack.test.sh`'s `nats-module` case uses the real `go`.
Outside CI the Postgres tests skip without their server: `LEGION_TEST_PG_DSN` for the durable-probe and marker-trigger tests, `DISPATCH_TEST_DATABASE_URL` for the rest; Bazel's `loadtest_postgres_test` makes the durable-probe test fail instead.
The copy-mode test of `job/continuation-run.sh` starts a PostgreSQL 18 of its own, and skips outside CI without that version's `initdb`, `pg_ctl` and `psql`.

[testdata/continuation](testdata/continuation) holds the pages and access lines that `TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer` of `cmd/dispatch` writes under `ISSUE_CONTINUATION_CAPTURE_DIR`, and the PostgreSQL counters that [capture-counters.sql](testdata/continuation/capture-counters.sql) writes; its header gives the command.
