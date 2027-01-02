# Tester-8's tests of `ref-queues` (INFRA-10507, pull request 21499)

Not for merge.

- `zz.go.txt`: the tests. `onto.sh <head>` puts them on top of a head and pushes `scratch/INFRA-10507-tester-8`.
- `evidence-run3.txt`: what run 3 logged at `dff8d3c7a5a4`, case by case.

## Run

    C=$(bash onto.sh <head>)
    "$LEGION_REMOTE_TEST" --ref "$C" --two-builds-previous legion-envoy-v102.6.0 \
      --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test \
      --test-arg '-test.run=^(TestZZ.*|TestTextsThatNameAQuestionWrittenLaterKeepTheirLinksAcrossBuilds|TestTextsThatWaitInThePreviousBuildsQueueAreReadAgain)$' \
      --test-arg -test.v --out run.log

`previous-release` is the build that `--two-builds-previous` names, and v102.3.0 without it. `rollback-floor` is v102.0.0.
Exit 0 alone shows little: read the `test.log` files in the run's `artifacts.tar.gz`, and the lines `OWED`, `LINKED`, `COPIED`, `CONTROL`, `EACH QUEUE`, `COMPARED`, `NOT RUN`, `DIFFERENCE` and `MEASURED`.

## Runs so far

| Run | Head | Older builds | Result |
|---|---|---|---|
| `20270102T051608Z-a8829b30f8d1-bea8` (implementer-8) | `a8829b30f8d1` | v102.0.0 | The change's own tests pass |
| `20270102T053545Z-9a7d056d0d3e-f22b` | `a8829b30f8d1` | v102.3.0, v102.0.0 | Two tests stop at a project key that is too long. The others pass |
| `20270102T060343Z-e0efbd0981aa-ead1` | `dff8d3c7a5a4` | v102.3.0, v102.0.0 | All pass. The four trigger controls were too weak: they could look before the reading build had made a pass |
| `20270102T063823Z-f8a1bfc57dfb-52ef` | `dff8d3c7a5a4` | v102.6.0, v102.0.0 | All pass, with the repaired controls, the copy and a second upgrade. See `extra-evidence-run5.txt` |
| `20270102T062728Z-dff8d3c7a5a4-f00a` | `dff8d3c7a5a4` | none | `docs_test` and `e2e_full_shard_1024`: 91 of 91 pass |

Run 6 and later hold #11493.

| Run | Head | Older builds | Result |
|---|---|---|---|
| `20270102T095742Z-3f8d3b6104c6-f0ad` | `ccb40e6b5f84` (the head) | v106.1.0, v102.0.0 | All pass but two tests of mine, whose expectations were wrong. See `extra-evidence-run6.txt` |
| `20270102T103303Z-748fdede5ed1-1a25` | `ccb40e6b5f84` (the head) | v106.1.0, v102.0.0 | The two repaired tests pass. See `extra-evidence-run8.txt` |
| `20270102T095805Z-ccb40e6b5f84-c984` | `ccb40e6b5f84` (the head) | none | `docs_test` and `e2e_full_shard_1024`: both named tests pass; 86 of 91 targets pass, 5 ran out of time |
| `20270102T103338Z-ccb40e6b5f84-e5b8` | `ccb40e6b5f84` (the head) | none | The same 5 targets alone: all pass |
| `20270102T111044Z-ccb40e6b5f84-f8bd` | `ccb40e6b5f84` (the head) | v102.0.0 | The change's own two tests, both servers at once: all pass. See `extra-evidence-run10.txt` |
| `20270102T111313Z-2f13584787fc-785b` | `ccb40e6b5f84` (the head) | v106.1.0, v102.0.0 | A question and a document in each old queue beside the comment and the message: all pass. See `extra-evidence-run11.txt` |
| `20270102T125412Z-224ffe39001f-4c87` | `8c16a56fc8f6` (the join with the train's group) | v106.1.0, v102.3.0 (its release floor) | Every case: all pass. New: the older build alone reads the old queues after the step, and the last batch of a seed that ends during the copy. See `extra-evidence-run14.txt` |
| `20270102T125423Z-31b5184c4b74-c263` | the same with the old `20270101050002` | v106.1.0, v102.3.0 | Control: the last batch's case fails beside both, as it must. See `extra-evidence-run15.txt` |
| `20270102T133031Z-e50bf9253514-c919` | `53c2def9cbb6` (#21499 on main, with #17319) | v107.3.1, v102.3.0 | The eight tests pass in every case. The two newest tests stop on a project key that is too long, a fault of the tests. See `extra-evidence-run17.txt` |
| `20270102T134147Z-588b86fa574d-200d` | `53c2def9cbb6` | v107.3.1, v102.3.0 | The two newest tests, repaired: questions written while the migrations run, and links to a retired decisions document. Both pass. The old decisions trigger owed nothing for that comment. See `extra-evidence-run18.txt` |

A build with #11493 never drains a row of kind `message`, so no test here waits for such a row to go. v106.1.0 stores a post to `/messages` as a comment.
