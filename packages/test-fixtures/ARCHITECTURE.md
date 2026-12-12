# Test fixtures architecture

`@legion/test-fixtures` is a private workspace package of the helpers that the Bun tests of the other packages share.
Its `package.json`'s `exports` lists the modules a test of another package imports.
The files under `docs/testing/` at the repository root hold the rules these helpers serve, and `docs/testing.md` is their index; this package has no `AGENTS.md`.

## Modules (paths under `src/`)

- `wait.ts`: the one wait of the Bun tests, which ends at its row's deadline.

- `deadline.ts` and `row-deadline.ts`: the deadline every wait ends by, and the preload that sets it for each row.
  A test of another package imports `deadline.ts` as `@legion/test-fixtures/deadline`.

- `fake-clock.ts`: waits for a test on Bun's fake clock.

- `postgres.ts`: a PostgreSQL database of a test's own, never the shared database the environment names.

- `contracts.ts`: the TypeScript twin of the Go package `packages/envoy/contracttest`, which a test of another package imports as `@legion/test-fixtures/contracts`.
  `answer` checks a stand-in's answer against a server's emitted OpenAPI document, `cases` runs a case table both languages share, and `replay` runs a reader over the recordings under `contracts/replay/<id>/`.

## Dependency rules

- This package depends on no workspace package, and each other TypeScript package directly under `packages/` depends on it as a devDependency.
  An import of another workspace package here would make a dependency cycle with it.

- No shipped code imports it: it is private, and no package lists it among its runtime dependencies.

## Component notes

No note in `.dispatch/architecture/` at the repository root describes this package.
