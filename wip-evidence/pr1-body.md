## What this changes

One small check now refuses a slow test, in place of the slow-test ratchet's checkers (INFRA-9347). Sami chose this in [the ask](dispatch://INFRA-9347/ask/78c107fe-b6c8-4246-a1c6-e83b7e4b87be). This PR adds the check while the old ratchet stays on. A second PR deletes the old ratchet, its rules_go patch, its tests and its data files.

The check has two parts:

1. **Case times.** `python3 bazel/slow_tests.py cases [--bep BEP_JSON] [--exceptions FILE] DIR...` reads every `test.xml` under the directories: a `bazel-testlogs` tree, or ci's collected `test-reports` and `failed-tests`. It refuses each Go or Bun case that took more than 60 s and that `bazel/slow-tests.tsv` does not name. A listed case may run up to its target's Bazel limit.
   - Exit 0 is a pass, 1 is a refusal (each case named), 2 is unreadable.
   - Unreadable means: a `test.xml` that does not parse or holds no case, an attempt that ran and left no `test.xml`, or no `test.xml` at all.
   - With `--bep`, a test that never started is reported and not judged. A cached result is judged, and its line says this job did not run it.
2. **Limits against main.** The step "Check test inventory against the comparison base" now also refuses:
   - a raise of a test target's size, timeout or `deadline:` tag;
   - a raise of any `--test_timeout` in `.bazelrc` or a workflow;
   - a new test above 60 s;
   - any row added to `bazel/slow-tests.tsv`.

   The one row a change may add is a move: a renamed case, or a new test that takes over a removed test's limit. Each removed row moves once.

Who runs the case check, agreed with each owner:
- `ci` runs it after its test phase (INFRA-6469's next workflow change, once this PR is on main).
- The merge train runs it from the group's base commit over its medium-test pods' outputs, and fails the group on a refusal.
- Both run the base's copy of the script with the candidate's own exceptions file. The candidate's added rows are refused by the inventory step, which gates the same merge.

## How a Go case is timed, and what that loses

Stock rules_go writes one `<testsuite>` per top-level test. Its `time` runs from the test's start to its PASS, parallel subtests included. When the test calls `t.Parallel()`, that time also counts the wait for a parallel slot. So:
- for a top-level test that never paused, the step uses the suite time;
- for one whose `test.log` shows `=== PAUSE <test>`, it uses the longest `<testcase time>` in its suite;
- where that log is missing, the step uses the paused reading (the side that does not refuse a passing test) and prints that the log was missing.

**Loss:** a top-level test that calls t.Parallel() is timed by its longest subtest, not by the wall time its parallel subtests take together. In 9 hosted runs with case-cap records (4,474 observations, 1,949 cases), 12 cases were over 60 s by the case cap. This reading admits 1 of them: `TestADeclaredNewerSchemaVersionIsRefusedBeforeEveryParse`, case cap 64.57 s against 16.03 s (54.4 s in 2 other runs). It refuses none that the cap passed. For tests that never paused, the suite time equals the case cap within 12 ms in all 125 observations. The test's target limit still bounds it.

Two losses Sami accepted before:
- a hung Go case is named only when its target's limit ends;
- time outside cases (TestMain, package init) is bounded only by the target's limit.

## The exceptions list

`bazel/slow-tests.tsv` lists 93 cases. They come from INFRA-6469's table of main's full runs ([main-full-suite-times-zip](dispatch://INFRA-9347/artifact/main-full-suite-times-zip)), which covers 5 runs of `bazel test //...` on main on 28 December, at `f2f46cca`, `6ba362aa`, `77b22fd1`, `aae1d3dd` and `1d000afd`. Each run lacks one verdict, for `//packages/proof-editor:proof_sdk_offline`. A case is listed when, in any of the 5 runs, it took more than 60 s by the step's reading. That includes cases that fail today's case cap:
- 155 Go suites (target, case) had a testcase over 60 s;
- 1,595 had a suite time over 60 s with every testcase at 60 s or less. The bucket keeps no `test.log`, so their pause flag is unknown. For each one, the test's source was read for a `t.Parallel()` call at the top of the test function: 1,576 call it (paused, not listed), 15 do not and 4 were not found (both listed). Where `bazel.log` held the log, 327 of 327 pause markers agree with the source;
- no Bun case took more than 60 s;
- three Playwright cases did, and the check does not time those (out of scope: Go and Bun).

A row names the target without its `_shard_<n>` part, so a case that moves between the parts of a split target stays listed. Each row's note names the repair: 12 name a line of [INFRA-7852's found-rows-2](dispatch://INFRA-7852/artifact/found-rows-2-md), 11 name #14945 (INFRA-7548, merged after these runs), 4 name #15038, and 66 name none yet. Main's merge train will add the cases its pods see over 60 s before the second PR lands. #15089 (INFRA-6469's 21 small Dispatch tests) is not on main yet, so no run holds it.

## The old ratchet during the change

The old ratchet's two checks in the inventory now run only while their lists (`bazel/test-size-exceptions.tsv`, `bazel/test-case-exceptions.tsv`) are in the tree. This is needed for the second PR: its own ci runs this PR's checker, as the base's trusted copy, over a tree without those lists. **Weakening, stated:** between the two merges, a change that deletes those lists also skips the old ratchet's static checks. The new limit check still refuses the same raises and new slow targets, and the old case cap still runs inside the tests.

## Trusted copies

`bazel/slow_tests.py` is a checker path for both ci's trusted copy (`.github/workflows/ci.yaml:305`, `bazel/.*\.py`) and `bazel/check-inventory.sh:42`. So a pull request is judged by main's copy, and cannot weaken its own judge. The exceptions file is data, compared with main's.

## Verification

<!-- filled below -->

## What is not proven here
