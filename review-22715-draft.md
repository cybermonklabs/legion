I ask for one change at `ee29c610563d0e031dcf7f2ea24f8c6972d6026e`. I read the whole diff, `5e07117fdeb6fa3aa6fe575d12889b1d29f92ed8..ee29c610563d0e031dcf7f2ea24f8c6972d6026e`, and the merge's own edits with `--remerge-diff`. Two agents audited it, one for correctness and security and one for structure. The code of the daemon is right; the change is in a test.

**What blocks**

`//scripts:dispatch_broker_role_test` is red every time with this change, and it is in the required `ci` ([job](https://github.com/cybermonklabs/legion/actions/runs/53261714979/job/164942035994)). `TestARoleWritesEveryKindWithItsOwnToken` wants a 2xx for each request that the daemon's client sends (`dispatch_broker_live_test.go:2698`). From the second launch on, the read of the description is now a 304, as intended. So the rows ConfirmTaskLaunch and BindReportLaunch fail. @@MAINBROKER@@

The repair: take a 304 for a GET there, and for nothing else. I read it at `4e4583eed2bd` on your side branch, and it is right. I searched the other tests for the same fault and found none.

@@WAITFINDING@@

**A launch is still refused when the route is gone**
- Dispatch's ETag is the SHA-256 of the exact bytes that it serves (`openapi_serve.go`, `load`). So two releases give one tag only if they serve one description, and a 304 always means the description that the daemon read.
- The daemon stores a tag only after it found the route in that description. A description without the route refuses the launch and stores nothing, each time.
- Two servers of different releases in turn: the older one does not know the tag, sends its whole description, and the launch is refused. The new test covers this order and the way back.
- A 304 without a stored tag is still an error, and so is every other status.
- Dispatch sends no 304 to a caller whose credential it cannot resolve (`CallerAllowsNotModified`). Such a launch reads the whole description, as before.
- The stored tag is one atomic pointer, and each tag in it stood for a description with the route. So launches at the same time cannot mislead one another.

**The gap that the body names is closed.** The red test above runs a real Dispatch. It answers 304 to the daemon's client with its broker credential, and the launch goes through. @@SCRATCH@@

**The repository's four terms for an approval**
1. The finding above is open.
2. No conflict with `main` at @@MAIN@@.
3. `//packages/daemon:go_vet_darwin` and `:go_vet_e2e` pass on the merge with `main` at `973174ffebd8`, run `20270102T064946Z-a863df28498b-c4c9`.
4. @@TESTS@@

**The red daemon shards in `Larger package tests / ci`** @@SHARDS@@

**Smaller points**
- `hears` and `rowsTried` in `worker_wait_stop_test.go`: both are repaired at `4e4583eed2bd`.
- `worker_wait_stop_test.go:160`: `restart()` has the name of the rig's own method and does more than it. A name such as `restartSettled` tells the two apart.
- `client.go:51`: the field `durableCatalogue` holds an ETag. `durableCatalogueTag` says so.
- The body names `TestTheEndOfAWorkersWaitReachesAStoppedWorkerOnceItIsRetried`. #22383 has split it on `main` into four tests, each in a target of its own. Name those, with a measure of them.

Applied from the base at 973174ffebd874bce6b9adbcf180f85b7db4eb02: AGENTS.md, CONTRIBUTING.md, packages/daemon/ARCHITECTURE.md, .legion/roles/reviewer.md
