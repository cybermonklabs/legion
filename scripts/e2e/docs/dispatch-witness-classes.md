# dispatch-witness-classes.sh

`dispatch-witness-classes.sh` runs the witness classes against one process, two processes of one build, or two exact builds, keeping every measured loss record.
The deployment's Job checks out the driver commit and invokes it; the driver decides what to build and which rows to run.
The deployment supplies the image, resources and result storage, with no deployment value or credential in this script.

## What it runs

The driver installs with `bun install --frozen-lockfile`, builds the contracts and web app, builds `packages/envoy/cmd/dispatch` with `-X main.buildCommit=<source-commit>`, and installs Chromium.
The web build takes `DISPATCH_BUILD=<source-commit>`.
The browser harness takes the stamped binary through `DISPATCH_E2E_SERVER_BIN` and starts its own isolated Postgres.
With `--build-b`, the driver fetches main and release-tag history and invokes `packages/envoy/scripts/build-dispatch-build.sh --commit` for B's exact binary and web app.
It supplies those through `DISPATCH_E2E_BINARY_B` and `DISPATCH_E2E_WEB_DIST_B`.

The selected spec runs in Chromium with one worker, `--max-failures=0`, the list and JSON reporters, `DISPATCH_E2E_WITNESS=1` and the selected process count.
Witness mode runs every selected case and order, including measured baseline losses that ordinary CI skips.
Each content row attaches its record before asserting preservation; a measured loss therefore fails its row by design.
The records, not a green exit alone, are the result of the witness classes.
See `packages/dispatch/e2e/README.md`, "The concurrent-edit witness", for the observer and store-gate controls that precede baseline collection and for the record format.

## Source and harness

`--source-commit` selects the actual server and web source, not just the record's label.
`--harness-commit` selects the witness harness and fixture files.
When both are the checkout's commit, the driver builds that checkout, with dirty execution refused unless explicitly allowed.
Otherwise it extracts a Git archive of the exact source commit and overlays the harness and fixture set resolved from the harness commit's tree.
The set matches `packages/dispatch/e2e/witness/*`, `packages/dispatch/e2e/concurrent-witness*.e2e.ts`, `packages/dispatch/e2e/__tests__/witness-*.test.ts`, `packages/dispatch/e2e/round-robin-proxy.ts` and `packages/envoy/internal/dispatch/pmdoc/testdata/corpus/witness-*.md`.
It also requires six explicit paths there: `packages/dispatch/e2e/api.ts`, `packages/dispatch/e2e/reset.ts`, `packages/dispatch/e2e/seed.ts`, `packages/dispatch/e2e/unread-caret.ts`, `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts` and `packages/envoy/internal/dispatch/pmdoc/testdata/fixtures.json`.
These are witness specs and helpers, their unit tests, the two-process proxy whose request log the report rows read, the test API, reset and seed helpers, the test fixture loader and generated witness fixtures; no production runtime file is overlaid.
The sorted set writes `overlay-files.txt` and selects `overlay.patch`, the exact source-to-harness diff for those paths.
The driver fetches an explicit source or harness commit when the checkout does not hold it, then resolves the set.
The fetch takes no depth, so it never makes a whole clone shallow, and it leaves file contents out (`--filter=blob:none`): git fetches each file from origin as a later read names it.
A missing required path is refused with exit `2`, naming that path in `source.log`.
A reconstruction failure stops before building anything that could be labelled as the requested source.

Before installing or building, the `overlay-closure` step invokes [`lib/witness-closure.ts`](lib/witness-closure.md) with the reconstructed source, `harness-files.txt`, `overlay-files.txt`, the output directory, `packages/dispatch` as the run directory, and the driver's spec, unit-test and proxy patterns.
The driver owns the overlay patterns used by both source reconstruction and closure entry selection.
The harness starts the proxy by a template-literal path (`script()` in `packages/dispatch/e2e/harness-listeners.ts`), which the closure does not follow, so the proxy pattern makes it an entry of its own, and the closure holds the files it imports to the harness commit's bytes.
It supplies the harness revision through `DISPATCH_E2E_WITNESS_HARNESS_COMMIT`.
The module writes the sorted reached paths to `harness-closure.txt` and reports its verdict in `overlay-closure.log`.
The library guide defines entry selection, dependency resolution and byte comparisons.
A failed closure stops before `install`.
The step also runs when both commits select the checkout, so `--allow-dirty` does not hide a changed closure file.

The driver sets `DISPATCH_E2E_WITNESS_SOURCE_COMMIT` and `DISPATCH_E2E_WITNESS_HARNESS_COMMIT` to the resolved commits, so a record never labels one runtime as another.
Build B always comes from its exact `--build-b` commit through the repository's build helper.

The harness waits for each server's schema-admission re-check by the count its test hook serves, `GET /api/v1/artifacts/_test/schema-rechecks` (`packages/dispatch/e2e/witness/recheck.ts`), which cybermonklabs/legion#10276 added.
The harness asks each server for that count and waits on the count of each server that serves one, whichever commit it serves.
A source or build B from before that merge, every release cut before it among them, answers that hook 404 and so serves none.
Build B, or the source of a run whose `--harness-commit` differs from its `--source-commit`, that serves none gets one live window of the registry and 2 s for a pass of its own, which the run's record notes, and the run settles again before its second verdict (`recheckEachProcess`, `packages/dispatch/e2e/witness/recheck.ts`).
A source the run builds with its own harness, `--harness-commit` equal to `--source-commit`, serves the count, so a 404 from it fails the row.

## Inputs and machine

Needs a Linux build Job or Linux host with `go`, `bun` and `bunx`, `git`, `tar`, GNU coreutils and findutils, PostgreSQL 18 binaries with `vector` and `pg_textsearch`, and Chromium's system libraries.
The machine needs network access to the public origin and package and browser downloads, and disk for the reconstructed source, caches and both builds.
Run builds and browser rows in a build Job rather than an issue pod.

- `--out <dir>` is required and must not already hold `statuses`.
  Use a short absolute path outside the checkout for Postgres's Unix sockets.

- `--processes 1|2` defaults to `1`.

- `--file <spec>` defaults to `e2e/concurrent-witness.e2e.ts` for one process and `e2e/concurrent-witness.multiprocess.e2e.ts` for two.
  The path is relative to `packages/dispatch` in the reconstructed source.

- `--grep <pattern>` optionally selects a class, order or control.
  Omitting it runs every row of the selected file in witness mode.

- `--build-b <commit>` optionally selects B's exact build and requires `--processes 2`.

- `--source-commit <commit>` and `--harness-commit <commit>` default to the checkout's commit.
  A baseline using main's runtime and the head's harness supplies both explicitly; the harness waits on its source's re-check count, or gives a source that serves none a live window ("Source and harness").

- `--pg-bin <dir>` defaults to `DISPATCH_E2E_PG_BIN`, then `pg_config --bindir`.

- `--allow-dirty` permits a recorded pre-push run.
  Without it, a dirty checkout or driver differing from its committed blob is refused.
  A reconstructed source still uses the explicit committed source and harness, not arbitrary working-copy changes.

Both drivers source [`lib/dispatch-driver.sh`](lib/dispatch-driver.md) for checkout evidence, work isolation under `--out/work`, the Playwright command and result copying.
This driver chooses Chromium, the spec and narrowing pattern, `witness-report.json` and the flat `results/` destination.

Build B below, and a source commit that differs from the harness commit, may each be a commit from before the re-check count: the harness gives such a server a live window in place of its count ("Source and harness").

```bash
bash scripts/e2e/dispatch-witness-classes.sh --out "$TMPDIR/witness-one" \
  --source-commit <source-commit> --harness-commit <harness-commit> \
  --grep 'witness control:(observer|store-gate)'
bash scripts/e2e/dispatch-witness-classes.sh --out "$TMPDIR/witness-two-builds" \
  --processes 2 --build-b <build-b-commit> \
  --source-commit <source-commit> --harness-commit <harness-commit> \
  --grep 'witness L-checked-bullet-list-only'
```

## Evidence and failure

`driver.txt` records the public repository, repository path, checkout commit, `git rev-parse HEAD:<path>`, `git hash-object <path>`, whether dirty execution was allowed and whether the checkout was modified.
A later check of merged code requires matching hashes and no modified checkout; `--allow-dirty` marks a pre-push run instead.
`checkout-status.log`, `shard.txt`, `overlay-files.txt`, `overlay.patch`, `harness-closure.txt` and `build-b-commit.txt`, when B is selected, record the checkout changes, resolved revisions, exact overlay, checked closure and selected rows.
Every step writes `<step>.log` and appends `name=exit` to `statuses`.
`witness-report.json` is the Playwright report, and `results/` keeps the JSON records, error contexts and traces copied from `packages/dispatch/e2e/test-results` before returning.
Work, reconstructed source, caches and builds remain under `--out/work`.

Independent steps continue after a failure, but a failed source reconstruction or closure check stops before the build.
The driver exits with the first failed step's status and exits `2` for refused inputs or checkout provenance.
A measured loss is not suppressed or changed to a successful exit, and an error record is not treated as a measured loss.
The witness classes run this driver for their one-process, two-process and cross-build records; the parent repair checks rerun the affected classes through the same driver.
