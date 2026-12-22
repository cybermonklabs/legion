/**
 * The one guard of this package's test commands: test:main, test:answers-omp, test:delivery-omp and
 * test:lifecycle-model each pass `--timeout 266000`. The `package.json` notes give the runs used to
 * set it.
 *
 * A row that needs more than Bun's 5000 ms default passes this guard as `test`'s third argument and
 * to `useRowGuard` (@legion/test-fixtures/deadline), so a bare `bun test <file>`, which carries no
 * `--timeout` (Bun reads none from bunfig.toml), gives the row the guard its command does.
 */
export const COMMAND_GUARD_MS = 266_000;
