I approve this pull request at `83213718a537bea7764e45c26031f496447febdf`. I read the whole diff, `5e07117fdeb6fa3aa6fe575d12889b1d29f92ed8..83213718a537bea7764e45c26031f496447febdf`, and the merge's own edits with `--remerge-diff`. Two agents audited it at `ee29c610563d` and again at this head, one for correctness and security and one for structure.

**Two findings at `ee29c610563d`, both repaired**
1. **`//scripts:dispatch_broker_role_test` was red every time.** `TestARoleWritesEveryKindWithItsOwnToken` wanted a 2xx for each request, and the second read of the description is now a 304. It is green on `main` alone (run `20270102T065708Z-973174ffebd8-3c5b`). The test now takes a 304 for a GET and for nothing else. I found no other test with this fault.
2. **The faster wait test missed a fault that the old one found.** I let the daemon's tick end a due wait although its worker is stopped (`endDueWaitBeforeStart` without `ClaimStopKeepsWait`). The cases `its time comes` and `its time comes, and the daemon starts again` found it like this:

   | Wait test | Found |
   |---|---|
   | before this pull request | 54 of 54 |
   | at `ee29c610563d` | 3 of 48 |
   | at this head | 180 of 180 |

**A launch is still refused when the route is gone**
- Dispatch's ETag is the SHA-256 of the exact bytes that it serves (`openapi_serve.go`, `load`). So a 304 always means the description that the daemon read.
- The daemon stores a tag only after it found the route in that description. A description without the route refuses the launch and stores nothing, each time.
- Two servers of different releases in turn: the older one does not know the tag and sends its whole description, and the launch is refused. The new test covers this order and the way back.
- A 304 without a stored tag is still an error, and so is every other status.

**Measured on a real Dispatch,** with the daemon's client and its signed credential, 60 times with one result: 200 at the first launch, 304 at the second and after a restart of the same build, 200 as soon as the description differs, 304 again, and 200 when the first description comes back. The check of the route refused no launch. To a caller whose credential it cannot resolve, Dispatch sends the whole description each time, as before.

**The repository's four terms for an approval**
1. The change is read and no finding is open.
2. No conflict with `main` at `efef8b33019eb9f86f20fc1b36ce28284772ec38`.
3. `//packages/daemon:go_vet_darwin` and `:go_vet_e2e` pass on the merge with `main` at `694180bb1326` (`2eee9948c8a8`), run `20270102T072905Z-2eee9948c8a8-6cce`.
4. The tests of the changed packages:
   - On the same merge and in the same run, these pass: `//packages/daemon/internal/dispatch:dispatch_test` and `:api_document_test`, `//scripts:dispatch_broker_role_test`, and the four wait tests of #22383, in 6 to 9 s each.
   - The required `ci` is green at this head.
   - I set the label `full-ci`, so the whole daemon suite ran at this head, merged with `main` at `973174ffebd8` ([job](https://github.com/cybermonklabs/legion/actions/runs/53266380328/job/164957196671)). Eleven tests are red there, and none comes from this change:
     - Ten are red on `main` alone at that commit too. Seven came from #22498, and #22783 has repaired them on `main` since. One came from #22153, and #22731 repairs it. Two came from #22448 (`TestAnAgentReadsEachPieceOfNewsOnceInItsNewestWords` and `TestOneOtherWordInTheTreeLeavesAWrittenTextAlone`), and INFRA's controller has a repair of them under way. The last three are in run `20270102T071620Z-973174ffebd8-8e4c`.
     - `TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead` began when its shard had used up its time. Its waits say so themselves ("this give-up is collateral"). In the same job at `ee29c610563d` it was not among the red tests. It passes alone on the merge `2eee9948c8a8`, together with the seven that #22783 repaired, run `20270102T074854Z-2eee9948c8a8-6f78`.

**Smaller points, for the issue's next change**
- `worker_wait_stop_test.go`: `restart()` has the name of the rig's own method and does more than it. A name such as `restartSettled` tells the two apart.
- `worker_wait_stop_test.go:474`: this tick of the controller is not needed any more, since `whileTried` applies one right after it.
- `client.go:51`: the field `durableCatalogue` holds an ETag. `durableCatalogueTag` says so.

Applied from the base at 694180bb1326158d963e9bb799fac0e3737f020c: AGENTS.md, CONTRIBUTING.md, packages/daemon/ARCHITECTURE.md, .legion/roles/reviewer.md
