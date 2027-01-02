Each run is `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>…` on the build cluster, with every shard of each target. The runner keeps the log of each run under the run's name.

**At the head, `@@HEAD@@`.** It is `main` at `@@MAINSHORT@@` with this change. @@SAMETREE@@

| Tests | Commit | Run | Result |
|---|---|---|---|
| `go vet` with the tags `testhooks`, `twobuild` and `memory` and without one, the generated files and the syntax of the scripts | `80facb78e63b` | @@VETRUN@@ | @@VET@@ |
| `store`, `refs`, `docs`, `asks`, `cmd/dispatch`, `cmd/dispatch-seed`, the API groups of questions and `rest`, both two-build targets, two browser shards, and the checks of migrations, `BUILD.bazel` files, dead code and changelog fragments | @@T5COMMIT@@ | @@T5RUN@@ | @@T5@@ |
| The three browser targets that were red there | `80facb78e63b` | @@E3RUN@@ | @@E3@@ |
| The revert named above, against this change | `@@REVERTSHA@@` | @@RVRUN@@ | @@RV@@ |

**At the head before, `ccb40e6b5f84`:** every target with a test that the merge of #11493 changed has passed there or two commits earlier, but not all of them in one run (`20270102T073357Z-e7b56e959cba-7f68`, `20270102T095140Z-ccb40e6b5f84-0f1f`, `20270102T103117Z-ccb40e6b5f84-1966`). @@CILARGER@@

**Beside other releases,** the cases of this change with this build as the other side:

| Older release | Commit | Run | Result |
|---|---|---|---|
| v102.3.0, whole two-build targets | `e62e1f8b8c73` | [`Larger package tests`](https://github.com/cybermonklabs/legion/actions/runs/53248048592/job/164898628586) | pass |
| v102.0.0 | `a8829b30f8d1` | `20270102T051608Z-a8829b30f8d1-bea8` | pass |
| v102.2.0, whole two-build targets | `68322475b237` | `20270102T031414Z-68322475b237-d5da` | 406 pass, 0 skips |
| v91.0.0 | `88b19d794bef` | `20270102T021611Z-88b19d794bef-50ad` | 60 pass, 0 skips |
| v93.1.0 | `108a552325db` | `20270101T204133Z-108a552325db-d46d` | 60 pass, 0 skips |
| v92.0.0 and v65.6.0 | `e0dd5257006d` | `20270101T155217Z-e0dd5257006d-b9bb`, `20270101T164018Z-e0dd5257006d-fe3f` | pass |
| v90.0.0 | `cdaa9c88834a` | `20270101T191336Z-cdaa9c88834a-5471` | pass |
| v82.0.0 | `178851261ff5` | `20270101T170343Z-178851261ff5-caf3` | pass |
| v80.1.0 | `1ce3789273c2` | `20270101T122013Z-1ce3789273c2-7923` | pass |

**Packages that ran only earlier:** 34 other Dispatch packages that use this index, at `26230e3df2de`: 119 of 121 pass, and the other two pass in a smaller run (`20270101T090923Z-26230e3df2de-e072`, `20270101T093902Z-7e2af01ca753-3f70`).

**The longest write while the ten migrations run:** `20270101T153159Z-f0d2938cdda9-6e3a`, a scratch commit with a measuring test on top of this change, with each wait at 250 ms. The same with 500 ms: `20270101T152001Z-1ab27af68289-ed85`.

`main` was merged @@MERGES@@ times. The conflicts were in generated lists, tests, `loadtest/seedfinish.go`, `e2e/reset.ts`, `docs/BUILD.bazel` and, with #21044, in `refs/refs.go` and `refs/item_blocks.go`. #21044 makes the owner role write a text's references, and this change settles `refs_forms_owed` inside that write. #21254 deleted the tests of old migrations and the part of `cmd/dispatch-seed` that made what an older schema lacks. `refs_forms_owed.rule` is such a thing now, so the seed adds this one column and drops it again. The merges after that met in lists alone, of leases, of locks, of case limits and of things to remove later, in one test of `docs`, and in five statement counts of `expert_press_trace_test.go`. In one of them, #22149 had moved the list of leases to `store/pool_leases.go`, so the new name of this lease stands there. The last one met #11493 in 26 files. That change keeps every message as a comment and made the nine drains read comments in place of messages. This change deletes eight of those drains and the seed, so their new tests go with them, and the one queue that stays got what #11493 gave each: the filter of its lists and its count, and the comment beside the message in the copy.