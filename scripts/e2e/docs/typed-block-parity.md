# typed-block-parity.sh

- `typed-block-parity.sh`

  Dispatch's Go reader and the Proof editor's strict reader agree on every row of pmdoc's typed-block parity table but the `R1:` and `Mixed:` rows, driven over HTTP through the real `envoy-dispatch` against a loopback PostgreSQL the caller names:
  each row, uploaded as one document, gets from the server the answer the strict reader of the same commit gives its markdown, and each `R1:` or `Mixed:` row the row's own Go answer.
  Run against a base binary (`DISPATCH_BIN`), it is the change's negative control

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [TYPED_BLOCK_PARITY_EVIDENCE_DIR=<directory>] \
  bash scripts/e2e/typed-block-parity.sh     # → "typed block parity e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `bun` after `bun install`, `curl`, `psql`, `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) and [`lib/held-port.py`](./lib/held-port.md#libheld-portpy)), and `go` unless `DISPATCH_BIN` names a binary — no Docker.
The table is `packages/envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json`, which the Go reader's own table test and the strict reader's (`packages/proof-editor/tests/typed-block-parity.test.ts`) read too.
Those two tests hold each reader to the table apart;
this proof holds the server's answer to an upload and the strict reader's answer to each other, on the wire.
An `R1:` or `Mixed:` row holds a typed block's opening that spaces or a tab end, which Dispatch reads as no opening, as every build serving its database does, and the strict reader reads as the same opening with nothing after it;
the row names its control in `sameAs`, and its `goRefusal` is Go's own refusal of it, or is absent where Go stores it.
The strict reader is `createHeadlessProof` (`packages/proof-editor/src/lib-headless.ts`) with the block schema the server serves (pmdoc's `schema/blocks.json`) and no `readOnly`.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves what it wrote there for inspection

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` from this checkout's `packages/envoy`

- `TYPED_BLOCK_PARITY_EVIDENCE_DIR` — unset

  the directory that keeps `record.json`, the driver's record of every row, and `logs/dispatch.log`, the server's log.
  `.github/workflows/e2e.yaml` sets it to the directory its upload step takes, as the row's `evidence_variable` names it.
  Unset, the run's work directory keeps both

The script drops every inherited `DISPATCH_*`, `ENVOY_*` and `NATS_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts the server through [`lib/rig.sh`](./lib/rig.md#librigsh)'s `start_held`, on a port the kernel chose and held from that choice until the server serves on it, so no other process can take the port in between.
Each setting is given as a `--setting`, so the database password is in no process's arguments, and the server's environment holds the settings and nothing else:
cookie identity with dev sign-in and an insecure cookie (`DISPATCH_IDENTITY=cookie`, `DISPATCH_DEV_SIGNIN=1`, `DISPATCH_INSECURE_COOKIE=1`), no NATS, an empty web build, the work directory as `TMPDIR`, and `/nonexistent` as `HOME` and as each XDG directory.
The driver sends a session cookie and never a bearer, so the server is given no agent token (`DISPATCH_AGENT_TOKEN` is optional).
The one value on a command line is the dashboard origin, `DISPATCH_SERVER_URL=http://127.0.0.1:{port}`, an `--env` of `start_held` that `held-port.py` completes with the port it holds, and it names no secret.
With dev sign-in the server's boot reads `DATABASE_URL` again with pgx and refuses a host that is not loopback (`loopbackDatabase` in `packages/envoy/cmd/dispatch/boot_config_features.go`), so the guard's libpq reading and the server's pgx reading both hold the run to this machine.
The run waits up to 300 s for `/healthz`, since a fresh database migrates before the server answers.

The driver, `typed-block-parity.ts`, signs the person `typed-block-parity@example.test` in through `GET /auth/_dev/signin` and sends that person's session cookie, with the dashboard origin every cookie write needs, on each request.
It makes one project (`TBP`) and one issue.
It uploads each row as one document, `row-<n>.md`, as `dispatch artifact --content-file` sends it: `POST /api/v1/issues/{key}/artifacts` with `{name, content}`.
It sends each upload before the strict reader reads the same row, so the two overlap.
For each row the server stores, it reads the stored text back with `GET /api/v1/issues/{key}/artifacts/{slug}/text`.

Each item below names an answer of the server's, then what the strict reader must answer for the row to agree.

- the server stores the row

  the strict reader reads the row, and the text the server stored, as the same tree:
  the sha256 of each reading's JSON with every block id taken out (`readingDigest` in `packages/proof-editor/tests/block-schema-fixture.ts`) is the same

- the server refuses the row

  the strict reader refuses it too, and the server's message holds the strict reader's reason, its `line <n>: ` taken off;
  or both refuse it at the typed-block nesting bound (`inside 32 typed blocks; a document nests at most 32 typed blocks`, 32 being `maxDirectiveNesting`) and name the same line;
  or both refuse a typed opening as one that continues a paragraph and name the same line and quote the same opening, since the two readers word that refusal differently (the server's reason adds `and inline text holds no block`)

- an `R1:` or `Mixed:` row

  the server's answer alone decides: it refuses the row with a message that holds the row's `goRefusal`, or stores the row where it gives none

The driver prints `agree | <case> | server <answer> | strict reader <answer>` for each row, with `DISAGREE` in place of `agree` where the row does not agree, and then `typed-block-parity: <n> rows, <n> agree, <n> disagree`.
Once it has read every row it writes the record, and exits 1 where a row disagrees.
It exits 2 where the server does not sign the person in, does not take the project or the issue, does not give back a text it stored, or does not answer at all.
The script reads a status of 0 as the pass, 1 with the record written as `FAIL rows: a row disagrees`, and any other status as a driver that stopped before it read every row.
It also fails when the server exited during the run.
The work directory, under `TMPDIR`, holds the binary and the server's port file:
removed when the run passes or an evidence directory is named, kept (without the binary) and printed when it fails.
The server is stopped on any exit.

**Negative control.**
Built from the commit this change starts from (`17616270ea62af8d6fc3891802362c65b048f57e`), whose server reads a typed block's opening that spaces or a tab end as the same opening with nothing after it, the server answers otherwise on all 135 `R1:` rows and on the one `Mixed:` row, 136 in all, and on no other row.
That server stores the 128 `R1:` rows within the nesting bound whose opening opens a typed block, refuses the four `R1:` rows inside 32 typed blocks at that bound, refuses the three `R1:` rows whose opening continues a paragraph four columns in (two at depth 0 and the one in a quote) as an opening that continues a paragraph, and refuses the `Mixed:` row with the footnote definition's reason.
Each of those rows' Go answer refuses it as a malformed directive (`typed block directives use :::name{...}; ...`), except the `R1:` row in a quote, which it stores.
So each of the 136 rows prints `DISAGREE`, and the run exits 1:

```sh
mkdir -p "$TMPDIR/base-src"
git --git-dir=<the checkout's git directory> archive 17616270ea62af8d6fc3891802362c65b048f57e packages/envoy |
  tar -x -C "$TMPDIR/base-src"
go -C "$TMPDIR/base-src/packages/envoy" build -o "$TMPDIR/envoy-dispatch-base" ./cmd/dispatch
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-base" bash scripts/e2e/typed-block-parity.sh
# → DISAGREE | R1: a typed opening then two spaces, as the document's first line, inside 0 typed
#   blocks | server stores it | strict reader reads …
#   and a DISAGREE line for each other R1 row and for the Mixed row, 136 in all, then
#   FAIL rows: a row disagrees, exit 1
```
