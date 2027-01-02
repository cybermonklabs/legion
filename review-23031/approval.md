I approve this pull request at `5c9a11241a964c84dd3c387b2b50c7ce42d857db`. I read the whole diff, `a81f3478b34d4d3633df8fcad93d7294aec41c52..5c9a11241a964c84dd3c387b2b50c7ce42d857db`: ten files, test code and `BUILD.bazel` alone. Two agents audited it, one for correctness and one for structure.

**No case is lost, and no limit is raised**
- I compared the cases by name in the artifacts of the runs. The previous-release target runs the same 403 cases at this head (run `20270102T085003Z-5c9a11241a96-5514`) as `main` does at `a81f3478b34d` (run `20270102T075910Z-a81f3478b34d-8908`), each with the same result. The same-build target does so too at `00b46f917789` (run `-bcb5`), and the two commits after it change the previous-release groups alone.
- The shard counts (23 and 19), the deadlines (120 s), the files of case caps and the 11 fixed groups of the previous-release target are as before.

**The eight places are all of them**
- I searched each function of `cmd/dispatch` for a shared database that it opens after it takes a place. On `main` there are exactly these eight, on #22929's head too, and at this head none.
- The refusal sits at each call that opens a template built by a Dispatch process, so a later test with the old order fails at its first run, by name. The memory tests also open a template while they hold places. That is safe: each builds its own, under a key of its own run, with the places that it holds.
- A test that builds the first database and then opens a second one is not refused: a process gives its place back when it exits, not at the end of the test.

**The groups hold when somebody adds a test**
- A new parallel test needs no entry. It moves the tests behind it to other shards, so I calculated what that does, with the times of run `-5514`. With one new test at a random place, the fullest shared shard holds 234 s of test time in the median and 255 s at the most, in 4,000 tries. Before this change it held 276 s. So the gain does not rest on today's order.
- A test that does not begin with `t.Parallel()` needs a group, and a group that names a missing test is an error. `dispatch_twobuild_previous_groups_test` refuses both on the pull request. `defs.bzl` and `cmd/dispatch/AGENTS.md` say so already.
- All 25 grouped names also exist on `main` and on #22929's head, and this merges with both without a conflict.

**The repository's four terms for an approval**
1. The change is read and no finding is open.
2. No conflict with `main` at `f8b7841f711627d74e3440b5056125ad9cbf46d6`, and none with #22250 or #22929.
3. `//packages/envoy:go_vet_linux` and `:go_vet_darwin` pass on the merge with `main` at `72e6d2006f85` (`8df7715fb3c6`), run `20270102T092335Z-8df7715fb3c6-bfc1`.
4. On the same merge and in the same run, `dispatch_twobuild_previous_test`, `dispatch_twobuild_same_test` and the two small tests of their groups pass. At this head itself the larger tests are green on CI's slow machines (run `53275909801`): the previous-release target took 79.0 s and the same-build target 76.5 s. The 36 release-one targets passed at `d27d7cb33653` (the body's run `-2d4c`). Since then only `BUILD.bazel` and `twobuild_excerpts_test.go` changed, and no release-one test reads either change.

**Smaller points. None blocks; each can go into a next change**
1. `packages/envoy/scripts/defs.bzl`: the sentence "A pool shard of parallel tests takes about as long as its longest test" is not true on CI's machines, and this pull request has measured it: a shared shard took 79 s and its longest test 55 s. The next person who reads it would put a long test back into the shared shards. It should say that about nine tests at once stretch each other there, and that long parallel tests are in the groups for this reason.
2. `twobuild_harness_test.go`, `openBuiltByProcesses`: `holding` also counts a process that the test's own database build has just started. So a test that opens two such databases at once is refused now and then, although it reserved nothing, as `TestEachBuildAloneAnswersTheReferencesRoutesAlike` was. The advice "open it before dispatchSlots.reserve" does not help there. One more half sentence does: open such databases one after the other.
3. `soloMigrationTemplate` and `releaseOneTemplates` return a plain `storetest.Built`, so `storetest.OpenBuilt(t, soloMigrationTemplate(...))` compiles and goes around the refusal. Nothing does that today: all five opens go through `openBuiltByProcesses`. A type of its own with an `open(t)` method, as `memoryTemplate` has, would close it.

Applied from the base at 72e6d2006f85e0da10c12da07f35c069251aaa26: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, .legion/roles/reviewer.md
