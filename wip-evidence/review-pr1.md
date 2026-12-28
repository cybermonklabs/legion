# Review brief: PR 1 of INFRA-9347 (slow-test step)

You did not write this change. Read it and answer: what does this change break, or claim without evidence? Cite file:line for each finding. Also flag any test that copies a list or value from the code (a blocking finding).

## The diff
`/work/infra9347/briefs/pr1.diff` (against cybermonklabs/legion main 4686e1c44c8). Tree with the change: `/work/worktrees/legion/ratchet-replace-step` (read only; do not edit, commit or push).

## What it must do (the owner's approved plan, Sami, INFRA-9347)
1. Keep Bazel's per-target time limit and Bun's per-case --timeout.
2. One step reads each Go and Bun case's time from the test.xml files Bazel, stock rules_go and Bun write, and fails when a case took more than 60 s and one short exceptions file does not name it.
3. The same step compares each test target's size and timeout, and CI's --test_timeout values, with main, and fails any raise, or any new target above 60 s, that the exceptions file does not list.
4. The step refuses any row added to the exceptions file against main. The one allowed change is a move: a new row that names a row the same change removes, once per removed row.
5. Minimal behaviour tests: a case over 60 s not listed fails; a listed one passes; a size raise fails; an added row fails; a target that ran but left no test.xml, or one with no case, fails. No test copies a list or value from the code.
6. Go reading (decided): a top-level test's time is its <testsuite time> when it never paused, and the largest <testcase time> in its suite when test.log shows `=== PAUSE <test>`. A missing test.log for such a suite: read as paused (lenient side) and print that.
7. The old ratchet stays on in this PR (a second PR deletes it). The old ratchet runs only while its two lists exist in the tree, so that the deletion PR, judged by this PR's checker as the base checker, is not judged by the old ratchet over a tree without its lists. Check that this cannot be abused while both are on main beyond what the new static check already refuses, and say so if it can.
8. Interface already promised to two other teams (do not propose changing it unless it is broken): `python3 bazel/slow_tests.py cases [--bep BEP_JSON] [--exceptions FILE] DIR...`; exit 0 pass, 1 refused, 2 unreadable; a target that never started (BEP testSummary, no testResult) is reported, not judged; ran-but-no-test.xml is unreadable; cached results judged with a note.

## Layouts it must read
- bazel-testlogs: `<pkg>/<target>/test.xml`, `shard_N_of_M/`, `run_N_of_M/`, `test_attempts/attempt_N.xml`.
- ci's collected layout (see `.github/workflows/ci.yaml` "Collect test reports" step, around lines 506-642): `test-reports/` and `failed-tests/` with `<pkg>/<target>/[run-R-shard-S-attempt-A/[config hash/]]test.xml`; passing attempts keep no test.log.
- rules_go test.xml (stock 0.65): one `<testsuite>` per top-level test, root `<testsuites>` with no attributes. Bun junit: root `<testsuites name="bun test">`, nested `<testsuite>` per file and describe. Bazel's own generated test.xml: testcase with a `duration` attribute. Playwright junit: root with attributes.

## Questions to answer specifically
- Any path where the time check passes on an empty or partial input without saying so.
- Any way a change can raise a limit, add a slow target, or add an exceptions row and pass the static check.
- Whether `--test_timeout` reading (largest value per category across .bazelrc and .github/workflows/*.yaml) misses a raise that matters today.
- Errors in the test-inventory.sh wiring (exceptions, base graph, imports).
Report findings ordered by severity, each with file:line and a concrete failing input where possible. Do not edit files.

## CI rules
> If your assignment needs CI status, read the assigned head's checks once.
> Report running checks as running.
> Do not wait for or poll CI.
> Never run `gh run watch` or `gh pr checks --watch`.
> Do not loop or `sleep` around a CI read.
> Return the result to your caller.
> Copy this block into each brief you write.
