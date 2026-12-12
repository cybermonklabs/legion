# dispatch-html-first-line.sh

- `dispatch-html-first-line.sh`

  repeats `c-html-enter`'s key sequence against a local build of the Dispatch commit it is given:
  Enter before the inline HTML node `</kbd>` in a list item, in a document and in a priority's description, then the stored text and a reload.
  An after-merge check (`c-html-production`) runs it from a checkout of the commit production serves, with that commit as its input.
  A run with a commit from before the fix is its negative control.
  It builds the commit with `packages/envoy/scripts/build-dispatch-build.sh`, runs two rows of `packages/dispatch/e2e/html-first-line.e2e.ts` from its own checkout in Chromium against that build, and exits 0 only when both rows pass

```sh
bash scripts/e2e/dispatch-html-first-line.sh --dispatch-commit <commit>
# → the selected rows, each row's result, its stored text and its reloaded tree, then
#   "dispatch html first line e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Run it in a build Job, in a container of the CI browser image: the image `.github/workflows/dispatch-browser.yaml` pins for its `shard` job, built from `.github/docker/browser.Dockerfile`.
That image holds Node, PostgreSQL 18 in `/usr/lib/postgresql/18/bin`, Playwright's Chromium under `PLAYWRIGHT_BROWSERS_PATH` and `jq`, and no Go and no Bun.
Run it from a clone of this repository at a commit that holds the driver.
The clone needs the history of the commit it builds, since the build helper takes that commit with `git archive` and refuses one that is not an ancestor of `HEAD`.
A clone made with `--filter=blob:none` is enough, and a `--depth 1` clone is not.
The clone also needs the release tags (`git fetch --tags`): the build helper refuses a clone without the tag of the oldest release it builds, which its `release_floor` names.

Needs:

- a user other than root, such as the image's `pwuser`:
  `initdb` refuses root, and the browser harness runs it

- `go` on `PATH`, a binary and not a shim that reads the caller's `HOME`.
  The build helper builds with `GOTOOLCHAIN=auto`.
  The browser harness runs `go run ./internal/dispatch/store/cmd/connections` in this checkout's `packages/envoy` for the connection limit of its PostgreSQL

- `bun` on `PATH`, a binary too, at the version that this checkout's `.bun-version` pins

- `node`, `jq`, `git`, `tar`, `setsid` and `sha256sum` on `PATH`

- the network to GitHub, from which a blobless clone takes the files of a commit when it needs them, and to the Go and npm registries

- room under `TMPDIR` for the build helper's own install of this repository's packages in its archive of the commit, beside this checkout's install and the Go caches.
  Keep `TMPDIR` short: the browser harness puts its PostgreSQL socket under it.
  The driver sets no time bound on a step, so bound the run with the Job's deadline

Each item below names an input and its default, then what it means.

- `--dispatch-commit` — required

  the commit to build, by its 40 lowercase hex characters:
  the commit production serves for the after-merge check, or a commit from before the fix for the negative control.
  It must be `HEAD` or an ancestor of `HEAD`.

- `DISPATCH_HTML_FIRST_LINE_EVIDENCE_DIR` — a fresh directory under `TMPDIR`

  where the run keeps its evidence, printed at its start and in its last line, whatever the run did:
  `logs/<step>.log` (each step's whole output), `playwright/list.json` and `playwright/run.json` (Playwright's JSON reports of the list and of the run), `playwright/output/` (each row's attachments, and the trace of a row that failed) and `summary.txt` (what the run printed of the commits and the rows).
  A directory given here must be empty, so the evidence is the run's alone.

## What it builds

`packages/envoy/scripts/build-dispatch-build.sh --commit <commit> --out <work>/build` builds the commit from `git archive` in a work directory of the run's own under `TMPDIR`.
The run uses two parts of that build: the server, `envoy-dispatch`, and its web app, `web/`.
Before it builds anything, the helper refuses a commit that is not `HEAD` or an ancestor of `HEAD`, a commit older than the oldest release it builds, and a clone without that release's tag.
The run then exits 2 with the helper's line.
The run checks that the build's `COMMIT` names the commit it was given, and prints that commit with the SHA-256 of `envoy-dispatch`.

The rows come from the checkout the driver runs from, at its `HEAD` with any edits there, not from the built commit.
So the run installs that checkout's packages (`bun install --frozen-lockfile --ignore-scripts` at its root) and builds the contracts' `dist/` (`bun run build:contracts` in `packages/dispatch`), which Playwright's config imports, as `bun run e2e` does.
Both write only paths that git ignores: `node_modules/` and `packages/contracts/dist/`.

## Everything the run takes is its own

The run sends no request to production, makes no write there, and uses no credential:

- the build and the run's `HOME` are in its work directory, which the run removes at its end, whatever it did.
  The evidence directory stays

- every step runs in the run's own environment.
  The run drops every variable the shell inherited but `PATH`, the locale (`LANG`, `LANGUAGE` and `LC_*`), `TMPDIR`, `TZ`, `TERM`, the shell's own `USER`, `LOGNAME`, `SHELL`, `HOSTNAME`, `PWD`, `OLDPWD` and `SHLVL`, `GOROOT`, `GOTOOLCHAIN`, the Go module proxy settings (`GOPROXY`, `GOSUMDB`, `GONOSUMDB`, `GOPRIVATE`, `GONOPROXY` and `GOINSECURE`), the HTTP proxies (`http_proxy`, `https_proxy` and `no_proxy`, in either case), `SSL_CERT_FILE` and `SSL_CERT_DIR`.
  So no step reads `DATABASE_URL`, a `DISPATCH_*`, `ENVOY_*` or `PG*` setting, or a credential of the caller's.
  `HOME` is a directory of the run's own.
  The Go build and module caches, Bun's package cache and Playwright's browsers are the caller's, named by path, so no step reads a configuration file under the caller's `HOME` (an `.npmrc`, a `.netrc`, a `.gitconfig`).
  Git also reads the checkout with no configuration of the caller's, so the checkout must belong to the user that runs the driver

- the browser harness starts one stack, as it does for one worker:
  a PostgreSQL 18 of its own from `DISPATCH_E2E_PG_BIN`, its fakes of Envoy, GitHub, the secrets broker and the model, and `packages/dispatch/e2e/run-server.sh`, on loopback ports it picks.
  `run-server.sh` serves the build's `envoy-dispatch` (`DISPATCH_E2E_SERVER_BIN`) and its web app (`DISPATCH_E2E_SERVER_WEB_DIST`), both by absolute path

## What it runs

Both Playwright steps run from `packages/dispatch` with the build's three settings above, as:

```sh
node <cli> test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
  --grep '<grep>' e2e/html-first-line.e2e.ts
```

`<cli>` is the `@playwright/test/cli` that `node -p 'require.resolve("@playwright/test/cli")'` finds there after the install.
The CLI runs under `node` and not `bunx`, which forwards each TERM it gets to its child.
`<grep>` has no `^`, since Playwright matches it against the project, the file, the titles and the tags, joined by spaces:

```text
a (document|priority description) keeps Bravo under the </kbd> item through Enter, the stored text and a reload$
```

The `list` step adds `--list --reporter=list,json`.
The run exits 2 unless the list selects exactly these two rows, each once, in the `chromium` project:

- `a document keeps Bravo under the </kbd> item through Enter, the stored text and a reload`

- `a priority description keeps Bravo under the </kbd> item through Enter, the stored text and a reload`

The `run` step adds `--reporter=list,json`, and `--output` in the evidence directory.
Each row seeds the corpus file `inline-html-split-in-a-list-item`.
It checks that the editor holds that file and that the caret is after `Ctrl` and before the HTML node `</kbd>`, then keeps the editor's tree and bytes as `input-tree` and `input-bytes`.
Then the row pushes an annotation of type `html-first-line` as it starts each phase, so the last one names the phase a failure belongs to:

- `after Enter`

  a trusted Enter, after which the editor's tree is the golden's, with four list items and `Bravo` under the `</kbd>` item.
  The row keeps `live-tree` and `live-bytes`

- `stored read`

  the stored text changes, and the headless engine reads it as the tree after Enter.
  The row keeps `stored-bytes` and `stored-tree`.
  The document row stores Go's writing, and the description row stores the live editor's writing

- `Bravo after reload`

  a reload, after which the editor holds `Bravo` under the `</kbd>` item and the tree after Enter.
  The row keeps `reloaded-tree` and `reloaded-bytes`

- `stored bytes`

  the stored text is the golden's bytes.
  The row checks them last, so a build before the fix fails on the reading or on the item, and never on these bytes

## How it reads a row

The run reads each row from Playwright's JSON report, and never from Playwright's exit alone:

- a pass is a row whose status is `passed`, which pushed the four phases in order and kept all eight attachments, with `input-tree` and `input-bytes` before `live-tree`

- a failed assertion is a row whose status is `failed`, which pushed at least `after Enter` and kept `input-tree` and `input-bytes` before `live-tree`.
  The first line of its error must also be the message of an assertion of its last phase, one of these:

  - `after Enter`: `the live tree after Enter is the golden's`, `the list items after Enter` or `Bravo under the </kbd> item after Enter`

  - `stored read`: `the stored spec after Enter`, `the stored description after Enter` or `the engine's reading of the stored text`

  - `Bravo after reload`: `the list items after a reload`, `Bravo under the </kbd> item after a reload` or `the tree after a reload`

  - `stored bytes`: `the stored spec's bytes` or `the stored description's bytes`

- every other row gives no result:

  - a failure with no phase, which is a failure of the row's setup

  - a status of `timedOut`, `interrupted` or `skipped`

  - an error whose first line names no assertion of its phase, such as a request that fails, a page that does not load or an editor with no handle

  - a pass that did not make every check

  - a row that the report does not hold exactly once

The run also gives no result when Playwright's report is missing or is no JSON, or holds an error outside the rows, such as a global setup's or a teardown's.
The same holds for a report with a row other than the two, a Playwright that exits with a failure although both rows passed, and a Playwright that a signal ends.

## How it fails

- exit 0: both rows passed.
  The last line is `dispatch html first line e2e: PASS in <n>s (evidence: <dir>)`

- exit 1: every row that did not pass failed an assertion after its Enter.
  The row's line names the phase, the assertion and what the failure means:

  - at `after Enter`, the editor's own tree after Enter is not the golden's

  - at `stored read`, the stored text does not read back as the tree after Enter

  - at `Bravo after reload`, the reloaded editor does not hold `Bravo` under the `</kbd>` item, or holds another tree

  - at `stored bytes` alone, the tree held through the reload, and only the stored bytes are not the golden's

- exit 2: the run gives no result.
  The causes are an argument that is not a 40-hex commit, a missing tool or PostgreSQL 18, root, a `go` or `bun` that does not run without the caller's `HOME`, a `bun` other than the pinned one, a directory that is no git checkout, or an evidence directory that cannot be made or holds files.
  They are also a step that failed (the build helper's refusals among them), a list that does not select exactly the two rows, and a row or a report that is not one of the results above

A run that an INT, a TERM or a HUP ends exits 130, 143 or 129, and its last line says FAIL.
Each step runs in a session of its own (`setsid`), so a Ctrl-C at the run's terminal reaches the driver alone.
The driver then sends the step's process group one TERM, waits up to 120 seconds for the group to end, and KILLs what still runs.
It reaps the step only after that bounded wait, so a step that ignores TERM cannot hold the driver past the bound.
One TERM is what the browser harness stops its stacks on: a second TERM during that stop makes it stop at once and leave them running.
A step that ends by itself leaves no process of its group running either: the driver waits for the group in the same way before the next step.
Every last line comes through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh), so a run that did not reach its end never reads as a pass.
An exit 1 from anything but the rows' result, such as a command of the driver that failed, becomes exit 2.

## The negative control

Run the same driver, from a checkout that holds the fix and the driver, with a commit of `main` that holds none of the fix as `--dispatch-commit`.
Before the merge, that commit is the tip of `main` that the change merges into.
After the merge, it is the merge's first parent.
The run must exit 1, with each row failing at `stored read` or at `Bravo after reload`: the save of the stored text is refused, or the text reads back with `Bravo` no longer a list item under the `</kbd>` item.
A row that fails at `after Enter` or at `stored bytes` also exits 1, but it is not this control.
An exit 2 is no negative control.

## In CI

No CI job runs it.
Its input is a commit that only its caller can name, the commit production serves or one from before the fix.
[`.github/e2e-scripts.json`](../../../.github/e2e-scripts.json) lists it among the scripts that no GitHub-hosted runner runs, with what it needs.
The pull-request lane of `.github/workflows/dispatch-browser.yaml` does not run these two rows.
Its full lane runs them against a build of the tree it tests, in the merge queue, in the nightly run and on a pull request labelled `lane:dispatch_browser`.
