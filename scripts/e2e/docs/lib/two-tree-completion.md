# lib/two-tree-completion.sh

`two_tree_resolve ROOT REF` fetches a named tag and resolves `REF^{commit}` in `ROOT`.
An unresolved ref returns 2 before a host starts.

`two_tree_prepare ROOT SERVER_REF PLUGINS_REF BACKEND EVIDENCE` prepares the separate-process builds for [late-completion.sh](../late-completion.md) and the rollback driver.
`ROOT` is the current client checkout.
An empty `SERVER_REF` selects its HEAD, and an empty `PLUGINS_REF` selects no old-client lifecycle.
`BACKEND` is `omp` or `claude`.
Its stdout is the absolute path of `EVIDENCE/two-tree-input.json`; build and source output goes to stderr.

The helper obtains main's history before computing the release stamps.
It archives each selected release under a private `TMPDIR` directory, installs that archive's dependencies, and builds its actual `legion` command with its own stamp linked into `api.contractOrder`.
The client build uses the current checkout and its HEAD stamp.
A patched checkout is development evidence only: a final compatibility row needs the actual committed client tree.

The input's `server`, `client` and optional `old` objects record `ref`, `commit`, `tree`, `stamp`, `contract`, `root`, `legion`, `entries` and `digests`.
`entries` is that rebuilt command's `version --contracts` output.
`digests.legion` is its SHA-256.
`main-basis.txt` records the main ref used to calculate those stamps, and `server-api-paths.txt` lists the selected server's actual API sources.
These are source rebuild identities, not published archive digests.

`expectedServerTree` and `expectedClientTree` declare the row independently of its observed binaries.
The caller may set `TWO_TREE_EXPECT_SERVER_TREE` and `TWO_TREE_EXPECT_CLIENT_TREE` to supply those tree ids.
`TWO_TREE_CONTROL=server-is-client` replaces the prepared server identity and build with the client's while retaining the expected server tree.
A cross-tree control run must fail the driver's named `tree-identities` assertion.

`LEGION_E2E_TWO_TREE_INPUT` names this input for the live-test constructor.
The Go launcher exposes `twoTreeBuild`, `twoTreeInputs`, `newTwoTreeHarness`, `boot`, `stop`, `pane`, and `close` in `packages/daemon/internal/daemon/two_tree_live_test.go`.
`stop` leaves the isolated tmux server alive; `close` stops that server during teardown.
The pane observation records session ids, pane and helper PIDs, executable digests and loaded plugin digests.
The existing boot, worker stream and registration routes mint and redeem each pane's real credentials.

`LATE_COMPLETION_RECEIPTS` names the receipt file written into the input, by default `EVIDENCE/receipts.jsonl`.
See [required pairing receipts](two-tree-required-pairings.md).
