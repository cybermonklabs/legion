# dispatch-html-first-line.sh

- `dispatch-html-first-line.sh`

  builds the Dispatch commit it is given and runs the real-save rows of `packages/dispatch/e2e/html-first-line.e2e.ts` against that build in Chromium.
  Each row saves first-line inline HTML from the document editor or the priority-description editor through the page's own path, then reads the stored text, the durable state and a fresh reload.
  Before the merge, a run at the head proves the guard, and a run at `main` is its negative control.
  After the merge, `c-q` runs it at the exact commit production serves, on an isolated build.
  Production stays read only: the run builds its own server and web app, and the browser harness starts its own PostgreSQL.

```sh
bash scripts/e2e/dispatch-html-first-line.sh --dispatch-commit <commit>
# → each row's verdict, fixture key, phase, stored bytes and reloaded tree, then
#   "dispatch html first line e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Run it in a build Job, in a container of the CI browser image that `.github/workflows/dispatch-browser.yaml` pins for its `shard` job (`.github/docker/browser.Dockerfile`).
Run it from a clone of this repository that holds the driver.
The clone needs the history from the build helper's oldest release, `legion-envoy-v30.11.0`, to the commit it builds, and that tag: the helper refuses a commit that is not an ancestor of `HEAD` and a clone without the tag.
A blobless clone (`--filter=blob:none`) with `git fetch --tags` is enough.
A clone made with `--depth 1` is not.

Needs:

- a user other than root, since the browser harness runs `initdb`

- `go`, `bun` at the version `.bun-version` pins, `node`, `jq`, `git`, `tar`, `setsid` and `sha256sum` on `PATH`.
  `go` and `bun` must be binaries that run without the caller's `HOME`, not shims

- PostgreSQL 18 in `/usr/lib/postgresql/18/bin`, which the CI browser image holds

- the network to GitHub, for the blobs of a blobless clone, and to the Go and npm registries

- room under `TMPDIR` for the build helper's own install and build.
  The driver sets no time bound on a step, so bound the run with the Job's deadline

Each item below names an input and its default, then what it means.

- `--dispatch-commit` — required

  the commit to build, as 40 lowercase hexadecimal characters.
  It must be `HEAD` or an ancestor of `HEAD`.

- `DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR` — a fresh directory under `TMPDIR`

  where the run keeps its evidence, whatever the run did: `logs/<step>.log`, `wanted-titles.json`, `playwright/list.json`, `playwright/run.json`, `playwright/output/` (each row's attachments), `results.json` (each row's verdict, fixture key, phase and attachment paths) and `summary.txt`.
  A directory given here must be empty.

## What it builds and runs

`packages/envoy/scripts/build-dispatch-build.sh --commit <commit>` builds the server, `envoy-dispatch`, and its web app from `git archive` of the commit, in a work directory the run removes at its end.
The run checks that the build's `COMMIT` names the commit, and prints the SHA-256 of `envoy-dispatch`.
The rows come from the driver's own checkout, not from the built commit, so one driver holds every build to the same rows.
The run installs that checkout's packages, builds the contracts' `dist/`, and reads the wanted row titles from `PRODUCTION_TITLES` in `packages/dispatch/e2e/html-first-line-fixtures.ts`.

Every step runs with a `HOME` of the run's own and without the caller's variables, but `PATH`, the locale, `TMPDIR`, `TZ`, the shell's own, the Go toolchain and proxy settings, the HTTP proxies and the certificate paths.
So no step reads `DATABASE_URL`, a `DISPATCH_*`, `ENVOY_*` or `PG*` setting, or a credential.
The Go, Bun and Playwright caches are the caller's, named by path.

Both Playwright steps run in `packages/dispatch` with `DISPATCH_E2E_SERVER_BIN`, `DISPATCH_E2E_SERVER_WEB_DIST` and `DISPATCH_E2E_PG_BIN` naming the build and PostgreSQL 18:

```sh
node <@playwright/test/cli> test --config e2e/playwright.config.ts --project=chromium \
  --workers=1 --retries=0 --grep 'through (Enter, )?the stored text and a reload$' \
  e2e/html-first-line.e2e.ts
```

The `list` step must select exactly the wanted titles, each once, in the `chromium` project: two rows of case 32304's Enter and two rows for each of the eleven guarded original trees, one on each surface.

## What a row does

Each row seeds the corpus file `inline-html-split-in-a-list-item`, as an issue's spec or a priority's description, and records the client and server builds (`builds`).
An Enter row checks that the editor holds that file and that the caret stands after `Ctrl` and before the node `</kbd>` (line 1, column 17), then presses a trusted Enter.
A tree row loads its authored tree through the drawn editor's own import (`setDocumentJSON`).
Each row annotates its fixture's original key (`html-first-line-key`) and each phase it enters (`html-first-line`):

- `after Enter` (Enter rows)

  the live tree is case 32304's post-Enter tree, and `Bravo` is the one list item under the `</kbd>` item

- `stored read`

  the save goes through the page's own path: the document's room sync, or the description's blur.
  The stored text changes, and every native reading of it, and of a description's submitted text, is the authored tree: the headless engine's parse, Go's strict write reader, whose tree an upload of the text stores and the run decodes from that upload's `doc_updates`, and Go's display reading.
  The durable state then holds the tree the editor held before the save: the room's `doc_updates` decoded with the editor's own Yjs, or the description in its `priority_nodes` row, which the headless engine reads as the authored tree.
  A description's database text is the stored text, and its last request sent the editor's `getMarkdown()`

- `after reload`

  a fresh reload draws the editor, with `Bravo` under the same item where the tree has one, and the reloaded tree is the tree the editor held, once settled, before the save

- `second save` (description rows)

  Dispatch's reader takes the stored description whole (`description_tree_exact`) and the reloaded editor is editable.
  A `!` typed at its end is then saved and the page reloaded.
  The native readings, the durable row and the reloaded editor must each be the committed authored tree with that `!` at the end of its last text.
  The live editor's own tree after the typed edit carries the label and type it derives for each item of an ordered list, which no reader of the stored text and no reloaded editor gives it, so the row keeps that tree beside the reloaded one (`edited-live-against-reloaded`) and asserts nothing on it

- `stored bytes`

  the stored text is the committed writer's bytes: Go's for a document, the live editor's for a description

Each comparison removes block ids and attributes at their declared schema defaults, and keeps every other attribute, text, mark, child, order and depth.
The rows keep every input, live, submitted, stored, durable and reloaded value as attachments, with Go's strict outcome and display tree and the position of each HTML value in the stored text.

## How it reads a row

The run reads each row from Playwright's JSON report:

- a pass is a passed row that entered every phase of its kind, in order, and kept every attachment of its kind

- a failed assertion is a failed row that kept `builds`, `input-tree` and `input-bytes`, and whose error's first line is the message of an assertion of the phase it entered last

- every other row gives no result: a failure in its setup, a timeout, an error that names no assertion of its phase, a pass that lacks a phase or an attachment, or a row the report does not hold exactly once

The report must hold no error outside the rows and exactly the wanted rows.

## How it fails

- exit 0: every row passed.
  The last line is `dispatch html first line e2e: PASS in <n>s (evidence: <dir>)`

- exit 1: every row that did not pass failed a named assertion.
  The run prints whether every failure was at `stored read` or `after reload`

- exit 2: the run gives no result: an argument, a prerequisite, a step, the selection or a row that is not one of the results above

An INT, a TERM or a HUP sends the running step's process group one TERM, waits up to 120 seconds, KILLs what still runs, and exits 130, 143 or 129.
Each step runs in a session of its own (`setsid`), so a Ctrl-C at the terminal reaches the driver alone.
Every last line comes through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh), so a run that did not reach its end never reads as a pass.

## The negative control

Run the same driver, from a checkout that holds it, with a commit that holds no guard as `--dispatch-commit`: before the merge, the tip of `main` the change merges into.
The run must exit 1 with every failing row at `stored read` or `after reload`: the save is refused, the stored text reads back without `Bravo` as a list item or without the authored HTML node, or the reload draws another tree.
A failure at `after Enter`, `second save` or `stored bytes` alone, and an exit 2, is no negative control.

## In CI

No CI job runs it: its input is a commit only its caller can name.
[`.github/e2e-scripts.json`](../../../.github/e2e-scripts.json) lists it among the scripts that no GitHub-hosted runner runs.
The full lane of `.github/workflows/dispatch-browser.yaml` runs the same rows against a build of the tree it tests.
