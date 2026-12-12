# list-delete-stays-production.sh

- `list-delete-stays-production.sh`

  the production driver of the checks `c-ordered`, `c-selection` and `c-server-write`.
  It builds Dispatch's server and web app at the commit `--commit` names, then runs the list-delete rows of the checkout it runs from against them, once on one Dispatch process and once on two.
  An after-merge check runs it in a `builds-linux` Job from a checkout of the commit production serves, with that commit as `--commit`, so it tests the deployed code on resources of the run's own

```sh
bash scripts/e2e/list-delete-stays-production.sh --commit <commit> --out <dir>
# → "list delete stays production e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Run it from inside the checkout.
The checkout's `HEAD` gives the driver and the rows; `--commit` gives the server and the web app the rows run against.
A run whose `--commit` is `HEAD` tests the commit its rows come from.
A run with another commit tests that commit's code with `HEAD`'s rows, which is how the merge-base control below runs.

Needs:

- a user other than root: `initdb`, which the browser harness runs, refuses root

- PostgreSQL 18's server programs with pgvector and pg_textsearch, in `DISPATCH_E2E_PG_BIN` or else in the directory `pg_config --bindir` prints, whose `postgresql.conf.sample` holds `shared_preload_libraries = 'pg_textsearch'`.
  The harness runs `initdb` from that sample, and Dispatch's migrations fail on a server that does not preload pg_textsearch, so the run refuses such an installation before it builds anything.
  The CI browser image, built from `.github/docker/browser.Dockerfile`, holds such an installation in `/usr/lib/postgresql/18/bin`

- Playwright's Chromium, already downloaded (`PLAYWRIGHT_BROWSERS_PATH`), as the CI browser image holds it

- `go` at the version `packages/envoy/go.mod` names (or a `GOTOOLCHAIN` that fetches it) and `bun` at the version `.bun-version` pins, on `PATH`; the CI browser image holds neither, so add them

- `git`, `tar`, `node`, `jq`, `cmp`, `sha256sum`, `realpath`, `openssl`, `python3` and `psql` on `PATH`

- the network to the npm registry and the Go module proxy

- a short `TMPDIR`: the harness puts each PostgreSQL's socket under it

- the commit `--commit` names, in the checkout.
  A one-commit clone holds `HEAD`; fetch any other commit first with `git fetch --depth 1 origin <sha>`

- no `.env` file and no `bunfig.toml` that git does not track in the checkout's root, in `packages/<name>` or in `packages/<name>/<dir>`: Bun reads them in the directory it runs in, including in the Bun processes the harness starts, so the run refuses them

It runs in a `builds-linux` Job, and in no CI job.

Each item below names an input and its default, then what it means.

- `--commit` — required

  the commit whose server and web app the run builds, as any revision the checkout holds; the run records its full SHA.

- `--out` — required

  an absent or empty directory, where the run keeps its evidence whatever the run did ([What it keeps](#what-it-keeps)).
  The run refuses `packages/dispatch/web/dist` and every directory inside it, read with every link resolved, before it makes anything: it replaces that directory with the web app it builds.

- `DISPATCH_E2E_PG_BIN` — the directory `pg_config --bindir` prints

  the directory of PostgreSQL 18's `initdb`, `pg_ctl` and `pg_config`; a relative path is read from the directory the run starts in, and the run hands the harness its absolute path.

## What it runs

In order:

1. After it reads its arguments and checks `--out`, it compares the running file's bytes with `HEAD`'s `scripts/e2e/list-delete-stays-production.sh`, with `git cat-file blob` and `cmp`, and writes the SHA-256 of both.
   A file whose bytes differ, a copy or a local edit, exits 3 here and builds nothing.

2. It refuses, with exit 2, a checkout whose tracked files differ from `HEAD`, whose `scripts/e2e/lib/run-verdict.sh` is not `HEAD`'s, or that holds a `.env` file or a `bunfig.toml` git does not track where Bun reads one, before it sources `lib/run-verdict.sh` from the checkout.
   It then refuses a root user, a tool not on `PATH`, a PostgreSQL that is not 18 or lacks pgvector, pg_textsearch or the preload line, and a `--commit` the checkout does not hold.

3. It drops every variable it inherited whose name starts with `DISPATCH_`, `ENVOY_` or `NATS_`, and `PLAYWRIGHT_BASE_URL`, `DATABASE_URL`, `PGHOSTADDR`, `PGSERVICE`, `PGSERVICEFILE`, `BUN_OPTIONS` and `NODE_OPTIONS`.
   An `--env-file` or a preload in `BUN_OPTIONS` or `NODE_OPTIONS` would set the others again in every Bun or Node process the run starts.
   Each `bun` command runs with `--no-env-file`, and Playwright's CLI runs under `node`, which reads no `.env` file.
   So no row reaches a deployed server, a database the harness did not start or the caller's Dispatch, listener or bus.

4. It takes the tree of `--commit` with `git archive` into a work directory under `TMPDIR`, and checks with `git get-tar-commit-id` that the archive carries that commit's id.
   There it takes the steps of the commit's image build (`packages/envoy/docker/Dockerfile`): `bun install --frozen-lockfile --ignore-scripts`, the contracts' `bun run gen:go`, `bun run build:web` in `packages/dispatch` with `DISPATCH_BUILD=<commit>`, and `go build -ldflags "-X main.buildCommit=<commit>" ./cmd/dispatch` in `packages/envoy`.
   `DISPATCH_BUILD` is the web app's build stamp, which would otherwise take `GITHUB_SHA` or the clock (`packages/dispatch/web/vite.config.ts`).
   It checks with `go version -m` that the server carries its stamp, and records whether the web app's entry chunk holds the commit.
   It does not use `packages/envoy/scripts/build-dispatch-build.sh`, whose full build refuses a commit unless it can show that the commit is an ancestor of `HEAD` and no older than a release tag, which a one-commit clone cannot show.

5. It installs the checkout's harness (`bun install --frozen-lockfile --ignore-scripts` and `bun run build:contracts` in `packages/dispatch`), and finds Playwright's CLI there with `node -p 'require.resolve("@playwright/test/cli")'`.
   It overwrites the checkout's `packages/dispatch/web/dist` with the web app it built, since Dispatch A always serves that directory, and names the server it built to the harness as `DISPATCH_E2E_SERVER_BIN`, which reaches every Dispatch process.

6. It runs `node <Playwright's CLI> test` from `packages/dispatch`, in Chromium, with one worker, no retry, the `list` and `json` reporters and its own `--output`: `e2e/list-delete-stays.e2e.ts`, then `e2e/list-delete-stays.multiprocess.e2e.ts` with `DISPATCH_E2E_PROCESSES=2`.
   The second run starts whatever the first did.
   A run passes when Playwright exits 0 and its JSON report counts at least one row and none unexpected, flaky or skipped.

Each run's PostgreSQL is the harness's own: `initdb` in the run's temporary directory, served on a unix socket and on no TCP port, and removed at the run's end.
The harness's fakes stand in for the Envoy listener, GitHub, the model and the secrets broker, as in every run of the browser suite.

## What it keeps

`--out` holds:

- `driver.sha256`: the SHA-256 of the running file, in `sha256sum`'s form, written once the arguments and `--out` are read and before the byte comparison, so a run the comparison stops keeps it too

- `provenance.txt`: `HEAD`, the running file's SHA-256 and `HEAD`'s, the outcome of the byte comparison, the commit built and whether it is `HEAD`, the PostgreSQL version, the commit id the archive carries, the SHA-256 of the built server, of its web app's `index.html` and of the entry chunk `index.html` names, with whether that chunk holds the commit, and the path of Playwright's CLI

- `build.log`: the output of the four build steps

- `checkout.log`: the output of the checkout's install

- `one-process/` and `two-processes/`: each run's `playwright.log` (Playwright's output, with the servers' logs, since one stack writes them to the run's own output), `report.json` and `test-results/` (each row's attachments, such as `server-update.json`, `upload-marks.json` and the drawn lists' screenshots, and the trace of a failed row)

- `summary.txt`: a line for each run, with Playwright's exit and the report's counts, and the outcome

The work directory, which holds the commit's tree and its builds, is removed at the run's end.

## How it fails

- exit 0: both runs passed every row, and `driver.sha256` and `provenance.txt` are still in `--out`; the last line is `list delete stays production e2e: PASS in <n>s (evidence: <dir>)`

- exit 1: a build step failed, a run failed a row or ran none, or `--out` lost `driver.sha256` or `provenance.txt`; the last line names the step, and `summary.txt` and the logs under `--out` say what failed

- exit 2: the run refused to start, before it built anything ([What it runs](#what-it-runs), step 2), or `--commit` or `--out` was missing or bad, or `--out` is in `packages/dispatch/web/dist`

- exit 3: the running file's bytes are not `HEAD`'s driver, so the run is no evidence; it built nothing

A run that a signal ends prints its last line through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh), so it never reads as a pass.

The three rows in which a third page's word survives pass only at a commit whose page and server keep a list item that has lost its leading paragraph, with its nested list.
At a commit without that, the pages delete the item, nested list and all, those three rows fail in each run, and the run exits 1.

## The controls

The driver-bytes control runs a copy of the driver whose bytes differ from the merged file, from the checkout:

```sh
cp scripts/e2e/list-delete-stays-production.sh "$TMPDIR/driver-copy.sh"
printf '\n' >>"$TMPDIR/driver-copy.sh"
bash "$TMPDIR/driver-copy.sh" --commit HEAD --out "$TMPDIR/evidence/bytes-control"
# → "FAIL driver-bytes: ...", exit 3; provenance.txt holds both SHA-256s
```

The merge-base control runs the merged driver from the merged checkout with the merge base as `--commit`, so `HEAD`'s rows run against the server and the web app from before the change:

```sh
git fetch --depth 1 origin <merge base>
bash scripts/e2e/list-delete-stays-production.sh --commit <merge base> --out "$TMPDIR/evidence/merge-base"
```

`c-production`'s negative control asks that the server-write rows fail there: the run exits 1, and both runs' reports name the three rows of an agent's Markdown write that drops an item's first paragraph among the failed rows.

## In CI

No CI job runs it.
Its input for `c-production` is the commit production serves, which only the after-merge check that reads production gives it, and [`.github/e2e-scripts.json`](../../../.github/e2e-scripts.json) lists it among the scripts no GitHub-hosted runner runs, with what it needs.
CI's browser lanes (`.github/workflows/dispatch-browser.yaml`) run the same two spec files with the rest of the browser suite, against the tree's own build.
