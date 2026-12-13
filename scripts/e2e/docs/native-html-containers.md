# native-html-containers.sh

- `native-html-containers.sh`

  the native writer keeps a paragraph's multiline HTML in its list item through the actual service, and the run records what that change does to versions, approvals and two builds serving one database.
  It builds `envoy-dispatch` from each named commit's archive, stamped with that commit, and runs `TestNativeHTMLContainers` of `packages/envoy/cmd/dispatch/native_html_containers_e2e_test.go` (build tag `e2e`) from this checkout.
  The test writes the four witness trees of pmdoc's `TestAWordsParagraphBeforeAnHTMLBlockInAnItemKeepsBothBlocks` through real document rooms, waits for durable storage, and reads them over HTTP.
  It judges every read against this checkout's pmdoc, which it first holds to the output commit's files.
  The released control build is the negative control: its text loses a whole HTML value or the list item that holds it.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/native-html-containers.sh --output <sha> --control <sha> \
    [--preparation <sha>] [--pre-preparation <sha>] [--legacy-producer <sha>] \
    [--mode service|rollout|all] [--out <dir>]
# → one "CHECK PASS|FAIL|UNRUN <case> :: <detail>" line per assertion, then
#   "RESULT PASS: <n> passed, 0 failed, 0 unrun (...)", exit 0
```

## What it needs

It needs a full checkout of this repository that holds every commit it builds.
It takes each tree with `git archive`, so the checkout is never touched.
A CI checkout is shallow and carries none but its own head, so a shallow clone fetches each commit first (`git fetch --depth 1 origin <sha>`).
The checkout's own files are the test and the pmdoc that computes every expected byte, so its pmdoc must be the output commit's: check it out at the output commit, with the committed driver.

It runs on a Linux host with `git`, `tar`, `go`, `python3` and `sha256sum`, and network access for Go's module downloads.
`python3` runs [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy), which refuses a server that is not on this machine.
The PostgreSQL server `LEGION_TEST_PG_DSN` names must carry the extensions Dispatch's migrations create, pgvector and `pg_textsearch`.
The test creates a database for each leg there and drops it when the leg ends.
It starts no container: the rollout legs' NATS server is the one the test binary links in.

## Its inputs

Each item below names an input and its default, then what it means.

- `--output` — required

  the full commit id of the candidate, whose build every service case proves.

- `--control` — required

  the full commit id of the released control, the commit of the default branch the candidate is built on.
  It is the negative control of S1, the build whose outcome S4 to S7 compare with, and the pre-preparation build of R3 when `--pre-preparation` is not given.

- `--preparation` — none

  the full commit id of the separate preparation build, which R1 and R2 run.
  Without it, each line of R1 and R2 is `UNRUN` and names the input it lacks, and the run fails.

- `--pre-preparation` — the control

  the full commit id of the released build before the preparation, which R1 and R3 run.

- `--legacy-producer` — none

  the full commit id of a build from before migration `0041_document_update_classes`, the only producer of authentic case-B state.
  Without it, each line of S7 and R2's case B is `UNRUN` and names the input it lacks, and the run fails.
  One that does not build fails each of those lines instead, naming its build log, `build-legacy-producer.log`, and every other case still runs.
  A row created with a null stamp is not case B, so the run never builds such a row in its place.
  `0e95e9acf437aac03e0421e5ad049b60dd4cc8ed`, the parent of the commit that added that migration, is the newest commit of this repository's history whose migrations stop before it.

- `--mode` — `all`

  `service` runs S1 to S7, `rollout` runs R1 to R3, and `all` runs both.

- `--out` — `out` inside the run's work directory

  the evidence directory, which must not exist or must be an empty directory the run can list, so every file in it is this run's.
  The work directory is a new directory under `TMPDIR`; the run removes the sources and binaries it built there when it ends.

- `LEGION_TEST_PG_DSN` — required

  a PostgreSQL server on `127.0.0.1`, `localhost` or `::1`.
  The test receives it as `DISPATCH_TEST_DATABASE_URL`, and no process argument holds it.

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `NATIVE_HTML_E2E_*` variable, and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, before it starts anything.
It hands the test each build as `NATIVE_HTML_E2E_<ROLE>_COMMIT` and `NATIVE_HTML_E2E_<ROLE>_BIN`, and the mode and the evidence directory as `NATIVE_HTML_E2E_MODE` and `NATIVE_HTML_E2E_OUT`.

## Through a build Job

In a pod with 7 CPUs and 8 GiB and Go's build cache restored, the command ran about six minutes: the test itself took two and a half, and vetting the package and building three commits took the rest.
That is too heavy for a shared machine, so it runs in a build Job of the cluster.
The Job checks out the output commit, which holds this driver and the pmdoc that computes the expected bytes, fetches the other commits it builds, and runs the script:

```sh
git fetch -q --depth 1 origin <control sha> [<legacy producer sha>]
(cd packages/envoy && go vet -tags e2e ./cmd/dispatch)
bash scripts/e2e/native-html-containers.sh --output <output sha> --control <control sha> \
  [--legacy-producer <legacy producer sha>] --out <evidence directory>
```

Keep the evidence directory with the Job's log: `checks.txt` and `answers/` are what a reader of the result needs.

## The cases

Each leg runs on a database of its own, cloned from a template that the leg's first build alone migrated from empty, as production's database was first migrated by the build that served it then.
A later build of the leg migrates the clone forward, as a rollout does.
Every process carries one signing key, an hour's settle delay, so a document settles only where the test makes it settle, and test hooks.
The rollout legs' two builds share one NATS server.

- S1, the witness trees

  on each of the output and control builds, a room peer installs each witness tree into a document of its own, and the test waits for the stored updates to hold everything the peer sent.
  It then reads the text with and without blocks, the blocks route and the display tree: right after the install, after a room update to the paragraph after the list (an incremental render), after the quiesce hook closes every room (a room reload) and after the process restarts.
  On the output build each read must hold the tree the room holds.
  On the control build the text, read as a reader is shown it, and the display tree the control serves must each lose a whole value or its holder.

- S2, version capture

  a quote-anchored comment takes a snapshot of each witness document and a named version writes one, and each version is read with its display tree, and with its blocks.
  On the output build the version read must hold the tree.
  Its read with blocks must hold the tree too, or be the same strict refusal the control answers for the same read, which the line records as a refusal and not as content kept.

- S3, render stamps

  the control writes an affected document, the pre witness, and an unaffected one through rooms and settles each.
  The output build then serves them with a resident room of each, and the latest version's renderer stamp is set by SQL to the version before this renderer's, the version after it and null.
  Each read must render from the room and hold the consistency assertion, and the affected document's answer is never the other renderer's stored text.
  Under the matching stamp a read may serve stored bytes: the output build's own named version must read consistent.

- S4, an approved affected document across the renderer change

  the control writes the pre witness and the test's person approves it; the control stops and the next build serves.
  A room peer types one character and undoes it, the stored updates are waited for, a quote-anchored comment takes a snapshot, and the peer leaves its room, whose last browser leaving settles the document.
  No version may be written, and the approval must be unchanged.
  The leg runs control-to-output and control-to-control, the released control's outcome; the output build's lines report what it does, whether or not it passes.

- S5, change and restore

  on a second approved document of each S4 leg: a change through a room and its revert to the approved tree through a room, a change and its restore through the edits route, and an upload of the approved text, the supported restore.
  Each step's versions, approval state, carried approval and status on the output build must equal the released control's.

- S6, history case A

  the control writes and approves both documents, then types and undoes a character nine times in each, every keystroke stored in a row of its own, and settles them.
  Once 16 of those rows are older than two minutes, the control's running compaction queue folds them.
  The fold passes each approved version's cursor and removes its replay point, which the leg's `established` line checks.
  S4's and S5's steps then run on the next build, control-to-output and control-to-control.

- S7, history case B

  the legacy producer uploads both documents and the person approves them, a room peer installs the pre witness, and the producer is killed before it settles.
  The next build migrates the database, and migration `0041_document_update_classes` backfills each approved version's cursor over the unversioned change, which the `established` line checks.
  The legacy producer admits its person by a trusted header and keeps no table of people who signed in, so migration `20261111210103_projects_default_assignee_not_null` refuses the leg's project.
  The leg then makes the repair that refusal names, `update projects set default_assignee = …`, after recording the test's person as signed in, the row a later build's header identity writes at that person's first request, and boots the build again; the repair writes no document, version or cursor.
  The first snapshot must version the genuine change and must not carry the approval; S4's and S5's steps then run, legacy-to-output and legacy-to-control.

- R1, pre-preparation beside preparation

  both builds serve one database, each with a resident room and a retained client of the approved pre witness.
  Each build types and undoes, snapshots and settles over the other's stamp, the second build names a version, and the two snapshot in turn.
  No step may write a version of unchanged content, and the approval must stand.

- R2, preparation beside output

  R1's steps with the preparation and output builds, on a retained history, case A and case B.

- R3, the wrong order

  R1's steps with the pre-preparation build, the control where none is given, beside the output build.
  The no-churn and approval assertions must reject the order: a step that writes a renderer-only version or loses the approval.

## The negative controls

S1's control lines prove the service check can fail: the control's text loses a whole value or its holder through the actual service.

S3 proves the consistency assertion rejects another renderer's stored text with current offsets and token twice.
The live control serves the control's stored text under a stamp set to this renderer's, which the read serves as stored bytes with the current token.
The in-process control pairs the control's stored text with the output build's current blocks and token.

R3 is the rollout check's negative control.

S4 to S7 run control-to-control beside control-to-output, so each assertion is shown to hold on the released control.

## What it prints

The test writes each assertion as one line of `checks.txt` in the evidence directory, and the script prints them all.

- `CHECK PASS|FAIL|UNRUN <case> :: <detail>`

  the case is a path: `setup/expected-bytes-are-the-output-commit`, `S1/<witness>/<point>/<read>`, `S1/<witness>/control-loses-value-or-holder`, `S2/<witness>/<snapshot|named>/<version|version-blocks>`, `S3/<affected|unaffected>/<stamp>/<text|text-blocks>`, `S3/negative-control/…`, `S<4|6|7>/<from>-to-<to>/<step>/…`, `S<4|5|6|7>/<step>/follows-control`, `R1/…`, `R2/…`, `R3/pre-preparation-beside-output/rejected` and `build/<role>`.
  A leg that stops before an assertion writes that assertion's line as a failure naming the step it stopped at, so a stopped leg never shortens the list.

- `RESULT PASS|FAIL: <n> passed, <n> failed, <n> unrun (mode <mode>; evidence <dir>)`

  the last line.

The evidence directory holds `checks.txt`, `inputs.txt` (the checkout, the commits and each binary's SHA-256), `builds.json` (each build's commit, binary SHA-256 and the commits its processes served on `/healthz`), each build's `build-<role>.log`, `go-test.log`, every HTTP request and answer whole under `answers/` with the Markdown of each read beside it, the version rows read from the database under `rows/`, and each process's output under `processes/`.

## Its exit status

It exits 0 only when every line of the selected mode passed, the test printed its own `--- PASS` line and go test exited 0.
An `UNRUN` line fails the run, so a run without the preparation build or the legacy producer never passes.
It exits 1 otherwise: when an argument or a guard refused the run, a build failed, or an assertion did not pass.
