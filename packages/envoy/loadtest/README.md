# Dispatch load test (`loadtest/`)

## Existing roots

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

## Server time by read (`route-cost`)

After `run-step.sh` stops Dispatch, reduce its access log:

```bash
packages/envoy/loadtest/stack.sh loadgen route-cost --step "$LOADTEST_ROOT/runs/<name>" \
  --out "$LOADTEST_ROOT/runs/<name>/route-cost.json"
```

`--step` is required; `--out` defaults to `<step>/route-cost.json`.
The command writes the JSON report and prints it.
A GET-IF row holds the reads of a GET-IF route that sent a retained ETag.
Their user-agent tag is `dispatch-loadgen-conditional`.
The plain GET row of the same route holds neither those reads nor the route's unvalidated ones.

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

```bash
# One replay step (setup, start, replay-get, replay-prepare, reset --replay, loadgen run, tables).
# LOADTEST_REPLAY_ISSUE names the issue the bundle's and the seed's parts are file artifacts of:
LOADTEST_REPLAY_ISSUE=<issue> packages/envoy/loadtest/run-step.sh replay-f0.05 --replay --rate 0.05 --manifest <finished-seed-manifest>
# The same on another commit compatible with that seed's migration ledger, Dispatch on one core:
LOADTEST_REPLAY_ISSUE=<issue> packages/envoy/loadtest/run-step.sh replay-f0.05-rev --replay --rate 0.05 --manifest <finished-seed-manifest> --dispatch-commit <rev> --gomaxprocs 1
# What a run would send, without a stack (counts only; no issue, it downloads nothing):
packages/envoy/loadtest/stack.sh loadgen replay-plan -replay-inputs "$LOADTEST_ROOT/replay/bundle" -replay-rate 0.05
```

**Running a replay step.** `LOADTEST_REPLAY_ISSUE=<issue> run-step.sh <name> --replay [--rate F]
[--reads RHO] [--read-mix M] [--uploads U] [--rng-seed N] [--from D --to D] [--roster N]
[--keys-file FILE] [--warmup D] [--gomaxprocs N] [--dispatch-commit REV] [--manifest FILE]
[--out DIR]` runs, in order (`LOADTEST_REPLAY_ISSUE` names the issue the manifest's parts are file
artifacts of; a `--replay` step without it is refused before anything starts):

1. `stack.sh setup` (incremental). `--dispatch-commit REV` builds `envoy-dispatch` alone from REV
   (`LOADTEST_DISPATCH_COMMIT`); a REV that names no commit is refused before anything starts.
2. `stack.sh start`. The synthetic seed (`dispatch_seed`) and its migration check are not used.
3. `stack.sh replay-get --manifest FILE` (default `replay-2026-10-26.json`) checks the manifest's migration against this build before downloading or restoring.
   Current builds refuse the default seed; give a finished-seed manifest instead.
   On repeated calls it still checks compatibility, then verifies the parts' and bundle files' hashes before reusing them.
4. `stack.sh replay-prepare`: this build's template, made once per build.
5. `stack.sh reset --replay`, whose `last-reset.json` it copies into the step directory.
6. `loadgen run -source replay -events 0 -requests 0 -replay-inputs $LOADTEST_ROOT/replay/bundle`,
   with `--rate`, `--reads`, `--read-mix`, `--uploads`, `--from`, `--to`, `--roster` and
   `--keys-file` as `-replay-rate`, `-replay-reads`, `-replay-read-mix`, `-replay-uploads`,
   `-replay-from`, `-replay-to`, `-replay-roster` and `-replay-keys-file`, then `loadgen tables`.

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
