# lib/index-upkeep.sh

The index upkeep's proofs run this shared build route with their mode as its first argument: `rebuild` ([index-upkeep-rebuild](../index-upkeep-rebuild.md)), `cycle-copy` ([index-upkeep-cycle-copy](../index-upkeep-cycle-copy.md)) and `copy-inputs`.
Run it only in a builds Job, never in an issue pod.
It requires `--output` with an empty absolute evidence directory, `DATABASE_URL`, and a disk-backed `TMPDIR`.
`cycle-copy` and `copy-inputs` also require `--live-rows` and `--pgvector-version`, the pgvector version the scratch server ships, and `cycle-copy` requires `--cycle-limit` and `--base-commit`, the commit of `main` whose server its second control runs; none of these has a default.
`--mix` (`today` or `post6816`, default `today`) and `--scale` (default 1.0) set the copy's writer, and `rebuild` takes `--case`, one of `a` to `p` or `all`, the default.
Before creating directories or building, the helper clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` and reads `DATABASE_URL` by name through the libpq loopback guard of [`lib/loopback-dsn.sh`](loopback-dsn.md), which accepts only `127.0.0.1`, `localhost` or `::1`.

The scratch server is PostgreSQL 18 with pgvector, whose login creates databases and extensions and runs `CHECKPOINT`.
The builds runner's PostgreSQL sidecar is that server: its image is `.github/ci-images.yaml`'s pgvector-textsearch row, PostgreSQL 18 with pgvector 0.8.7, production's version, with initdb's `dynamic_shared_memory_type` of `posix` and its `/dev/shm` a memory-backed volume of 1 GiB.
The driver reads the version the server's extension files ship (`pg_available_extensions`) and refuses, with exit 2, a server whose version is not `--pgvector-version`.
The first progress line and every verdict name that version.
Each case, and each copy, runs in a database of its own, migrated by the head's store, with its search indexes built and the retired-index list's indexes dropped, as a server's boot and first serve leave it; the driver drops it only after a pass.

The helper builds `cmd/dispatch-upkeep-test` from the checkout and, for `rebuild` and `cycle-copy`, the head's `envoy-dispatch`, and records the checkout commit, the mode, the case and the pgvector version in `source-identities.txt`, and each binary's SHA-256.
Every server build, the wrong builds and `main`'s included, carries `-tags testhooks`: `dispatch-upkeep-test` starts each server with `DISPATCH_TEST_HOOKS=1`.
It runs each build, driver and cleanup operation as a stage of [`lib/proof-stages.sh`](proof-stages.md), which [`lib/hnsw-freeze.sh`](hnsw-freeze.md) runs its stages through too: each stage's output reaches the Job log and the stage's log, its closed end line `stages/<label>.txt`, and the run ends with that file's checkpoint, cleanup and verdict rules.
When the runner supplies `RT_STORE`, the helper and the driver store each closed evidence file under `cf-<mode>/`.

## Python for the copy

The copy's modes run the ported copy harness of `scripts/e2e/index-upkeep-copy`, which needs a `python3` that imports `numpy` and `psycopg2`; the helper refuses a run without one, naming both.
The builds runner's test container runs as an unprivileged user with neither `apt` nor `pip`, so the Job's command makes a virtual environment with uv before it calls the helper:

```bash
curl -LsSf https://astral.sh/uv/0.12.5/install.sh | env UV_INSTALL_DIR=/work/uv sh
/work/uv/uv venv --python 3.14.7 /work/venv
/work/uv/uv pip install --python /work/venv/bin/python numpy==2.5.5 psycopg2-binary==2.9.13
export PATH=/work/venv/bin:$PATH
```

On a machine with `apt`, `python3-numpy` and `python3-psycopg2` serve as well.

## rebuild

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/lib/index-upkeep.sh rebuild --output /work/rebuild --case all
```

The helper first runs `lib/index-upkeep-judge-controls.sh` (below), then the driver's `--mode rebuild` against the head's server for each case, then each wrong build of those cases against its own server ([index-upkeep-rebuild](../index-upkeep-rebuild.md#the-wrong-builds)).
It runs every case and every control whatever the others end in, and passes only when every case's verdict passes and every control fails on its named predicate.
The cases need the scratch server's settings that [index-upkeep-rebuild](../index-upkeep-rebuild.md#the-scratch-server) gives.

## lib/index-upkeep-judge-controls.sh

`bash scripts/e2e/lib/index-upkeep-judge-controls.sh <evidence directory>` shows that each judgement of the cases can fail.
It runs `TestEachCaseJudgementFailsOnItsWrongReading` with `upkeeptest/judge.go` unchanged, which must pass, then, for each judgement, a copy of `judge.go` in which that function answers nil before its first statement, given to `go test -overlay`; each predicate that judgement decides must then fail its row.
A build that fails is tried once more and never read as a passing row, and the run fails when the test has a row no control names.
It writes `controls.txt`, a line per predicate, and one log per judgement.

## cycle-copy

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/lib/index-upkeep.sh cycle-copy --output /work/cycle-copy \
  --live-rows 6422181 --pgvector-version 0.8.7 --cycle-limit 146m --base-commit <main's full commit>
```

The driver builds the copy in the migrated database's own `embeddings` table and runs the server's cycle on it under the writer, then the same run against the wrong build `cycle-skips-smallest` and against `main`'s server, the two controls, and against the wrong build `cleanup-first`, a measurement, as [index-upkeep-cycle-copy](../index-upkeep-cycle-copy.md#running-cf-cycle-copy) describes.

## copy-inputs

`copy-inputs` checks the production-shaped copy's inputs alone, with no server.

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/lib/index-upkeep.sh copy-inputs \
  --output /work/copy-inputs --live-rows 100000 --pgvector-version 0.8.7
```

The driver runs `setup.py` in the migrated database's `embeddings` table (`SETUP_TABLE=migrated`) at `--live-rows`, with eight load sessions and a build memory of 512 MB for the setup's own builds, whose parallel segment fits the sidecar's 1 GiB `/dev/shm`.
`setup.py` records the table's indexes as the migrations and the search-index build left them, drops each that no constraint owns, loads the rows with the table's triggers off, and makes each index again from its own definition.
It compares the copy's summary statistics, which `summary.py read` takes from the database, with those the generator draws for that many rows, which `summary.py expect` computes from the same draws without a database: rows and vectors by kind, the rows loaded, deleted and re-embedded, the text bytes at p10, p50 and p90 of each kind, the option `vacuum_index_cleanup` off, and exactly the indexes `setup.py` recorded, all valid.
A copy that differs fails `copy_summary`.
The copy's dead line pointers, index sizes and vector geometry are recorded beside the comparison with no bound.
It then runs `writer.py` at `--mix` and `--scale` for a two-minute warm-up and a ten-minute window and judges the window with `rates.py`: each class must commit every row it offered, and offer within 4.5 standard deviations of its arrivals of its rate, or the run fails `writer_rates`.
Its evidence is `setup.json`, the three summary files, the writer's `writer.jsonl` and `stmts.tsv`, its rates and the verdict.
