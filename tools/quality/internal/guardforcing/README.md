# The control of testgit.Guard and the deadline (scratch kit)

This directory is a scratch kit on the branch `infra-8091/scratch-testgit-guard-kit`.
It is never merged.
It holds the forcing (`forcing_test.go` and `BUILD.bazel`) and the script that runs it (`run-control.sh`).

## What the kit compares

- The base arm is the tree of the base commit (`main`, `9a9789d87c4ddc89c337d49e9a85ef66b85f521d`) with this directory added.
  At the base, `testgit.Guard` unsets `LEGION_DEADLINE_END` before `testwait.Run`.

- The head arm is the tree of the fix (the head of `infra-8091/testgit-guard-deadline`) with this directory added.
  At the head, `testgit.Guard` keeps `LEGION_DEADLINE_END` and `LEGION_ACTION_DEADLINE_MS`.

- Both arms hold the same bytes of this directory.
  The script makes the base arm from the kit commit: it checks out the base's copy of each file that the fix changes and removes each file that the fix adds.
  It then checks that the arm differs from the base only in this directory.
  It prints the SHA-256 of the forcing's files and of each file of the fix in each arm.

## The forcing

`//tools/quality/internal/guardforcing:guardforcing_test` is a Go test with `deadline = 30`, so it runs under `bazel/sh/deadline.sh` with a budget of 25 s.
`deadline.sh` sends TERM at 30 s, 5 s to 6 s after `LEGION_DEADLINE_END`.
`wrapper.sh` gives the binary `TEST_TIMEOUT` of 23 s or 24 s (the whole seconds left of the budget, less one), and rules_go makes that the binary's `-test.timeout`.

- Its `TestMain` holds 10 s and then calls `testgit.Main(m)`, as the six quality test binaries do.
  Go starts the alarm in `m.Run`, so an alarm that nothing cuts comes at about `LEGION_DEADLINE_END` less 1 s plus the hold, and any hold above 6 s puts it past the TERM.

- Its one test, `TestStillRunsPastTheBudget`, never ends.

- Each step writes a mark to stderr: `forcing: at_ms=<epoch ms> LEGION_DEADLINE_END="<value>" <step>`.
  The test writes a mark every 0.5 s.
  The marks give the time of each line of the log, and the value of `LEGION_DEADLINE_END` that the test sees.

## Expected outcomes, written before any run

In each arm, `bazel test` exits 3 (the test failed) in each run.

- **Base arm, 3 of 3 runs:** `testwait.Run` finds no `LEGION_DEADLINE_END`, so go test's alarm keeps its `-test.timeout` of 23 s or 24 s.
  Go starts it in `m.Run`, 10 s late, so the alarm would come at about 9 s after `LEGION_DEADLINE_END`, after the TERM.
  - The marks inside the test show `LEGION_DEADLINE_END=""`.
  - testwait's watchdog line (`testwait: the test binary still runs 2s past the end ...`) comes at about 2 s after `LEGION_DEADLINE_END`, while the binary is inside `m.Run`.
  - No Go alarm (`panic: test timed out after ...`) comes before the TERM.
    If the alarm comes at all, the marks before it are later than the TERM.
  - The log ends with `deadline.sh`'s line: `deadline.sh: ... ran past its deadline of 30 s (setup and cleanup included) ...`.

- **Head arm, 3 of 3 runs:** `testwait.Run` finds `LEGION_DEADLINE_END` and cuts `-test.timeout` to the 14 s or so that are left.
  - The marks inside the test show `LEGION_DEADLINE_END="<epoch seconds>"`.
  - Go's alarm comes at about `LEGION_DEADLINE_END`, before the TERM: `panic: test timed out after <about 14 s>`, then `running tests:` and `TestStillRunsPastTheBudget`.
  - The binary ends there, so the log has no `deadline.sh` line and no watchdog line.

The script prints one `control: result:` line for each run and a `control: summary:` line.
It exits 0 only when the base arm is as expected in each of its runs and the head arm is as expected in each of its runs.

## Running it

From the kit commit, with the base and the head as full commits:

```sh
"$LEGION_REMOTE_TEST" --ref <kit commit> --class build-nosandbox-spot --cpus 7 --mem 12Gi --work-disk 32Gi \
  --script tools/quality/internal/guardforcing/run-control.sh <base commit> <head commit> 3
```

The runs alternate: base 1, head 1, base 2, head 2, base 3, head 3.
Each run is `bazel test --config=ci --nocache_test_results //tools/quality/internal/guardforcing:guardforcing_test`, with the Bazel that `.bazelversion` pins, downloaded from the `bazel` row of `.github/ci-tools.yaml` and checked against its SHA-256.
The script prints each run's whole `test.log`.
