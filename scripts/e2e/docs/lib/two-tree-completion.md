# lib/two-tree-completion.sh

`two_tree_resolve ROOT REF` fetches a selected tag by name when that local tag exists or `REF` does not already resolve locally, then resolves `REF^{commit}` in `ROOT`.
An already-resolved object or branch with no tag of that name needs no tag fetch, so a 40-hex H commit is not mistaken for a required tag.
An unresolved ref or refused selected-tag fetch returns 2 before a host starts.
A stale local tag is never a fallback for a failed fetch.

`two_tree_prepare ROOT SERVER_REF PLUGINS_REF BACKEND EVIDENCE` prepares the separate-process builds for [late-completion.sh](../late-completion.md) and the rollback driver.
`ROOT` is the current client checkout.
An empty `SERVER_REF` selects its HEAD, and an empty `PLUGINS_REF` selects no old-client lifecycle.
`BACKEND` is `omp` or `claude`.
Its stdout is the absolute path of `EVIDENCE/two-tree-input.json`; build and source output goes to stderr.

The helper obtains main's history before computing the release stamps.
It archives each selected release under a private `TMPDIR` directory, installs that archive's dependencies, and builds its actual `legion` command with its own stamp linked into the API package that Go resolves in that tree.
The client build uses the current checkout and its HEAD stamp.
The source directories stay unchanged under nested modules or a repository-root module; linker package identities come from each selected tree's Go metadata.
Explicit-tree mode refuses tracked or untracked source changes before builds, rechecks the client source before plugin installation, and refuses a changed HEAD.
No-flag hosted mode does not take this explicit-tree preflight.

The input's `server`, `client` and optional `old` objects record `ref`, `commit`, `tree`, `stamp`, `sourceContract`, `contract`, `root`, `legion`, `version`, `entries`, `sourceEvidence` and `digests`.
`sourceContract` is computed from the resolved source; `contract` is parsed from that actual rebuilt executable's `version --contracts` output.
The two must agree.
`version` and `entries` are that command's `version` and `version --contracts` output.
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

- `two_tree_record REF COMMIT TREE STAMP ROOT LEGION SEED SEED_SOURCE FILES IDENTITY [PLUGINS]` writes `IDENTITY/build.json` from the files in `FILES`; `PLUGINS` names a directory of that tree's own plugin archives (`pi-envoy.tgz`, `pi-legion.tgz` and, when Pi Envoy does not bundle Dispatch, `pi-dispatch.tgz`), which the server profile installs in place of `LEGION_TEST_CHAIN_PLUGINS`.

- `two_tree_input SERVER CLIENT OLD ROW BACKEND VIA_SUPPORT EVIDENCE` writes `EVIDENCE/two-tree-input.json` from the three `build.json` files.

The Bazel build of [composed-workflows.sh](../composed-workflows.md#task-workflow-import)'s writers calls the same steps on each release's pinned source.

`prepareProfile` uses the normal pack/install helpers and verifies the package paths that `omp plugin list --json` reports.
Each build installs in a fresh staging HOME, then moves only its uniquely named profile into the runtime HOME, whose native module links already exist.
The runtime HOME's own `omp plugin list --json` must still resolve both enabled packages to that build's canonical package paths.
It reads the built `pi-legion/package.json` and, for Claude runs, `claude-envoy/package.json`, and requires each actual `legion.daemonApiVersion` to equal that build's observed Go contract number.
It records `pi-envoy`'s manifest as shipped, without adding a contract field; dependency code bundled from `pi-shared` gets no invented package contract.
Each `<package>-identity.json` beside the source evidence records the source commit, actual manifest field (`null` when absent), package name/version, canonical file paths, and manifest/bundle SHA-256 values.
The driver also prints these records and includes the client and next-client package records in a passing receipt.
The JavaScript packages retain their normal contents; the source-bound generated entry/order map remains separate.

The caller must independently declare `TWO_TREE_EXPECT_SERVER_COMMIT`, `TWO_TREE_EXPECT_SERVER_TREE`, `TWO_TREE_EXPECT_CLIENT_COMMIT` and `TWO_TREE_EXPECT_CLIENT_TREE`.
An OLD row also requires `TWO_TREE_EXPECT_OLD_COMMIT` and `TWO_TREE_EXPECT_OLD_TREE`.
The matrix supplies H's values from its pushed-candidate record and R/OLD's from the retained inventory before the Job starts, not from the refs selected inside that Job.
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

Canonical R/H uses the existing rollback driver, not fresh H acceptance on R.
Its four isolated traces retain the H reviewer and H merger, exercise an original idle-H re-registration refusal and R-owned replacement, complete real record/completion/next-start work while R serves it, and preserve the separate H → R → H reapplication path.
Only the idle-refusal trace enables R's supported one-per-minute, burst-one wake pacing.
The probe reads the original H launch's boot token privately and posts that same session, session file and observed contract to R's native registration route.
It is labelled a driver re-registration probe, not an automatic host request or a new H launch.
The native queued-wake or boot refresh-gate observation and unchanged idle identity precede the request; the exact 409 and queued native replacement precede the R launch.
The request is made immediately after R boot readiness, and a queued due time must leave more than the existing HTTP request timeout for the probe.
No source flag exempts the caller or changes stale-plugin policy.
Tmux's future-launch bundle is explicitly selected with the daemon; the harness claims no automatic plugin installation.
Kubernetes+Claude's `noPluginInstall` branch and R's `!PluginRelaunchable` keep branch remain governed by actual deployed backend and daemon plugin-pair facts, not an inference from committed project YAML.
The existing rollout qualification records both facts.

Before a passing receipt, the implementer's actual tool runs `read_build`.
The driver records its raw result before parsing it and requires the same session, pane/helper/host processes and package paths/hashes on both sides of the call.
It compares the reported package name, version and plugin contract with that process's launch-selected manifest and registered contract, and its daemon contract with the observed server contract.
This is runtime metadata evidence, not loaded-byte attestation.

## Receipt observations

`observations.schemaVersion` is `1`.
`observations.executables` contains the loader's actual version output, contract map, contract number and executable digest, beside explicitly labelled `sourceTree`, `sourceContract` and source-artifact identity.
`observations.events` is ordered by capture.
Every event has `kind`, `at`, `boot`, `serverCommit`, `serverPID` and `data`.
Every event of an OLD or rollback row also has `subcase`, the isolated run that captured it.
The event's `at` is capture time; a captured daemon log also retains its own `data.time`.

| kind | observed data |
| :--- | :--- |
| `registration-prediction` | role/backend, actual build contract numbers, the tmux source predicates and the prediction for a fresh registration if attempted; no claim that a retained pane registered again |
| `daemon-boot` | daemon PID and `/proc` executable digest, executable/source contract numbers, actual `/healthz` project/status and `Legion-Daemon-Contract` header, the launch helper commit/contract/digest (`launchHelpers*`), and that boot's actual `launchPackages`; a retained pane's separate build is read by its own `pane` events |
| `registration-accepted`, `registration-refused` | selected fields from the daemon's exact registration log messages, not credentials or a claimed capture of its full HTTP response |
| `registration-outcome` | safe claim snapshot, fresh prediction, observed acceptance or retained/refused lifecycle, and separate `freshAcceptanceRequired`/`freshAcceptanceObserved` flags |
| `pane` | safe claim snapshot, pane/shim/bridge/host PIDs, host process start time, helper executable digests, canonical package paths, actual manifest/package provenance and rehashed installed-file digests |
| `stale-plugin-held`, `stale-plugin-relaunch`, `stale-call-refused` | selected fields from the daemon's exact stale-lifecycle log messages, including contracts and incarnation/trigger where the message supplies them; a generic crash relaunch is not relabelled as stale evidence |
| `completion-answer` | the daemon's actual claim, role, record, commit, status/code, duration and next-start fields |
| `read-build-result`, `runtime-build-identity` | raw real-tool result, then checked package/version/contracts associated with the unchanged implementer process and its actual selected manifest |
| `claims-snapshot` | final safe API claim snapshots, including registered contracts, sessions, generations and locators |
| `rollback-retained` | named checkpoint and separate before/after safe pane identities, including the original H reviewer or merger under R and the retained R tester after H reapplication |
| `rollback-record` | actual record HTTP status, issue/generation/phase/`completionPhase`, claim identity and native run identity; the late review run is ended, while implementation/test continuations and the held merge are open |
| `rollback-completion`, `rollback-reviewer-completion` | real tool error/result, exact daemon answer, actual Dispatch handoff id/version/head and resulting issue phase/handoff state |
| `rollback-merger-owed`, `rollback-merger-completion` | original merging run generation/entry/commit, verifying with owed mark and no receipt, first completion and exact receipt, then repeat/ended-step refusals and unchanged owed/unrelated state |
| `rollback-idle-h`, `rollback-idle-policy-window`, `rollback-idle-refusal` | actual idle H pane, observed native queue or boot refresh-gate hold, explicit same-session re-registration probe, actual 409/native message and unchanged original identity with its native paced replacement queued; no credential value |
| `rollback-r-replacement` | original H identity and separately observed replacement incarnation, generation, processes, R helper/plugin identity and registration |
| `rollback-next-start` | actual next claim, phase, delivery id, queued/acknowledged/confirmed times, bound to the turn and its separately observed pane |
| `rollback-reapplication` | successful normal H reapplication, retained-run and discarded-selection assertions, original Dispatch record comparison and the R tester retained across that boot |

Safe claim snapshots omit grants, boot tokens, secrets and task text.
`loadedBundleSha256` stays `null` because no runtime surface supplies it.
The receipt also retains `expectedBuilds` separately from observed values.
Source predictions, installed files, daemon logs, claims and the real tool result remain distinct evidence sources.

The rollback receipt keeps `client=H` and top-level `nextClient=R`.
Each run's `nextClient`, `clientPackages` and `nextClientPackages` separately identify its original client and actual final launch helpers.
The reapplication run ends on H; the reviewer, merger and full R-continuation runs end on R.
The reader requires all four named traces and binds each operation to its actual server commit, PID, boot and subcase.
It never uses setup acceptance at H to satisfy an R promise or calls an R replacement retained H.

Any nonempty `TWO_TREE_CONTROL` or `COMPLETION_ROLLBACK_CONTROL` is retained in the input's `controls`.
A control that reaches the receipt boundary fails `control-unexpected-pass` and writes no compatibility pass receipt, even if its environment marker was cleared after preparation.

`LATE_COMPLETION_RECEIPTS` names the receipt file written into the input, by default `EVIDENCE/receipts.jsonl`.
The launcher excludes `LATE_COMPLETION_PROMISE_RESOLUTIONS` from child-daemon environments so tmux does not pass receipt metadata in its environment-setting argv.
The driver keeps the complete JSON array and writes every supplied resolution under the receipt's `resolutions`.
See [required pairing receipts](two-tree-required-pairings.md).
