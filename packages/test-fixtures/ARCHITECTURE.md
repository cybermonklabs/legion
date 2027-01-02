# Test fixtures architecture

`@legion/test-fixtures` is a private workspace package of the helpers the Bun tests of the other TypeScript packages share.
`bun test` runs every file of a package in one process, so what one file leaves behind is what the next file reads; these helpers are how a test waits, makes scratch state and leaves nothing behind.
This package has no `AGENTS.md`.

## Parts

- Waits: the one wait of the Bun tests, the deadline every wait ends by, the row-deadline preload that sets it, and the waits for a row on Bun's fake clock.

- Scratch state: temporary directories, a test's own PostgreSQL database, environment restores, ports, sockets and the host programs a test runs.

- Go commands: the runs of go that a test or test helper starts, with go's standard error reaching the test's output as go writes it, its standard output kept apart as the caller's data, and a failure that names the command and carries both streams; the asynchronous run also works under Node, for the Dispatch e2e harness that Playwright loads.
  A synchronous run can be `quiet`, for a caller whose own standard error is part of what it answers: go's standard error then reaches only the run's answer and its failure, so a download that stalls shows nothing until go exits.

- Test calls: the header that marks a request to Dispatch as one that a test wrote itself, without which the build for tests refuses an ended route as production does (`packages/envoy/internal/dispatch/testcall`).

- `sleep-rule/` contains the Biome plugin that detects real-clock sleeps in TypeScript tests and the per-package Bazel checks that run it.

Its `package.json`'s `exports` lists the modules a test of another package may import.

## Invariants

- A test waits for a fact through the shared wait, or the fake-clock wait on Bun's fake clock, and gives it no duration.
  Each wait ends at its row's deadline, which the command's one guard and the row-deadline preload set, or at the end of the target's budget (`LEGION_DEADLINE_END`) where that comes first, so the wait's own failure, naming what it waited for, prints before Bun's timeout ends the row, and before the TERM ends the target where the end comes before it and no probe blocks the process past it (the wait runs its probe before it arms its timer).
  Both moments are read on one clock, `/proc/uptime`, whose offset to the epoch is taken once, from `performance.now()` as the module loads (if it loads under a fake clock, at its first reading: from `performance.now()` again if real timers are back by then, else from the wall clock of a separate realm), so neither Bun's fake clock nor a later step of the wall clock moves it, except under gVisor, whose `/proc/uptime` follows the wall clock; where there is no `/proc`, they are read on `performance.now()` under real timers and on that realm's wall clock under fake ones, which a step does move.

- A test that writes to PostgreSQL makes a database of its own, never using the one the environment names: that is the server's shared database, which other test binaries, files and pod roles write too.

- Apart from the preloads, no module here registers a test hook in its module body; a helper that needs hooks registers them where the test calls it.
  Bun evaluates an imported module once per process, so a hook in a module body would take the scope of whichever file imported it first.

- The fixture helpers import only their own modules, `node:`, `bun:` and `bun`, and depend on no workspace package.
  The checks in `sleep-rule/` also load `typescript`.
  Each other TypeScript package directly under `packages/` depends on it as a devDependency, so an import of one of them here would make a dependency cycle.

- No shipped code imports it: it is private, and no package lists it among its runtime dependencies.

## Build and deploy

It is not built or released; other packages' test commands load it from the workspace.
`bun run typecheck` checks this package.
Tests that use its fixtures run in their own packages.
Packages that have TypeScript tests run the sleep rule as `sleep_rule`.
The `//packages/test-fixtures/sleep-rule:policy` target checks that the allowlist does not grow.

## Where to start

- `src/wait.ts`: the one wait of the Bun tests.

## Component notes

- `.dispatch/architecture/test-fixtures.md` at the repository root: the Bun tests' shared helpers.
