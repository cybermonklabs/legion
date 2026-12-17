# lib/index-upkeep.sh

The index upkeep's proofs run this shared build route with their mode as its first argument.
Run it only in a builds Job, never in an issue pod.
It requires `--output` with an empty absolute evidence directory, `DATABASE_URL`, a disk-backed `TMPDIR`, and `--pgvector-version` with the pgvector version the scratch server ships, which has no default.
Before creating directories or building, the helper clears `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE` and reads `DATABASE_URL` by name through the libpq loopback guard of [`lib/loopback-dsn.sh`](loopback-dsn.md), which accepts only `127.0.0.1`, `localhost` or `::1`.
It refuses a run whose `python3` cannot import `numpy` and `psycopg2`, naming both.

The scratch server is PostgreSQL 18 with pgvector, whose login creates databases and the `vector`, `pageinspect` and `pgstattuple` extensions and runs `CHECKPOINT`.
The builds runner's PostgreSQL sidecar is that server: its image is `.github/ci-images.yaml`'s pgvector-textsearch row, PostgreSQL 18 with pgvector 0.8.7, production's version, with initdb's `dynamic_shared_memory_type` of `posix` and its `/dev/shm` a memory-backed volume of 1 GiB.
The driver reads the version the server's extension files ship (`pg_available_extensions`) and refuses, with exit 2, a server whose version is not `--pgvector-version`.
The first progress line and every verdict name that version.

The helper builds `cmd/dispatch-upkeep-test` from the checkout, records the checkout commit, the mode and the pgvector version in `source-identities.txt`, and each binary's SHA-256.
It copies each stage's output to the Job log and to the stage's log, and writes each stage's closed end line to `stages/<label>.txt`, as [`lib/hnsw-freeze.sh`](hnsw-freeze.md) does, with the same checkpoint, cleanup and verdict rules.
When the runner supplies `RT_STORE`, the helper and the driver store each closed evidence file under `cf-<mode>/`.

## copy-inputs

`copy-inputs` checks the production-shaped copy's inputs alone, with no server: the ported copy harness of `scripts/e2e/index-upkeep-copy` (the [cycle-copy guide](../index-upkeep-cycle-copy.md) describes it).

```bash
DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" bash scripts/e2e/lib/index-upkeep.sh copy-inputs \
  --output /work/copy-inputs --live-rows 100000 --pgvector-version 0.8.7
```

The driver makes a database of its own, then runs `setup.py` there at `--live-rows`, with eight load sessions and a build memory of 512 MB for the setup's own builds, whose parallel segment fits the sidecar's 1 GiB `/dev/shm`.
It compares the copy's summary statistics, which `summary.py read` takes from the database, with those the generator draws for that many rows, which `summary.py expect` computes from the same draws without a database: rows and vectors by kind, the rows loaded, deleted and re-embedded, the text bytes at p10, p50 and p90 of each kind, the option `vacuum_index_cleanup` off, and exactly the schema's four HNSW and eight btree indexes, all valid.
A copy that differs fails `copy_summary`.
The copy's dead line pointers, index sizes and vector geometry are recorded beside the comparison with no bound.
It then runs `writer.py` at `--mix today --scale 1.0` for a two-minute warm-up and a ten-minute window and judges the window with `rates.py`: each class must commit every row it offered, and offer within 4.5 standard deviations of its arrivals of its rate, or the run fails `writer_rates`.
Its evidence is `setup.json`, the three summary files, the writer's `writer.jsonl` and `stmts.tsv`, its rates and the verdict.
The driver drops its database only after a pass.
