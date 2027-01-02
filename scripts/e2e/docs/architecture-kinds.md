# architecture-kinds.sh

- `architecture-kinds.sh`

  each `depends_on` edge of the architecture notes reaches Dispatch's readers with the kind its note writes, `build` or `runtime`, driven over HTTP through the real `envoy-dispatch` against a loopback PostgreSQL the caller names, a NATS of the run's own and the e2e harness's fake GitHub, which serves every `.dispatch/architecture/*.md` of the checkout as one repository:
  a project's sync of that repository takes the notes, with no `last_error`, at the fake's commit, and the tree's components are the notes' ids;
  each edge of the architecture tree's `dependencies` and of `GET /api/v1/references` and `GET /api/v2/references` from each note's node carries the kind its note's front matter writes, compared as whole sets per note;
  and a client of `main` still reads the tree's `depends_on` as each component's target ids, sorted, and each graph edge's `kind`, `direction` and other end's `node.id`, with `dependency_kind` beside them.
  Run against a base binary (`DISPATCH_BIN`) on the notes rewritten in the list form that binary reads (`ARCHITECTURE_KINDS_E2E_NOTES`), it is the change's negative control

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [DISPATCH_BIN=<envoy-dispatch>] [ARCHITECTURE_KINDS_E2E_NOTES=<directory>] \
  bash scripts/e2e/architecture-kinds.sh
# → "architecture kinds e2e: PASS in <n>s (commit <the fake's commit>, last_error null, edges by kind:
#   the tree answered <b> build and <r> runtime, the notes write <b> build and <r> runtime)", exit 0
```

In a Legion pod, run it from the checkout's root on a database of its own on the server `LEGION_TEST_PG_DSN` names, and drop that database afterwards:

```sh
db="akinds_$(date +%s)"
createdb -h 127.0.0.1 -p 5433 -U legion_test "$db"
DATABASE_URL="postgres://legion_test@127.0.0.1:5433/$db?sslmode=disable" bash scripts/e2e/architecture-kinds.sh
dropdb -h 127.0.0.1 -p 5433 -U legion_test "$db"
```

Runs on any Linux host with `go`, `bun`, `curl`, `psql`, `openssl` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker.
It proves on the wire that each `depends_on` edge of the architecture notes carries its kind from the note to every reader:
the notes' parser (`notes.Parse`, `packages/envoy/internal/dispatch/architecture/notes/parse.go`) takes the kind each note's front matter writes and refuses an edge with none, the importer stores it, and the architecture tree (`architecture_tree.go`) and both references reads (`references.go`, in `packages/envoy/internal/dispatch/api`) answer it.
`TestTheHeadsNotesImportWithTheirKinds` (`packages/envoy/internal/dispatch/api/tests/checks/architecture_head_notes_test.go`) makes the same comparison against the server's handler, and is what CI runs; this script makes it against the running binary.

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a scratch PostgreSQL database with `pgvector` available, on `127.0.0.1`, `localhost` or `::1`: [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer.
  The run empties its `public` schema with [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` before the server migrates it: every table, view, sequence, routine and type goes, and the extensions stay.
  In a Legion pod, a database that `createdb` makes on the server `LEGION_TEST_PG_DSN` names holds `vector`, so it serves.
  The run leaves what it wrote there for inspection

- `DISPATCH_BIN` — unset

  a prebuilt `envoy-dispatch` to run; unset, the script builds `./cmd/dispatch` with `-tags testhooks` from this checkout's `packages/envoy`

- `ARCHITECTURE_KINDS_E2E_NOTES` — unset

  a directory whose `*.md` files the fake GitHub serves in place of the checkout's `.dispatch/architecture/*.md`.
  The script reads it before it drops the inherited variables, refuses a value that is not a directory, and makes it absolute.
  The driver refuses, before any case, a directory that does not hold the checkout's file names, each note with the checkout's `depends_on` targets, in either form:
  only how each note writes its kinds may differ.
  The kind each edge must carry is always the one the checkout's own notes write.
  A negative control names the checkout's notes rewritten in the list form here (below)

- `ARCHITECTURE_KINDS_E2E_DISPATCH_PORT` — `19091`

  the server's port; refused when something already answers on it

- `ARCHITECTURE_KINDS_E2E_ENVOY_PORT` — `19093`

  the fake Envoy listener's port; refused the same way

- `ARCHITECTURE_KINDS_E2E_GITHUB_PORT` — `19095`

  the fake GitHub's port; refused the same way, and the three must differ

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything, so a Legion pane's real listener, Dispatch and NATS credentials reach none of it.
It starts a NATS of its own (`internal/testnats/cmd/natsd`, JetStream on, on a port the kernel picks), the harness's fake Envoy listener (`packages/dispatch/e2e/fake-envoy.ts`), so the server calls no listener of the machine's, the harness's fake GitHub (`packages/dispatch/e2e/fake-github.ts`, which the server reads as `DISPATCH_GITHUB_API_BASE`), and the server with NATS on, dev sign-in, an insecure cookie, an agent token minted for the run and a throwaway RSA App key, in an environment holding nothing else.
The server asks that listener about sessions and roles, and sends to them through it: a `-tags testhooks` build of this checkout at `DISPATCH_TEST_ENVOY_STAND_IN`, and a build that has no such setting at `ENVOY_URL`.
`natsd -envoy-stream` provisions `ENVOY_NOTIFICATIONS` through `testnatsstream.Provision` before Dispatch starts.
The script waits for `natsd: provisioned ENVOY_NOTIFICATIONS`, not just NATS accepting connections.
Dispatch creates no stream and refuses startup when NATS confirms that stream is absent.
The script reads the complete client address that natsd logs, including its claimed loopback host.
Before the HTTP cases, it waits until `/healthz` reports `nats: true` for Dispatch's own publisher.
The App key is what makes the architecture import run at all, and every GitHub call it makes goes to the fake.

The driver, `architecture-kinds.ts`, acts as the person `alice` through `GET /auth/_dev/signin`.
It decodes each note's front matter itself (`lib/architecture-notes.ts`), with Bun's YAML parser rather than the server's: a mapping of each target to its kind, or the list form, each of whose edges has no kind.
As the server's parser does, it passes over one byte order mark the note starts with, and a note behind two marks opens no front matter.
An immediately closed, empty front-matter block has no dependency edges.
Its setup seeds the fake GitHub through `PUT /__fixture/repos` with one repository, `acme/architecture`, whose `.dispatch/architecture/` holds the notes and whose branch `main` is at a commit the fake derives from them, which the driver reads back from the fake's own branch read.
It then creates the project `ACME`.
A step of the setup that fails exits 2 naming it.

Each item below names a case and how it is driven, then what must hold for it to pass.

- `the-source-takes-the-notes` — `PUT /api/v2/projects/ACME/architecture-sources/acme/architecture` with the branch `main`, then `POST /api/v2/projects/ACME/architecture-syncs`, then `GET /api/v2/projects/ACME/architecture-sources` and the tree

  the sync's answer and the listed row each hold no `last_error`, the fake's commit as `last_commit` and one component per note, and the tree's components are the notes' ids exactly.
  When it fails, the run stops there, since every later case reads what the sync imported:
  a note that writes an edge with no kind fails here, with the parser's refusal as `last_error`

- `the-tree-answers-each-kind` — `GET /api/v2/projects/ACME/architecture`

  each component's `dependencies` is its note's edges, each `{id, kind}` with the kind its note writes, compared as a whole set per note, and no edge answers a kind other than `build` or `runtime`.
  A component that answers no `dependencies` reads as each of its `depends_on` targets with no kind

- `the-v1-references-answer-each-kind` and `the-v2-references-answer-each-kind` — `GET /api/v1/references` and `GET /api/v2/references` (with `limit=200`) with `from=dispatch://ACME/component/<id>` and `kind=depends_on`, for each note

  each answer's edges are its note's edges, each with the other end's `node.id` `ACME/<target>` and the `dependency_kind` its note writes, compared as a whole set per note, and no edge answers a kind other than `build` or `runtime`.
  The `/api/v2` page must hold its whole `total`

- `a-client-of-main-reads-as-before` — the tree and both references reads again

  each component's `depends_on` is its note's target ids, sorted, as `main` answers it, and each edge of both references reads keeps `kind` `depends_on`, `direction` `out` and the other end's `node.id`, compared as a whole set per note, with `dependency_kind` beside them on every edge

Every case prints `== <case>`, what it read, and `ok <case>` or `FAIL <case>: <why>`; a FAIL of the tree or of a references read prints each note whose answer differs, with what the server answered and what the note writes.
A summary follows, and any FAIL exits 1.
The last line names the source's commit, its `last_error`, cut at 200 characters, and the edges by kind, as the tree answered them and as the checkout's notes write them.
The work directory, under `TMPDIR`, holds the binaries and the logs of natsd, the two fakes and the server:
removed when the run passes, kept (without the binaries) and printed when it fails.
Every process the run started is stopped on any exit.

**Negative control.**
A server built from a commit before this change reads no kind:
its parser takes `depends_on` as a list of ids alone, and refuses the checkout's notes at the sync (`cannot unmarshal !!map into []string`), which would be a failure in this proof's first case and no proof of its comparison.
So the control serves that server the checkout's notes rewritten in the list form it reads, through `ARCHITECTURE_KINDS_E2E_NOTES`, with every component and target as the checkout writes them.
That commit's own notes are not that fixture: their components or their targets differ from the checkout's, which the driver refuses before any case.
The sync then passes, and the run fails at the edge comparison, since the base server answers no kind:

```sh
mkdir -p "$TMPDIR/base-src"
git --git-dir="$(git rev-parse --git-common-dir)" archive <base commit> packages/envoy | tar -x -C "$TMPDIR/base-src"
go -C "$TMPDIR/base-src/packages/envoy" build -tags testhooks -o "$TMPDIR/envoy-dispatch-base" ./cmd/dispatch
mkdir "$TMPDIR/<list notes>"
for note in .dispatch/architecture/*.md; do
  sed -E 's/^depends_on: \{\}$/depends_on: []/;/^depends_on:$/,/^[^ ]*:/s/^  ([a-z0-9-]+): (build|runtime)$/  - \1/' \
    "$note" >"$TMPDIR/<list notes>/${note##*/}"
done
DATABASE_URL=… DISPATCH_BIN="$TMPDIR/envoy-dispatch-base" ARCHITECTURE_KINDS_E2E_NOTES="$TMPDIR/<list notes>" \
  bash scripts/e2e/architecture-kinds.sh
# → ok the-source-takes-the-notes
# → FAIL the-tree-answers-each-kind, the-v1-references-answer-each-kind and
#   the-v2-references-answer-each-kind: <n> of <m> notes differ, each edge answered with no kind
# → FAIL a-client-of-main-reads-as-before: <e> of <e> edges carry no dependency_kind, on both reads
#   exit 1
rm -rf "$TMPDIR/base-src" "$TMPDIR/<list notes>" "$TMPDIR/envoy-dispatch-base"
```

The same fixture served to this checkout's server fails at `the-source-takes-the-notes`, its `last_error` naming each edge with no kind, which is how every run fails while a note of the checkout writes an edge with no kind.
