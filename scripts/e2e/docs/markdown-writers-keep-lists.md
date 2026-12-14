# markdown-writers-keep-lists.sh

`markdown-writers-keep-lists.sh` builds Dispatch and runs one browser spec against a disposable local stack.
It runs the `chromium`, `firefox` and `webkit` projects together, with one worker and zero retries.
The default spec is `packages/dispatch/e2e/markdown-writers-keep-lists.e2e.ts`.
The existing projects select Firefox and WebKit rows by the spec's `@firefox` and `@webkit` tags.
The driver does not add tags, change assertions or broaden those projects' selection.

Two deletion rows start from the corpus fixtures `task-words-then-a-paragraph` and `task-words-then-a-paragraph-checked`.
Each seed holds a task with `Gone`, unchecked in the first and checked in the second, then a second paragraph holding `After`.
Each row selects `Gone` with four Shift+ArrowRight presses and deletes it with Backspace on both surfaces.
Task paragraphs share a visual line, so Shift+End would select `After` too.
These rows have no engine or `@pr` tag, so only Chromium selects them.

Before the save, the editor keeps the task box as seeded, an empty first paragraph and `After`.
The stored Markdown and both readers' readings must keep that same task.
Go writes `- [ ] []()\n\n  After\n` or `- [x] []()\n\n  After\n`.
The editor's `getMarkdown` writes the same form after `*`, such as `* [ ] []()\n\n  After\n`.
The description reload reads that Markdown, and the spec reload loads the room's tree.
Both must show the task with its seeded checked state, its empty first paragraph and `After`.

The box control `6723d4fc90f2b30537a125fee53339c3fe3d553c` runs these deletion rows before the writers keep the box, and each must fail on the lost box.
At the earlier deletion control `8d26bf9c73068d797d594ec9899c0e6901d83fb9`, the writers lose the empty first paragraph, so the unchanged deletion row failed at the description reload.
The earlier control `497e31d84cba23496552152d7d30d45b53b01400` still runs every old row, including both task-typing rows in each of Chromium, Firefox and WebKit.

## Commands

Run from the checkout that contains the driver:

```sh
TMPDIR=/path/to/scratch \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bash scripts/e2e/markdown-writers-keep-lists.sh \
    --output-dir /path/to/evidence/head
```

`/path/to/scratch` must already be a writable absolute directory.
The output directory must be new, and its parent must already exist.
Without `--output-dir`, the driver creates an evidence directory under `TMPDIR` and prints its path.

For a negative control, build another checkout's application while retaining this checkout's spec, configuration and dependencies:

```sh
TMPDIR=/path/to/scratch \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bash /path/to/checks/scripts/e2e/markdown-writers-keep-lists.sh \
    --app-root /path/to/main \
    --output-dir /path/to/evidence/main-control
```

The driver does not fetch or select a revision.
The caller prepares `/path/to/main` at the revision the control needs.
A control's failure remains a nonzero exit, not a successful driver result.
Its JSON report records each selected engine's results without assuming that every engine must fail.

To run a tester's probe file under the script checkout's `packages/dispatch/e2e` directory:

```sh
TMPDIR=/path/to/scratch \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  bash /path/to/checks/scripts/e2e/markdown-writers-keep-lists.sh \
    --spec e2e/probe.e2e.ts \
    --output-dir /path/to/evidence/probe
```

`--spec` takes one existing `*.e2e.ts` file, not a directory, pattern or file list.
Relative paths start at the script checkout's `packages/dispatch`, even with `--app-root`.
An absolute path must also resolve inside that checkout's `packages/dispatch/e2e` directory.
Symlinks that resolve outside that directory are refused.
The driver escapes and anchors the resolved full path because Playwright interprets positional file arguments as regular expressions.
A similarly named spec cannot match that argument.
The three projects still decide which rows of a probe they select.

`bash scripts/e2e/markdown-writers-keep-lists.sh --help` prints the options without installing dependencies, building or starting a server.
The driver takes no additional Playwright arguments.

## Prerequisites and environment

Run as a non-root user with a passwd entry.
The checkout, scratch directory, output parent and explicit caches must be writable by that user.
The driver refuses root and never changes users or escalates privileges.

These tools must already be on `PATH`: Bash, Bun, `bunx`, Node, Go, Python 3, OpenSSL, `psql`, `tee`, `mktemp` and `id`.
Use Bash 4 or later and Python 3.9 or later.
Use the repository's Bun and Go versions and a Node version supported by its locked Playwright.
Browser runtime libraries must already be installed.
The driver runs no OS package installer and no `playwright install-deps` command.
A standalone run also needs registry and module access for dependencies that its caches lack.

Set exactly one existing harness provider:

- `DISPATCH_E2E_PG_BIN` names a PostgreSQL installation's directory containing executable `initdb` and `pg_ctl`.
  PostgreSQL must have the extensions that Dispatch requires, including `vector`.
  `psql` must also be on `PATH`.

- `DISPATCH_E2E_PG_IMAGE` names the PostgreSQL image for the existing harness's Docker provider.
  This route needs a local Linux Docker engine that shares the host filesystem, not a VM-backed engine.
  The harness owns its container limits, Unix socket, database creation and removal.

The repository's browser image supplies browser libraries, PostgreSQL 18 and its extensions.
Its source of truth is the `built: .github/docker/browser.Dockerfile` row in `.github/ci-images.yaml` and that Dockerfile.
Run that image as its non-root `pwuser`, uid 1001.
The caller supplies the repository's Go and Bun toolchains on `PATH`.
The image sets `PLAYWRIGHT_BROWSERS_PATH=/ms-playwright` for its installed Chromium, Firefox and WebKit.
The driver preserves that directory and does not download browsers when the variable is set.

A caller can set another nonempty `PLAYWRIGHT_BROWSERS_PATH` for browsers matching the script checkout's locked Playwright.
Relative browser paths resolve from the invoking directory.
Playwright's special value `0` retains its package-local meaning.
An empty value is refused.
When the variable is absent, the driver runs `bunx playwright install chromium firefox webkit` into its own scratch directory.
That command downloads browsers only, not host libraries.

The driver refuses these inherited inputs before any install, build or server start:

- `DATABASE_URL`, `PLAYWRIGHT_BASE_URL` and `PLAYWRIGHT_DATABASE_URL`, even when set to empty strings.
  There is no production, staging, deployed-server or supplied-database mode.

- Every `DISPATCH_E2E_*` variable except `DISPATCH_E2E_PG_BIN` and `DISPATCH_E2E_PG_IMAGE`.
  This includes server reuse, stack manifests, server paths, multiprocess builds, bus, stub, sign-in, broker and file-store overrides.
  Use `--app-root` to choose the application build instead of inherited server paths.

- `FAKE_*_PORT` and `PLAIN_HTTP_PORT`.
  The harness chooses and holds its own local ports.

- `DISPATCH_REWRITE_DEFINE_MODEL_*`, `DISPATCH_TEST_*`, `DISPATCH_SERVED_ORIGINS`, `DISPATCH_FORMER_ORIGINS` and `DISPATCH_PARENT_STATUS_RULE`.
  The check uses the harness's model, origin and test settings, not a caller's server settings.

- `PLAYWRIGHT_JSON_OUTPUT_*`.
  `--output-dir` owns the JSON report's location.

Unset a refused variable instead of setting it to a neutral-looking value.
The server's existing `run-server.sh` also removes inherited Dispatch, Envoy and NATS service settings before it executes Dispatch.
No database URL or credential is printed by the driver's input summary.

Explicit `BUN_INSTALL_CACHE_DIR`, `GOCACHE`, `GOMODCACHE`, `XDG_CACHE_HOME` and `npm_config_cache` directories remain caller-owned.
Relative cache paths resolve from the invoking directory.
Without those inputs, their caches stay under the driver's scratch directory, never the default home caches.
The driver appends `-modcacherw` to any inherited `GOFLAGS` before its Go commands.
Go then writes downloaded modules as writable directories, so a non-root run can remove its own module cache.
Temporary binaries and tool scratch stay there too.
Use a short `TMPDIR`: the existing harness refuses PostgreSQL Unix socket paths that exceed the platform limit.

## Build and harness ownership

The driver uses the following sequence:

1. Validate the options, environment, provider, checkouts and single spec file.
   These checks start no service.

2. Run `bun install --frozen-lockfile` at the script checkout's root.
   With a different `--app-root`, install that checkout's frozen dependencies too.

3. Run `bun run build:contracts` in the script checkout's `packages/dispatch`.
   This builds Dispatch's contracts before Node loads the Playwright configuration or spec.
   With a different application checkout, run that same package script there too.

4. Run `bun run build:web` in the application checkout's `packages/dispatch`.
   Run `go build -o <scratch>/bin/envoy-dispatch ./cmd/dispatch` in its `packages/envoy`.

5. Download the three matching browsers only when `PLAYWRIGHT_BROWSERS_PATH` was absent.

6. Run the script checkout's `bunx playwright test` with its existing `e2e/playwright.config.ts` and the exact spec filter.
   Set `DISPATCH_E2E_SERVER_BIN` to the temporary application binary.
   Set `DISPATCH_E2E_SERVER_WEB_DIST` to the application checkout's `packages/dispatch/web/dist`.

The two source checkouts keep their installed dependencies and generated contracts.
The application checkout also keeps its built `web/dist`.
The driver does not restore or delete those checkout outputs.
Use separate checkouts for checks that must build different revisions concurrently.

`packages/dispatch/e2e/global-setup.ts` starts the stack through `harness-pool.ts` and `harness-start.ts`.
The harness owns PostgreSQL, its database, fake listeners, held ports, server startup and process teardown.
The driver starts no separate PostgreSQL and creates no separate database lifecycle.
`global-teardown.ts` stops the stack after the run.
The existing harness also handles interrupted startup and signal cleanup.
The driver does not replace those hooks or reuse another server.
See `packages/dispatch/e2e/README.md` for their lifecycle and signal rules.

## Evidence and exit status

The evidence directory is retained on success and failure:

- `inputs.txt` records the script checkout, application checkout, resolved spec, browser directory, project selection and scratch path.

- `install-script.log`, optional `install-app.log`, `contracts-script.log`, optional `contracts-app.log`, `web.log` and `server.log` record completed or failed build stages.
  `browsers.log` exists when the driver attempted a browser download.

- `playwright.log` records the browser runner and the one-stack harness's output.
  The harness sends a one-stack run's server logs to that stream instead of a separate stack log directory.

- `report.json` is Playwright's JSON report, including each test's project, attempts, errors and attachments.
  `test-results/` holds the configured failure traces, screenshots and spec attachments.
  A failure before reporter startup can leave either output absent or incomplete.

- `exit-code` records the final status once the driver's exit handler runs.
  A forced kill can prevent that handler and leave no status file or final verdict.

The browser command uses `line`, `json` and the repository's `failure-reporter.ts` reporters.
The last reporter preserves the existing harness's success/failure cleanup decision.
The driver returns the install, build or Playwright failure status unchanged.
If a command succeeds but its log writer fails, the writer's status fails the driver.
A refusal returns 2 before services start.
`--help` returns 0 without running the check.
A completed successful check returns 0 and ends with `markdown writers keep lists e2e: PASS` followed by its duration and evidence path.

The driver's `EXIT` handler uses `scripts/e2e/lib/run-verdict.sh`.
Only `run_end`, immediately after the final browser check, allows a PASS verdict.
A signal-ended run cannot become PASS because the last completed command returned 0.
Signal statuses remain nonzero, and an early zero exit without the end mark becomes 1.

On success, the driver removes its own scratch directory, including its temporary binary, default caches, writable module downloads and downloaded browsers.
On failure, it retains that directory and prints its path beside the evidence path.
The harness remains responsible for stopping its services and removing database data on either outcome.
After inspecting a failure, remove only the exact printed scratch and evidence directories when their processes have stopped.
A forced kill can bypass cleanup, so inspect the harness's logs before removing its remaining scratch.
Caller-owned caches and browser installations are never removed.
