# dispatch-references-two-builds.sh

Dispatch's references reads answer, byte for byte, what the base build answers for every reader and every route form while both builds serve one PostgreSQL.
Two real `envoy-dispatch` binaries serve the database at once, as a rolling release does: the build of the commit `--base-commit` names (for a pull request, its merge base with `main`), taken with `git archive` into the run's own work directory, and the build of this checkout.

## Invocation and prerequisites

```sh
DATABASE_URL='postgres://<user>:<password>@127.0.0.1:<port>/<database>?sslmode=disable' \
bash scripts/e2e/dispatch-references-two-builds.sh --base-commit <rev> [--sample FILE]
```

The shared [two-build harness](lib/two-builds.md) refuses a non-loopback `DATABASE_URL` and a database without the `vector` extension, and takes the ports.
Without `REFERENCES_TWO_BUILDS_BASE_PORT`, `REFERENCES_TWO_BUILDS_HEAD_PORT` and `REFERENCES_TWO_BUILDS_ENVOY_PORT` the run holds ports the kernel chose; a port one of them gives is used as given.
The proof also needs `jq`.

## Readers and comparison

The readers sign in through `two_builds_identity`; PRIV is the private project.

- `alice@example.com`, the author of the writes and of the reserved nodes, and PRIV's owner

- `bob@example.com`, a full member PRIV does not list

- `carol@example.com`, a full member PRIV lists

- `erin@example.com`, a limited member PRIV lists

- `frank@example.com`, a limited member no project lists

- the shared agent bearer, which proves no reader

For every reader and form, both builds' HTTP status and raw response bytes are compared with no field dropped.
A failure names the stage, the reader, the route and the form, and prints the first differing lines.
A read that answers 503 `REFERENCES_TIMEOUT` during the concurrent pass is not asked again under the same load: it is asked again at idle, one item and one build at a time, up to four more times.
A build that still times out at idle fails the comparison.

## The fixture mode

Without `--sample` the run empties the database's `public` schema, and the base build migrates it and seeds it through its API.
The fixture holds a public and a private project, issues with documents, blocks, typed pointers (listed and unlisted), removed blocks, and comments, messages and asks that link in both directions.
SQL writes the private access rows and the author-reserved nodes, which no route writes.
This build then starts beside it and migrates forward.

These forms are compared:

- `GET /api/v1/issues/{key}/references`, with `versions` absent and `latest`

- `GET /api/v2/issues/{key}/references`, with `relation` at `links`, `linked_from` and `members`

- `GET /api/v1/references` and `GET /api/v2/references`, with `to=` and `from=` for every node kind, bare, with `kind=mentions`, and with `since=` or `after=`

- `GET /api/v1/artifacts/{id}/references` for every document

The stages run in this order:

1. `initial-comparison` compares both builds over the fixture and fails where the answers hold nothing.

2. `planted-reserved` plants four links into PUB-2 from nodes reserved for another author, checks that their author reads all four on both builds, and requires every compared reader's answers to stay as they were.

3. `t2-<row>` runs each row of the mutation table while this build serves: `link-added`, `link-removed`, `block-removed`, `block-restored`, `item-block`, `held`, `listed`, `reserved`, `document-moved` and `deleted`.
   The base build writes each one, and both builds are compared after it.

## The sample mode

`--sample FILE` runs on a copy of a deployment's database, a restored production-size copy for example, that a build at or before the base commit migrated.
FILE names issue keys, one a line; blank lines and lines that start with `#` are left out.
The run neither empties the schema nor writes the fixture.
It refuses a missing, unreadable or empty FILE, a database with no issue, and a key that names no issue of it.
Each build gets 30 minutes to start on the copy, and each call 120 seconds.

The run makes the project that holds the most sampled issues private, and writes one issue there that the planted links are written in.
It compares each sampled issue's v1 read, its v2 read at `links` and `linked_from`, and `GET /api/v1/references` and `GET /api/v2/references` to and from it.
It then plants the four reserved links into the first sampled issue and the 21st, or the last of fewer, and compares again.

## Negative control

Replace the body of `visibleWhere` in `packages/envoy/internal/dispatch/refs/visibility.go` with `(true or <param>::jsonb is null)`.
This build then shows a reserved node to a reader who may not see it, and the run fails naming that reader, the route and the form; in the sample mode it fails at `planted-reserved`.
