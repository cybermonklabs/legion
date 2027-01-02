- **Outcome:** a launch of an agent no longer costs the daemon a download of Dispatch's whole API description, and one slow daemon test takes about a quarter of its time.
- **Why:** two tests of the daemon stood close to their cap of 60 s and turned `main` red (INFRA-10514). One of them was slow because of the daemon itself: before each confirmation of a launch it downloaded and decoded 4 MB to see whether Dispatch takes durable run reports.
- **Change:**
  - The daemon keeps the ETag of a description that has the route, and sends it with `If-None-Match`. An unchanged description then costs an answer without a body. A changed one is read again, and a description without the route still refuses the launch each time.
  - `TestTheEndOfAWorkersWaitReachesAStoppedWorkerOnceItIsRetried` no longer waits a fixed 5 s, 5 s and 3 s. It waits until the outbox has tried each row, five times, and applies a tick of the controller itself before it looks. Every case stays. #22383 has since split this test on `main` into `TestAWaitWhoseTimeComesReachesAStoppedWorkerOnceItIsRetried`, `TestAWaitWhoseBlockerFinishesReachesAStoppedWorkerOnceItIsRetried`, `TestAWaitWhoseTimeComesReachesAWorkerStoppedAroundItsWordOnceItIsRetried` and `TestAWaitWhoseBlockerFinishesReachesAWorkerStoppedAroundItsWordOnceItIsRetried`. All four go through the helpers that this change makes faster.
  - `TestARoleWritesEveryKindWithItsOwnToken` takes a 304 as the answer to a read, and to nothing else.
- **Proven by:** runs on the build cluster with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>`, before (`c49cd642ce7a99fe3fc80408e6b0a3296c2ed176`) and after (`f581dcd5a58710e6248eb6cbfa3be4d87efe9dbf`). The commits after that one merge `main` and repair tests; at the head, `83213718a537bea7764e45c26031f496447febdf`, the three tests of stopped workers and the one of the custom roles pass together in 37.7 s (run `20270102T071236Z-83213718a537-bf10`).

  | | before | after |
  |---|---|---|
  | the wait test alone | 55.2 s | 12.7 s |
  | the wait test in `daemon_test_shard_93` | 53.6 s, 63.3 s (failed) | 14.3 s, 14.8 s |
  | `TestSelectedCustomRolesAttestTheImplementation` alone | 36.4 s, 22.1 s | 21.3 s, 16.8 s |
  | the same in `daemon_test_shard_37` | 20.7 s, 30.3 s | 18.8 s, 24.6 s |

  - The wait test still finds what it found: four faults put into the daemon, one at a time, fail the same cases in the old and the new test. The review put in a fifth: a tick of the controller that ends the wait of a stopped worker. The old test found it in 54 of 54 runs, and the shorter one in 3 of 48, because it often ended before the first tick. So it applies the tick itself now, and finds the fault in 180 of 180 runs.
  - With `main` merged (`a863df28498b`), the four tests of #22383 and the three of the custom roles pass in 6 to 11 s each: run `20270102T065803Z-a863df28498b-8ef3`.
  - `TestEachTaskLaunchAsksWhetherTheReportCatalogueItReadStillStands` covers an unchanged, a changed and a missing route, also where two Dispatch servers of different releases answer in turn.
  - A real Dispatch answers the daemon's client with a 304, and the launch goes through: `//scripts:dispatch_broker_role_test`, run `20270102T070116Z-4e4583eed2bd-c47a`. At `ee29c610563d`, which still wanted a 2xx for each read, the same test failed on exactly those four requests ([job](https://github.com/cybermonklabs/legion/actions/runs/53261714979/job/164942035994)).
- **Not proven:**
  - The gain of the roles test is small, and its times in the shard overlap. Nobody reproduced its failure on `main`.
  - The whole daemon package has not run at this commit. CI runs the tests that it selects.

**What made them slow:** #21772 wrote the wait test with its fixed waits. #13801 added the read of the whole description before each launch.

**Checks:** `dispatch results --issue INFRA-10514`, head `83213718a537bea7764e45c26031f496447febdf`.
