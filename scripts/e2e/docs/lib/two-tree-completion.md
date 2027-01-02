# lib/two-tree-completion.sh

`two_tree_resolve ROOT REF` fetches a selected tag by name when that local tag exists or `REF` does not already resolve locally, then resolves `REF^{commit}` in `ROOT`.
An already-resolved object or branch with no tag of that name needs no tag fetch, so a 40-hex H commit is not mistaken for a required tag.
An unresolved ref or refused selected-tag fetch returns 2 before a host starts.
A stale local tag is never a fallback for a failed fetch.

`two_tree_prepare ROOT SERVER_REF PLUGINS_REF BACKEND EVIDENCE` prepares the separate-process builds for [composed-workflows.sh](../composed-workflows.md#task-workflow-import).
`ROOT` is the current client checkout.
An empty `SERVER_REF` selects its HEAD, and an empty `PLUGINS_REF` selects no old-client lifecycle.
`BACKEND` is `omp` or `claude`.
Its stdout is the absolute path of `EVIDENCE/two-tree-input.json`; build and source output goes to stderr.

The helper obtains main's history before it computes the stamp of a release whose tree holds `scripts/daemon-contract-order.sh`.
Any other tree, the client's among them, has no stamp.
It archives each selected release under a private `TMPDIR` directory, installs that archive's dependencies, and builds its actual `legion` command with its stamp, if it has one, linked into the API package that Go resolves in that tree.
The client build uses the current checkout.
The source directories stay unchanged under nested modules or a repository-root module; linker package identities come from each selected tree's Go metadata.
Explicit-tree mode refuses tracked or untracked source changes before builds, rechecks the client source before plugin installation, and refuses a changed HEAD.
No-flag hosted mode does not take this explicit-tree preflight.

The input's `server`, `client` and optional `old` objects record `ref`, `commit`, `tree`, `stamp`, `sourceContract`, `contract`, `root`, `legion`, `version`, `entries`, `sourceEvidence` and `digests`.
`sourceContract` is what `scripts/daemon-contract.sh` prints in the resolved source.
For a tree with a stamp, `contract` is parsed from the rebuilt executable's `version --contracts` output, which `entries` holds, and the two numbers must agree.
For a tree without one, `contract` is `sourceContract` and `entries` is empty.
`version` is the executable's `version` output.
`digests.legion` is its SHA-256.
A release whose daemon is a command of its own also has `digests.legiond`, the SHA-256 of the `legiond` built beside it, which is the executable a boot runs and `daemon-boot` records.
The live constructor hashes and invokes all three selected executables, including `old` when present.
It requires the executable's commit, contract number and stamped map to match the input and its source evidence.
It prints the command output it just observed, not a declaration substituted for that output.

`sourceEvidence` names a separate `source-contracts.json`, hashed as `digests.source-contracts`.
The helper generates its entry/number/slug map from the resolved commit's API paths and release-order stamp, and requires the actual executable's map to match it.
The artifact binds that map to the source commit, tree, contract number and main basis and records the capture commands.
`EVIDENCE/build-identities/server/`, `client/` and optional `old/` keep each build's `build.json`, `version.txt`, `entries.txt`, `source-api-paths.txt` and `source-contracts.json`.
`main-basis.txt` records the main ref used to calculate the stamps, and `server-api-paths.txt` lists the selected server's actual API sources.
These are source rebuild identities, not published archive digests.

`two_tree_prepare` builds each tree with steps that a build without Git history also uses:

- `two_tree_compile COMMIT STAMP SOURCE DEST` builds `legion` and `legiond` from `SOURCE` with that commit and stamp linked in.

- `two_tree_identity REF COMMIT TREE STAMP MAIN_BASIS SOURCE_CONTRACT LEGION DEST` writes `version.txt`, `entries.txt` and `source-contracts.json` from that `legion`, and refuses a contract or entry map that disagrees with the source; the test checks the commit when it loads `build.json`.

- `two_tree_seed_prepare ROOT COMMIT SOURCE DEST [CONTRACT]` and `two_tree_seed_build REF SOURCE SEED` prepare and build the tree's two-tree seed.

- `two_tree_record REF COMMIT TREE STAMP ROOT LEGION SEED SEED_SOURCE FILES IDENTITY [PLUGINS]` writes `IDENTITY/build.json` from the files in `FILES`; `PLUGINS` names a directory of that tree's own `pi-envoy.tgz` and `pi-legion.tgz`, which the server profile installs in place of `LEGION_TEST_CHAIN_PLUGINS`.

- `two_tree_input SERVER CLIENT OLD ROW BACKEND VIA_SUPPORT EVIDENCE` writes `EVIDENCE/two-tree-input.json` from the three `build.json` files.

The Bazel build of [composed-workflows.sh](../composed-workflows.md#task-workflow-import)'s writers calls the same steps on each release's pinned source.

`prepareProfile` uses the normal pack/install helpers and verifies the package paths that `omp plugin list --json` reports.
Each build installs in a fresh staging HOME, then moves only its uniquely named profile into the runtime HOME, whose native module links already exist.
The runtime HOME's own `omp plugin list --json` must still resolve both enabled packages to that build's canonical package paths.
It reads the built `pi-legion/package.json` and, for Claude runs, `claude-envoy/package.json`, and requires each actual `legion.daemonApiVersion` to equal that build's observed Go contract number.
It records `pi-envoy`'s manifest as shipped, without adding a contract field; dependency code bundled from `pi-shared` gets no invented package contract.
Each `<package>-identity.json` beside the source evidence records the source commit, actual manifest field (`null` when absent), package name/version, canonical file paths, and manifest/bundle SHA-256 values.
The driver also prints these records.
The JavaScript packages retain their normal contents; the source-bound generated entry/order map remains separate.

The caller must independently declare `TWO_TREE_EXPECT_SERVER_COMMIT`, `TWO_TREE_EXPECT_SERVER_TREE`, `TWO_TREE_EXPECT_CLIENT_COMMIT` and `TWO_TREE_EXPECT_CLIENT_TREE`.
An OLD row also requires `TWO_TREE_EXPECT_OLD_COMMIT` and `TWO_TREE_EXPECT_OLD_TREE`.
The helper checks every selected commit/tree against those declarations before building.
The live constructor repeats the check against `expectedServerCommit`/`expectedServerTree`, `expectedClientCommit`/`expectedClientTree` and optional `expectedOldCommit`/`expectedOldTree`.
An H/H row can intentionally declare equal trees; an R/H row's retained R declaration rejects an accidental H server.
`TWO_TREE_CONTROL=server-is-client` replaces the prepared server identity and build with the client's while retaining the expected server tree.
A cross-tree control run must fail the driver's named `tree-identities` assertion.

`LEGION_E2E_TWO_TREE_INPUT` names this input for the live-test constructor.
The Go launcher exposes `twoTreeBuild`, `twoTreeInputs`, `newTwoTreeHarness`, `boot`, `stop`, `pane`, and `close` in `packages/daemon/internal/daemon/two_tree_live_test.go`.
`stop` leaves the isolated tmux server alive; `close` stops that server during teardown.
Both the selected binary's `config check` and its daemon process receive a PATH led by `<state_dir>/bin`, followed by the harness's private executable directory and the inherited PATH.
The launcher directory satisfies the tmux environment contract without changing the selected daemon or the helper executable swapped at its launch path.
These traces name no pane user and do not select sudo execution.
The pane observation records session ids, pane, helper and host PIDs, the host's process start time, executable digests, and launch-selected package paths and file digests.
Harness launchers resolve the selected Oh My Pi profile before exec and pin Claude's plugin directories and MCP bundle path before exec.
The pane reader obtains those immutable profile/package paths from the actual host environment or command line and requires a Claude MCP process on the canonical bundle path.
It never assigns a retained process the profile selected when the reader first notices it.
It rehashes the selected package files and compares the real registration's contract number with their build.
`PluginDigests` is the retained-comparison field for these launch-selected files, not an attestation of loaded JavaScript bytes.
Registration proves the contract the session reported; the shipped `read_build` reports package name, version and contract numbers.
Neither surface reports a bundle digest or source commit, so exact loaded bundle bytes remain unobserved.
The driver prints `loaded-bundle-sha256=unavailable` rather than inventing that evidence.
The existing boot, worker stream and registration routes mint and redeem each pane's real credentials.
