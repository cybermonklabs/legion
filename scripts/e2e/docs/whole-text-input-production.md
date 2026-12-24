# whole-text-input-production.sh

- `whole-text-input-production.sh`

  Runs two existing document-editor browser rows at the commit production reports, without sending any request to production.
  One row inserts all nine word shapes as one text into a document in its own local database.
  The other composes and commits the seven shapes whose text holds no line break.
  The script builds the client and uses the Dispatch browser suite's existing server and Postgres setup.

```sh
TMPDIR=<absolute writable scratch directory> \
  DISPATCH_E2E_PG_BIN=<absolute Postgres bin directory> \
  bash scripts/e2e/whole-text-input-production.sh <full production commit SHA>
```

## Read production first

After the release serves production, use the session's own GET access to read production's `/healthz`.
The production origin and the session's access are inputs to that read, not defaults in this repository.
Record the response, its time and where the GET ran.
Do not use another session's credential, start a probe account or write a production document.

Record both the pull request's merge commit and the commit `/healthz` reports.
Confirm that the reported commit contains the merge before treating the local result as production evidence.
If `/healthz` abbreviates its commit, resolve the full SHA from that release's source metadata.
A release without the merge is not a pass.
The driver does not read `/healthz` or check ancestry: its shallow checkout contains only the requested commit.

Use `scripts/e2e/whole-text-input-production.sh` from that exact production commit for the command above.
The driver compares its running file with the copy in the fetched commit and refuses a different revision.
An unmerged driver copied from an evidence attachment is not sufficient.

## Inputs and prerequisites

- The one argument is a full 40-character commit SHA of `cybermonklabs/legion`, not a branch or tag.
  The public GitHub repository must serve it.
  The script fetches that commit with `--depth=1 --no-tags` into a fresh directory under `TMPDIR`.
  It checks out detached, verifies `HEAD`, and prints the commit, driver path and local checkout path.
  It never fetches into or changes the caller's checkout.
  Before its first Git command it unsets any inherited `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY` and `GIT_ALTERNATE_OBJECT_DIRECTORIES`, which `git -C` does not override.

- `TMPDIR` must be an existing absolute writable directory with room for the checkout, dependencies, builds and reports.
  Use a machine or a build Job with resources for a client build, a Go build, Chromium and Postgres.
  The driver must not run in a shared issue pod.

- `DISPATCH_E2E_PG_BIN` must name an absolute local Postgres installation directory containing executable `initdb`, `pg_ctl` and `postgres`.
  Postgres needs the `vector` extension, and the caller must not be root because `initdb` refuses root.
  `psql` must be on `PATH`.
  The suite's Postgres provider creates, migrates and removes a database cluster of this run's own.
  This driver does not accept a caller's `DATABASE_URL` or a Docker image as its database source.

- Install Bash, Git, Bun, `bunx`, Node, Go, Python 3, OpenSSL, `flock` and standard coreutils, including `cmp` and `tee`.
  Bun must match `.bun-version` at the requested commit.
  Go must support `packages/envoy/go.mod` at that commit, with its toolchain available locally or downloadable.
  The run needs network access for the public Git fetch, frozen Bun dependencies and uncached Go modules.

- Install the requested commit's Playwright Chromium and its operating-system libraries before the run.
  In a dependency-installed checkout of that commit, `cd packages/dispatch && bun run e2e:install` downloads all three engines.
  `bunx playwright install chromium` there downloads only the engine this driver uses.
  Install Chromium's system libraries through the operating system, or use the repository's browser image.
  An optional `PLAYWRIGHT_BROWSERS_PATH` must be absolute and point to that downloaded browser cache.
  The driver does not install browsers or system libraries.
  The suite's existing preflight refuses a missing browser before starting a harness or Postgres, naming `bun run e2e:install`.

The script removes inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `FAKE_*`, `PLAYWRIGHT_*` and Postgres settings from its environment.
It also removes the harness's plain-HTTP and broker port overrides and its timing-report setting.
It restores only the explicitly supplied Postgres installation and optional browser cache from those namespaces.
Thus an inherited deployed URL, reused stack, prebuilt server, file-store bucket or database cannot redirect the run.
It keeps the caller's normal toolchain and package-cache settings.

## The rows

The script runs only `packages/dispatch/e2e/whole-text-input.e2e.ts`, with `--project=chromium --workers=1 --retries=0`.
Its `-g` pattern escapes and joins these literal titles, anchored at the title's end:

1. `words put in as one inserted text in the outer item of - - Bravo keep every character @firefox @webkit`

2. `words with no line break an input method composes in the outer item of - - Bravo keep every character`

These are the smallest row selection that covers both input methods without testing a composition whose text holds a line break.
The inserted-text row groups all nine shapes, so selecting it also exercises the other shapes it contains.
The shapes are `Zed`, ` Zed`, `Zed `, `Zed\nMore`, `\nZed`, `- Zed`, `1. Zed`, `**Zed**` and `*Zed`, where `\n` denotes a line break.
The composition row omits `Zed\nMore` and `\nZed`.
In particular, `**Zed**` exercises the strong input rule, and `- Zed` exercises an input that must retain its characters without becoming a list.
The outer item of `- - Bravo` is the place where losing `Zed` would leave `* * Bravo`.
The Firefox and WebKit tags belong to the inserted-text title but do not select those projects in this run.

The first row uses `page.keyboard.insertText` once per shape.
The second sets each composition once to its complete text with `Input.imeSetComposition`, then commits with `Input.insertText`.
It does not select the separate row that grows each composition character by character.
Both selected rows call `expectSaved`, which creates the `CORE` project and a fresh issue with its own spec document.
Each document has one copy of the outer-item seed for each shape, headed `Case 1.` through `Case 9.` for inserted text and through `Case 7.` for compositions.
The suite resets its isolated database before each row.
These seeds are documents of the tester's own local run, not production documents.

## Build, run and failure

The driver installs the fetched commit's dependencies with `bun install --frozen-lockfile --ignore-scripts`.
From `packages/dispatch`, it runs `bun run build:contracts`, then `bun --bun run build:web`, then `bunx playwright test --config e2e/playwright.config.ts` with the row selection below.
The explicit `--bun` builds even an older package script's dashboard on Bun, while Playwright keeps its Node runtime.
Playwright's existing `globalSetup` starts the real Go Dispatch, the local fakes and the isolated Postgres.
Its `globalTeardown` stops the stacks after the run, including a normal interrupted run.
See `packages/dispatch/e2e/README.md`, "End-to-end tests", for that lifecycle and the two Postgres providers.
This driver uses the binaries provider rather than creating a second harness.

Missing commands, invalid inputs, a missing driver at the commit or a different driver revision produce a message and exit 2.
The existing harness reports missing browser libraries, pgvector or other startup failures through Playwright.
An install or build failure exits non-zero.
A Playwright failure keeps its non-zero status even though its output also goes through `tee`.
A `tee` failure, which leaves `playwright.log` incomplete, fails the run with `tee`'s status even when Playwright passed.
After Playwright ends, the driver reads its JSON report and requires exactly the two literal titles in Chromium, each passed on one attempt.
A missing report, zero rows, a skipped row, a changed title or an incomplete run fails rather than becoming a pass.
The script's cleanup trap removes only the exact checkout directory it created, on success or failure.
It preserves and prints the evidence directory under `TMPDIR`.

## Record the run

Keep the printed evidence directory after the command ends.
It contains:

- `commit.txt`: the fetched commit, the driver's repository path and the temporary checkout path.

- `titles.txt`: the exact selected row titles.

- `playwright.log`: the build and browser command's output, including the single stack's server output.

- `report.json`: Playwright's row results and each row's attachments.
  An attachment a row made from a file names that file in its `path`.
  An attachment a row made from its text, as each `markdown <place>.json` is, has no `path` and no file of its own: its `body` holds that text, base64-encoded.

- `test-results/`: the files Playwright writes for a row, such as failure traces when it writes them; no saved-Markdown JSON is among them.

Each saved-Markdown JSON holds `before`, `after` and `shapes`.
The `Case <n>.` sections in `before` and `after` correspond to the same index in `shapes`.
Copy the saved Markdown before and after each input case into the check result, not merely a pass count.
Include `**Zed**` and the second shape explicitly, and retain the full attachments for all nine inserted-text shapes and all seven composition shapes.
Each saved-Markdown JSON exists only in `report.json`, as the base64 `body` of the row's `markdown outer.json` attachment, so keep `report.json`.
After each row's result line, the driver prints `Saved Markdown attachment: markdown outer.json` and that JSON decoded, on its own output rather than in `playwright.log`.

The result records both commits, the driver's path at the production commit, the exact command and exit status.
It also records where the production GET, dependency installation, client build, local Dispatch and browser rows ran.
A completed local run alone does not prove that production contains the merge: keep the GET and ancestry evidence beside it.
The driver joins `.github/e2e-scripts.json` under `elsewhere` because the tester must choose the production commit and provide Postgres and browser prerequisites.
It adds no scheduled CI job.
