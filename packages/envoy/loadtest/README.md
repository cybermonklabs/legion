# Dispatch load test (`loadtest/`)

This package reproduces the load of the 2026-10-26 Dispatch outage on one 2-core machine. It runs
a local stack (native Postgres, a latency proxy, NATS, the Envoy listener and Dispatch),
puts a measured load on it and writes tables of what happened.

## Requirements

- A Linux machine with 2 vCPUs, the shape of a Legion issue pod.
  The samplers read `/proc`, so the harness
  runs on Linux only.
- No other heavy work on the machine during a step. `meta.json` records `box_busy_before`: the
  share of the box's CPU time that was busy over 5 s just before the step, from two `/proc/stat`
  reads. `run-step.sh` takes it before its reset, while Dispatch is stopped and the rest of the
  stack is idle (`loadgen box-busy`), so Dispatch's own start-up work is not in it; an idle box
  reads 0%. When it is above 10%, `run.log` warns that another process on the machine uses CPU; before it, `run-step.sh` waits for a box at most 10% busy and refuses the step when the box stays busier. The
  load average proves nothing here: on gVisor `/proc/loadavg` always reads 0.00. Each Legion role
  runs in its own PID namespace, so the processes of other roles in the same pod are invisible to
  `ps` and to the sampler, but their CPU shows in this number.
- One run at a time on a `LOADTEST_ROOT`.
- The Go toolchain (`go`). `stack.sh setup` builds the binaries and `nats-server` with it.
  `loadgen tables` uses `go tool pprof`.
- A native PostgreSQL 18 installation with `postgres`, `initdb`, `pg_config`, `psql`, `pg_dump` and `pg_restore` in one bin directory.
  The default is `/usr/lib/postgresql/18/bin`, as in the worker and browser images.
  Another installed PostgreSQL 18 can be selected with `LOADTEST_PG_BINDIR`.
  Its extension directory must supply `vector`, contrib `btree_gin`, and `pg_textsearch` with default version **1.5.1**.
  `setup` checks their control files and shared libraries through that installation's own `pg_config`.
  It also checks `pg_textsearch--1.5.1.sql`.
  The worker image recipe is `packages/daemon/docker/worker.Dockerfile`.
  On another machine, install these server, client and extension files before setup.
  The harness installs or modifies none of them.
  It needs no Docker, Python, `uv`, extension compiler or wheel.
- `jq`, `curl` and `flock` (util-linux), and `taskset` (util-linux) when a CPU list is set.
- `find` from GNU findutils 4.9+ (for `-files0-from`), to identify processes holding a port.
- `git` is optional. Without it, `meta.json` and `seed.meta.json` record the build commit as
  `unknown`.
- Disk space under `LOADTEST_ROOT`. In the historical PostgreSQL 16.2 runs, each step directory held 20-25 MB, most
  of it `heap.txt`, and the Postgres data directory held about 520 MB: the seed template and the
  step's copy of it. These sizes are not PostgreSQL 18 measurements.

### Existing roots

Do not start PostgreSQL 18 on an existing PostgreSQL 16 data directory.
`setup`, `start` and database commands refuse an incompatible data major, recorded version or binary directory before they change the stack.
They do not delete or reinitialize the data.
`stop` and `status` still recognize a running old server by its recorded executable.
For a root without `pg_bindir`, they recognize the old wheel's executable path for process cleanup only.
They do not require that executable to remain installed.

Prefer a fresh root and reseed it:

```bash
# Preserve the old root. Stop its processes by their recorded pids.
LOADTEST_ROOT=/path/to/old-root packages/envoy/loadtest/stack.sh stop

# Choose a new, unused path. The old data and results remain unchanged.
export LOADTEST_ROOT=/path/to/new-pg18-root
packages/envoy/loadtest/stack.sh setup
packages/envoy/loadtest/stack.sh start
packages/envoy/loadtest/stack.sh seed
```

For data that must be retained, use PostgreSQL's logical dump/restore upgrade procedure into a separate, initialized PostgreSQL 18 root.
Run the old server with its matching binaries only for the export.
Use the new installation's `pg_dump` and `pg_restore` for the logical transfer.
Keep the old root until the new databases and their seed/replay records have been verified.
Do not copy a PostgreSQL 16 data directory or stale seed/replay metadata into the new root.

## Run one step

```bash
packages/envoy/loadtest/run-step.sh <name> --events <per s> --sessions <n> --requests <per s> \
  [--duration 180s] [--warmup 30s] [--grace 20s] [--event-mix <preset or kind=w,...>] \
  [--route-mix <file>] [--human 0.1] [--live <n>] [--rng-seed 1] [--xact-interval 10ms] \
  [--heap-samples] [--out <dir>] \
  [--schedule <factor>x:<duration>,...] [--recovery-ref-p99 <ms>] \
  [--live-resume 0|1] [--live-stale <n>] [--restart-at <duration>] \
  [--mention-frac <0..1>] [--mentions <n>] [--envoy-rtt <duration>] \
  [--editors 0] [--editor-rate 2] [--editor-docs 10] [--before-window <script>] [--probe]
```

A replay step takes `--replay` and the replay's flags instead (The replay, below).

Example, the 1x step:

```bash
packages/envoy/loadtest/run-step.sh step-1x --events 4 --sessions 400 --requests 60
```

The step name comes first. It can hold only letters, digits, `.`, `_` and `-`. Every flag takes a
value but `--heap-samples` and `--replay`, which take none.

`run-step.sh` does these steps in order:

1. `stack.sh setup`: it builds the binaries from the checkout (incremental), so a step always runs
   the checkout's current code.
2. `stack.sh start`, then `stack.sh seed`. Each one does nothing when its work is already done. So
   `run-step.sh` is the one command from a fresh checkout. On the first run, the seed alone takes
   37 to 50 minutes.
3. The migration check.
4. `stack.sh reset`, with Dispatch's log in the step directory.
5. With `--probe`, `loadgen probe -event-mix <the step's --event-mix>`. A
   probe that fails refuses the step: Dispatch stops, and the step's not-run record holds the
   probe's lines.
6. `loadgen run`. It writes the step's files.
7. It stops Dispatch, and the listener's latency proxy of `--envoy-rtt`. It also stops them when
   the step fails. Postgres, the proxy, NATS and the listener keep running. `stack.sh stop` stops
   them.
8. It copies the listener and NATS logs, and the log of the listener's latency proxy under
   `--envoy-rtt`, into the step directory and runs `loadgen tables` there.

To run a step name again, remove its step directory first.

## The replay (`-source replay`)

`loadgen run -source replay` replaces the request generator with a replay bundle's logged writes:
LINUX's real write log of 2026-10-26 22:55:00Z-23:34:00Z, re-sent at the log's offsets from
22:55:00 as the dispatch CLI 10.25.1 sends each write, with read actions before each
write at a stated assumption (no read was logged). It runs against a stack whose Dispatch database
holds the restored replay seed (`stack.sh replay-seed`'s dump), whose
`public.loadtest_replay_ids` maps every logged comment, artifact, ask and issue to its local id;
`loadgen run` reads that table once, over the stack's Postgres URL, before the window.

For a current build, use `--manifest` with the manifest of a dump prepared by **Finishing the seed's one-time fills** below.
The default manifest's migration 114 is refused by `replay-get` before it downloads or restores the seed.

**Finishing the seed's one-time fills.** Dispatch no longer runs ten one-time fills of earlier
releases, so on a seed they never reached, the build under test leaves the seed's rows out of
searches, issue lists and priorities, and a replay measures reads that find almost nothing.
When the build under test holds a migration of one of these fills and the seed lacks it, the replay commands refuse the seed, as they refuse the 2026-10-26 dump for a current build.
They do not check that the fills of a later dump finished: read that yourself, with the query below, before you take the dump.

To obtain the default replay's dump and bundle when a current build refuses its manifest, first prepare a separate local stack with a Dispatch build from before the ten creating migrations.
Run its `replay-get` with the default manifest and the replay issue configured; that old build can restore the migration-114 seed and download the bundle.
Keep that bundle for the seed comparison, and upgrade a disposable restored copy with a release that still runs the fills as follows.

To finish them:

- On a database that `legion-envoy-v45.3.0` or a later release that still runs the fills has
  migrated, keep that release running.
- On an older database, the 2026-10-26 dump among them, run `legion-envoy-v45.3.0`, which migrates it
  first. On that dump, its migration `20261111210103_projects_default_assignee_not_null` needs the
  manual SQL in [Repairing an old dump's default assignee](#repairing-an-old-dumps-default-assignee).
- Stop that release once the query under Migrations in
  `docs/site/src/content/docs/dispatch/running-dispatch.md` answers 0, and only then start the build
  under test: a current build drops the fills' tables, and no release can finish a fill after that.

On the local stack, an already restored `dispatch_replay_seed` can be upgraded in place for direct `stack.sh replay-prepare` and `stack.sh reset --replay` use.
`run-step.sh --replay` always runs `replay-get` first, so it still needs the new dump and manifest described below; finishing the restored database does not change the default manifest.
For a dump not yet restored, restore it into a separate database and finish the fills there.

Before running `stack.sh replay-prepare` on a database upgraded in place, or checking or dumping a separate copy, move an old replay ID map to the names the current `loadgen` reads.
`replay-prepare` reuses a finished template, so a move made after it does not reach that template.
The following does nothing when the tables already have their public names:

```sql
do $$
begin
  if to_regclass('loadtest.replay_ids') is not null
     and to_regclass('public.loadtest_replay_ids') is null then
    alter table loadtest.replay_ids set schema public;
    alter table public.replay_ids rename to loadtest_replay_ids;
    alter table loadtest.replay_anchors set schema public;
    alter table public.replay_anchors rename to loadtest_replay_anchors;
  end if;
end;
$$;
```

Compare the upgraded copy with the unchanged replay bundle using `loadgen replay-check-seed`, passing the bundle directory with `-bundle` and the database name with `-db`.
Take a new dump (`pg_dump -Fc`) only after that check passes.
Update the existing manifest's `seed` to describe the new dump: `dump_sha256`, `bytes`, `compression`, `migration` and `parts`, and record the new check result under `seed.check`.
That check must have `passed: true`, `version_size_mismatches: 0` and `anchors_outside_logged_block: 0`; a missing or failed check is refused.
Upload the new seed parts and give the updated manifest with `--manifest`.

### Repairing an old dump's default assignee

When finishing an old dump on a release that still runs the fills, migration `20261111210103_projects_default_assignee_not_null` can refuse projects with no default assignee.
The replay driver does not repair those projects or restart a failed pod.
On a disposable restored copy, after migration `0116_project_default_assignee` has added the column, choose the intended assignee, or use the first signed-in person for the replay fixture:

```sql
update projects set default_assignee = (select lower(email) from people order by email limit 1) where default_assignee is null;
```

The `people` table must hold that person.
Restart the release that still runs the fills and follow **Finishing the seed's one-time fills** above before making the usable dump.
