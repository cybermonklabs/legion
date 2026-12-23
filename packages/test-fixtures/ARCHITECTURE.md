# Test fixtures architecture

`@legion/test-fixtures` is a private workspace package of the helpers the Bun tests of the other TypeScript packages share.
`bun test` runs every file of a package in one process, so what one file leaves behind is what the next file reads; these helpers are how a test waits, makes scratch state and leaves nothing behind.
The rules they serve are in `docs/testing/`; this package has no `AGENTS.md`.

## Parts

- Waits: the one wait of the Bun tests, the deadline every wait ends by, the row-deadline preload that sets it, and the waits for a row on Bun's fake clock.

- Scratch state: temporary directories, a test's own PostgreSQL database, environment restores, ports, sockets and the host programs a test runs.

- Go commands: the runs of go that a test or test helper starts, with go's standard error reaching the test's output as go writes it, its standard output kept apart as the caller's data, and a failure that names the command and carries both streams; the asynchronous run also works under Node, for the Dispatch e2e harness that Playwright loads.

- The sleep rule of the TypeScript tests (`sleep-rule/`, a Bazel package of its own): the Biome plugin that reports a real-clock sleep in a test file, the Bun list of the test files that keep one, and the Bazel tests that run them over each package's test files, which `sleep-rule/sleep_rule.bzl` declares.

Its `package.json`'s `exports` lists the modules a test of another package may import.

## Invariants

- A test waits for a fact through the shared wait, or the fake-clock wait on Bun's fake clock, and gives it no duration.
  Each wait ends at its row's deadline, which the command's one guard and the row-deadline preload set, so the wait's own failure, naming what it waited for, prints before Bun's timeout ends the row.

- A test that writes to PostgreSQL makes a database of its own, never using the one the environment names: that is the server's shared database, which other test binaries, files and pod roles write too.

- Apart from the preloads, no module here registers a test hook in its module body; a helper that needs hooks registers them where the test calls it.
  Bun evaluates an imported module once per process, so a hook in a module body would take the scope of whichever file imported it first.

- This package imports only its own modules, `node:`, `bun:` and `bun`, and depends on no workspace package; the checks of `sleep-rule/`, which no test imports, also load `typescript`.
  Each other TypeScript package directly under `packages/` depends on it as a devDependency, so an import of one of them here would make a dependency cycle.

- No shipped code imports it: it is private, and no package lists it among its runtime dependencies.

## Build and deploy

It is not built or released; other packages' test commands load it from the workspace.
Its own suite is `bun run test`; "A Bun test waits for its fact, and its command sets its one guard" in `docs/testing/` says why the guard sits on the command line.
The sleep rule runs only as Bazel tests: the test `sleep_rule` of each package that holds a TypeScript test file, and `//packages/test-fixtures/sleep-rule:policy`, which compares the list with the change base's, which `LEGION_BASE_SHA` names (`bazel/change_base.bzl`).

## Where to start

- `src/wait.ts`: the one wait of the Bun tests.

- `docs/testing/bun-tests.md`: the rules the scratch-state helpers serve.

## Component notes

- `.dispatch/architecture/test-fixtures.md` at the repository root: the Bun tests' shared helpers.
