# version-line-feeds-reads.sh

- `version-line-feeds-reads.sh`

  a running Dispatch reads a stored document version whose text ends its lines with CR LF, or with lone carriage returns, as it reads the same version with line feeds alone, driven over HTTP through the real `envoy-dispatch` built from the commit `--commit` names, started the way the browser suite's harness starts it, against a private PostgreSQL cluster of the run's own:
  each document's one version is seeded by a direct write to the database, as a write from before line endings were normalized could have stored it;
  the version read with its blocks, the issue and project block reads at a past time (`as_of`) and the text read at a past time, with and without its blocks, each answer 200;
  each read with blocks answers the same blocks, types, attributes, ranges and named ids as the copy with line feeds alone, and the same rendering once each minted id is set aside;
  the text read without blocks answers the stored bytes;
  the ids minted for blocks that name none are named from the stored bytes;
  and a malformed typed block stays refused 409 `DOC_SCHEMA`.
  Run with `--commit` naming a commit from before the server read such versions, each read of the CR LF document with blocks answers 409 `DOC_SCHEMA` and the CHECK assertions fail, which is the change's negative control

```sh
bash scripts/e2e/version-line-feeds-reads.sh --commit <rev> [--out <dir>]
# → "RESULT CHECK PASS: 34 passed, 0 failed" and "RESULT PROBE PASS: <n> passed, 0 failed", exit 0
```

It needs a full checkout of this repository that holds the commit it builds, which it takes with `git archive` from `--commit` into its own work directory, so the checkout is never touched.
A CI checkout is shallow and carries none but its own head, so the script runs by hand, or in a build Job, from a full checkout.
It runs on a Linux host with `git`, `tar`, `go`, `bun`, `python3`, `psql`, `createdb`, `pg_isready` and `flock`, the PostgreSQL server packages and extensions the checkout's [`packages/daemon/docker/legion-testpg`](../../../packages/daemon/docker/legion-testpg) starts its cluster with (pgvector and `pg_textsearch`), and network access for `bun install` and Go's module downloads.
A Legion worker image of the checkout's release holds each of them; an older image whose PostgreSQL has no `pg_textsearch` fails the run at the cluster's start.

Each item below names an input and its default, then what it means.

- `--commit` — required

  the commit whose Dispatch the run builds, which this checkout must hold.
  To check a change before its merge, make the merge of its head with the default branch in the checkout and name that merge.
  To check a deployment, check out the commit it serves and name it.

- `--out` — a new directory under `TMPDIR`

  the directory the run writes its evidence to.
  The run creates it, prints it and keeps it, with the work directory beside it.

## The guard

Before it reads anything, the run compares the blob of the file it runs, and the blob of `packages/daemon/docker/legion-testpg`, the one other file of the checkout it runs, with each file's blob at the checkout's `HEAD` (`git rev-parse HEAD:<path>`).
It prints the `HEAD` commit and the blob ids.
It fails when either pair differs, so a copy of the script whose bytes are not the committed file's, or one run from outside a checkout, reads nothing.

## Its database

The PostgreSQL is a private cluster of the checkout's `legion-testpg` in the run's work directory, on a loopback port the kernel picked, for the user `legion_vlf` with no password.
The run makes its own database there, and stops that cluster when it ends.
Nothing reaches a deployed Dispatch, and no value of a deployment is an input.

## What it prints

The probe, the Python program at the end of the script, prints one line per assertion.

- `CHECK PASS|FAIL <name> :: <detail>`

  a CR LF version against its copy with line feeds alone: every read answers 200;
  each read with blocks answers the same blocks, types, attributes, ranges and named ids, and the same rendering once each minted id is set aside;
  each range slices the rendering it indexes at its block;
  the text read without blocks answers the stored bytes;
  two version reads answer the same bytes;
  the minted ids are named from the stored bytes;
  and no read writes a version

- `PROBE PASS|FAIL <name> :: <detail>`

  lone carriage returns, mixed line endings, versions that hold an ask block, the project block read, concurrent and conditional reads, and a malformed typed block that stays refused 409 `DOC_SCHEMA`

A `RESULT` line follows for each kind.
`answers.json` in the evidence directory holds every answer, so the answers of two builds can be compared.

## Its exit status

It exits 0 when every assertion passed.
It exits 1 when a guard refused the run, a step failed or an assertion failed.
The evidence directory's `statuses` names each step's status, where `route=1` is a CHECK assertion that failed and `route=2` a PROBE assertion alone.
