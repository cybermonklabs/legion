# leading-mark-reads.sh

- `leading-mark-reads.sh`

  a running Dispatch reads a stored text that starts with a byte order mark, U+FEFF, as the browser's Markdown parser does, driven over HTTP through the real `envoy-dispatch` built from this checkout and started by the browser suite's harness (`packages/dispatch/e2e/harness-up.ts`), on a database of its own for each of its four parts in a loopback PostgreSQL the caller names:
  one leading U+FEFF is dropped before the first line and a second one is text;
  every position the server answers beside a rendering, and every search snippet, points into the text as stored;
  and no read changes the stored bytes or the version count.
  A throwaway change to the checkout that breaks one of these fails the part that reads it, which is the negative control

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/leading-mark-reads.sh
# → "leading mark reads e2e: PASS in <n>s (evidence: <directory>)", exit 0
```

Runs on any Linux host with `go`, `bun`, `python3`, `psql`, `git`, `od` and `openssl` (the harness's `run-server.sh` runs `openssl`) — no Docker, tmux or root.
It runs `bun install --frozen-lockfile` in the checkout, builds `./cmd/dispatch` from `packages/envoy`, and starts each stack with `DISPATCH_E2E_SERVER_BIN` naming that build and `DISPATCH_E2E_REAL_BROKER=0`.
It builds and drives the checkout it is in.
To test another commit with the same assertions, copy the script into that commit's `scripts/e2e` and run the copy there:
the run prints the git blob id of the file it runs, so a record can name the bytes that ran.

Each item below names an input and its default, then what it means.

- `LEGION_TEST_PG_DSN` — required

  a PostgreSQL server with pgvector on `127.0.0.1`, `localhost` or `::1`: [`require_loopback_env`](./lib/loopback-dsn.md#libloopback-dsnsh) reads it by its variable name, and the run refuses every other host.
  Each part creates a database of its own there through [`run_database_url_env`](./lib/loopback-dsn.md#libloopback-dsnsh), and the run drops every database it created on any exit

- `LEADING_MARK_READS_EVIDENCE_DIR` — a fresh directory under `TMPDIR`

  where the run keeps each part's assertions (`<part>.log`), each harness's log and the build logs; printed on the last line

The script drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `DATABASE_URL` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything.
A stack's exports hold its `DATABASE_URL` with any password it carries, so the run writes them to a file only it can read, with xtrace off.
The script's `run_part.py` reads that file with Python's `shlex` rather than a shell, and hands the URL to the part through its environment alone.
A stored version under test is seeded by a direct write to the part's database, as a write made before the drop could leave it, since no document write of this build stores a version whose markdown starts with a raw U+FEFF.
Each part's server runs the version pass every 200 ms (`DISPATCH_TEST_VERSION_PASS_INTERVAL`), so a version older than its document's newest can be stored as a delta while the part reads it, and the part reads such a version's text through `artifact_version_text`.

Each item below names a part, then what it requires.
Each part prints `PASS` or `FAIL` for every assertion, `OBSERVED` for what it records without asserting, and ends with a `RESULT` line.

- `reads` — a document whose stored version starts with U+FEFF, with a heading as its first line, a typed block and a checked task, and CR LF line endings after the mark, each beside a twin version without the mark

  its document, version, text and display reads answer 200, and the heading and the task read as a heading and a checked task;
  each range a read answers beside a rendering slices that rendering at the block it names;
  each search snippet is a cut of the stored bytes, at the twin's place past the mark;
  the stored bytes and the version count are the same after the reads as before them;
  a comment's block index keeps the mark in its first block, which starts at unit 0, and each block cuts the stored body at its own range;
  a later block of a comment, of a message or of a document that starts with a U+FEFF of its text keeps it as text in its reference target;
  an ask's question drops its leading mark in its reference target;
  a comment, and an edit of one, holding an ask block behind one mark is refused as it is without the mark, and behind two marks it is taken;
  `&#65279;x` is stored as `&#xFEFF;x` and read back as a paragraph that starts with U+FEFF;
  and a piece inserted at a document's start keeps its U+FEFF as content, written as `&#xFEFF;`

- `snippets` — a search whose snippet starts at a U+FEFF that is content of a later paragraph

  the snippet's text and its tree keep that U+FEFF, the tree is one paragraph, and `_under_` reads as literal text with no emphasis

- `first-lines` — a root comment and its reply, read in the Inbox (`GET /api/v1/me/replies`)

  `\ufeff\nShip it` gives the subject `Ship it` and the reply's first line `Ship it now`;
  `\ufeff\ufeff\nShip it` gives a string that keeps both marks, since a line at its text's first byte is a cut of the given text, and a subject tree whose text is one U+FEFF;
  and the same text with no mark gives `Ship it`

- `decision-cuts` — six decisions documents whose stored version spells a loose list another way, with a Keep summing that spelling's section.
  Four are stamped with an older renderer: the stored text with and without a leading U+FEFF, each with the two candidate ends of the cut.
  Two more hold the same text with and without the mark, stamped with this build's own renderer, which the conversion's historical comparison skips

  `envoy-dispatch convert-decisions --project DCUT`, run by hand beside a server whose decisions step is held (`DISPATCH_TEST_HOLD_DECISIONS_STEP`), exits 0;
  of the four, exactly one candidate cut matches the Keep without the mark, and the same cut matches it with the mark, so `docs.decisionCuts` reads `pmdoc.RenderingOutline`'s `LineStart`, `Start` and `ContainerEnd` three bytes on;
  the seeding of all six is asserted, and what the conversion does with the two current-renderer seeds is recorded, not asserted, so a reader can compare it with another build's

The last line is the verdict, from [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh):
PASS only for a run that reached its end with every part passed, or FAIL naming the step it stopped at.
The work directory, under `TMPDIR`, holds the binaries and each part's exports and Python modules, and is removed on any exit.

**Negative control.**
Each control applies one throwaway change to the checkout and runs the same command:

- the version read stores this build's rendering of a version when it differs from the stored bytes (`api/core/requestkit/artifacts.go`): `reads` fails at `stored bytes of … unchanged by the reads`

- `pmdoc`'s `markdownOffsets.inMarkdown` and `offsetsBack` in `display_places.go` drop the mark without moving the offsets past it: `reads` fails at a range or snippet assertion

- `searchSnippet` reads its cut without `pieceSpelled`: `snippets` fails

- `pmdoc.RenderingOutline` sets the outline's mark offset to 0: `decision-cuts` fails at `with a stored version that starts with U+FEFF, the same cut … matches the Keep`

A checkout of a commit that does not drop the mark fails `first-lines` at its one-mark case, whose subject reads `\ufeff`.
