# version-line-feeds-reads.sh

- `version-line-feeds-reads.sh`

  a running Dispatch reads a stored document version whose text ends its lines with CR LF, or with lone carriage returns, as it reads the same version with line feeds alone, driven over HTTP through the real `envoy-dispatch` built from the commit `--commit` names, started the way the browser suite's harness starts it, against a private PostgreSQL cluster of the run's own:
  each document's one version is seeded by a direct write to the database, as a write from before line endings were normalized could have stored it;
  for each issue pair it compares, the version read with its blocks, the block read at a past time (`as_of`) and the text read at that time, with and without its blocks, each answer 200, and so does the project pair's block read at that time;
  for each issue pair it compares, each read with blocks answers the same blocks, types, attributes, ranges and named ids as the copy with line feeds alone, and the same rendering once each minted id is set aside, and the project pair's block read answers the same blocks, types, attributes, ranges and named ids as its copy;
  for each issue pair it compares, the text read without blocks answers each document's stored bytes, except a read that takes an attribute off an ask block, as the asks form takes off `state`, which renders the version again as it renders the copy with line feeds alone, once each minted id is set aside;
  for the CR LF, lone carriage-return and mixed pairs, the ids the version read mints for blocks that name none are named from the stored bytes, and the block read names the unnamed callout the same;
  and a malformed typed block stays refused 409 `DOC_SCHEMA`.
  Run with `--commit` naming a commit from before the server read such versions, each read of the CR LF document with blocks answers 409 `DOC_SCHEMA`, the text read without blocks still answers 200 with the stored bytes, since it parses nothing, and the CHECK result is a fail, which is the change's negative control

```sh
bash scripts/e2e/version-line-feeds-reads.sh --commit <rev> [--out <dir>]
# → "RESULT CHECK PASS: <n> passed, 0 failed" and "RESULT PROBE PASS: <n> passed, 0 failed", exit 0
```

It needs a full checkout of this repository that holds the commit it builds, which it takes with `git archive` from `--commit` into its own work directory, so the checkout is never touched.
A CI checkout is shallow and carries none but its own head, so the script runs by hand, or in a build Job, from a full checkout.
It runs on a Linux host with `git`, `tar`, `go`, `bun`, `python3`, `psql`, `createdb`, `pg_isready` and `flock`, the PostgreSQL server packages and extensions the checkout's [`packages/daemon/docker/legion-testpg`](../../../packages/daemon/docker/legion-testpg) starts its cluster with (pgvector and `pg_textsearch`), and network access for `bun install` and Go's module downloads.
A Legion worker image of the checkout's release holds each of them; an older image whose PostgreSQL has no `pg_textsearch` fails the run at the cluster's start.
A commit whose Dispatch links the Markdown engine also needs cgo and the pinned clang ([README.md, "Development"](../../../README.md#development)): the archived tree's [`packages/envoy/scripts/markdown-engine.sh`](../../../packages/envoy/scripts/markdown-engine.sh) builds the engine bundle before `go build`, and refuses a build without cgo.

Each item below names an input and its default, then what it means.

- `--commit` — required

  the commit whose Dispatch the run builds, which this checkout must hold.
  To check a change before its merge, make the merge of its head with the default branch in the checkout and name that merge.
  To check a deployment, check out the commit it serves and name it.

- `--out` — `out` inside the run's work directory

  the directory the run writes its evidence to, which must not exist or must be an empty directory the run can list, so every file in it is this run's: the run refuses any other before it writes.
  The run keeps it and the work directory, a new directory under `TMPDIR`, printing both when it starts and when it ends.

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

  a CR LF version against its copy with line feeds alone, on the issue: each of the seven reads of each answers 200 (the version read twice, the blocks read at a past time, and the text read at that time in both forms, with and without blocks);
  each read with blocks answers the same blocks, types, attributes, ranges and named ids, and the same rendering once each minted id is set aside;
  each range of each document slices the rendering it indexes at its block;
  the text read without blocks of each answers its stored bytes;
  each document's two version reads answer the same bytes;
  the minted ids are named from the stored bytes;
  and no read writes a version of either

- `PROBE PASS|FAIL <name> :: <detail>`

  lone carriage returns, mixed line endings, versions that hold an ask block, the project block read, concurrent and conditional reads, a malformed typed block that stays refused 409 `DOC_SCHEMA`, and that no read writes a version of any other seeded document

A `RESULT` line follows for each kind.
Once every read is made, `answers.json` in the evidence directory holds the status and body of every GET the probe made of a seeded document, so the answers of two builds can be compared.
A probe that stops before then writes none.

## Its exit status

It exits 0 when every assertion passed, and 1 otherwise: when a guard or an argument refused the run, a step stopped it, or an assertion failed.
`exit-status` in the evidence directory keeps the status the run stopped with.
`statuses` names the status of the steps `install`, `engine` (for a commit whose Dispatch links the Markdown engine), `build` and `route`.
`route=1` is a CHECK assertion that failed, or a probe that stopped before its results, such as on a refused setup request or an exception, which `route.log` names.
`route=2` is a PROBE assertion alone.
