# index-upkeep-cycle-copy

`cf-cycle-copy` runs the server's rebuild-and-cleanup cycle on a production-shaped copy of `embeddings` under production's write rate.
Its inputs are the copy measurement's harness, ported into `scripts/e2e/index-upkeep-copy` so that a reviewer can rebuild the copy and rerun the measurement runs it names.
The production inputs the port holds are summary statistics only: nine numbers of vector geometry, the kinds' shares, text percentiles by kind, write rates by class and server settings.
It holds no production row, vector or text, and it names no bucket: evidence leaves through the builds runner's `RT_STORE` checkpoint, as [`lib/hnsw-freeze.sh`](lib/hnsw-freeze.md) stores it.

## Running cf-cycle-copy

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/index-upkeep-cycle-copy.sh --output /work/cycle-copy \
  --live-rows 6422181 --pgvector-version 0.8.7 --cycle-limit 146m --base-commit <main's full commit>
```

`--live-rows` is production's `n_live_tup` of `public.embeddings` on the day of the run, read through the read login (6,422,181 on 2026-12-16).
`--cycle-limit` is the copy's cycle limit, which the spec's Design ("The deadline and the windows") gives, 1.5 times the measured cycle; `--pgvector-version` is production's, 0.8.7.
`--base-commit` is the commit of `main` the change stacks on, whose server the second control runs.
None of the four has a default, so no run passes on a guessed value.
`--control-cycle-limit` is the limit each control's cycle is judged within, 30 minutes by default: how long `main`'s server waits for a first statement that never comes, and how long the wrong build that leaves out the smallest graph has to rebuild the others and run its cleanup; the head keeps `--cycle-limit`.
A control needs no head's limit: a limit well past what the per-kind graphs' rebuilds take still lets a correct server pass, which is what keeps the control meaningful, while each wrong build fails within the hour rather than within the head's hours.
The helper ([`lib/index-upkeep.sh`](lib/index-upkeep.md#cycle-copy)) needs a `python3` that imports `numpy` and `psycopg2`, and that guide shows the uv route for the builds runner.

The driver migrates a database with the head's store, builds its search indexes and drops the indexes the retired-index list names (`store.RetireIndexes`, as a server does once it serves).
So `embeddings` starts as production stands when a deployment names it: every index of main's migrations but `embeddings_cosine`, which the list names (`store/retired_indexes.go`) and which production drops at the release's first serve, and so the three per-kind HNSW graphs.
`setup.py` builds the copy in that table (`SETUP_TABLE=migrated`): it records each index, drops each that no constraint owns, loads the rows with the table's triggers off, makes each index again from its own definition, leaves production's dead-element and dead-line-pointer backlog, and sets `vacuum_index_cleanup` off.
`summary.py` checks the copy against the generator's own draws, as in `copy-inputs`.
Then the writer runs `--mix` at `--scale` for the whole run, `sampler.py` reads the database's counters and progress views every 5 s, and after the writer's two-minute warm-up the driver starts the head's server with `public.embeddings` named and the fixed gauge passing every guard.
The server's own cycle must rebuild each HNSW index that the retired-index list does not name, the three per-kind graphs, and complete its cleanup within `--cycle-limit` of the cycle's due time, which the record holds once the cycle's first statement starts (`cycle_within_limit`), and the writer must commit every row it offered over the run (`writer_rates`).
The cycle's record lists the HNSW indexes it judged (`wanted`).
A copy whose `setup.json` still records an index the retired-index list names is refused before the writer starts, naming the index: the driver did not drop it first, so the copy would not start as production stands.
The record also names the smallest judged graph at the cycle's first statement (`smallest_wanted`), the one the server rebuilds first, with every index's size read then, the cycle's duration from its due time to its cleanup's end (`cycle_seconds`), and whether that cleanup completed (`cleanup_completed`); a cleanup that had not completed when the wait gave up, `--cycle-limit` and 30 minutes after the server started, leaves the duration a lower bound, ending at the give-up.
The run records each rebuild's and the cleanup's line, the indexes' sizes, the table's counters, the database's size and the write-ahead log's position before and after the cycle, the writer's rates and the sampler's readings.
Size the PostgreSQL sidecar's data disk for the copy, its graphs rebuilt beside the old ones and the write-ahead log, and its memory for the server's build setting; a run at a lower `--live-rows` on a smaller sidecar passes `--build-workers 0` and a `--build-memory` that fits.
A build with workers takes one shared-memory segment of its whole build memory, whatever the index's size, so at the measured setting (4 workers and 44 GB) the sidecar must hold a 44 GiB segment: give it `--postgres-setting dynamic_shared_memory_type=sysv` and memory for the segment, since the runner's default `posix` keeps those segments in a `/dev/shm` of 1 GiB and every build would end at once with SQLSTATE 53100.
A run of 2026-12-18 held a 47,241,564,000-byte System V segment with 4 workers on a sidecar of 72 GiB (probe run `20261218T012037Z-3a453ddd9e79-3a52`).
The driver reads the server's `dynamic_shared_memory_type` and its `/dev/shm` before it builds the copy and refuses a server that cannot hold the segment, naming both.

Then the same run, on a fresh copy each, against two servers that must fail `cycle_within_limit` within `--control-cycle-limit`, each for its own reason:

- `cycle-skips-smallest`, the head built with the wrong build of that name (`cmd/dispatch-upkeep-test/mutants.go`): its cycle leaves out its smallest HNSW index that the retired-index list does not name, rebuilding the others and running its cleanup, so it must fail naming that graph alone, the control's own `smallest_wanted`, as `not rebuilt [<graph>]`;

- `main`, the server of `--base-commit`, archived from the repository and built, which has no index upkeep and starts no cycle, so it must fail waiting for the cycle's first statement.

A control that fails otherwise, or passes, fails the run, as does a head run that fails.

Beside them, the same run against the wrong build `cleanup-first`, which runs the cleanup vacuum before the rebuilds: with nothing rebuilt it starts the cleanup, whose completion ends the cycle, so it rebuilds no graph.
It is a measurement, not a control: it runs within `--cycle-limit`, and `measurements/cleanup-first.json` and the run's verdict hold its verdict, its cycle's duration from its due time to its cleanup's end and whether that cleanup completed, whatever they are; a cleanup that did not complete leaves the duration a lower bound.
That duration, the cleanup on graphs not yet rebuilt, says whether the cycle's order still matters on `embeddings` without `embeddings_cosine`.
A measurement run that recorded no cycle, so measured nothing, fails the run, as does its lost evidence.

## The port

- `schema.sql`, `indexes_btree.sql` and `indexes_hnsw.sql`: `embeddings` as main's migrations left it on 2026-12-16, with production's eight btree indexes and its four HNSW graphs at pgvector's default options.

- `corpus.py`: the generator of rows, texts and vectors, deterministic in its seed, 8789, and its fitted parameters, `corpus.FITTED` (`{"a":1.0,"alpha":0.7033,"s_topic":0.9024,"s_owner":0.6034,"s_block":0.6351,"s_iso":0.6365,"zipf":0.9544}`).
  Its blocks per owner, `BLOCKS_PER_OWNER`, are an inference: production's owner sizes were not read.

- `calibrate.py`: the fit of those parameters to production's sample of 2000 vectors (mean norm, random-pair cosine percentiles, nearest-neighbour cosine percentiles).

- `load.py`: the parallel binary `COPY` of the rows, and the staging of the re-embedded vectors.

- `setup.py`: the starting state, production's shape on 2026-12-16: the live rows, today's backlog of dead elements and dead line pointers, and `vacuum_index_cleanup` off.

- `writer.py DSN OUTDIR MIX SCALE`: production's write load with the statements of `embedqueue`, `today` or `post6816`, writing `writer.jsonl` and `stmts.tsv`.
  Its 13% share of pending rows that take one retry rewrite, `RETRY_SHARE`, is an inference that brings the updates beyond enqueue, claim and commit to production's 2.2k an hour.

- `rates.py`: a writer run's offered and committed rows by class, and the check that it reached its rates.

- `summary.py`: the copy's summary statistics, drawn from the generator (`expect`), read from a built copy (`read`), and compared (`compare`).
  `expected/copy-100000.json` and `expected/generator.json` are the generator's statistics at 100,000 live rows and its geometry, which `test_ported.py` holds the generator to.

- `cycle.py`, with `mkplans.py`, `sampler.py`, `hnswparse.py`, `instrument.py` and `run.sh`: the measurement runner, with which a reviewer reruns runs f-a to f-p4-44.

`bazel test //scripts:index_upkeep_copy_ported_test` runs `test_ported.py` on the Python and numpy of the copy's builds Jobs, which the declared uv fetches: the generator at seed 8789 reproduces the committed statistics, a copy that differs fails the comparison, the writer's classes sum to its offered rate and its scheduler offers each statement at its rate, and the rate check fails a shortfall or a failed statement.
In the directory, a `python3` that imports numpy runs it with `python3 -m unittest -v test_ported`.
`summary.py expect` reads the very draws `load.py` writes (`load.owner_rows`, `load.reembed_picks`), so the comparison checks a copy against the draws that built it.

## Rerunning a measurement run

`run.sh` builds pgvector v0.8.7 with `instrument.py`'s counters (`-DHNSW_BENCH -DHNSW_VACUUM_PROGRESS`; the patch applies to v0.8.7 unchanged), starts an owned PostgreSQL 18 with the setup's settings, builds the copy with `setup.py`, restarts the server with production's settings and runs one plan of `cycle.py`.
Run it as root in a builds Job whose image is `.github/ci-images.yaml`'s PostgreSQL 18 pgvector row, with a disk at `/scratch` that holds the copy, the snapshots its plan takes (`snapshot` copies the data directory) and the write-ahead log, after `python3 scripts/e2e/index-upkeep-copy/mkplans.py /scratch/plans`:

```bash
RUNID=f-p4-44-rerun LIVE=6422181 PLAN=/scratch/plans/plan-f-p4-44.json \
  bash scripts/e2e/index-upkeep-copy/run.sh
```

Runs f-a through f-p4-44, which the spec's R9 numbers come from, ran an instrumented pgvector v0.8.5; a rerun runs v0.8.7.
The difference between the two is recorded below.

## pgvector 0.8.5 and 0.8.7

Production's library is pgvector 0.8.7 (Cloud SQL PostgreSQL 18.7), and production's catalog reports the extension at 0.8.5.
The measurement runs ran 0.8.5, so the build, vacuum and insert paths of the two were compared once, with `git diff v0.8.5 v0.8.7 -- src/hnswbuild.c src/hnswvacuum.c src/hnswutils.c src/hnswinsert.c` in a clone of pgvector at v0.8.5 `159b79aaad5983fb7459c1e3df2897fbb2d11788` and v0.8.7 `f37c13f68b57d2c3472b2214fbcff699d6d34876`.
Its output, 72 lines added and 36 removed in the four files, is `scripts/e2e/index-upkeep-copy/pgvector-0.8.5-0.8.7-hnsw.diff`.

- The insert path changed: every update of a neighbour's tuple on disk now first checks that the connection does not exist already (pgvector's fix of the duplicate neighbours of an insert racing a vacuum, `UpdateNeighborOnDisk`), where 0.8.5 checked only on the vacuum's repair.
  An insert of an HNSW element on disk, and a build's insert once its graph no longer fits its memory, now read each neighbour's connections before writing one.

- Every built or inserted value is now checked against the index's dimensions (`HnswCheckDim`), one more function call per tuple.

- The build's and the vacuum's size arithmetic is now overflow-checked (`add_size`, `mul_size`), and a level draw of exactly zero takes the top level, where it was undefined; neither changes a build of valid sizes.

- The vacuum path changed only in its call of the neighbour update, which 0.8.5 already made with the existence check, so the repair does the same work.

Beside the four files, `src/hnsw.h` caps an element's level at 63 instead of 255 (an element of a graph with `m` 16 reaches level 63 with a probability below 10^-75), and the `Makefile` adds `-ffp-contract=fast`, which lets the compiler fuse the multiply and add of distance computations; the measurement runs and `run.sh` build with `OPTFLAGS=""`.

The insert and build paths changed, so runs f-a through f-p4-44 stay as calibration only, and `cf-cycle-copy` at 0.8.7 is what proves the cycle.

pgvector's upgrade scripts between the two versions change no function, type, operator, aggregate, operator class or access method: `sql/vector--0.8.5--0.8.6.sql` holds only its guard line, and `sql/vector--0.8.6--0.8.7.sql` holds 147 `COMMENT ON` statements, on 114 functions, 26 operators, 4 aggregates and 3 types.
A catalog at 0.8.5 therefore names every SQL object the 0.8.7 library serves, with the same definitions, and differs from a catalog at 0.8.7 only in those descriptions and its `extversion`.
