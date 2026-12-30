# A test in `packages/daemon/internal/workspace` keeps its runner's state local

The package's `TestMain` runs eight parallel tests at once (`workspaceTestParallelism`); an explicit `go test -parallel` overrides it.
Tests that change the process environment, stderr or a package variable stay serial.
The stalled-download row also runs alone because it changes `downloadWindow`; its sibling rows call `t.Parallel()`.

Each recording runner supplies its own jj identity and tool wrappers to `NewRunnerIn`.
The GitHub stand-in supplies its own certificate and proxy there too, without changing the process environment.
Tests share one temporary home: jj stores repository and workspace configuration under their own random ids.
A test that plants such configuration must use a fresh id.
A seeded remote is copied from a template built once per default branch; the template itself is not changed.
