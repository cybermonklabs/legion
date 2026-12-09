# Native merge-window check map

The source inventory is the merge-window entry at first parent `7a5900ba2aaa9948614aa5a87c5716f77db4e2f0`.
The native contract is second parent `de2d84054ad16773eff1d16566fd12b01e85d0df`.
Property and fault array indexes below refer to that immutable inventory, not a new runtime manifest.
The added `code-carry-needs-no-independent-read` binding has no array index in that inventory.
The added `merge_window_five_test` regression also has no array index in that inventory.
The literal executable steps and build-row resources are in `.github/ci/model-checks.yaml`.
`ci-job-models.yaml` runs each hosted matrix part through the shared native step executor.
The scheduled build Jobs execute the same native step format.
Each step has a matching node in `.dispatch/spec/models.yaml`.
Each part name ends with an opaque digest word, `id` and eight hexadecimal digits, so no ID word reads as a position and no name holds a double dash.
So no part's name followed by a dash starts another part's check IDs, and the outcome census selects exactly that part's declarations.

Fast rows are the 43 matrix legs of `model-merge-window`, each with a five-minute job deadline including setup and compilation.
The job's name is `model-merge-window (${{ matrix.part }})`, so each leg's check run is `model-merge-window / model-merge-window (<part>)`.
Go commands run Bazel, restore its compiled-action cache, and append an explicit `-test.run` selector.
A Go step reads the target's `test.xml` and `test.log` from the `testResult` event of its own invocation's Build Event Protocol file, because `.bazelrc` writes no `bazel-testlogs` link in the workspace.
A build failure, another target's result, a retried or cached attempt, or an incomplete event file gives no result, never a caught fault.
A code fault also names the disagreement its comparison must report, as `name=value` arguments.
Only a completed comparison with those facts counts as caught.
An ordinary assertion failure or a disagreement in another scenario or at another required state does not.
Each leg's executor gives its Go steps one trace directory of that leg alone, through `LEGION_TEST_MODEL_TRACE_CACHE` and a writable sandbox path, so the baseline and the faults of the leg decode one set of traces.
No test result is cached, and every baseline and fault comparison still runs.
No prebuild occurs outside the job bound.
Every Go comparison and all twelve registered Go faults remain required.
The independent-read fault runs in the existing carry leg after its full unpatched comparison, at both depths.
The directed trace requires an earlier approved boundary, a real resolving merge, refusal with only its maker's review, and recovery after an independent review.
The placement leg runs `model-jobs.py placement --model merge-window` over the native steps, caller workflow, Bazel inputs and spec declarations.
It refuses a missing model directory or model file, README, affected-code Bazel target, bound, property step or planted fault step, and a step or check without its census partner.
It reads `job_steps_test.data` from `.github/ci/jobs/BUILD.bazel`, rather than accepting an unrelated code label in the caller.
The inputs must hold each Go comparison's tree and each code path that a registered fault changes.
No fast passing time is claimed here.

The 46 deep GitHub legs are the `route: github` rows of the native step file, each with its own limit: 350 minutes for a property, fault or Go leg, and 15 minutes for a typecheck or model-test leg.
`formal-models-deep` adds them to its matrix only when its `models` input is empty or names merge-window.
Deep GitHub legs retain 50,000 samples of 30 steps, new printed seeds, and the 6,300-second simulation bound.
Deep exhaustive rows retain their original row boundaries, component proofs, baselines, fault matrices, heaps, workers and cumulative bounds.
They need at least a 16G heap plus 2,049 MiB, or an 8-CPU/large-heap Apalache allocation, and use build Jobs.
Build rows carry `route: build` in that native step file and are absent from the hosted matrix.
The workflow stays below the repository's 64,000-byte file limit without dropping any check.
No sibling row supplies an induction result or fault baseline.
A fault's complete-matrix step requires its actual primary detection and every observation.
A permitted co-violation records observed or not_observed.

The existing README's original-row table still maps each archived launch to its property or alias.
This table maps every effective property/stage/fault expansion to native steps, including repeated observation baselines, typechecks, model tests, complete-matrix aggregates and the placement control.
An aggregate step reads only same-row, same-run results of the actual checker steps it names.
A simulation result is sample evidence, never an exhaustive or inductive proof.
Simulation steps run Quint's Rust backend, so their selectors name `backend=rust`.
A sampled fault or witness step must find its counterexample within its maximum samples, steps and seconds, and it stops at the first valid trace.
A completed sample that finds no trace shows nothing about whether one exists, and it gives no pass.

## Build rows and resource bounds

| Original row | Native part | One cumulative row bound (seconds) | Heap | Workers | Route |
| --- | --- | ---: | --- | ---: | --- |
| `holds:merge_window_deep.qnt:merge_window_deep` | `merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9` | 362110 | 200G | 8 | scheduled build Jobs |
| `staleBecomesCurrent` | `merge-window-row-stale-becomes-current-idc212d58f` | 4500 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleased` | `merge-window-row-holder-eventually-released-idec8b4a73` | 4500 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueue` | `merge-window-row-ready-reaches-queue-id435cc674` | 4500 | 16G | 8 | scheduled build Jobs |
| `topReachesQueue` | `merge-window-row-top-reaches-queue-id92c2c1d9` | 8700 | 16G | 8 | scheduled build Jobs |
| `staleWithoutEvaluator` | `merge-window-row-stale-without-evaluator-id105eb4dc` | 2400 | 16G | 8 | scheduled build Jobs |
| `staleWithoutReconcile` | `merge-window-row-stale-without-reconcile-id1ccfe05b` | 2400 | 16G | 8 | scheduled build Jobs |
| `holderWithoutEvaluator` | `merge-window-row-holder-without-evaluator-iddd195207` | 2400 | 16G | 8 | scheduled build Jobs |
| `readyWithoutMerger` | `merge-window-row-ready-without-merger-idaa1c4230` | 2400 | 16G | 8 | scheduled build Jobs |
| `topWithoutMerger` | `merge-window-row-top-without-merger-id358e2908` | 2400 | 16G | 8 | scheduled build Jobs |
| `noRace` | `merge-window-row-no-race-id9f9f117e` | 1860 | 16G | 8 | scheduled build Jobs |
| `noRaceInTwoTransitions` | `merge-window-row-no-race-in-two-transitions-id27f82cd3` | 1860 | 16G | 8 | scheduled build Jobs |
| `someEntered` | `merge-window-row-some-entered-id3e980eac` | 2040 | 16G | 8 | scheduled build Jobs |
| `someHeld` | `merge-window-row-some-held-id4434f929` | 2040 | 16G | 8 | scheduled build Jobs |
| `someFreed` | `merge-window-row-some-freed-id343f28aa` | 2040 | 16G | 8 | scheduled build Jobs |
| `someLanded` | `merge-window-row-some-landed-idad3fff2e` | 2040 | 16G | 8 | scheduled build Jobs |
| `someStackLanded` | `merge-window-row-some-stack-landed-id189d611b` | 2040 | 16G | 8 | scheduled build Jobs |
| `someStackHeld` | `merge-window-row-some-stack-held-id6b93e245` | 2040 | 16G | 8 | scheduled build Jobs |
| `someGaveWay` | `merge-window-row-some-gave-way-id85e65604` | 2040 | 16G | 8 | scheduled build Jobs |
| `staleBecomesCurrentDeep` | `merge-window-row-stale-becomes-current-deep-id1b1f877a` | 89420 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleasedDeep` | `merge-window-row-holder-eventually-released-deep-id278f12b2` | 89420 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueueDeep` | `merge-window-row-ready-reaches-queue-deep-id49793aa5` | 89420 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueDeep` | `merge-window-row-top-reaches-queue-deep-id1d43a685` | 233100 | 16G | 8 | scheduled build Jobs |
| `staleWithoutEvaluatorDeep` | `merge-window-row-stale-without-evaluator-deep-idb85daf22` | 7520 | 16G | 8 | scheduled build Jobs |
| `staleWithoutReconcileDeep` | `merge-window-row-stale-without-reconcile-deep-idacca0594` | 4770 | 16G | 8 | scheduled build Jobs |
| `holderWithoutEvaluatorDeep` | `merge-window-row-holder-without-evaluator-deep-idbdbd31d7` | 6540 | 16G | 8 | scheduled build Jobs |
| `readyWithoutMergerDeep` | `merge-window-row-ready-without-merger-deep-id5348d65a` | 2940 | 16G | 8 | scheduled build Jobs |
| `topWithoutMergerDeep` | `merge-window-row-top-without-merger-deep-id410e9591` | 2960 | 16G | 8 | scheduled build Jobs |
| `noRaceDeep` | `merge-window-row-no-race-deep-id86c17863` | 1940 | 16G | 8 | scheduled build Jobs |
| `noRaceInTwoTransitionsDeep` | `merge-window-row-no-race-in-two-transitions-deep-id03c9006c` | 1920 | 16G | 8 | scheduled build Jobs |
| `someEnteredDeep` | `merge-window-row-some-entered-deep-id432c393c` | 1920 | 16G | 8 | scheduled build Jobs |
| `someHeldDeep` | `merge-window-row-some-held-deep-id024784ab` | 1940 | 16G | 8 | scheduled build Jobs |
| `someFreedDeep` | `merge-window-row-some-freed-deep-id48ea0edd` | 2940 | 16G | 8 | scheduled build Jobs |
| `someLandedDeep` | `merge-window-row-some-landed-deep-id8addbacb` | 1970 | 16G | 8 | scheduled build Jobs |
| `staleBecomesCurrentWithinOne` | `merge-window-row-stale-becomes-current-within-one-id37e0f10c` | 20490 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleasedWithinOne` | `merge-window-row-holder-eventually-released-within-one-idffcda758` | 20490 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueueWithinOne` | `merge-window-row-ready-reaches-queue-within-one-id3b7f18e0` | 20490 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueWithinOne` | `merge-window-row-top-reaches-queue-within-one-ida65f33e6` | 20490 | 16G | 8 | scheduled build Jobs |
| `staleBecomesCurrentWithinTwo` | `merge-window-row-stale-becomes-current-within-two-idce8793f6` | 25200 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleasedWithinTwo` | `merge-window-row-holder-eventually-released-within-two-id7c732c84` | 25200 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueueWithinTwo` | `merge-window-row-ready-reaches-queue-within-two-id534ff0ef` | 25200 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueWithinTwo` | `merge-window-row-top-reaches-queue-within-two-ide980a5ce` | 25200 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueWithinThree` | `merge-window-row-top-reaches-queue-within-three-id789d277e` | 53040 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueWithinFour` | `merge-window-row-top-reaches-queue-within-four-id4f374621` | 73800 | 16G | 8 | scheduled build Jobs |
| `noRaceFromInductiveStart` | `merge-window-row-no-race-from-inductive-start-id3710da1c` | 150 | 12G | 8 | scheduled build Jobs |
| `inductiveInvariantStep` | `merge-window-row-inductive-invariant-step-id62ac07be` | 47520 | 200G | 8 | scheduled build Jobs |
| `holdersInvariantAtInit` | `merge-window-row-holders-invariant-at-init-id31eaca05` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersReadyFromHoldersStart` | `merge-window-row-holders-ready-from-holders-start-idab8b71f2` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersHigherFromHoldersStart` | `merge-window-row-holders-higher-from-holders-start-idfe2e750d` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersConflictFromHoldersStart` | `merge-window-row-holders-conflict-from-holders-start-ida87f264f` | 13680 | 200G | 8 | scheduled build Jobs |
| `highestNeverHeldFromHoldersStart` | `merge-window-row-highest-never-held-from-holders-start-id28208518` | 13680 | 200G | 8 | scheduled build Jobs |
| `windowNeverDequeuesFromHoldersStart` | `merge-window-row-window-never-dequeues-from-holders-start-id7fbef983` | 13680 | 200G | 8 | scheduled build Jobs |
| `queuedConflictNeverFreeFromHoldersStart` | `merge-window-row-queued-conflict-never-free-from-holders-st-id6aeccb6f` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersStartIsEmpty` | `merge-window-row-holders-start-is-empty-idc7e8a4d8` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersInvariantStepEnvironment` | `merge-window-row-holders-invariant-step-environment-id7df25d6c` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersInvariantStepEvaluate` | `merge-window-row-holders-invariant-step-evaluate-idff0eee59` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersInvariantStepReconcile` | `merge-window-row-holders-invariant-step-reconcile-idbec3db28` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersInvariantStepEnter` | `merge-window-row-holders-invariant-step-enter-id35579ca3` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersInvariantStepQueue` | `merge-window-row-holders-invariant-step-queue-idc4ed3165` | 13680 | 200G | 8 | scheduled build Jobs |
| `holdersInvariantStepStutter` | `merge-window-row-holders-invariant-step-stutter-idac4dba61` | 13680 | 200G | 8 | scheduled build Jobs |
| `holds:merge_window_checks.qnt:merge_window_checks` | `merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e` | 352390 | 16G | 8 | scheduled build Jobs |
| `staleBecomesCurrentOnFixtures` | `merge-window-row-stale-becomes-current-on-fixtures-id8884f778` | 150600 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleasedOnFixtures` | `merge-window-row-holder-eventually-released-on-fixtures-idab406f5d` | 48700 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueueOnFixtures` | `merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e` | 24300 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueOnFixtures` | `merge-window-row-top-reaches-queue-on-fixtures-id995eaf06` | 106500 | 16G | 8 | scheduled build Jobs |
| `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3` | 33400 | 16G | 8 | scheduled build Jobs |
| `staleBecomesCurrentOnStacks` | `merge-window-row-stale-becomes-current-on-stacks-id27cbf149` | 14700 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleasedOnStacks` | `merge-window-row-holder-eventually-released-on-stacks-id2fb28c4e` | 14700 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueueOnStacks` | `merge-window-row-ready-reaches-queue-on-stacks-idb53f6d5c` | 14700 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueOnStacks` | `merge-window-row-top-reaches-queue-on-stacks-idcd25b97c` | 31330 | 16G | 8 | scheduled build Jobs |
| `holds:race_bounds.qnt:race_bounds:boundedInit:depthOne` | `merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id037519cb` | 19000 | 16G | 8 | scheduled build Jobs |
| `noRaceInDepthTwo` | `merge-window-row-no-race-in-depth-two-id7142fdf1` | 1860 | 16G | 8 | scheduled build Jobs |
| `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82` | 19000 | 16G | 8 | scheduled build Jobs |
| `staleBecomesCurrentOnFailedHolder` | `merge-window-row-stale-becomes-current-on-failed-holder-ideff5ba5e` | 1860 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleasedOnFailedHolder` | `merge-window-row-holder-eventually-released-on-failed-holde-id5c42247e` | 1860 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueueOnFailedHolder` | `merge-window-row-ready-reaches-queue-on-failed-holder-id25cf047a` | 1860 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueOnFailedHolder` | `merge-window-row-top-reaches-queue-on-failed-holder-id632dcfbf` | 1860 | 16G | 8 | scheduled build Jobs |
| `staleBecomesCurrentOnQueueOnly` | `merge-window-row-stale-becomes-current-on-queue-only-id805148d5` | 1870 | 16G | 8 | scheduled build Jobs |
| `holderEventuallyReleasedOnQueueOnly` | `merge-window-row-holder-eventually-released-on-queue-only-idc9561c44` | 1870 | 16G | 8 | scheduled build Jobs |
| `readyReachesQueueOnQueueOnly` | `merge-window-row-ready-reaches-queue-on-queue-only-ida7675094` | 1870 | 16G | 8 | scheduled build Jobs |
| `topReachesQueueOnQueueOnly` | `merge-window-row-top-reaches-queue-on-queue-only-ide2a2aedf` | 1870 | 16G | 8 | scheduled build Jobs |
| `someGaveWayDeep` | `merge-window-row-some-gave-way-deep-ida53edb34` | 2040 | 16G | 8 | scheduled build Jobs |
| `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e` | 29800 | 16G | 8 | scheduled build Jobs |
| `someGaveWayOnCapGap` | `merge-window-row-some-gave-way-on-cap-gap-id9e6bab02` | 2040 | 16G | 8 | scheduled build Jobs |
| `holdersInvariantStepRemoveTail` | `merge-window-row-holders-invariant-step-remove-tail-id6471c4f6` | 13680 | 200G | 8 | scheduled build Jobs |

## Expanded steps

| Immutable source | Depth/stage | Row or leg | Native check step | Effective selectors | Resources and bound | Required same-run baseline steps |
| --- | --- | --- | --- | --- | --- | --- |
| `properties[12] staleBecomesCurrent` | ci/exhaustive | `merge-window-ci-stale-becomes-current-id6a8ac7d1` | `check-merge-window-ci-stale-becomes-current-id6a8ac7d1-stale-becomes-current` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `faults[0] own-push-only -> properties[12] staleBecomesCurrent` | ci/exhaustive | `merge-window-ci-stale-becomes-current-id6a8ac7d1` | `check-merge-window-ci-stale-becomes-current-id6a8ac7d1-fault-own-push-only` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s | `check-merge-window-ci-stale-becomes-current-id6a8ac7d1-stale-becomes-current` |
| `properties[13] holderEventuallyReleased` | ci/exhaustive | `merge-window-ci-holder-eventually-released-id0387812c` | `check-merge-window-ci-holder-eventually-released-id0387812c-holder-eventually-released` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `faults[28] never-release-holder -> properties[13] holderEventuallyReleased` | ci/exhaustive | `merge-window-ci-holder-eventually-released-id0387812c` | `check-merge-window-ci-holder-eventually-released-id0387812c-fault-never-release-holder` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s | `check-merge-window-ci-holder-eventually-released-id0387812c-holder-eventually-released` |
| `properties[14] readyReachesQueue` | ci/exhaustive | `merge-window-ci-ready-reaches-queue-idf42c6bd6` | `check-merge-window-ci-ready-reaches-queue-idf42c6bd6-ready-reaches-queue` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `faults[27] entry-never-queues -> properties[14] readyReachesQueue` | ci/exhaustive | `merge-window-ci-ready-reaches-queue-idf42c6bd6` | `check-merge-window-ci-ready-reaches-queue-idf42c6bd6-fault-entry-never-queues` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s | `check-merge-window-ci-ready-reaches-queue-idf42c6bd6-ready-reaches-queue` |
| `properties[15] topReachesQueue` | ci/exhaustive | `merge-window-ci-top-reaches-queue-idf898d88c` | `check-merge-window-ci-top-reaches-queue-idf898d88c-top-reaches-queue` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `faults[6] shared-head-per-member -> properties[15] topReachesQueue` | ci/exhaustive | `merge-window-ci-top-reaches-queue-idf898d88c` | `check-merge-window-ci-top-reaches-queue-idf898d88c-fault-shared-head-per-member` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s | `check-merge-window-ci-top-reaches-queue-idf898d88c-top-reaches-queue` |
| `faults[10] no-inheritance -> properties[15] topReachesQueue` | ci/exhaustive | `merge-window-ci-top-reaches-queue-idf898d88c` | `check-merge-window-ci-top-reaches-queue-idf898d88c-fault-no-inheritance` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s | `check-merge-window-ci-top-reaches-queue-idf898d88c-top-reaches-queue` |
| `faults[12] same-stack-alias-deadlock -> properties[15] topReachesQueue` | ci/exhaustive | `merge-window-ci-top-reaches-queue-idf898d88c` | `check-merge-window-ci-top-reaches-queue-idf898d88c-fault-same-stack-alias-deadlock` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s | `check-merge-window-ci-top-reaches-queue-idf898d88c-top-reaches-queue` |
| `properties[16] staleWithoutEvaluator` | ci/exhaustive | `merge-window-ci-stale-without-evaluator-id624b289a` | `check-merge-window-ci-stale-without-evaluator-id624b289a-stale-without-evaluator` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `properties[17] staleWithoutReconcile` | ci/exhaustive | `merge-window-ci-stale-without-reconcile-id78ce9abe` | `check-merge-window-ci-stale-without-reconcile-id78ce9abe-stale-without-reconcile` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `properties[18] holderWithoutEvaluator` | ci/exhaustive | `merge-window-ci-holder-without-evaluator-id9c152ff2` | `check-merge-window-ci-holder-without-evaluator-id9c152ff2-holder-without-evaluator` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `properties[19] readyWithoutMerger` | ci/exhaustive | `merge-window-ci-ready-without-merger-id4914e52c` | `check-merge-window-ci-ready-without-merger-id4914e52c-ready-without-merger` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `properties[20] topWithoutMerger` | ci/exhaustive | `merge-window-ci-top-without-merger-id226ea96f` | `check-merge-window-ci-top-without-merger-id226ea96f-top-without-merger` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=3G, workers=1, 240s |  |
| `properties[30] entryRespectsCurrentAtCi` | ci/simulate | `merge-window-ci-entry-respects-current-at-ci-ide733b2f7` | `check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-entry-respects-current-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[42] unread-as-none-at-ci -> properties[30] entryRespectsCurrentAtCi` | ci/simulate | `merge-window-ci-entry-respects-current-at-ci-ide733b2f7` | `check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-fault-unread-as-none-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-entry-respects-current-at-ci` |
| `faults[45] top-layer-only-at-ci -> properties[30] entryRespectsCurrentAtCi` | ci/simulate | `merge-window-ci-entry-respects-current-at-ci-ide733b2f7` | `check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-fault-top-layer-only-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-entry-respects-current-at-ci` |
| `properties[31] holdersReadyAtCi` | ci/simulate | `merge-window-ci-holders-ready-at-ci-id2e90f207` | `check-merge-window-ci-holders-ready-at-ci-id2e90f207-holders-ready-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[1] approval-only -> properties[31] holdersReadyAtCi` | ci/simulate | `merge-window-ci-holders-ready-at-ci-id2e90f207` | `check-merge-window-ci-holders-ready-at-ci-id2e90f207-fault-approval-only` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-holders-ready-at-ci-id2e90f207-holders-ready-at-ci` |
| `faults[80] base-conflict-ready -> properties[31] holdersReadyAtCi` | ci/simulate | `merge-window-ci-holders-ready-at-ci-id2e90f207` | `check-merge-window-ci-holders-ready-at-ci-id2e90f207-fault-base-conflict-ready` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-holders-ready-at-ci-id2e90f207-holders-ready-at-ci` |
| `faults[81] carry-across-resolution -> properties[31] holdersReadyAtCi` | ci/simulate | `merge-window-ci-holders-ready-at-ci-id2e90f207` | `check-merge-window-ci-holders-ready-at-ci-id2e90f207-fault-carry-across-resolution` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-holders-ready-at-ci-id2e90f207-holders-ready-at-ci` |
| `properties[32] holdersHigherAtCi` | ci/simulate | `merge-window-ci-holders-higher-at-ci-id72760aec` | `check-merge-window-ci-holders-higher-at-ci-id72760aec-holders-higher-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[47] per-layer-rank-at-ci -> properties[32] holdersHigherAtCi` | ci/simulate | `merge-window-ci-holders-higher-at-ci-id72760aec` | `check-merge-window-ci-holders-higher-at-ci-id72760aec-fault-per-layer-rank-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-holders-higher-at-ci-id72760aec-holders-higher-at-ci` |
| `properties[33] holdersConflictAtCi` | ci/simulate | `merge-window-ci-holders-conflict-at-ci-id3a05820a` | `check-merge-window-ci-holders-conflict-at-ci-id3a05820a-holders-conflict-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[43] ignore-conflicts-at-ci -> properties[33] holdersConflictAtCi` | ci/simulate | `merge-window-ci-holders-conflict-at-ci-id3a05820a` | `check-merge-window-ci-holders-conflict-at-ci-id3a05820a-fault-ignore-conflicts-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-holders-conflict-at-ci-id3a05820a-holders-conflict-at-ci` |
| `properties[34] highestNeverHeldAtCi` | ci/simulate | `merge-window-ci-highest-never-held-at-ci-id99b1b357` | `check-merge-window-ci-highest-never-held-at-ci-id99b1b357-highest-never-held-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[25] lower-rank-holds-at-ci -> properties[34] highestNeverHeldAtCi` | ci/simulate | `merge-window-ci-highest-never-held-at-ci-id99b1b357` | `check-merge-window-ci-highest-never-held-at-ci-id99b1b357-fault-lower-rank-holds-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-highest-never-held-at-ci-id99b1b357-highest-never-held-at-ci` |
| `properties[35] windowNeverDequeuesAtCi` | ci/simulate | `merge-window-ci-window-never-dequeues-at-ci-id7ee3f815` | `check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-window-never-dequeues-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[2] window-dequeues -> properties[35] windowNeverDequeuesAtCi` | ci/simulate | `merge-window-ci-window-never-dequeues-at-ci-id7ee3f815` | `check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-fault-window-dequeues` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-window-never-dequeues-at-ci` |
| `faults[24] reconcile-dequeues -> properties[35] windowNeverDequeuesAtCi` | ci/simulate | `merge-window-ci-window-never-dequeues-at-ci-id7ee3f815` | `check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-fault-reconcile-dequeues` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-window-never-dequeues-at-ci` |
| `properties[36] stackNeverHoldsItselfAtCi` | ci/simulate | `merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5` | `check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-stack-never-holds-itself-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[46] no-stacks-at-ci -> properties[36] stackNeverHoldsItselfAtCi` | ci/simulate | `merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5` | `check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-fault-no-stacks-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-stack-never-holds-itself-at-ci` |
| `faults[48] same-stack-alias-at-ci -> properties[36] stackNeverHoldsItselfAtCi` | ci/simulate | `merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5` | `check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-fault-same-stack-alias-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-stack-never-holds-itself-at-ci` |
| `properties[37] queuedConflictNeverFreeAtCi` | ci/simulate | `merge-window-ci-queued-conflict-never-free-at-ci-id3d27392d` | `check-merge-window-ci-queued-conflict-never-free-at-ci-id3d27392d-queued-conflict-never-free-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[44] no-queue-hold-at-ci -> properties[37] queuedConflictNeverFreeAtCi` | ci/simulate | `merge-window-ci-queued-conflict-never-free-at-ci-id3d27392d` | `check-merge-window-ci-queued-conflict-never-free-at-ci-id3d27392d-fault-no-queue-hold-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-queued-conflict-never-free-at-ci-id3d27392d-queued-conflict-never-free-at-ci` |
| `properties[38] noRaceInOneTransitionAtCi` | ci/simulate | `merge-window-ci-no-race-in-one-transition-at-ci-id5803390e` | `check-merge-window-ci-no-race-in-one-transition-at-ci-id5803390e-no-race-in-one-transition-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[26] entry-collapses-race-at-ci -> properties[38] noRaceInOneTransitionAtCi` | ci/simulate | `merge-window-ci-no-race-in-one-transition-at-ci-id5803390e` | `check-merge-window-ci-no-race-in-one-transition-at-ci-id5803390e-fault-entry-collapses-race-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-no-race-in-one-transition-at-ci-id5803390e-no-race-in-one-transition-at-ci` |
| `properties[39] capRespectedAtCi` | ci/simulate | `merge-window-ci-cap-respected-at-ci-id6e045565` | `check-merge-window-ci-cap-respected-at-ci-id6e045565-cap-respected-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[49] no-cap-at-ci -> properties[39] capRespectedAtCi` | ci/simulate | `merge-window-ci-cap-respected-at-ci-id6e045565` | `check-merge-window-ci-cap-respected-at-ci-id6e045565-fault-no-cap-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-cap-respected-at-ci-id6e045565-cap-respected-at-ci` |
| `properties[40] capByRankAtCi` | ci/simulate | `merge-window-ci-cap-by-rank-at-ci-idbc22f755` | `check-merge-window-ci-cap-by-rank-at-ci-idbc22f755-cap-by-rank-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[50] cap-lowest-first-at-ci -> properties[40] capByRankAtCi` | ci/simulate | `merge-window-ci-cap-by-rank-at-ci-idbc22f755` | `check-merge-window-ci-cap-by-rank-at-ci-idbc22f755-fault-cap-lowest-first-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-cap-by-rank-at-ci-idbc22f755-cap-by-rank-at-ci` |
| `properties[41] giveWayOnlyPastReadGapAtCi` | ci/simulate | `merge-window-ci-give-way-only-past-read-gap-at-ci-id3235481c` | `check-merge-window-ci-give-way-only-past-read-gap-at-ci-id3235481c-give-way-only-past-read-gap-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `faults[51] early-give-way-at-ci -> properties[41] giveWayOnlyPastReadGapAtCi` | ci/simulate | `merge-window-ci-give-way-only-past-read-gap-at-ci-id3235481c` | `check-merge-window-ci-give-way-only-past-read-gap-at-ci-id3235481c-fault-early-give-way-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s | `check-merge-window-ci-give-way-only-past-read-gap-at-ci-id3235481c-give-way-only-past-read-gap-at-ci` |
| `properties[42] noRaceAtCi` | ci/simulate | `merge-window-ci-no-race-at-ci-idf968b82d` | `check-merge-window-ci-no-race-at-ci-idf968b82d-no-race-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[43] noRaceInTwoTransitionsAtCi` | ci/simulate | `merge-window-ci-no-race-in-two-transitions-at-ci-id7aec0f12` | `check-merge-window-ci-no-race-in-two-transitions-at-ci-id7aec0f12-no-race-in-two-transitions-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[44] someEnteredAtCi` | ci/simulate | `merge-window-ci-some-entered-at-ci-id6282fc62` | `check-merge-window-ci-some-entered-at-ci-id6282fc62-some-entered-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[45] someHeldAtCi` | ci/simulate | `merge-window-ci-some-held-at-ci-id310ea83b` | `check-merge-window-ci-some-held-at-ci-id310ea83b-some-held-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[46] someFreedAtCi` | ci/simulate | `merge-window-ci-some-freed-at-ci-idf99f84ab` | `check-merge-window-ci-some-freed-at-ci-idf99f84ab-some-freed-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[47] someLandedAtCi` | ci/simulate | `merge-window-ci-some-landed-at-ci-idc69f05e0` | `check-merge-window-ci-some-landed-at-ci-idc69f05e0-some-landed-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[48] someStackLandedAtCi` | ci/simulate | `merge-window-ci-some-stack-landed-at-ci-id2372cbe6` | `check-merge-window-ci-some-stack-landed-at-ci-id2372cbe6-some-stack-landed-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[49] someStackHeldAtCi` | ci/simulate | `merge-window-ci-some-stack-held-at-ci-id4540e645` | `check-merge-window-ci-some-stack-held-at-ci-id4540e645-some-stack-held-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[50] someGaveWayAtCi` | ci/simulate | `merge-window-ci-some-gave-way-at-ci-idfe74c148` | `check-merge-window-ci-some-gave-way-at-ci-idfe74c148-some-gave-way-at-ci` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=rust, samples=2000, max-steps=15, seed=6540` | heap=-, workers=1, 600s |  |
| `properties[51] verdictAgreesWithTheModel` | ci/go-tests | `merge-window-ci-verdict-agrees-with-the-model-id57ac7084` | `check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-verdict-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[13] code-board-order-reversed -> properties[51] verdictAgreesWithTheModel` | ci/go-tests | `merge-window-ci-verdict-agrees-with-the-model-id57ac7084` | `check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-fault-code-board-order-reversed` | `aggregate or named Go comparison; intended disagreement test=TestVerdictAgreesWithTheModel/boardOrderInProject kind=verdict reach=1 pr=4 head=4 model=held code=free` | heap=-, workers=1, 600s | `check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-verdict-agrees-with-the-model` |
| `faults[14] code-approval-alone -> properties[51] verdictAgreesWithTheModel` | ci/go-tests | `merge-window-ci-verdict-agrees-with-the-model-id57ac7084` | `check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-fault-code-approval-alone` | `aggregate or named Go comparison; intended disagreement test=TestVerdictAgreesWithTheModel/failedHolderCheck kind=verdict reach=1 pr=4 head=4 model=free code=held` | heap=-, workers=1, 600s | `check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-verdict-agrees-with-the-model` |
| `faults[15] code-base-conflict-ready -> properties[51] verdictAgreesWithTheModel` | ci/go-tests | `merge-window-ci-verdict-agrees-with-the-model-id57ac7084` | `check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-fault-code-base-conflict-ready` | `aggregate or named Go comparison; intended disagreement test=TestVerdictAgreesWithTheModel/baseConflictHolderCleared kind=verdict reach=1 pr=4 head=4 model=free code=held` | heap=-, workers=1, 600s | `check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-verdict-agrees-with-the-model` |
| `properties[52] windowSequenceAgreesWithTheModel` | ci/go-tests | `merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a` | `check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-window-sequence-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[16] code-reconcile-returns-before-read -> properties[52] windowSequenceAgreesWithTheModel` | ci/go-tests | `merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a` | `check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-fault-code-reconcile-returns-before-read` | `aggregate or named Go comparison; intended disagreement kind=records step=reconcile` | heap=-, workers=1, 600s | `check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-window-sequence-agrees-with-the-model` |
| `faults[17] code-window-dequeues -> properties[52] windowSequenceAgreesWithTheModel` | ci/go-tests | `merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a` | `check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-fault-code-window-dequeues` | `aggregate or named Go comparison; intended disagreement kind=dequeue step=evaluate` | heap=-, workers=1, 600s | `check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-window-sequence-agrees-with-the-model` |
| `properties[53] capturedTraceIsAcceptedByTheModel` | ci/go-tests | `merge-window-ci-captured-trace-is-accepted-by-the-model-idb2b6b082` | `check-merge-window-ci-captured-trace-is-accepted-by-the-model-idb2b6b082-captured-trace-is-accepted-by-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `properties[54] conflictOnlySampleTakesEveryNonOrderEvent` | ci/go-tests | `merge-window-ci-conflict-only-sample-takes-every-non-order-event-ida52ec5d6` | `check-merge-window-ci-conflict-only-sample-takes-every-non-order-event-ida52ec5d6-conflict-only-sample-takes-every-non-order-event` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `properties[55] stackJoinAgreesWithTheModel` | ci/go-tests | `merge-window-ci-stack-join-agrees-with-the-model-idb973e34b` | `check-merge-window-ci-stack-join-agrees-with-the-model-idb973e34b-stack-join-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[18] code-stack-join-skipped -> properties[55] stackJoinAgreesWithTheModel` | ci/go-tests | `merge-window-ci-stack-join-agrees-with-the-model-idb973e34b` | `check-merge-window-ci-stack-join-agrees-with-the-model-idb973e34b-fault-code-stack-join-skipped` | `aggregate or named Go comparison; intended disagreement test=TestStackJoinAgreesWithTheModel kind=verdict reach=1 pr=4 head=4 model=free code=held` | heap=-, workers=1, 600s | `check-merge-window-ci-stack-join-agrees-with-the-model-idb973e34b-stack-join-agrees-with-the-model` |
| `properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | ci/go-tests | `merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b` | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-window-cap-tail-and-never-read-agree-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[19] code-tail-removes-building -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | ci/go-tests | `merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b` | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-tail-removes-building` | `aggregate or named Go comparison; intended disagreement kind=tail-dequeue step=removeTail` | heap=-, workers=1, 600s | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-window-cap-tail-and-never-read-agree-with-the-model` |
| `faults[20] code-tail-ignores-cap -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | ci/go-tests | `merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b` | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-tail-ignores-cap` | `aggregate or named Go comparison; intended disagreement kind=tail-without-cap` | heap=-, workers=1, 600s | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-window-cap-tail-and-never-read-agree-with-the-model` |
| `faults[21] code-cap-not-applied -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | ci/go-tests | `merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b` | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-cap-not-applied` | `aggregate or named Go comparison; intended disagreement kind=check model=waits-for-cap` | heap=-, workers=1, 600s | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-window-cap-tail-and-never-read-agree-with-the-model` |
| `faults[22] code-never-read-no-give-way -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | ci/go-tests | `merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b` | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-never-read-no-give-way` | `aggregate or named Go comparison; intended disagreement kind=check model=gives-way` | heap=-, workers=1, 600s | `check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-window-cap-tail-and-never-read-agree-with-the-model` |
| `properties[57] windowCarryAgreesWithTheModel` | ci/go-tests | `merge-window-ci-window-carry-agrees-with-the-model-ide0edf014` | `check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-window-carry-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[23] code-carry-across-resolution -> properties[57] windowCarryAgreesWithTheModel` | ci/go-tests | `merge-window-ci-window-carry-agrees-with-the-model-ide0edf014` | `check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-fault-code-carry-across-resolution` | `aggregate or named Go comparison; intended disagreement test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsNewApproval kind=readiness reach=1 pr=2 head=6 model=barred code=ready` | heap=-, workers=1, 600s | `check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-window-carry-agrees-with-the-model` |
| Added binding: `code-carry-needs-no-independent-read -> windowCarryAgreesWithTheModel` | ci/go-tests | `merge-window-ci-window-carry-agrees-with-the-model-ide0edf014` | `check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-fault-code-carry-needs-no-independent-read` | `TestWindowCarryAgreesWithTheModel`, full comparison through `//packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test`; intended disagreement `test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsIndependentReview kind=readiness reach=2 pr=2 head=6 model=barred code=ready` | heap=-, workers=1, 600s; whole leg 5m | `check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-window-carry-agrees-with-the-model` |
| `typecheck stage, merge_window_checks.qnt` | ci/typecheck | `merge-window-ci-typecheck-merge-window-checks-qnt-id07d318ef` | `check-merge-window-ci-typecheck-merge-window-checks-qnt-id07d318ef-typechecks` | `main=merge_window_checks.qnt` | heap=-, workers=1, 600s; whole leg 5m |  |
| `typecheck stage, merge_window_fast.qnt` | ci/typecheck | `merge-window-ci-typecheck-merge-window-fast-qnt-id05caee46` | `check-merge-window-ci-typecheck-merge-window-fast-qnt-id05caee46-typechecks` | `main=merge_window_fast.qnt` | heap=-, workers=1, 600s; whole leg 5m |  |
| `quint.tests[0] merge_window_test.qnt` | ci/test | `merge-window-ci-test-merge-window-test-qnt-id4116665f` | `check-merge-window-ci-test-merge-window-test-qnt-id4116665f-tests` | `main=merge_window_test.qnt, module=merge_window_test, backend=rust, samples=2000, seed=6540` | heap=-, workers=1, 600s; whole leg 5m |  |
| Added regression: `merge_window_five_test` | ci/test | `merge-window-ci-test-merge-window-test-qnt-id4116665f` | `check-merge-window-ci-test-merge-window-test-qnt-id4116665f-five-request-tests` | `main=merge_window_test.qnt, module=merge_window_five_test, backend=rust, samples=2000, seed=6540` | heap=-, workers=1, 600s; whole leg 5m |  |
| `quint.tests[1] merge_window_fast_test.qnt` | ci/test | `merge-window-ci-test-merge-window-fast-test-qnt-id066e7cdb` | `check-merge-window-ci-test-merge-window-fast-test-qnt-id066e7cdb-tests` | `main=merge_window_fast_test.qnt, module=merge_window_fast_test, backend=rust, samples=2000, seed=6540` | heap=-, workers=1, 600s; whole leg 5m |  |
| `quint.tests[2] merge_window_deep_test.qnt` | ci/test | `merge-window-ci-test-merge-window-deep-test-qnt-id0c06a66e` | `check-merge-window-ci-test-merge-window-deep-test-qnt-id0c06a66e-tests` | `main=merge_window_deep_test.qnt, module=merge_window_deep_test, backend=rust, samples=2000, seed=6540` | heap=-, workers=1, 600s; whole leg 5m |  |
| Added control: placement of the merge-window model | ci/placement | `merge-window-ci-placement-id50352d01` | `check-merge-window-ci-placement-id50352d01-placement` | `model=merge-window, native step file, caller workflow, spec declarations` | no checker; whole leg 5m |  |
| `properties[0] entryRespectsCurrent` | deep/simulate | `merge-window-deep-entry-respects-current-id4eae146a` | `check-merge-window-deep-entry-respects-current-id4eae146a-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[0] entryRespectsCurrent` | deep/simulate | `merge-window-deep-entry-respects-current-fault-unread-as-none-id88100af1` | `check-merge-window-deep-entry-respects-current-fault-unread-as-none-id88100af1-baseline-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[3] unread-as-none -> properties[0] entryRespectsCurrent` | deep/simulate | `merge-window-deep-entry-respects-current-fault-unread-as-none-id88100af1` | `check-merge-window-deep-entry-respects-current-fault-unread-as-none-id88100af1-fault-unread-as-none` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-entry-respects-current-fault-unread-as-none-id88100af1-baseline-entry-respects-current` |
| `properties[0] entryRespectsCurrent` | deep/simulate | `merge-window-deep-entry-respects-current-fault-top-layer-only-idd4a21f5c` | `check-merge-window-deep-entry-respects-current-fault-top-layer-only-idd4a21f5c-baseline-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[7] top-layer-only -> properties[0] entryRespectsCurrent` | deep/simulate | `merge-window-deep-entry-respects-current-fault-top-layer-only-idd4a21f5c` | `check-merge-window-deep-entry-respects-current-fault-top-layer-only-idd4a21f5c-fault-top-layer-only` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-entry-respects-current-fault-top-layer-only-idd4a21f5c-baseline-entry-respects-current` |
| `properties[1] holdersReady` | deep/simulate | `merge-window-deep-holders-ready-idb2cc6100` | `check-merge-window-deep-holders-ready-idb2cc6100-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[2] holdersHigher` | deep/simulate | `merge-window-deep-holders-higher-id69b1deca` | `check-merge-window-deep-holders-higher-id69b1deca-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[2] holdersHigher` | deep/simulate | `merge-window-deep-holders-higher-fault-per-layer-rank-id7c304df8` | `check-merge-window-deep-holders-higher-fault-per-layer-rank-id7c304df8-baseline-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[9] per-layer-rank -> properties[2] holdersHigher` | deep/simulate | `merge-window-deep-holders-higher-fault-per-layer-rank-id7c304df8` | `check-merge-window-deep-holders-higher-fault-per-layer-rank-id7c304df8-fault-per-layer-rank` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-holders-higher-fault-per-layer-rank-id7c304df8-baseline-holders-higher` |
| `properties[3] holdersConflict` | deep/simulate | `merge-window-deep-holders-conflict-id4c389d1f` | `check-merge-window-deep-holders-conflict-id4c389d1f-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[3] holdersConflict` | deep/simulate | `merge-window-deep-holders-conflict-fault-ignore-conflicts-id1aa46c42` | `check-merge-window-deep-holders-conflict-fault-ignore-conflicts-id1aa46c42-baseline-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[4] ignore-conflicts -> properties[3] holdersConflict` | deep/simulate | `merge-window-deep-holders-conflict-fault-ignore-conflicts-id1aa46c42` | `check-merge-window-deep-holders-conflict-fault-ignore-conflicts-id1aa46c42-fault-ignore-conflicts` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-holders-conflict-fault-ignore-conflicts-id1aa46c42-baseline-holders-conflict` |
| `properties[4] highestNeverHeld` | deep/simulate | `merge-window-deep-highest-never-held-id3b437967` | `check-merge-window-deep-highest-never-held-id3b437967-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[5] windowNeverDequeues` | deep/simulate | `merge-window-deep-window-never-dequeues-idafc8542c` | `check-merge-window-deep-window-never-dequeues-idafc8542c-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[6] stackNeverHoldsItself` | deep/simulate | `merge-window-deep-stack-never-holds-itself-ide4b4871e` | `check-merge-window-deep-stack-never-holds-itself-ide4b4871e-stack-never-holds-itself` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[6] stackNeverHoldsItself` | deep/simulate | `merge-window-deep-stack-never-holds-itself-fault-no-stacks-id4e1d6c87` | `check-merge-window-deep-stack-never-holds-itself-fault-no-stacks-id4e1d6c87-baseline-stack-never-holds-itself` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[8] no-stacks -> properties[6] stackNeverHoldsItself` | deep/simulate | `merge-window-deep-stack-never-holds-itself-fault-no-stacks-id4e1d6c87` | `check-merge-window-deep-stack-never-holds-itself-fault-no-stacks-id4e1d6c87-fault-no-stacks` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-stack-never-holds-itself-fault-no-stacks-id4e1d6c87-baseline-stack-never-holds-itself` |
| `properties[6] stackNeverHoldsItself` | deep/simulate | `merge-window-deep-stack-never-holds-itself-fault-same-stack-alias-id2a148b7b` | `check-merge-window-deep-stack-never-holds-itself-fault-same-stack-alias-id2a148b7b-baseline-stack-never-holds-itself` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[11] same-stack-alias -> properties[6] stackNeverHoldsItself` | deep/simulate | `merge-window-deep-stack-never-holds-itself-fault-same-stack-alias-id2a148b7b` | `check-merge-window-deep-stack-never-holds-itself-fault-same-stack-alias-id2a148b7b-fault-same-stack-alias` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-stack-never-holds-itself-fault-same-stack-alias-id2a148b7b-baseline-stack-never-holds-itself` |
| `properties[7] queuedConflictNeverFree` | deep/simulate | `merge-window-deep-queued-conflict-never-free-id2b84709c` | `check-merge-window-deep-queued-conflict-never-free-id2b84709c-queued-conflict-never-free` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[7] queuedConflictNeverFree` | deep/simulate | `merge-window-deep-queued-conflict-never-free-fault-no-queue-hold-id856ef7ab` | `check-merge-window-deep-queued-conflict-never-free-fault-no-queue-hold-id856ef7ab-baseline-queued-conflict-never-free` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[5] no-queue-hold -> properties[7] queuedConflictNeverFree` | deep/simulate | `merge-window-deep-queued-conflict-never-free-fault-no-queue-hold-id856ef7ab` | `check-merge-window-deep-queued-conflict-never-free-fault-no-queue-hold-id856ef7ab-fault-no-queue-hold` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-queued-conflict-never-free-fault-no-queue-hold-id856ef7ab-baseline-queued-conflict-never-free` |
| `properties[8] noRaceInOneTransition` | deep/simulate | `merge-window-deep-no-race-in-one-transition-id8923e440` | `check-merge-window-deep-no-race-in-one-transition-id8923e440-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[9] capRespected` | deep/simulate | `merge-window-deep-cap-respected-idb35c85ad` | `check-merge-window-deep-cap-respected-idb35c85ad-cap-respected` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[9] capRespected` | deep/simulate | `merge-window-deep-cap-respected-fault-no-cap-id48e263ac` | `check-merge-window-deep-cap-respected-fault-no-cap-id48e263ac-baseline-cap-respected` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[39] no-cap -> properties[9] capRespected` | deep/simulate | `merge-window-deep-cap-respected-fault-no-cap-id48e263ac` | `check-merge-window-deep-cap-respected-fault-no-cap-id48e263ac-fault-no-cap` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-cap-respected-fault-no-cap-id48e263ac-baseline-cap-respected` |
| `properties[10] capByRank` | deep/simulate | `merge-window-deep-cap-by-rank-ide3a61923` | `check-merge-window-deep-cap-by-rank-ide3a61923-cap-by-rank` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[10] capByRank` | deep/simulate | `merge-window-deep-cap-by-rank-fault-cap-lowest-first-id1894665d` | `check-merge-window-deep-cap-by-rank-fault-cap-lowest-first-id1894665d-baseline-cap-by-rank` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[40] cap-lowest-first -> properties[10] capByRank` | deep/simulate | `merge-window-deep-cap-by-rank-fault-cap-lowest-first-id1894665d` | `check-merge-window-deep-cap-by-rank-fault-cap-lowest-first-id1894665d-fault-cap-lowest-first` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-cap-by-rank-fault-cap-lowest-first-id1894665d-baseline-cap-by-rank` |
| `properties[11] giveWayOnlyPastReadGap` | deep/simulate | `merge-window-deep-give-way-only-past-read-gap-idaea72cb2` | `check-merge-window-deep-give-way-only-past-read-gap-idaea72cb2-give-way-only-past-read-gap` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[11] giveWayOnlyPastReadGap` | deep/simulate | `merge-window-deep-give-way-only-past-read-gap-fault-early-give-way-id42ac4f41` | `check-merge-window-deep-give-way-only-past-read-gap-fault-early-give-way-id42ac4f41-baseline-give-way-only-past-read-gap` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[41] early-give-way -> properties[11] giveWayOnlyPastReadGap` | deep/simulate | `merge-window-deep-give-way-only-past-read-gap-fault-early-give-way-id42ac4f41` | `check-merge-window-deep-give-way-only-past-read-gap-fault-early-give-way-id42ac4f41-fault-early-give-way` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-deep-give-way-only-past-read-gap-fault-early-give-way-id42ac4f41-baseline-give-way-only-past-read-gap` |
| `properties[21] noRace` | deep/simulate | `merge-window-deep-no-race-id2e4eeba5` | `check-merge-window-deep-no-race-id2e4eeba5-no-race` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[22] noRaceInTwoTransitions` | deep/simulate | `merge-window-deep-no-race-in-two-transitions-idba8c1e1a` | `check-merge-window-deep-no-race-in-two-transitions-idba8c1e1a-no-race-in-two-transitions` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[23] someEntered` | deep/simulate | `merge-window-deep-some-entered-idcac878c8` | `check-merge-window-deep-some-entered-idcac878c8-some-entered` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[24] someHeld` | deep/simulate | `merge-window-deep-some-held-idb204e12d` | `check-merge-window-deep-some-held-idb204e12d-some-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[25] someFreed` | deep/simulate | `merge-window-deep-some-freed-idf35e4f0a` | `check-merge-window-deep-some-freed-idf35e4f0a-some-freed` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[26] someLanded` | deep/simulate | `merge-window-deep-some-landed-id989aa76e` | `check-merge-window-deep-some-landed-id989aa76e-some-landed` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[27] someStackLanded` | deep/simulate | `merge-window-deep-some-stack-landed-idc937629d` | `check-merge-window-deep-some-stack-landed-idc937629d-some-stack-landed` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[28] someStackHeld` | deep/simulate | `merge-window-deep-some-stack-held-idf3af23be` | `check-merge-window-deep-some-stack-held-idf3af23be-some-stack-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[29] someGaveWay` | deep/simulate | `merge-window-deep-some-gave-way-id28c5f9c6` | `check-merge-window-deep-some-gave-way-id28c5f9c6-some-gave-way` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[51] verdictAgreesWithTheModel` | deep/go-tests | `merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26` | `check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-verdict-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[13] code-board-order-reversed -> properties[51] verdictAgreesWithTheModel` | deep/go-tests | `merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26` | `check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-fault-code-board-order-reversed` | `aggregate or named Go comparison; intended disagreement test=TestVerdictAgreesWithTheModel/boardOrderInProject kind=verdict reach=1 pr=4 head=4 model=held code=free` | heap=-, workers=1, 600s | `check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-verdict-agrees-with-the-model` |
| `faults[14] code-approval-alone -> properties[51] verdictAgreesWithTheModel` | deep/go-tests | `merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26` | `check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-fault-code-approval-alone` | `aggregate or named Go comparison; intended disagreement test=TestVerdictAgreesWithTheModel/failedHolderCheck kind=verdict reach=1 pr=4 head=4 model=free code=held` | heap=-, workers=1, 600s | `check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-verdict-agrees-with-the-model` |
| `faults[15] code-base-conflict-ready -> properties[51] verdictAgreesWithTheModel` | deep/go-tests | `merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26` | `check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-fault-code-base-conflict-ready` | `aggregate or named Go comparison; intended disagreement test=TestVerdictAgreesWithTheModel/baseConflictHolderCleared kind=verdict reach=1 pr=4 head=4 model=free code=held` | heap=-, workers=1, 600s | `check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-verdict-agrees-with-the-model` |
| `properties[52] windowSequenceAgreesWithTheModel` | deep/go-tests | `merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32` | `check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-window-sequence-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[16] code-reconcile-returns-before-read -> properties[52] windowSequenceAgreesWithTheModel` | deep/go-tests | `merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32` | `check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-fault-code-reconcile-returns-before-read` | `aggregate or named Go comparison; intended disagreement kind=records step=reconcile` | heap=-, workers=1, 600s | `check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-window-sequence-agrees-with-the-model` |
| `faults[17] code-window-dequeues -> properties[52] windowSequenceAgreesWithTheModel` | deep/go-tests | `merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32` | `check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-fault-code-window-dequeues` | `aggregate or named Go comparison; intended disagreement kind=dequeue step=evaluate` | heap=-, workers=1, 600s | `check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-window-sequence-agrees-with-the-model` |
| `properties[53] capturedTraceIsAcceptedByTheModel` | deep/go-tests | `merge-window-deep-captured-trace-is-accepted-by-the-model-idf70bf417` | `check-merge-window-deep-captured-trace-is-accepted-by-the-model-idf70bf417-captured-trace-is-accepted-by-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `properties[54] conflictOnlySampleTakesEveryNonOrderEvent` | deep/go-tests | `merge-window-deep-conflict-only-sample-takes-every-non-order-event-id839744d3` | `check-merge-window-deep-conflict-only-sample-takes-every-non-order-event-id839744d3-conflict-only-sample-takes-every-non-order-event` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `properties[55] stackJoinAgreesWithTheModel` | deep/go-tests | `merge-window-deep-stack-join-agrees-with-the-model-id2995d467` | `check-merge-window-deep-stack-join-agrees-with-the-model-id2995d467-stack-join-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[18] code-stack-join-skipped -> properties[55] stackJoinAgreesWithTheModel` | deep/go-tests | `merge-window-deep-stack-join-agrees-with-the-model-id2995d467` | `check-merge-window-deep-stack-join-agrees-with-the-model-id2995d467-fault-code-stack-join-skipped` | `aggregate or named Go comparison; intended disagreement test=TestStackJoinAgreesWithTheModel kind=verdict reach=1 pr=4 head=4 model=free code=held` | heap=-, workers=1, 600s | `check-merge-window-deep-stack-join-agrees-with-the-model-id2995d467-stack-join-agrees-with-the-model` |
| `properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | deep/go-tests | `merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399` | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-window-cap-tail-and-never-read-agree-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[19] code-tail-removes-building -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | deep/go-tests | `merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399` | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-tail-removes-building` | `aggregate or named Go comparison; intended disagreement kind=tail-dequeue step=removeTail` | heap=-, workers=1, 600s | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-window-cap-tail-and-never-read-agree-with-the-model` |
| `faults[20] code-tail-ignores-cap -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | deep/go-tests | `merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399` | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-tail-ignores-cap` | `aggregate or named Go comparison; intended disagreement kind=tail-without-cap` | heap=-, workers=1, 600s | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-window-cap-tail-and-never-read-agree-with-the-model` |
| `faults[21] code-cap-not-applied -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | deep/go-tests | `merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399` | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-cap-not-applied` | `aggregate or named Go comparison; intended disagreement kind=check model=waits-for-cap` | heap=-, workers=1, 600s | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-window-cap-tail-and-never-read-agree-with-the-model` |
| `faults[22] code-never-read-no-give-way -> properties[56] windowCapTailAndNeverReadAgreeWithTheModel` | deep/go-tests | `merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399` | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-never-read-no-give-way` | `aggregate or named Go comparison; intended disagreement kind=check model=gives-way` | heap=-, workers=1, 600s | `check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-window-cap-tail-and-never-read-agree-with-the-model` |
| `properties[57] windowCarryAgreesWithTheModel` | deep/go-tests | `merge-window-deep-window-carry-agrees-with-the-model-id3ca09367` | `check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-window-carry-agrees-with-the-model` | `aggregate or named Go comparison` | heap=-, workers=1, 600s |  |
| `faults[23] code-carry-across-resolution -> properties[57] windowCarryAgreesWithTheModel` | deep/go-tests | `merge-window-deep-window-carry-agrees-with-the-model-id3ca09367` | `check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-fault-code-carry-across-resolution` | `aggregate or named Go comparison; intended disagreement test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsNewApproval kind=readiness reach=1 pr=2 head=6 model=barred code=ready` | heap=-, workers=1, 600s | `check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-window-carry-agrees-with-the-model` |
| Added binding: `code-carry-needs-no-independent-read -> windowCarryAgreesWithTheModel` | deep/go-tests | `merge-window-deep-window-carry-agrees-with-the-model-id3ca09367` | `check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-fault-code-carry-needs-no-independent-read` | `TestWindowCarryAgreesWithTheModel`, full comparison through `//packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test`; intended disagreement `test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsIndependentReview kind=readiness reach=2 pr=2 head=6 model=barred code=ready` | heap=-, workers=1, 600s; whole leg 350m | `check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-window-carry-agrees-with-the-model` |
| `typecheck stage, merge_window_checks.qnt` | deep/typecheck | `merge-window-deep-typecheck-merge-window-checks-qnt-id6072136e` | `check-merge-window-deep-typecheck-merge-window-checks-qnt-id6072136e-typechecks` | `main=merge_window_checks.qnt` | heap=-, workers=1, 600s; whole leg 15m |  |
| `typecheck stage, merge_window_deep.qnt` | deep/typecheck | `merge-window-deep-typecheck-merge-window-deep-qnt-idbfd037e0` | `check-merge-window-deep-typecheck-merge-window-deep-qnt-idbfd037e0-typechecks` | `main=merge_window_deep.qnt` | heap=-, workers=1, 600s; whole leg 15m |  |
| `typecheck stage, merge_window_fast.qnt` | deep/typecheck | `merge-window-deep-typecheck-merge-window-fast-qnt-iddd66c295` | `check-merge-window-deep-typecheck-merge-window-fast-qnt-iddd66c295-typechecks` | `main=merge_window_fast.qnt` | heap=-, workers=1, 600s; whole leg 15m |  |
| `typecheck stage, race_bounds.qnt` | deep/typecheck | `merge-window-deep-typecheck-race-bounds-qnt-id12c7c82f` | `check-merge-window-deep-typecheck-race-bounds-qnt-id12c7c82f-typechecks` | `main=race_bounds.qnt` | heap=-, workers=1, 600s; whole leg 15m |  |
| `typecheck stage, temporal_scenarios.qnt` | deep/typecheck | `merge-window-deep-typecheck-temporal-scenarios-qnt-idd0506e80` | `check-merge-window-deep-typecheck-temporal-scenarios-qnt-idd0506e80-typechecks` | `main=temporal_scenarios.qnt` | heap=-, workers=1, 600s; whole leg 15m |  |
| `quint.tests[0] merge_window_test.qnt` | deep/test | `merge-window-deep-test-merge-window-test-qnt-id397e5db6` | `check-merge-window-deep-test-merge-window-test-qnt-id397e5db6-tests` | `main=merge_window_test.qnt, module=merge_window_test, backend=rust, samples=50000, seed=new, printed` | heap=-, workers=1, 600s; whole leg 15m |  |
| Added regression: `merge_window_five_test` | deep/test | `merge-window-deep-test-merge-window-test-qnt-id397e5db6` | `check-merge-window-deep-test-merge-window-test-qnt-id397e5db6-five-request-tests` | `main=merge_window_test.qnt, module=merge_window_five_test, backend=rust, samples=50000, seed=new, printed` | heap=-, workers=1, 600s; whole leg 15m |  |
| `quint.tests[1] merge_window_fast_test.qnt` | deep/test | `merge-window-deep-test-merge-window-fast-test-qnt-id2d18bbcb` | `check-merge-window-deep-test-merge-window-fast-test-qnt-id2d18bbcb-tests` | `main=merge_window_fast_test.qnt, module=merge_window_fast_test, backend=rust, samples=50000, seed=new, printed` | heap=-, workers=1, 600s; whole leg 15m |  |
| `quint.tests[2] merge_window_deep_test.qnt` | deep/test | `merge-window-deep-test-merge-window-deep-test-qnt-id69cb7406` | `check-merge-window-deep-test-merge-window-deep-test-qnt-id69cb7406-tests` | `main=merge_window_deep_test.qnt, module=merge_window_deep_test, backend=rust, samples=50000, seed=new, printed` | heap=-, workers=1, 600s; whole leg 15m |  |
| `properties[92] inductiveInvariantAtInit` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=apalache, steps=0` | heap=40G, workers=8, 410s |  |
| `properties[93] entryRespectsCurrentFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[94] holdersReadyFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[95] holdersHigherFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[96] holdersConflictFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[97] highestNeverHeldFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[98] windowNeverDequeuesFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[99] stackNeverHoldsItselfFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[100] queuedConflictNeverFreeFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[101] capRespectedFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[102] capByRankFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[103] giveWayOnlyPastReadGapFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[104] noRaceInOneTransitionFromInductiveStart` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=60G, workers=8, 2200s |  |
| `properties[107] inductiveInvariantStepEnvironment` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=stepEnvironment, backend=apalache, steps=1` | heap=200G, workers=8, 16200s |  |
| `properties[108] inductiveInvariantStepEvaluate` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=stepEvaluate, backend=apalache, steps=1` | heap=200G, workers=8, 16200s |  |
| `properties[109] inductiveInvariantStepReconcile` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=stepReconcile, backend=apalache, steps=1` | heap=200G, workers=8, 16200s |  |
| `properties[110] inductiveInvariantStepEnter` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=stepEnter, backend=apalache, steps=1` | heap=200G, workers=8, 16200s |  |
| `properties[111] inductiveInvariantStepQueue` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=stepQueue, backend=apalache, steps=1` | heap=200G, workers=8, 16200s |  |
| `properties[112] inductiveInvariantStepStutter` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=stepStutter, backend=apalache, steps=1` | heap=200G, workers=8, 16200s |  |
| `properties[185] inductiveInvariantStepRemoveTail` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=stepRemoveTail, backend=apalache, steps=1` | heap=200G, workers=8, 16200s |  |
| `properties[0] entryRespectsCurrent` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-from-inductive-start` |
| `properties[1] holdersReady` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-from-inductive-start` |
| `properties[2] holdersHigher` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-from-inductive-start` |
| `properties[3] holdersConflict` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-from-inductive-start` |
| `properties[4] highestNeverHeld` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-from-inductive-start` |
| `properties[5] windowNeverDequeues` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-from-inductive-start` |
| `properties[6] stackNeverHoldsItself` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-from-inductive-start` |
| `properties[7] queuedConflictNeverFree` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-from-inductive-start` |
| `properties[8] noRaceInOneTransition` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-from-inductive-start` |
| `properties[9] capRespected` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-from-inductive-start` |
| `properties[10] capByRank` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-from-inductive-start` |
| `properties[11] giveWayOnlyPastReadGap` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-from-inductive-start` |
| `properties[58] entryRespectsCurrentDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-from-inductive-start` |
| `properties[59] holdersReadyDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-from-inductive-start` |
| `properties[60] holdersHigherDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-from-inductive-start` |
| `properties[61] holdersConflictDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-from-inductive-start` |
| `properties[62] highestNeverHeldDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-from-inductive-start` |
| `properties[63] windowNeverDequeuesDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-from-inductive-start` |
| `properties[64] noRaceInOneTransitionDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-from-inductive-start` |
| `properties[65] stackNeverHoldsItselfDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-from-inductive-start` |
| `properties[66] queuedConflictNeverFreeDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-from-inductive-start` |
| `properties[170] capRespectedDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-from-inductive-start` |
| `properties[171] capByRankDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-from-inductive-start` |
| `properties[172] giveWayOnlyPastReadGapDeep` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-deep` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-from-inductive-start` |
| `properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[1] holdersReady` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[2] holdersHigher` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[3] holdersConflict` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[3] unread-as-none -> properties[0] entryRespectsCurrent` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[3] unread-as-none -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[3] unread-as-none -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[3] unread-as-none -> properties[1] holdersReady` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[3] unread-as-none -> properties[3] holdersConflict` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[3] unread-as-none -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[3] unread-as-none -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[3] unread-as-none -> properties[0] entryRespectsCurrent, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[3] holdersConflict` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[1] holdersReady` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[4] ignore-conflicts -> properties[3] holdersConflict, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[7] queuedConflictNeverFree` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[1] holdersReady` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[3] holdersConflict` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition` |
| `faults[5] no-queue-hold -> properties[7] queuedConflictNeverFree, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-no-race-in-one-transition` |
| `faults[7] top-layer-only -> properties[0] entryRespectsCurrent` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-top-layer-only` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current` |
| `faults[7] top-layer-only -> properties[0] entryRespectsCurrent, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-top-layer-only-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-top-layer-only` |
| `faults[8] no-stacks -> properties[6] stackNeverHoldsItself` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-stacks` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself` |
| `faults[8] no-stacks -> properties[6] stackNeverHoldsItself, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-stacks-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-stacks` |
| `faults[9] per-layer-rank -> properties[2] holdersHigher` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-per-layer-rank` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher` |
| `faults[9] per-layer-rank -> properties[2] holdersHigher, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-per-layer-rank-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-per-layer-rank` |
| `faults[11] same-stack-alias -> properties[6] stackNeverHoldsItself` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-same-stack-alias` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself` |
| `faults[11] same-stack-alias -> properties[6] stackNeverHoldsItself, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-same-stack-alias-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-same-stack-alias` |
| `faults[34] reconcile-dequeues-deep -> properties[63] windowNeverDequeuesDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-reconcile-dequeues-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 180s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-deep` |
| `faults[34] reconcile-dequeues-deep -> properties[63] windowNeverDequeuesDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-reconcile-dequeues-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-reconcile-dequeues-deep` |
| `faults[35] lower-rank-holds-deep -> properties[62] highestNeverHeldDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-lower-rank-holds-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 140s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-deep` |
| `faults[35] lower-rank-holds-deep -> properties[62] highestNeverHeldDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-lower-rank-holds-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-lower-rank-holds-deep` |
| `faults[36] entry-collapses-race-deep -> properties[64] noRaceInOneTransitionDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-entry-collapses-race-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 180s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-deep` |
| `faults[36] entry-collapses-race-deep -> properties[64] noRaceInOneTransitionDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-entry-collapses-race-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-entry-collapses-race-deep` |
| `faults[39] no-cap -> properties[9] capRespected` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current` |
| `faults[39] no-cap -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current` |
| `faults[39] no-cap -> properties[9] capRespected, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap-observes-simulate-entry-respects-current` |
| `faults[40] cap-lowest-first -> properties[10] capByRank` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current` |
| `faults[40] cap-lowest-first -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current` |
| `faults[40] cap-lowest-first -> properties[10] capByRank, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first-observes-simulate-entry-respects-current` |
| `faults[41] early-give-way -> properties[11] giveWayOnlyPastReadGap` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current` |
| `faults[41] early-give-way -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current` |
| `faults[41] early-give-way -> properties[11] giveWayOnlyPastReadGap, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way`, `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way-observes-simulate-entry-respects-current` |
| `faults[63] approval-only-deep -> properties[59] holdersReadyDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-approval-only-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 140s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-deep` |
| `faults[63] approval-only-deep -> properties[59] holdersReadyDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-approval-only-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-approval-only-deep` |
| `faults[64] window-dequeues-deep -> properties[63] windowNeverDequeuesDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-window-dequeues-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 180s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-deep` |
| `faults[64] window-dequeues-deep -> properties[63] windowNeverDequeuesDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-window-dequeues-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-window-dequeues-deep` |
| `faults[65] unread-as-none-deep -> properties[58] entryRespectsCurrentDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 440s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-deep` |
| `faults[65] unread-as-none-deep -> properties[58] entryRespectsCurrentDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-deep` |
| `faults[66] ignore-conflicts-deep -> properties[61] holdersConflictDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 140s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-deep` |
| `faults[66] ignore-conflicts-deep -> properties[61] holdersConflictDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-deep` |
| `faults[82] base-conflict-ready-deep -> properties[59] holdersReadyDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-base-conflict-ready-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-deep` |
| `faults[82] base-conflict-ready-deep -> properties[59] holdersReadyDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-base-conflict-ready-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-base-conflict-ready-deep` |
| `faults[83] carry-across-resolution-deep -> properties[59] holdersReadyDeep` | deep/exhaustive | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-carry-across-resolution-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-deep` |
| `faults[83] carry-across-resolution-deep -> properties[59] holdersReadyDeep, complete observation matrix` | deep/aggregate | `holds:merge_window_deep.qnt:merge_window_deep` | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-carry-across-resolution-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-carry-across-resolution-deep` |
| `properties[12] staleBecomesCurrent` | deep/exhaustive | `staleBecomesCurrent` | `check-merge-window-row-stale-becomes-current-idc212d58f-stale-becomes-current` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `faults[0] own-push-only -> properties[12] staleBecomesCurrent` | deep/exhaustive | `staleBecomesCurrent` | `check-merge-window-row-stale-becomes-current-idc212d58f-fault-own-push-only` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-stale-becomes-current-idc212d58f-stale-becomes-current` |
| `faults[0] own-push-only -> properties[12] staleBecomesCurrent, complete observation matrix` | deep/aggregate | `staleBecomesCurrent` | `check-merge-window-row-stale-becomes-current-idc212d58f-fault-own-push-only-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-stale-becomes-current-idc212d58f-fault-own-push-only` |
| `properties[13] holderEventuallyReleased` | deep/exhaustive | `holderEventuallyReleased` | `check-merge-window-row-holder-eventually-released-idec8b4a73-holder-eventually-released` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `faults[28] never-release-holder -> properties[13] holderEventuallyReleased` | deep/exhaustive | `holderEventuallyReleased` | `check-merge-window-row-holder-eventually-released-idec8b4a73-fault-never-release-holder` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-holder-eventually-released-idec8b4a73-holder-eventually-released` |
| `faults[28] never-release-holder -> properties[13] holderEventuallyReleased, complete observation matrix` | deep/aggregate | `holderEventuallyReleased` | `check-merge-window-row-holder-eventually-released-idec8b4a73-fault-never-release-holder-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holder-eventually-released-idec8b4a73-fault-never-release-holder` |
| `properties[14] readyReachesQueue` | deep/exhaustive | `readyReachesQueue` | `check-merge-window-row-ready-reaches-queue-id435cc674-ready-reaches-queue` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `faults[27] entry-never-queues -> properties[14] readyReachesQueue` | deep/exhaustive | `readyReachesQueue` | `check-merge-window-row-ready-reaches-queue-id435cc674-fault-entry-never-queues` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-ready-reaches-queue-id435cc674-ready-reaches-queue` |
| `faults[27] entry-never-queues -> properties[14] readyReachesQueue, complete observation matrix` | deep/aggregate | `readyReachesQueue` | `check-merge-window-row-ready-reaches-queue-id435cc674-fault-entry-never-queues-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-ready-reaches-queue-id435cc674-fault-entry-never-queues` |
| `properties[15] topReachesQueue` | deep/exhaustive | `topReachesQueue` | `check-merge-window-row-top-reaches-queue-id92c2c1d9-top-reaches-queue` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `faults[6] shared-head-per-member -> properties[15] topReachesQueue` | deep/exhaustive | `topReachesQueue` | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-shared-head-per-member` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-top-reaches-queue-id92c2c1d9-top-reaches-queue` |
| `faults[6] shared-head-per-member -> properties[15] topReachesQueue, complete observation matrix` | deep/aggregate | `topReachesQueue` | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-shared-head-per-member-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-shared-head-per-member` |
| `faults[10] no-inheritance -> properties[15] topReachesQueue` | deep/exhaustive | `topReachesQueue` | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-no-inheritance` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-top-reaches-queue-id92c2c1d9-top-reaches-queue` |
| `faults[10] no-inheritance -> properties[15] topReachesQueue, complete observation matrix` | deep/aggregate | `topReachesQueue` | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-no-inheritance-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-no-inheritance` |
| `faults[12] same-stack-alias-deadlock -> properties[15] topReachesQueue` | deep/exhaustive | `topReachesQueue` | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-same-stack-alias-deadlock` | `main=merge_window_fast.qnt, module=merge_window_fast_top, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-top-reaches-queue-id92c2c1d9-top-reaches-queue` |
| `faults[12] same-stack-alias-deadlock -> properties[15] topReachesQueue, complete observation matrix` | deep/aggregate | `topReachesQueue` | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-same-stack-alias-deadlock-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-same-stack-alias-deadlock` |
| `properties[16] staleWithoutEvaluator` | deep/exhaustive | `staleWithoutEvaluator` | `check-merge-window-row-stale-without-evaluator-id105eb4dc-stale-without-evaluator` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `properties[17] staleWithoutReconcile` | deep/exhaustive | `staleWithoutReconcile` | `check-merge-window-row-stale-without-reconcile-id1ccfe05b-stale-without-reconcile` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `properties[18] holderWithoutEvaluator` | deep/exhaustive | `holderWithoutEvaluator` | `check-merge-window-row-holder-without-evaluator-iddd195207-holder-without-evaluator` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `properties[19] readyWithoutMerger` | deep/exhaustive | `readyWithoutMerger` | `check-merge-window-row-ready-without-merger-idaa1c4230-ready-without-merger` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `properties[20] topWithoutMerger` | deep/exhaustive | `topWithoutMerger` | `check-merge-window-row-top-without-merger-id358e2908-top-without-merger` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `properties[21] noRace` | deep/exhaustive | `noRace` | `check-merge-window-row-no-race-id9f9f117e-no-race` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[22] noRaceInTwoTransitions` | deep/exhaustive | `noRaceInTwoTransitions` | `check-merge-window-row-no-race-in-two-transitions-id27f82cd3-no-race-in-two-transitions` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[23] someEntered` | deep/exhaustive | `someEntered` | `check-merge-window-row-some-entered-id3e980eac-some-entered` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[24] someHeld` | deep/exhaustive | `someHeld` | `check-merge-window-row-some-held-id4434f929-some-held` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[25] someFreed` | deep/exhaustive | `someFreed` | `check-merge-window-row-some-freed-id343f28aa-some-freed` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[26] someLanded` | deep/exhaustive | `someLanded` | `check-merge-window-row-some-landed-idad3fff2e-some-landed` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[27] someStackLanded` | deep/exhaustive | `someStackLanded` | `check-merge-window-row-some-stack-landed-id189d611b-some-stack-landed` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[28] someStackHeld` | deep/exhaustive | `someStackHeld` | `check-merge-window-row-some-stack-held-id6b93e245-some-stack-held` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[29] someGaveWay` | deep/exhaustive | `someGaveWay` | `check-merge-window-row-some-gave-way-id85e65604-some-gave-way` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[67] staleBecomesCurrentDeep` | deep/exhaustive | `staleBecomesCurrentDeep` | `check-merge-window-row-stale-becomes-current-deep-id1b1f877a-stale-becomes-current-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 81000s |  |
| `faults[62] own-push-only-deep -> properties[67] staleBecomesCurrentDeep` | deep/exhaustive | `staleBecomesCurrentDeep` | `check-merge-window-row-stale-becomes-current-deep-id1b1f877a-fault-own-push-only-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 4820s | `check-merge-window-row-stale-becomes-current-deep-id1b1f877a-stale-becomes-current-deep` |
| `faults[62] own-push-only-deep -> properties[67] staleBecomesCurrentDeep, complete observation matrix` | deep/aggregate | `staleBecomesCurrentDeep` | `check-merge-window-row-stale-becomes-current-deep-id1b1f877a-fault-own-push-only-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-stale-becomes-current-deep-id1b1f877a-fault-own-push-only-deep` |
| `properties[68] holderEventuallyReleasedDeep` | deep/exhaustive | `holderEventuallyReleasedDeep` | `check-merge-window-row-holder-eventually-released-deep-id278f12b2-holder-eventually-released-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 81000s |  |
| `faults[38] never-release-holder-deep -> properties[68] holderEventuallyReleasedDeep` | deep/exhaustive | `holderEventuallyReleasedDeep` | `check-merge-window-row-holder-eventually-released-deep-id278f12b2-fault-never-release-holder-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 4820s | `check-merge-window-row-holder-eventually-released-deep-id278f12b2-holder-eventually-released-deep` |
| `faults[38] never-release-holder-deep -> properties[68] holderEventuallyReleasedDeep, complete observation matrix` | deep/aggregate | `holderEventuallyReleasedDeep` | `check-merge-window-row-holder-eventually-released-deep-id278f12b2-fault-never-release-holder-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holder-eventually-released-deep-id278f12b2-fault-never-release-holder-deep` |
| `properties[69] readyReachesQueueDeep` | deep/exhaustive | `readyReachesQueueDeep` | `check-merge-window-row-ready-reaches-queue-deep-id49793aa5-ready-reaches-queue-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 81000s |  |
| `faults[37] entry-never-queues-deep -> properties[69] readyReachesQueueDeep` | deep/exhaustive | `readyReachesQueueDeep` | `check-merge-window-row-ready-reaches-queue-deep-id49793aa5-fault-entry-never-queues-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 4820s | `check-merge-window-row-ready-reaches-queue-deep-id49793aa5-ready-reaches-queue-deep` |
| `faults[37] entry-never-queues-deep -> properties[69] readyReachesQueueDeep, complete observation matrix` | deep/aggregate | `readyReachesQueueDeep` | `check-merge-window-row-ready-reaches-queue-deep-id49793aa5-fault-entry-never-queues-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-ready-reaches-queue-deep-id49793aa5-fault-entry-never-queues-deep` |
| `properties[70] topReachesQueueDeep` | deep/exhaustive | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 81000s |  |
| `properties[0] entryRespectsCurrent` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[1] holdersReady` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[2] holdersHigher` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[3] holdersConflict` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[4] highestNeverHeld` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[5] windowNeverDequeues` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[8] noRaceInOneTransition` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[52] shared-head-per-member-at-deep -> properties[70] topReachesQueueDeep` | deep/exhaustive | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[2] holdersHigher` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[0] entryRespectsCurrent` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[1] holdersReady` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[3] holdersConflict` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[4] highestNeverHeld` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[5] windowNeverDequeues` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[8] noRaceInOneTransition` | deep/simulate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition` |
| `faults[52] shared-head-per-member-at-deep -> properties[70] topReachesQueueDeep, complete observation matrix` | deep/aggregate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-no-race-in-one-transition` |
| `faults[53] no-inheritance-at-deep -> properties[70] topReachesQueueDeep` | deep/exhaustive | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-no-inheritance-at-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep` |
| `faults[53] no-inheritance-at-deep -> properties[70] topReachesQueueDeep, complete observation matrix` | deep/aggregate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-no-inheritance-at-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-no-inheritance-at-deep` |
| `faults[54] same-stack-alias-deadlock-at-deep -> properties[70] topReachesQueueDeep` | deep/exhaustive | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-same-stack-alias-deadlock-at-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 300s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep` |
| `faults[54] same-stack-alias-deadlock-at-deep -> properties[70] topReachesQueueDeep, complete observation matrix` | deep/aggregate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-same-stack-alias-deadlock-at-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-same-stack-alias-deadlock-at-deep` |
| `faults[67] shared-head-per-member-deep -> properties[70] topReachesQueueDeep` | deep/exhaustive | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 54000s | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep` |
| `faults[67] shared-head-per-member-deep -> properties[70] topReachesQueueDeep, complete observation matrix` | deep/aggregate | `topReachesQueueDeep` | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-deep-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-deep` |
| `properties[71] staleWithoutEvaluatorDeep` | deep/exhaustive | `staleWithoutEvaluatorDeep` | `check-merge-window-row-stale-without-evaluator-deep-idb85daf22-stale-without-evaluator-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 5720s |  |
| `properties[72] staleWithoutReconcileDeep` | deep/exhaustive | `staleWithoutReconcileDeep` | `check-merge-window-row-stale-without-reconcile-deep-idacca0594-stale-without-reconcile-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 2970s |  |
| `properties[73] holderWithoutEvaluatorDeep` | deep/exhaustive | `holderWithoutEvaluatorDeep` | `check-merge-window-row-holder-without-evaluator-deep-idbdbd31d7-holder-without-evaluator-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 4740s |  |
| `properties[74] readyWithoutMergerDeep` | deep/exhaustive | `readyWithoutMergerDeep` | `check-merge-window-row-ready-without-merger-deep-id5348d65a-ready-without-merger-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1140s |  |
| `properties[75] topWithoutMergerDeep` | deep/exhaustive | `topWithoutMergerDeep` | `check-merge-window-row-top-without-merger-deep-id410e9591-top-without-merger-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1160s |  |
| `properties[76] noRaceDeep` | deep/exhaustive | `noRaceDeep` | `check-merge-window-row-no-race-deep-id86c17863-no-race-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 140s |  |
| `properties[77] noRaceInTwoTransitionsDeep` | deep/exhaustive | `noRaceInTwoTransitionsDeep` | `check-merge-window-row-no-race-in-two-transitions-deep-id03c9006c-no-race-in-two-transitions-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 120s |  |
| `properties[78] someEnteredDeep` | deep/exhaustive | `someEnteredDeep` | `check-merge-window-row-some-entered-deep-id432c393c-some-entered-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 120s |  |
| `properties[79] someHeldDeep` | deep/exhaustive | `someHeldDeep` | `check-merge-window-row-some-held-deep-id024784ab-some-held-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 140s |  |
| `properties[80] someFreedDeep` | deep/exhaustive | `someFreedDeep` | `check-merge-window-row-some-freed-deep-id48ea0edd-some-freed-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1140s |  |
| `properties[81] someLandedDeep` | deep/exhaustive | `someLandedDeep` | `check-merge-window-row-some-landed-deep-id8addbacb-some-landed-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 170s |  |
| `properties[82] staleBecomesCurrentWithinOne` | deep/exhaustive | `staleBecomesCurrentWithinOne` | `check-merge-window-row-stale-becomes-current-within-one-id37e0f10c-stale-becomes-current-within-one` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin1, backend=tlc` | heap=16G, workers=8, 18690s |  |
| `properties[83] holderEventuallyReleasedWithinOne` | deep/exhaustive | `holderEventuallyReleasedWithinOne` | `check-merge-window-row-holder-eventually-released-within-one-idffcda758-holder-eventually-released-within-one` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin1, backend=tlc` | heap=16G, workers=8, 18690s |  |
| `properties[84] readyReachesQueueWithinOne` | deep/exhaustive | `readyReachesQueueWithinOne` | `check-merge-window-row-ready-reaches-queue-within-one-id3b7f18e0-ready-reaches-queue-within-one` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin1, backend=tlc` | heap=16G, workers=8, 18690s |  |
| `properties[85] topReachesQueueWithinOne` | deep/exhaustive | `topReachesQueueWithinOne` | `check-merge-window-row-top-reaches-queue-within-one-ida65f33e6-top-reaches-queue-within-one` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin1, backend=tlc` | heap=16G, workers=8, 18690s |  |
| `properties[86] staleBecomesCurrentWithinTwo` | deep/exhaustive | `staleBecomesCurrentWithinTwo` | `check-merge-window-row-stale-becomes-current-within-two-idce8793f6-stale-becomes-current-within-two` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin2, backend=tlc` | heap=16G, workers=8, 23400s |  |
| `properties[87] holderEventuallyReleasedWithinTwo` | deep/exhaustive | `holderEventuallyReleasedWithinTwo` | `check-merge-window-row-holder-eventually-released-within-two-id7c732c84-holder-eventually-released-within-two` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin2, backend=tlc` | heap=16G, workers=8, 23400s |  |
| `properties[88] readyReachesQueueWithinTwo` | deep/exhaustive | `readyReachesQueueWithinTwo` | `check-merge-window-row-ready-reaches-queue-within-two-id534ff0ef-ready-reaches-queue-within-two` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin2, backend=tlc` | heap=16G, workers=8, 23400s |  |
| `properties[89] topReachesQueueWithinTwo` | deep/exhaustive | `topReachesQueueWithinTwo` | `check-merge-window-row-top-reaches-queue-within-two-ide980a5ce-top-reaches-queue-within-two` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin2, backend=tlc` | heap=16G, workers=8, 23400s |  |
| `properties[90] topReachesQueueWithinThree` | deep/exhaustive | `topReachesQueueWithinThree` | `check-merge-window-row-top-reaches-queue-within-three-id789d277e-top-reaches-queue-within-three` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin3, backend=tlc` | heap=16G, workers=8, 23400s |  |
| `faults[68] shared-head-per-member-within-three -> properties[90] topReachesQueueWithinThree` | deep/exhaustive | `topReachesQueueWithinThree` | `check-merge-window-row-top-reaches-queue-within-three-id789d277e-fault-shared-head-per-member-within-three` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin3, backend=tlc` | heap=16G, workers=8, 26040s | `check-merge-window-row-top-reaches-queue-within-three-id789d277e-top-reaches-queue-within-three` |
| `faults[68] shared-head-per-member-within-three -> properties[90] topReachesQueueWithinThree, complete observation matrix` | deep/aggregate | `topReachesQueueWithinThree` | `check-merge-window-row-top-reaches-queue-within-three-id789d277e-fault-shared-head-per-member-within-three-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-within-three-id789d277e-fault-shared-head-per-member-within-three` |
| `properties[91] topReachesQueueWithinFour` | deep/exhaustive | `topReachesQueueWithinFour` | `check-merge-window-row-top-reaches-queue-within-four-id4f374621-top-reaches-queue-within-four` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin4, backend=tlc` | heap=16G, workers=8, 23400s |  |
| `faults[69] shared-head-per-member-within-four -> properties[91] topReachesQueueWithinFour` | deep/exhaustive | `topReachesQueueWithinFour` | `check-merge-window-row-top-reaches-queue-within-four-id4f374621-fault-shared-head-per-member-within-four` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=stepWithin4, backend=tlc` | heap=16G, workers=8, 46800s | `check-merge-window-row-top-reaches-queue-within-four-id4f374621-top-reaches-queue-within-four` |
| `faults[69] shared-head-per-member-within-four -> properties[91] topReachesQueueWithinFour, complete observation matrix` | deep/aggregate | `topReachesQueueWithinFour` | `check-merge-window-row-top-reaches-queue-within-four-id4f374621-fault-shared-head-per-member-within-four-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-within-four-id4f374621-fault-shared-head-per-member-within-four` |
| `properties[105] noRaceFromInductiveStart` | deep/exhaustive | `noRaceFromInductiveStart` | `check-merge-window-row-no-race-from-inductive-start-id3710da1c-no-race-from-inductive-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=0` | heap=12G, workers=8, 150s |  |
| `properties[106] inductiveInvariantStep` | deep/exhaustive | `inductiveInvariantStep` | `check-merge-window-row-inductive-invariant-step-id62ac07be-inductive-invariant-step` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=1` | heap=200G, workers=8, 28800s |  |
| `faults[70] approval-only-inductive-step -> properties[106] inductiveInvariantStep` | deep/exhaustive | `inductiveInvariantStep` | `check-merge-window-row-inductive-invariant-step-id62ac07be-fault-approval-only-inductive-step` | `main=merge_window_deep.qnt, module=merge_window_deep, init=inductiveInit, step=step, backend=apalache, steps=1` | heap=200G, workers=8, 18720s | `check-merge-window-row-inductive-invariant-step-id62ac07be-inductive-invariant-step` |
| `faults[70] approval-only-inductive-step -> properties[106] inductiveInvariantStep, complete observation matrix` | deep/aggregate | `inductiveInvariantStep` | `check-merge-window-row-inductive-invariant-step-id62ac07be-fault-approval-only-inductive-step-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-inductive-invariant-step-id62ac07be-fault-approval-only-inductive-step` |
| `properties[113] holdersInvariantAtInit` | deep/exhaustive | `holdersInvariantAtInit` | `check-merge-window-row-holders-invariant-at-init-id31eaca05-holders-invariant-at-init` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[114] holdersReadyFromHoldersStart` | deep/exhaustive | `holdersReadyFromHoldersStart` | `check-merge-window-row-holders-ready-from-holders-start-idab8b71f2-holders-ready-from-holders-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[115] holdersHigherFromHoldersStart` | deep/exhaustive | `holdersHigherFromHoldersStart` | `check-merge-window-row-holders-higher-from-holders-start-idfe2e750d-holders-higher-from-holders-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[116] holdersConflictFromHoldersStart` | deep/exhaustive | `holdersConflictFromHoldersStart` | `check-merge-window-row-holders-conflict-from-holders-start-ida87f264f-holders-conflict-from-holders-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[117] highestNeverHeldFromHoldersStart` | deep/exhaustive | `highestNeverHeldFromHoldersStart` | `check-merge-window-row-highest-never-held-from-holders-start-id28208518-highest-never-held-from-holders-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[118] windowNeverDequeuesFromHoldersStart` | deep/exhaustive | `windowNeverDequeuesFromHoldersStart` | `check-merge-window-row-window-never-dequeues-from-holders-start-id7fbef983-window-never-dequeues-from-holders-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[119] queuedConflictNeverFreeFromHoldersStart` | deep/exhaustive | `queuedConflictNeverFreeFromHoldersStart` | `check-merge-window-row-queued-conflict-never-free-from-holders-st-id6aeccb6f-queued-conflict-never-free-from-holders-start` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[120] holdersStartIsEmpty` | deep/exhaustive | `holdersStartIsEmpty` | `check-merge-window-row-holders-start-is-empty-idc7e8a4d8-holders-start-is-empty` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=step, backend=apalache, steps=0` | heap=200G, workers=8, 13680s |  |
| `properties[121] holdersInvariantStepEnvironment` | deep/exhaustive | `holdersInvariantStepEnvironment` | `check-merge-window-row-holders-invariant-step-environment-id7df25d6c-holders-invariant-step-environment` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=stepEnvironment, backend=apalache, steps=1` | heap=200G, workers=8, 13680s |  |
| `properties[122] holdersInvariantStepEvaluate` | deep/exhaustive | `holdersInvariantStepEvaluate` | `check-merge-window-row-holders-invariant-step-evaluate-idff0eee59-holders-invariant-step-evaluate` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=stepEvaluate, backend=apalache, steps=1` | heap=200G, workers=8, 13680s |  |
| `properties[123] holdersInvariantStepReconcile` | deep/exhaustive | `holdersInvariantStepReconcile` | `check-merge-window-row-holders-invariant-step-reconcile-idbec3db28-holders-invariant-step-reconcile` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=stepReconcile, backend=apalache, steps=1` | heap=200G, workers=8, 13680s |  |
| `properties[124] holdersInvariantStepEnter` | deep/exhaustive | `holdersInvariantStepEnter` | `check-merge-window-row-holders-invariant-step-enter-id35579ca3-holders-invariant-step-enter` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=stepEnter, backend=apalache, steps=1` | heap=200G, workers=8, 13680s |  |
| `properties[125] holdersInvariantStepQueue` | deep/exhaustive | `holdersInvariantStepQueue` | `check-merge-window-row-holders-invariant-step-queue-idc4ed3165-holders-invariant-step-queue` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=stepQueue, backend=apalache, steps=1` | heap=200G, workers=8, 13680s |  |
| `properties[126] holdersInvariantStepStutter` | deep/exhaustive | `holdersInvariantStepStutter` | `check-merge-window-row-holders-invariant-step-stutter-idac4dba61-holders-invariant-step-stutter` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=stepStutter, backend=apalache, steps=1` | heap=200G, workers=8, 13680s |  |
| `properties[162] staleBecomesCurrentOnFailedHolder` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[163] holderEventuallyReleasedOnFailedHolder` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[164] readyReachesQueueOnFailedHolder` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[166] staleBecomesCurrentOnQueueOnly` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 70s |  |
| `properties[167] holderEventuallyReleasedOnQueueOnly` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 70s |  |
| `properties[168] readyReachesQueueOnQueueOnly` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 70s |  |
| `properties[127] entryRespectsCurrentOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 17200s |  |
| `properties[127] entryRespectsCurrentOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[128] holdersReadyOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[129] holdersHigherOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-higher-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[130] holdersConflictOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[131] highestNeverHeldOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-highest-never-held-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[132] windowNeverDequeuesOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[133] stackNeverHoldsItselfOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stack-never-holds-itself-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[134] queuedConflictNeverFreeOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[135] noRaceInOneTransitionOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-no-race-in-one-transition-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[174] capRespectedOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-cap-respected-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[175] capByRankOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-cap-by-rank-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[176] giveWayOnlyPastReadGapOnFixtures` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-give-way-only-past-read-gap-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold` |
| `properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[1] holdersReady` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[2] holdersHigher` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[3] holdersConflict` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[29] reconcile-dequeues-on-fixtures -> properties[132] windowNeverDequeuesOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-reconcile-dequeues-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures` |
| `faults[29] reconcile-dequeues-on-fixtures -> properties[132] windowNeverDequeuesOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-reconcile-dequeues-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-reconcile-dequeues-on-fixtures` |
| `faults[30] lower-rank-holds-on-fixtures -> properties[131] highestNeverHeldOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-highest-never-held-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-higher-on-fixtures` |
| `faults[30] lower-rank-holds-on-fixtures -> properties[129] holdersHigherOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures-observes-exhaustive-holders-higher-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-highest-never-held-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-higher-on-fixtures` |
| `faults[30] lower-rank-holds-on-fixtures -> properties[131] highestNeverHeldOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures-observes-exhaustive-holders-higher-on-fixtures` |
| `faults[31] entry-collapses-race-on-fixtures -> properties[135] noRaceInOneTransitionOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-entry-collapses-race-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-no-race-in-one-transition-on-fixtures` |
| `faults[31] entry-collapses-race-on-fixtures -> properties[135] noRaceInOneTransitionOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-entry-collapses-race-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-entry-collapses-race-on-fixtures` |
| `faults[56] approval-only-on-fixtures -> properties[128] holdersReadyOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[163] holderEventuallyReleasedOnFailedHolder` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[3] holdersConflict` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[162] staleBecomesCurrentOnFailedHolder` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-stale-becomes-current-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[164] readyReachesQueueOnFailedHolder` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder` |
| `faults[56] approval-only-on-fixtures -> properties[128] holdersReadyOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-no-race-in-one-transition`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-stale-becomes-current-on-failed-holder`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-failed-holder` |
| `faults[57] window-dequeues-on-fixtures -> properties[132] windowNeverDequeuesOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[167] holderEventuallyReleasedOnQueueOnly` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-holder-eventually-released-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[166] staleBecomesCurrentOnQueueOnly` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-stale-becomes-current-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[168] readyReachesQueueOnQueueOnly` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-ready-reaches-queue-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[1] holdersReady` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[3] holdersConflict` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[57] window-dequeues-on-fixtures -> properties[132] windowNeverDequeuesOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-holder-eventually-released-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-stale-becomes-current-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-ready-reaches-queue-on-queue-only`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[127] entryRespectsCurrentOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[1] holdersReady` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[3] holdersConflict` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[58] unread-as-none-on-fixtures -> properties[127] entryRespectsCurrentOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[130] holdersConflictOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[1] holdersReady` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[59] ignore-conflicts-on-fixtures -> properties[130] holdersConflictOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[134] queuedConflictNeverFreeOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[0] entryRespectsCurrent` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[1] holdersReady` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[2] holdersHigher` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[3] holdersConflict` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[60] no-queue-hold-on-fixtures -> properties[134] queuedConflictNeverFreeOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-entry-respects-current`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-ready`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-higher`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-conflict`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `faults[84] base-conflict-ready-on-fixtures -> properties[128] holdersReadyOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[84] base-conflict-ready-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[84] base-conflict-ready-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[84] base-conflict-ready-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[84] base-conflict-ready-on-fixtures -> properties[128] holdersReadyOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `faults[85] carry-across-resolution-on-fixtures -> properties[128] holdersReadyOnFixtures` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[85] carry-across-resolution-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[85] carry-across-resolution-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[85] carry-across-resolution-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition` |
| `faults[85] carry-across-resolution-on-fixtures -> properties[128] holdersReadyOnFixtures, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `properties[136] staleBecomesCurrentOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[137] holderEventuallyReleasedOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[138] readyReachesQueueOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[139] topReachesQueueOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[0] entryRespectsCurrent` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[1] holdersReady` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[2] holdersHigher` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[3] holdersConflict` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[4] highestNeverHeld` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[5] windowNeverDequeues` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[8] noRaceInOneTransition` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[55] own-push-only-on-fixtures -> properties[136] staleBecomesCurrentOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[137] holderEventuallyReleasedOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[139] topReachesQueueOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-top-reaches-queue-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[138] readyReachesQueueOnFixtures` | deep/exhaustive | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[0] entryRespectsCurrent` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[1] holdersReady` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[2] holdersHigher` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[3] holdersConflict` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition` |
| `faults[55] own-push-only-on-fixtures -> properties[136] staleBecomesCurrentOnFixtures, complete observation matrix` | deep/aggregate | `staleBecomesCurrentOnFixtures` | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-top-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-fixtures`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-entry-respects-current`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-ready`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-higher`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-conflict`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `properties[12] staleBecomesCurrent` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `properties[137] holderEventuallyReleasedOnFixtures` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[128] holdersReadyOnFixtures` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 17200s |  |
| `properties[128] holdersReadyOnFixtures` | deep/aggregate | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold` |
| `properties[129] holdersHigherOnFixtures` | deep/aggregate | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold` |
| `properties[130] holdersConflictOnFixtures` | deep/aggregate | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold` |
| `properties[131] highestNeverHeldOnFixtures` | deep/aggregate | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold` |
| `faults[33] never-release-holder-on-fixtures -> properties[137] holderEventuallyReleasedOnFixtures` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current` |
| `faults[33] never-release-holder-on-fixtures -> properties[128] holdersReadyOnFixtures` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-ready-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current` |
| `faults[33] never-release-holder-on-fixtures -> properties[129] holdersHigherOnFixtures` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-higher-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current` |
| `faults[33] never-release-holder-on-fixtures -> properties[130] holdersConflictOnFixtures` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-conflict-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current` |
| `faults[33] never-release-holder-on-fixtures -> properties[131] highestNeverHeldOnFixtures` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-highest-never-held-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current` |
| `faults[33] never-release-holder-on-fixtures -> properties[12] staleBecomesCurrent` | deep/exhaustive | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-stale-becomes-current` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current` |
| `faults[33] never-release-holder-on-fixtures -> properties[137] holderEventuallyReleasedOnFixtures, complete observation matrix` | deep/aggregate | `holderEventuallyReleasedOnFixtures` | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-ready-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-higher-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-conflict-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-highest-never-held-on-fixtures`, `check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-stale-becomes-current` |
| `properties[12] staleBecomesCurrent` | deep/exhaustive | `readyReachesQueueOnFixtures` | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-stale-becomes-current` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 600s |  |
| `properties[138] readyReachesQueueOnFixtures` | deep/exhaustive | `readyReachesQueueOnFixtures` | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-ready-reaches-queue-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `faults[32] entry-never-queues-on-fixtures -> properties[138] readyReachesQueueOnFixtures` | deep/exhaustive | `readyReachesQueueOnFixtures` | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-ready-reaches-queue-on-fixtures`, `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-stale-becomes-current` |
| `faults[32] entry-never-queues-on-fixtures -> properties[12] staleBecomesCurrent` | deep/exhaustive | `readyReachesQueueOnFixtures` | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures-observes-exhaustive-stale-becomes-current` | `main=merge_window_fast.qnt, module=merge_window_fast_holder, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-ready-reaches-queue-on-fixtures`, `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-stale-becomes-current` |
| `faults[32] entry-never-queues-on-fixtures -> properties[138] readyReachesQueueOnFixtures, complete observation matrix` | deep/aggregate | `readyReachesQueueOnFixtures` | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures`, `check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures-observes-exhaustive-stale-becomes-current` |
| `properties[139] topReachesQueueOnFixtures` | deep/exhaustive | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[0] entryRespectsCurrent` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[1] holdersReady` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[2] holdersHigher` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[3] holdersConflict` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[4] highestNeverHeld` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[5] windowNeverDequeues` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `properties[8] noRaceInOneTransition` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s |  |
| `faults[61] shared-head-per-member-on-fixtures -> properties[139] topReachesQueueOnFixtures` | deep/exhaustive | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures` | `main=merge_window_checks.qnt, module=merge_window_checks, init=init, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[2] holdersHigher` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-higher` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[0] entryRespectsCurrent` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-entry-respects-current` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[1] holdersReady` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-ready` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[3] holdersConflict` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-conflict` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[4] highestNeverHeld` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-highest-never-held` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[5] windowNeverDequeues` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-window-never-dequeues` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[8] noRaceInOneTransition` | deep/simulate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-no-race-in-one-transition` | `main=merge_window_checks.qnt, module=merge_window_full, init=init, step=step, backend=rust, samples=50000, max-steps=30, seed=new, printed` | heap=-, workers=1, 6300s | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition` |
| `faults[61] shared-head-per-member-on-fixtures -> properties[139] topReachesQueueOnFixtures, complete observation matrix` | deep/aggregate | `topReachesQueueOnFixtures` | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-higher`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-entry-respects-current`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-ready`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-conflict`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-highest-never-held`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-window-never-dequeues`, `check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-no-race-in-one-transition` |
| `properties[140] entryRespectsCurrentOnStacks` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 17200s |  |
| `properties[140] entryRespectsCurrentOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-entry-respects-current-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `properties[141] holdersReadyOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-holders-ready-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `properties[142] holdersHigherOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-holders-higher-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `properties[143] holdersConflictOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-holders-conflict-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `properties[144] highestNeverHeldOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-highest-never-held-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `properties[145] windowNeverDequeuesOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-window-never-dequeues-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `properties[146] stackNeverHoldsItselfOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-stack-never-holds-itself-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `properties[147] noRaceInOneTransitionOnStacks` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-no-race-in-one-transition-on-stacks` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold` |
| `faults[72] same-stack-alias-on-stacks -> properties[146] stackNeverHoldsItselfOnStacks` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-same-stack-alias-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-stack-never-holds-itself-on-stacks` |
| `faults[72] same-stack-alias-on-stacks -> properties[146] stackNeverHoldsItselfOnStacks, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-same-stack-alias-on-stacks-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-same-stack-alias-on-stacks` |
| `faults[74] per-layer-rank-on-stacks -> properties[142] holdersHigherOnStacks` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-per-layer-rank-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-holders-higher-on-stacks` |
| `faults[74] per-layer-rank-on-stacks -> properties[142] holdersHigherOnStacks, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-per-layer-rank-on-stacks-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-per-layer-rank-on-stacks` |
| `faults[75] no-stacks-on-stacks -> properties[146] stackNeverHoldsItselfOnStacks` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-no-stacks-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-stack-never-holds-itself-on-stacks` |
| `faults[75] no-stacks-on-stacks -> properties[146] stackNeverHoldsItselfOnStacks, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-no-stacks-on-stacks-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-no-stacks-on-stacks` |
| `faults[76] top-layer-only-on-stacks -> properties[140] entryRespectsCurrentOnStacks` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-top-layer-only-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-entry-respects-current-on-stacks` |
| `faults[76] top-layer-only-on-stacks -> properties[140] entryRespectsCurrentOnStacks, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:stackInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-top-layer-only-on-stacks-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-top-layer-only-on-stacks` |
| `properties[148] staleBecomesCurrentOnStacks` | deep/exhaustive | `staleBecomesCurrentOnStacks` | `check-merge-window-row-stale-becomes-current-on-stacks-id27cbf149-stale-becomes-current-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[149] holderEventuallyReleasedOnStacks` | deep/exhaustive | `holderEventuallyReleasedOnStacks` | `check-merge-window-row-holder-eventually-released-on-stacks-id2fb28c4e-holder-eventually-released-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[150] readyReachesQueueOnStacks` | deep/exhaustive | `readyReachesQueueOnStacks` | `check-merge-window-row-ready-reaches-queue-on-stacks-idb53f6d5c-ready-reaches-queue-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `properties[151] topReachesQueueOnStacks` | deep/exhaustive | `topReachesQueueOnStacks` | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-top-reaches-queue-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 12900s |  |
| `faults[71] no-inheritance-on-stacks -> properties[151] topReachesQueueOnStacks` | deep/exhaustive | `topReachesQueueOnStacks` | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-no-inheritance-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 130s | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-top-reaches-queue-on-stacks` |
| `faults[71] no-inheritance-on-stacks -> properties[151] topReachesQueueOnStacks, complete observation matrix` | deep/aggregate | `topReachesQueueOnStacks` | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-no-inheritance-on-stacks-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-no-inheritance-on-stacks` |
| `faults[73] same-stack-alias-deadlock-on-stacks -> properties[151] topReachesQueueOnStacks` | deep/exhaustive | `topReachesQueueOnStacks` | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-same-stack-alias-deadlock-on-stacks` | `main=merge_window_checks.qnt, module=merge_window_checks, init=stackInit, step=step, backend=tlc` | heap=16G, workers=8, 12900s | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-top-reaches-queue-on-stacks` |
| `faults[73] same-stack-alias-deadlock-on-stacks -> properties[151] topReachesQueueOnStacks, complete observation matrix` | deep/aggregate | `topReachesQueueOnStacks` | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-same-stack-alias-deadlock-on-stacks-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-same-stack-alias-deadlock-on-stacks` |
| `properties[152] noRaceInDepthOne` | deep/exhaustive | `holds:race_bounds.qnt:race_bounds:boundedInit:depthOne` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id037519cb-row-invariants-hold` | `main=race_bounds.qnt, module=race_bounds, init=boundedInit, step=depthOne, backend=tlc` | heap=16G, workers=8, 17200s |  |
| `properties[152] noRaceInDepthOne` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthOne` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id037519cb-no-race-in-depth-one` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id037519cb-row-invariants-hold` |
| `properties[153] noRaceInDepthTwo` | deep/exhaustive | `noRaceInDepthTwo` | `check-merge-window-row-no-race-in-depth-two-id7142fdf1-no-race-in-depth-two` | `main=race_bounds.qnt, module=race_bounds, init=boundedInit, step=depthTwo, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[154] entryRespectsCurrentInDepthThree` | deep/exhaustive | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` | `main=race_bounds.qnt, module=race_bounds, init=boundedInit, step=depthThree, backend=tlc` | heap=16G, workers=8, 17200s |  |
| `properties[154] entryRespectsCurrentInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-entry-respects-current-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[155] holdersReadyInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-holders-ready-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[156] holdersHigherInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-holders-higher-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[157] holdersConflictInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-holders-conflict-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[158] highestNeverHeldInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-highest-never-held-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[159] windowNeverDequeuesInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-window-never-dequeues-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[160] stackNeverHoldsItselfInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-stack-never-holds-itself-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[161] queuedConflictNeverFreeInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-queued-conflict-never-free-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[182] capRespectedInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-cap-respected-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[183] capByRankInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-cap-by-rank-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[184] giveWayOnlyPastReadGapInDepthThree` | deep/aggregate | `holds:race_bounds.qnt:race_bounds:boundedInit:depthThree` | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-give-way-only-past-read-gap-in-depth-three` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold` |
| `properties[162] staleBecomesCurrentOnFailedHolder` | deep/exhaustive | `staleBecomesCurrentOnFailedHolder` | `check-merge-window-row-stale-becomes-current-on-failed-holder-ideff5ba5e-stale-becomes-current-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[163] holderEventuallyReleasedOnFailedHolder` | deep/exhaustive | `holderEventuallyReleasedOnFailedHolder` | `check-merge-window-row-holder-eventually-released-on-failed-holde-id5c42247e-holder-eventually-released-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[164] readyReachesQueueOnFailedHolder` | deep/exhaustive | `readyReachesQueueOnFailedHolder` | `check-merge-window-row-ready-reaches-queue-on-failed-holder-id25cf047a-ready-reaches-queue-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[165] topReachesQueueOnFailedHolder` | deep/exhaustive | `topReachesQueueOnFailedHolder` | `check-merge-window-row-top-reaches-queue-on-failed-holder-id632dcfbf-top-reaches-queue-on-failed-holder` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=scenarioInit, step=failedHolderStep, backend=tlc` | heap=16G, workers=8, 60s |  |
| `properties[166] staleBecomesCurrentOnQueueOnly` | deep/exhaustive | `staleBecomesCurrentOnQueueOnly` | `check-merge-window-row-stale-becomes-current-on-queue-only-id805148d5-stale-becomes-current-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 70s |  |
| `properties[167] holderEventuallyReleasedOnQueueOnly` | deep/exhaustive | `holderEventuallyReleasedOnQueueOnly` | `check-merge-window-row-holder-eventually-released-on-queue-only-idc9561c44-holder-eventually-released-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 70s |  |
| `properties[168] readyReachesQueueOnQueueOnly` | deep/exhaustive | `readyReachesQueueOnQueueOnly` | `check-merge-window-row-ready-reaches-queue-on-queue-only-ida7675094-ready-reaches-queue-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 70s |  |
| `properties[169] topReachesQueueOnQueueOnly` | deep/exhaustive | `topReachesQueueOnQueueOnly` | `check-merge-window-row-top-reaches-queue-on-queue-only-ide2a2aedf-top-reaches-queue-on-queue-only` | `main=temporal_scenarios.qnt, module=temporal_scenarios, init=queueOnlyInit, step=queueOnlyStep, backend=tlc` | heap=16G, workers=8, 70s |  |
| `properties[173] someGaveWayDeep` | deep/exhaustive | `someGaveWayDeep` | `check-merge-window-row-some-gave-way-deep-ida53edb34-some-gave-way-deep` | `main=merge_window_deep.qnt, module=merge_window_deep, init=init, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[177] capRespectedOnCapGap` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold` | `main=merge_window_checks.qnt, module=merge_window_checks, init=capGapInit, step=step, backend=tlc` | heap=16G, workers=8, 17200s |  |
| `properties[177] capRespectedOnCapGap` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-cap-respected-on-cap-gap` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold` |
| `properties[178] capByRankOnCapGap` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-cap-by-rank-on-cap-gap` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold` |
| `properties[179] giveWayOnlyPastReadGapOnCapGap` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-give-way-only-past-read-gap-on-cap-gap` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold` |
| `properties[180] windowNeverDequeuesOnCapGap` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-window-never-dequeues-on-cap-gap` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold` |
| `faults[77] no-cap-on-cap-gap -> properties[177] capRespectedOnCapGap` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-no-cap-on-cap-gap` | `main=merge_window_checks.qnt, module=merge_window_checks, init=capGapInit, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-cap-respected-on-cap-gap` |
| `faults[77] no-cap-on-cap-gap -> properties[177] capRespectedOnCapGap, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-no-cap-on-cap-gap-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-no-cap-on-cap-gap` |
| `faults[78] cap-lowest-first-on-cap-gap -> properties[178] capByRankOnCapGap` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-cap-lowest-first-on-cap-gap` | `main=merge_window_checks.qnt, module=merge_window_checks, init=capGapInit, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-cap-by-rank-on-cap-gap` |
| `faults[78] cap-lowest-first-on-cap-gap -> properties[178] capByRankOnCapGap, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-cap-lowest-first-on-cap-gap-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-cap-lowest-first-on-cap-gap` |
| `faults[79] early-give-way-on-cap-gap -> properties[179] giveWayOnlyPastReadGapOnCapGap` | deep/exhaustive | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-early-give-way-on-cap-gap` | `main=merge_window_checks.qnt, module=merge_window_checks, init=capGapInit, step=step, backend=tlc` | heap=16G, workers=8, 1800s | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-give-way-only-past-read-gap-on-cap-gap` |
| `faults[79] early-give-way-on-cap-gap -> properties[179] giveWayOnlyPastReadGapOnCapGap, complete observation matrix` | deep/aggregate | `holds:merge_window_checks.qnt:merge_window_checks:capGapInit:step` | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-early-give-way-on-cap-gap-complete-matrix` | `aggregate or named Go comparison` | component bounds, no separate checker duration | `check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-early-give-way-on-cap-gap` |
| `properties[181] someGaveWayOnCapGap` | deep/exhaustive | `someGaveWayOnCapGap` | `check-merge-window-row-some-gave-way-on-cap-gap-id9e6bab02-some-gave-way-on-cap-gap` | `main=merge_window_checks.qnt, module=merge_window_checks, init=capGapInit, step=step, backend=tlc` | heap=16G, workers=8, 240s |  |
| `properties[186] holdersInvariantStepRemoveTail` | deep/exhaustive | `holdersInvariantStepRemoveTail` | `check-merge-window-row-holders-invariant-step-remove-tail-id6471c4f6-holders-invariant-step-remove-tail` | `main=merge_window_deep.qnt, module=merge_window_deep, init=holdersInit, step=stepRemoveTail, backend=apalache, steps=1` | heap=200G, workers=8, 13680s |  |

## Commands and observation causes

Run these commands from the repository root with the step environment from the workflow.
Use an isolated checkout for patches. A fault requires all its named baselines from the same row and run.

### check-merge-window-ci-stale-becomes-current-id6a8ac7d1-stale-becomes-current

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-stale-becomes-current-id6a8ac7d1-fault-own-push-only

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal'
```

### check-merge-window-ci-holder-eventually-released-id0387812c-holder-eventually-released

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/holder-eventually-released-tlc.json" holderEventuallyReleased --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-holder-eventually-released-id0387812c-fault-never-release-holder

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/holder-eventually-released-tlc.json" holderEventuallyReleased --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal'
```

### check-merge-window-ci-ready-reaches-queue-idf42c6bd6-ready-reaches-queue

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-tlc.json" readyReachesQueue --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-ready-reaches-queue-idf42c6bd6-fault-entry-never-queues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-never-queues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-tlc.json" readyReachesQueue --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal'
```

### check-merge-window-ci-top-reaches-queue-idf898d88c-top-reaches-queue

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-top-reaches-queue-idf898d88c-fault-shared-head-per-member

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal'
```

### check-merge-window-ci-top-reaches-queue-idf898d88c-fault-no-inheritance

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-inheritance.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal'
```

### check-merge-window-ci-top-reaches-queue-idf898d88c-fault-same-stack-alias-deadlock

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal'
```

### check-merge-window-ci-stale-without-evaluator-id624b289a-stale-without-evaluator

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-without-evaluator-tlc.json" staleWithoutEvaluator --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-stale-without-reconcile-id78ce9abe-stale-without-reconcile

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-without-reconcile-tlc.json" staleWithoutReconcile --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-holder-without-evaluator-id9c152ff2-holder-without-evaluator

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/holder-without-evaluator-tlc.json" holderWithoutEvaluator --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-ready-without-merger-id4914e52c-ready-without-merger

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/ready-without-merger-tlc.json" readyWithoutMerger --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-top-without-merger-id226ea96f-top-without-merger

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-without-merger-tlc.json" topWithoutMerger --main merge_window_fast_holder --init init --step step --heap 3G --workers 1 --timeout 240 --transpile-timeout 240 --temporal
```

### check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-entry-respects-current-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 entryRespectsCurrentAtCi
```

### check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-fault-unread-as-none-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 entryRespectsCurrentAtCi'
```

### check-merge-window-ci-entry-respects-current-at-ci-ide733b2f7-fault-top-layer-only-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/top-layer-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 entryRespectsCurrentAtCi'
```

### check-merge-window-ci-holders-ready-at-ci-id2e90f207-holders-ready-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersReadyAtCi
```

### check-merge-window-ci-holders-ready-at-ci-id2e90f207-fault-approval-only

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersReadyAtCi'
```

### check-merge-window-ci-holders-ready-at-ci-id2e90f207-fault-base-conflict-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/base-conflict-ready.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersReadyAtCi'
```

### check-merge-window-ci-holders-ready-at-ci-id2e90f207-fault-carry-across-resolution

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/carry-across-resolution.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersReadyAtCi'
```

### check-merge-window-ci-holders-higher-at-ci-id72760aec-holders-higher-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersHigherAtCi
```

### check-merge-window-ci-holders-higher-at-ci-id72760aec-fault-per-layer-rank-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/per-layer-rank.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersHigherAtCi'
```

### check-merge-window-ci-holders-conflict-at-ci-id3a05820a-holders-conflict-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersConflictAtCi
```

### check-merge-window-ci-holders-conflict-at-ci-id3a05820a-fault-ignore-conflicts-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 holdersConflictAtCi'
```

### check-merge-window-ci-highest-never-held-at-ci-id99b1b357-highest-never-held-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 highestNeverHeldAtCi
```

### check-merge-window-ci-highest-never-held-at-ci-id99b1b357-fault-lower-rank-holds-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/lower-rank-holds.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 highestNeverHeldAtCi'
```

### check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-window-never-dequeues-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 windowNeverDequeuesAtCi
```

### check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-fault-window-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 windowNeverDequeuesAtCi'
```

### check-merge-window-ci-window-never-dequeues-at-ci-id7ee3f815-fault-reconcile-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/reconcile-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 windowNeverDequeuesAtCi'
```

### check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-stack-never-holds-itself-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 stackNeverHoldsItselfAtCi
```

### check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-fault-no-stacks-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-stacks.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 stackNeverHoldsItselfAtCi'
```

### check-merge-window-ci-stack-never-holds-itself-at-ci-id1446a4d5-fault-same-stack-alias-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 stackNeverHoldsItselfAtCi'
```

### check-merge-window-ci-queued-conflict-never-free-at-ci-id3d27392d-queued-conflict-never-free-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 queuedConflictNeverFreeAtCi
```

### check-merge-window-ci-queued-conflict-never-free-at-ci-id3d27392d-fault-no-queue-hold-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 queuedConflictNeverFreeAtCi'
```

### check-merge-window-ci-no-race-in-one-transition-at-ci-id5803390e-no-race-in-one-transition-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 noRaceInOneTransitionAtCi
```

### check-merge-window-ci-no-race-in-one-transition-at-ci-id5803390e-fault-entry-collapses-race-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-collapses-race.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 noRaceInOneTransitionAtCi'
```

### check-merge-window-ci-cap-respected-at-ci-id6e045565-cap-respected-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 capRespectedAtCi
```

### check-merge-window-ci-cap-respected-at-ci-id6e045565-fault-no-cap-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-cap.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 capRespectedAtCi'
```

### check-merge-window-ci-cap-by-rank-at-ci-idbc22f755-cap-by-rank-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 capByRankAtCi
```

### check-merge-window-ci-cap-by-rank-at-ci-idbc22f755-fault-cap-lowest-first-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/cap-lowest-first.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 capByRankAtCi'
```

### check-merge-window-ci-give-way-only-past-read-gap-at-ci-id3235481c-give-way-only-past-read-gap-at-ci

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 giveWayOnlyPastReadGapAtCi
```

### check-merge-window-ci-give-way-only-past-read-gap-at-ci-id3235481c-fault-early-give-way-at-ci

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/early-give-way.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 giveWayOnlyPastReadGapAtCi'
```

### check-merge-window-ci-no-race-at-ci-idf968b82d-no-race-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 noRaceAtCi
```

### check-merge-window-ci-no-race-in-two-transitions-at-ci-id7aec0f12-no-race-in-two-transitions-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 noRaceInTwoTransitionsAtCi
```

### check-merge-window-ci-some-entered-at-ci-id6282fc62-some-entered-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 'not(someEnteredAtCi)'
```

### check-merge-window-ci-some-held-at-ci-id310ea83b-some-held-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 'not(someHeldAtCi)'
```

### check-merge-window-ci-some-freed-at-ci-idf99f84ab-some-freed-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 'not(someFreedAtCi)'
```

### check-merge-window-ci-some-landed-at-ci-idc69f05e0-some-landed-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 'not(someLandedAtCi)'
```

### check-merge-window-ci-some-stack-landed-at-ci-id2372cbe6-some-stack-landed-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 'not(someStackLandedAtCi)'
```

### check-merge-window-ci-some-stack-held-at-ci-id4540e645-some-stack-held-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 'not(someStackHeldAtCi)'
```

### check-merge-window-ci-some-gave-way-at-ci-idfe74c148-some-gave-way-at-ci

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_checks --init init --step step --samples 2000 --steps 15 --timeout 600 --seed 6540 'not(someGaveWayAtCi)'
```

### check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-verdict-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0
```

### check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-fault-code-board-order-reversed

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-board-order-reversed.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0 test=TestVerdictAgreesWithTheModel/boardOrderInProject kind=verdict reach=1 pr=4 head=4 model=held code=free'
```

### check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-fault-code-approval-alone

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-approval-alone.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0 test=TestVerdictAgreesWithTheModel/failedHolderCheck kind=verdict reach=1 pr=4 head=4 model=free code=held'
```

### check-merge-window-ci-verdict-agrees-with-the-model-id57ac7084-fault-code-base-conflict-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-base-conflict-ready.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0 test=TestVerdictAgreesWithTheModel/baseConflictHolderCleared kind=verdict reach=1 pr=4 head=4 model=free code=held'
```

### check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-window-sequence-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowSequenceAgreesWithTheModel 0
```

### check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-fault-code-reconcile-returns-before-read

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-reconcile-returns-before-read.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowSequenceAgreesWithTheModel 0 kind=records step=reconcile'
```

### check-merge-window-ci-window-sequence-agrees-with-the-model-id2437a59a-fault-code-window-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-window-dequeues.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowSequenceAgreesWithTheModel 0 kind=dequeue step=evaluate'
```

### check-merge-window-ci-captured-trace-is-accepted-by-the-model-idb2b6b082-captured-trace-is-accepted-by-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestCapturedTraceIsAcceptedByTheModel 0
```

### check-merge-window-ci-conflict-only-sample-takes-every-non-order-event-ida52ec5d6-conflict-only-sample-takes-every-non-order-event

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestConflictOnlySampleTakesEveryNonOrderEvent 0
```

### check-merge-window-ci-stack-join-agrees-with-the-model-idb973e34b-stack-join-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestStackJoinAgreesWithTheModel 0
```

### check-merge-window-ci-stack-join-agrees-with-the-model-idb973e34b-fault-code-stack-join-skipped

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-stack-join-skipped.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestStackJoinAgreesWithTheModel 0 test=TestStackJoinAgreesWithTheModel kind=verdict reach=1 pr=4 head=4 model=free code=held'
```

### check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-window-cap-tail-and-never-read-agree-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1
```

### check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-tail-removes-building

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-tail-removes-building.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=tail-dequeue step=removeTail'
```

### check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-tail-ignores-cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-tail-ignores-cap.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=tail-without-cap'
```

### check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-cap-not-applied

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-cap-not-applied.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=check model=waits-for-cap'
```

### check-merge-window-ci-window-cap-tail-and-never-read-agree-with-the-model-id430d352b-fault-code-never-read-no-give-way

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-never-read-no-give-way.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=check model=gives-way'
```

### check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-window-carry-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCarryAgreesWithTheModel 1
```

### check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-fault-code-carry-across-resolution

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-carry-across-resolution.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCarryAgreesWithTheModel 1 test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsNewApproval kind=readiness reach=1 pr=2 head=6 model=barred code=ready'
```

### check-merge-window-ci-window-carry-agrees-with-the-model-ide0edf014-fault-code-carry-needs-no-independent-read

The actual patch bypasses `approvalCoverage`, not the worker, suffix proof or comparison.
The expected failure is a readiness comparison at the first post-merge evaluation of `resolvingMergeNeedsIndependentReview`.
The evaluator reports #2 approved at head 6, while the model requires it not ready.
The unpatched trace must also reach recovery after the independent review.
No run of the expanded binding is claimed here.

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-carry-needs-no-independent-read.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCarryAgreesWithTheModel 1 test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsIndependentReview kind=readiness reach=2 pr=2 head=6 model=barred code=ready'
```

### check-merge-window-ci-typecheck-merge-window-checks-qnt-id07d318ef-typechecks

```bash
bash .github/scripts/quint-check.sh typecheck tests/models/merge-window/merge_window_checks.qnt --timeout 600
```

### check-merge-window-ci-typecheck-merge-window-fast-qnt-id05caee46-typechecks

```bash
bash .github/scripts/quint-check.sh typecheck tests/models/merge-window/merge_window_fast.qnt --timeout 600
```

### check-merge-window-ci-test-merge-window-test-qnt-id4116665f-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_test.qnt --main merge_window_test --seed 6540 --samples 2000 --timeout 600
```

### check-merge-window-ci-test-merge-window-test-qnt-id4116665f-five-request-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_test.qnt --main merge_window_five_test --seed 6540 --samples 2000 --timeout 600
```

### check-merge-window-ci-test-merge-window-fast-test-qnt-id066e7cdb-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_fast_test.qnt --main merge_window_fast_test --seed 6540 --samples 2000 --timeout 600
```

### check-merge-window-ci-test-merge-window-deep-test-qnt-id0c06a66e-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_deep_test.qnt --main merge_window_deep_test --seed 6540 --samples 2000 --timeout 600
```

### check-merge-window-ci-placement-id50352d01-placement

```bash
python3 .github/scripts/model-jobs.py placement --model merge-window
```

### check-merge-window-deep-entry-respects-current-id4eae146a-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-deep-entry-respects-current-fault-unread-as-none-id88100af1-baseline-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-deep-entry-respects-current-fault-unread-as-none-id88100af1-fault-unread-as-none

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent'
```

### check-merge-window-deep-entry-respects-current-fault-top-layer-only-idd4a21f5c-baseline-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-deep-entry-respects-current-fault-top-layer-only-idd4a21f5c-fault-top-layer-only

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/top-layer-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent'
```

### check-merge-window-deep-holders-ready-idb2cc6100-holders-ready

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady
```

### check-merge-window-deep-holders-higher-id69b1deca-holders-higher

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher
```

### check-merge-window-deep-holders-higher-fault-per-layer-rank-id7c304df8-baseline-holders-higher

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher
```

### check-merge-window-deep-holders-higher-fault-per-layer-rank-id7c304df8-fault-per-layer-rank

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/per-layer-rank.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher'
```

### check-merge-window-deep-holders-conflict-id4c389d1f-holders-conflict

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict
```

### check-merge-window-deep-holders-conflict-fault-ignore-conflicts-id1aa46c42-baseline-holders-conflict

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict
```

### check-merge-window-deep-holders-conflict-fault-ignore-conflicts-id1aa46c42-fault-ignore-conflicts

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-deep-highest-never-held-id3b437967-highest-never-held

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld
```

### check-merge-window-deep-window-never-dequeues-idafc8542c-window-never-dequeues

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues
```

### check-merge-window-deep-stack-never-holds-itself-ide4b4871e-stack-never-holds-itself

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 stackNeverHoldsItself
```

### check-merge-window-deep-stack-never-holds-itself-fault-no-stacks-id4e1d6c87-baseline-stack-never-holds-itself

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 stackNeverHoldsItself
```

### check-merge-window-deep-stack-never-holds-itself-fault-no-stacks-id4e1d6c87-fault-no-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-stacks.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 stackNeverHoldsItself'
```

### check-merge-window-deep-stack-never-holds-itself-fault-same-stack-alias-id2a148b7b-baseline-stack-never-holds-itself

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 stackNeverHoldsItself
```

### check-merge-window-deep-stack-never-holds-itself-fault-same-stack-alias-id2a148b7b-fault-same-stack-alias

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 stackNeverHoldsItself'
```

### check-merge-window-deep-queued-conflict-never-free-id2b84709c-queued-conflict-never-free

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 queuedConflictNeverFree
```

### check-merge-window-deep-queued-conflict-never-free-fault-no-queue-hold-id856ef7ab-baseline-queued-conflict-never-free

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 queuedConflictNeverFree
```

### check-merge-window-deep-queued-conflict-never-free-fault-no-queue-hold-id856ef7ab-fault-no-queue-hold

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 queuedConflictNeverFree'
```

### check-merge-window-deep-no-race-in-one-transition-id8923e440-no-race-in-one-transition

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition
```

### check-merge-window-deep-cap-respected-idb35c85ad-cap-respected

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 capRespected
```

### check-merge-window-deep-cap-respected-fault-no-cap-id48e263ac-baseline-cap-respected

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 capRespected
```

### check-merge-window-deep-cap-respected-fault-no-cap-id48e263ac-fault-no-cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-cap.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 capRespected'
```

### check-merge-window-deep-cap-by-rank-ide3a61923-cap-by-rank

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 capByRank
```

### check-merge-window-deep-cap-by-rank-fault-cap-lowest-first-id1894665d-baseline-cap-by-rank

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 capByRank
```

### check-merge-window-deep-cap-by-rank-fault-cap-lowest-first-id1894665d-fault-cap-lowest-first

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/cap-lowest-first.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 capByRank'
```

### check-merge-window-deep-give-way-only-past-read-gap-idaea72cb2-give-way-only-past-read-gap

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 giveWayOnlyPastReadGap
```

### check-merge-window-deep-give-way-only-past-read-gap-fault-early-give-way-id42ac4f41-baseline-give-way-only-past-read-gap

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 giveWayOnlyPastReadGap
```

### check-merge-window-deep-give-way-only-past-read-gap-fault-early-give-way-id42ac4f41-fault-early-give-way

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/early-give-way.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 giveWayOnlyPastReadGap'
```

### check-merge-window-deep-no-race-id2e4eeba5-no-race

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRace
```

### check-merge-window-deep-no-race-in-two-transitions-idba8c1e1a-no-race-in-two-transitions

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInTwoTransitions
```

### check-merge-window-deep-some-entered-idcac878c8-some-entered

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 'not(someEntered)'
```

### check-merge-window-deep-some-held-idb204e12d-some-held

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 'not(someHeld)'
```

### check-merge-window-deep-some-freed-idf35e4f0a-some-freed

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 'not(someFreed)'
```

### check-merge-window-deep-some-landed-id989aa76e-some-landed

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 'not(someLanded)'
```

### check-merge-window-deep-some-stack-landed-idc937629d-some-stack-landed

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 'not(someStackLanded)'
```

### check-merge-window-deep-some-stack-held-idf3af23be-some-stack-held

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 'not(someStackHeld)'
```

### check-merge-window-deep-some-gave-way-id28c5f9c6-some-gave-way

```bash
bash .github/scripts/quint-check.sh violate tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 'not(someGaveWay)'
```

### check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-verdict-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0
```

### check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-fault-code-board-order-reversed

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-board-order-reversed.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0 test=TestVerdictAgreesWithTheModel/boardOrderInProject kind=verdict reach=1 pr=4 head=4 model=held code=free'
```

### check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-fault-code-approval-alone

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-approval-alone.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0 test=TestVerdictAgreesWithTheModel/failedHolderCheck kind=verdict reach=1 pr=4 head=4 model=free code=held'
```

### check-merge-window-deep-verdict-agrees-with-the-model-id1e6e0d26-fault-code-base-conflict-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-base-conflict-ready.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestVerdictAgreesWithTheModel 0 test=TestVerdictAgreesWithTheModel/baseConflictHolderCleared kind=verdict reach=1 pr=4 head=4 model=free code=held'
```

### check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-window-sequence-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowSequenceAgreesWithTheModel 0
```

### check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-fault-code-reconcile-returns-before-read

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-reconcile-returns-before-read.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowSequenceAgreesWithTheModel 0 kind=records step=reconcile'
```

### check-merge-window-deep-window-sequence-agrees-with-the-model-id26ad8f32-fault-code-window-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-window-dequeues.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowSequenceAgreesWithTheModel 0 kind=dequeue step=evaluate'
```

### check-merge-window-deep-captured-trace-is-accepted-by-the-model-idf70bf417-captured-trace-is-accepted-by-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestCapturedTraceIsAcceptedByTheModel 0
```

### check-merge-window-deep-conflict-only-sample-takes-every-non-order-event-id839744d3-conflict-only-sample-takes-every-non-order-event

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestConflictOnlySampleTakesEveryNonOrderEvent 0
```

### check-merge-window-deep-stack-join-agrees-with-the-model-id2995d467-stack-join-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestStackJoinAgreesWithTheModel 0
```

### check-merge-window-deep-stack-join-agrees-with-the-model-id2995d467-fault-code-stack-join-skipped

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-stack-join-skipped.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestStackJoinAgreesWithTheModel 0 test=TestStackJoinAgreesWithTheModel kind=verdict reach=1 pr=4 head=4 model=free code=held'
```

### check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-window-cap-tail-and-never-read-agree-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1
```

### check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-tail-removes-building

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-tail-removes-building.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=tail-dequeue step=removeTail'
```

### check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-tail-ignores-cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-tail-ignores-cap.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=tail-without-cap'
```

### check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-cap-not-applied

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-cap-not-applied.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=check model=waits-for-cap'
```

### check-merge-window-deep-window-cap-tail-and-never-read-agree-with-the-model-id171df399-fault-code-never-read-no-give-way

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-never-read-no-give-way.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCapTailAndNeverReadAgreeWithTheModel 1 kind=check model=gives-way'
```

### check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-window-carry-agrees-with-the-model

```bash
python3 .github/scripts/model-results.py go hold //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCarryAgreesWithTheModel 1
```

### check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-fault-code-carry-across-resolution

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-carry-across-resolution.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCarryAgreesWithTheModel 1 test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsNewApproval kind=readiness reach=1 pr=2 head=6 model=barred code=ready'
```

### check-merge-window-deep-window-carry-agrees-with-the-model-id3ca09367-fault-code-carry-needs-no-independent-read

This runs the same complete comparison and actual patch as the fast binding, after this deep leg's own full baseline.

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/code-carry-needs-no-independent-read.patch -- bash -e -o pipefail -c 'python3 .github/scripts/model-results.py go violation //packages/envoy/internal/dispatch/mergewindow:mergewindow_model_test TestWindowCarryAgreesWithTheModel 1 test=TestWindowCarryAgreesWithTheModel/resolvingMergeNeedsIndependentReview kind=readiness reach=2 pr=2 head=6 model=barred code=ready'
```

### check-merge-window-deep-typecheck-merge-window-checks-qnt-id6072136e-typechecks

```bash
bash .github/scripts/quint-check.sh typecheck tests/models/merge-window/merge_window_checks.qnt --timeout 600
```

### check-merge-window-deep-typecheck-merge-window-deep-qnt-idbfd037e0-typechecks

```bash
bash .github/scripts/quint-check.sh typecheck tests/models/merge-window/merge_window_deep.qnt --timeout 600
```

### check-merge-window-deep-typecheck-merge-window-fast-qnt-iddd66c295-typechecks

```bash
bash .github/scripts/quint-check.sh typecheck tests/models/merge-window/merge_window_fast.qnt --timeout 600
```

### check-merge-window-deep-typecheck-race-bounds-qnt-id12c7c82f-typechecks

```bash
bash .github/scripts/quint-check.sh typecheck tests/models/merge-window/race_bounds.qnt --timeout 600
```

### check-merge-window-deep-typecheck-temporal-scenarios-qnt-idd0506e80-typechecks

```bash
bash .github/scripts/quint-check.sh typecheck tests/models/merge-window/temporal_scenarios.qnt --timeout 600
```

### check-merge-window-deep-test-merge-window-test-qnt-id397e5db6-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_test.qnt --main merge_window_test --samples 50000 --timeout 600
```

### check-merge-window-deep-test-merge-window-test-qnt-id397e5db6-five-request-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_test.qnt --main merge_window_five_test --samples 50000 --timeout 600
```

### check-merge-window-deep-test-merge-window-fast-test-qnt-id2d18bbcb-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_fast_test.qnt --main merge_window_fast_test --samples 50000 --timeout 600
```

### check-merge-window-deep-test-merge-window-deep-test-qnt-id69cb7406-tests

```bash
bash .github/scripts/quint-check.sh test tests/models/merge-window/merge_window_deep_test.qnt --main merge_window_deep_test --samples 50000 --timeout 600
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantAtInit --main merge_window_deep --init init --step step --steps 0 --heap 40G --timeout 410
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt entryRespectsCurrentFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersReadyFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersHigherFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersConflictFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt highestNeverHeldFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt windowNeverDequeuesFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt stackNeverHoldsItselfFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt queuedConflictNeverFreeFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt capRespectedFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt capByRankFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt giveWayOnlyPastReadGapFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt noRaceInOneTransitionFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 60G --timeout 2200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStepEnvironment --main merge_window_deep --init inductiveInit --step stepEnvironment --steps 1 --heap 200G --timeout 16200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStepEvaluate --main merge_window_deep --init inductiveInit --step stepEvaluate --steps 1 --heap 200G --timeout 16200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStepReconcile --main merge_window_deep --init inductiveInit --step stepReconcile --steps 1 --heap 200G --timeout 16200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStepEnter --main merge_window_deep --init inductiveInit --step stepEnter --steps 1 --heap 200G --timeout 16200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStepQueue --main merge_window_deep --init inductiveInit --step stepQueue --steps 1 --heap 200G --timeout 16200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStepStutter --main merge_window_deep --init inductiveInit --step stepStutter --steps 1 --heap 200G --timeout 16200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStepRemoveTail --main merge_window_deep --init inductiveInit --step stepRemoveTail --steps 1 --heap 200G --timeout 16200
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-entry-respects-current-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-ready-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-higher-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-holders-conflict-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-highest-never-held-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-window-never-dequeues-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-no-race-in-one-transition-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-stack-never-holds-itself-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-queued-conflict-never-free-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-respected-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-cap-by-rank-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-deep

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-at-init.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-environment.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-evaluate.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-reconcile.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-enter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-queue.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-remove-tail.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-inductive-invariant-step-stutter.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-give-way-only-past-read-gap-from-inductive-start.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-ready

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-higher

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-holders-conflict

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-highest-never-held

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-window-never-dequeues

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-baseline-simulate-no-race-in-one-transition

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/entry-respects-current-tlc.json" entryRespectsCurrent --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-higher

Permitted co-violation: Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher --allow-violation '"'"'Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request'"'"''
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-highest-never-held

Permitted co-violation: Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld --allow-violation '"'"'Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request'"'"''
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holders-conflict-tlc.json" holdersConflict --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-entry-respects-current

Permitted co-violation: The fault makes every pair of heads conflict, so a ready request that the sound rule frees is held, and its place under the cap goes to a request lower in the cap's order, which posts Free and current and enters; `enter` sets `badEntry` because the sound verdict of the current facts makes that request wait for the cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent --allow-violation '"'"'The fault makes every pair of heads conflict, so a ready request that the sound rule frees is held, and its place under the cap goes to a request lower in the cap'"'"'"'"'"'"'"'"'s order, which posts Free and current and enters; `enter` sets `badEntry` because the sound verdict of the current facts makes that request wait for the cap'"'"''
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-higher

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/queued-conflict-never-free-tlc.json" queuedConflictNeverFree --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-entry-respects-current

Permitted co-violation: The sound rule holds the ready request whose head conflicts with a queued entry (`queueHoldFaultTest`); the faulty rule frees it, so it posts Free and current and is admissible, and `enter` sets `badEntry` because the sound `evaluateHeadIn` of the current facts still holds it

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent --allow-violation '"'"'The sound rule holds the ready request whose head conflicts with a queued entry (`queueHoldFaultTest`); the faulty rule frees it, so it posts Free and current and is admissible, and `enter` sets `badEntry` because the sound `evaluateHeadIn` of the current facts still holds it'"'"''
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-higher

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-queue-hold-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-top-layer-only

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/top-layer-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/entry-respects-current-tlc.json" entryRespectsCurrent --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-top-layer-only-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-top-layer-only.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-stacks.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stack-never-holds-itself-tlc.json" stackNeverHoldsItself --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-stacks-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-stacks.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-per-layer-rank

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/per-layer-rank.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holders-higher-tlc.json" holdersHigher --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-per-layer-rank-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-per-layer-rank.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-same-stack-alias

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stack-never-holds-itself-tlc.json" stackNeverHoldsItself --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-same-stack-alias-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-same-stack-alias.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-reconcile-dequeues-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/reconcile-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/window-never-dequeues-deep-tlc.json" windowNeverDequeuesDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 180 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-reconcile-dequeues-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-reconcile-dequeues-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-lower-rank-holds-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/lower-rank-holds.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/highest-never-held-deep-tlc.json" highestNeverHeldDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 140 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-lower-rank-holds-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-lower-rank-holds-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-entry-collapses-race-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-collapses-race.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/no-race-in-one-transition-deep-tlc.json" noRaceInOneTransitionDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 180 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-entry-collapses-race-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-entry-collapses-race-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-cap.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/cap-respected-tlc.json" capRespected --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap-observes-simulate-entry-respects-current

Permitted co-violation: With no cap, a request is freed while the queue is at its cap, so its entry breaks the sound verdict of the current facts, which makes it wait for the cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-cap.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent --allow-violation '"'"'With no cap, a request is freed while the queue is at its cap, so its entry breaks the sound verdict of the current facts, which makes it wait for the cap'"'"''
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-no-cap-observes-simulate-entry-respects-current.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/cap-lowest-first.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/cap-by-rank-tlc.json" capByRank --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first-observes-simulate-entry-respects-current

Permitted co-violation: The free place goes to the lower-ranked request, so its entry breaks the sound verdict of the current facts, which makes it wait for the cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/cap-lowest-first.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent --allow-violation '"'"'The free place goes to the lower-ranked request, so its entry breaks the sound verdict of the current facts, which makes it wait for the cap'"'"''
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-cap-lowest-first-observes-simulate-entry-respects-current.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/early-give-way.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/give-way-only-past-read-gap-tlc.json" giveWayOnlyPastReadGap --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way-observes-simulate-entry-respects-current

Permitted co-violation: A give-way at the read bound frees a request that the sound verdict of the current facts still holds, so its entry breaks that verdict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/early-give-way.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent --allow-violation '"'"'A give-way at the read bound frees a request that the sound verdict of the current facts still holds, so its entry breaks that verdict'"'"''
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-early-give-way-observes-simulate-entry-respects-current.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-approval-only-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holders-ready-deep-tlc.json" holdersReadyDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 140 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-approval-only-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-approval-only-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-window-dequeues-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/window-never-dequeues-deep-tlc.json" windowNeverDequeuesDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 180 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-window-dequeues-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-window-dequeues-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/entry-respects-current-deep-tlc.json" entryRespectsCurrentDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 440 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-unread-as-none-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holders-conflict-deep-tlc.json" holdersConflictDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 140 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-ignore-conflicts-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-base-conflict-ready-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/base-conflict-ready.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holders-ready-deep-tlc.json" holdersReadyDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-base-conflict-ready-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-base-conflict-ready-deep.json"
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-carry-across-resolution-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/carry-across-resolution.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holders-ready-deep-tlc.json" holdersReadyDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-carry-across-resolution-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-deep-qnt-merge-window-d-ideba997f9-fault-carry-across-resolution-deep.json"
```

### check-merge-window-row-stale-becomes-current-idc212d58f-stale-becomes-current

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-idc212d58f-fault-own-push-only

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-stale-becomes-current-idc212d58f-fault-own-push-only-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-idc212d58f-fault-own-push-only.json"
```

### check-merge-window-row-holder-eventually-released-idec8b4a73-holder-eventually-released

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/holder-eventually-released-tlc.json" holderEventuallyReleased --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-idec8b4a73-fault-never-release-holder

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/holder-eventually-released-tlc.json" holderEventuallyReleased --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-holder-eventually-released-idec8b4a73-fault-never-release-holder-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-idec8b4a73-fault-never-release-holder.json"
```

### check-merge-window-row-ready-reaches-queue-id435cc674-ready-reaches-queue

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-tlc.json" readyReachesQueue --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-id435cc674-fault-entry-never-queues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-never-queues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-tlc.json" readyReachesQueue --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-ready-reaches-queue-id435cc674-fault-entry-never-queues-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-ready-reaches-queue-id435cc674-fault-entry-never-queues.json"
```

### check-merge-window-row-top-reaches-queue-id92c2c1d9-top-reaches-queue

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-shared-head-per-member

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-shared-head-per-member-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-shared-head-per-member.json"
```

### check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-no-inheritance

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-inheritance.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-no-inheritance-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-no-inheritance.json"
```

### check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-same-stack-alias-deadlock

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-reaches-queue-tlc.json" topReachesQueue --main merge_window_fast_top --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-same-stack-alias-deadlock-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-id92c2c1d9-fault-same-stack-alias-deadlock.json"
```

### check-merge-window-row-stale-without-evaluator-id105eb4dc-stale-without-evaluator

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-without-evaluator-tlc.json" staleWithoutEvaluator --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-without-reconcile-id1ccfe05b-stale-without-reconcile

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-without-reconcile-tlc.json" staleWithoutReconcile --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-without-evaluator-iddd195207-holder-without-evaluator

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/holder-without-evaluator-tlc.json" holderWithoutEvaluator --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-without-merger-idaa1c4230-ready-without-merger

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/ready-without-merger-tlc.json" readyWithoutMerger --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-without-merger-id358e2908-top-without-merger

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/top-without-merger-tlc.json" topWithoutMerger --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-no-race-id9f9f117e-no-race

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/no-race-tlc.json" noRace --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800
```

### check-merge-window-row-no-race-in-two-transitions-id27f82cd3-no-race-in-two-transitions

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/no-race-in-two-transitions-tlc.json" noRaceInTwoTransitions --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800
```

### check-merge-window-row-some-entered-id3e980eac-some-entered

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-entered-tlc.json" 'not(someEntered)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-some-held-id4434f929-some-held

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-held-tlc.json" 'not(someHeld)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-some-freed-id343f28aa-some-freed

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-freed-tlc.json" 'not(someFreed)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-some-landed-idad3fff2e-some-landed

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-landed-tlc.json" 'not(someLanded)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-some-stack-landed-id189d611b-some-stack-landed

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-stack-landed-tlc.json" 'not(someStackLanded)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-some-stack-held-id6b93e245-some-stack-held

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-stack-held-tlc.json" 'not(someStackHeld)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-some-gave-way-id85e65604-some-gave-way

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-gave-way-tlc.json" 'not(someGaveWay)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-stale-becomes-current-deep-id1b1f877a-stale-becomes-current-deep

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stale-becomes-current-deep-tlc.json" staleBecomesCurrentDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 81000 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-deep-id1b1f877a-fault-own-push-only-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stale-becomes-current-deep-tlc.json" staleBecomesCurrentDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 4820 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-stale-becomes-current-deep-id1b1f877a-fault-own-push-only-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-deep-id1b1f877a-fault-own-push-only-deep.json"
```

### check-merge-window-row-holder-eventually-released-deep-id278f12b2-holder-eventually-released-deep

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holder-eventually-released-deep-tlc.json" holderEventuallyReleasedDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 81000 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-deep-id278f12b2-fault-never-release-holder-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holder-eventually-released-deep-tlc.json" holderEventuallyReleasedDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 4820 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-holder-eventually-released-deep-id278f12b2-fault-never-release-holder-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-deep-id278f12b2-fault-never-release-holder-deep.json"
```

### check-merge-window-row-ready-reaches-queue-deep-id49793aa5-ready-reaches-queue-deep

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-deep-tlc.json" readyReachesQueueDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 81000 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-deep-id49793aa5-fault-entry-never-queues-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-never-queues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-deep-tlc.json" readyReachesQueueDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 4820 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-ready-reaches-queue-deep-id49793aa5-fault-entry-never-queues-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-ready-reaches-queue-deep-id49793aa5-fault-entry-never-queues-deep.json"
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-top-reaches-queue-deep

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-deep-tlc.json" topReachesQueueDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 81000 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-ready

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-higher

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-holders-conflict

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-highest-never-held

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-window-never-dequeues

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-baseline-simulate-no-race-in-one-transition

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-deep-tlc.json" topReachesQueueDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-higher

Permitted co-violation: Each request at a shared head keeps its own verdict, so a request below the top is held by one that does not outrank the top

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher --allow-violation '"'"'Each request at a shared head keeps its own verdict, so a request below the top is held by one that does not outrank the top'"'"''
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-entry-respects-current

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-at-deep-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-no-inheritance-at-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-inheritance.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-deep-tlc.json" topReachesQueueDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-no-inheritance-at-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-no-inheritance-at-deep.json"
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-same-stack-alias-deadlock-at-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-deep-tlc.json" topReachesQueueDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 300 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-same-stack-alias-deadlock-at-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-same-stack-alias-deadlock-at-deep.json"
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-deep

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-deep-tlc.json" topReachesQueueDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 54000 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-deep-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-deep-id1d43a685-fault-shared-head-per-member-deep.json"
```

### check-merge-window-row-stale-without-evaluator-deep-idb85daf22-stale-without-evaluator-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stale-without-evaluator-deep-tlc.json" staleWithoutEvaluatorDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 5720 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-without-reconcile-deep-idacca0594-stale-without-reconcile-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stale-without-reconcile-deep-tlc.json" staleWithoutReconcileDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 2970 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-without-evaluator-deep-idbdbd31d7-holder-without-evaluator-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holder-without-evaluator-deep-tlc.json" holderWithoutEvaluatorDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 4740 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-without-merger-deep-id5348d65a-ready-without-merger-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/ready-without-merger-deep-tlc.json" readyWithoutMergerDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 1140 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-without-merger-deep-id410e9591-top-without-merger-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-without-merger-deep-tlc.json" topWithoutMergerDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 1160 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-no-race-deep-id86c17863-no-race-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/no-race-deep-tlc.json" noRaceDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 140 --transpile-timeout 1800
```

### check-merge-window-row-no-race-in-two-transitions-deep-id03c9006c-no-race-in-two-transitions-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/no-race-in-two-transitions-deep-tlc.json" noRaceInTwoTransitionsDeep --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 120 --transpile-timeout 1800
```

### check-merge-window-row-some-entered-deep-id432c393c-some-entered-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-entered-deep-tlc.json" 'not(someEnteredDeep)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 120 --transpile-timeout 1800
```

### check-merge-window-row-some-held-deep-id024784ab-some-held-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-held-deep-tlc.json" 'not(someHeldDeep)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 140 --transpile-timeout 1800
```

### check-merge-window-row-some-freed-deep-id48ea0edd-some-freed-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-freed-deep-tlc.json" 'not(someFreedDeep)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 1140 --transpile-timeout 1800
```

### check-merge-window-row-some-landed-deep-id8addbacb-some-landed-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-landed-deep-tlc.json" 'not(someLandedDeep)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 170 --transpile-timeout 1800
```

### check-merge-window-row-stale-becomes-current-within-one-id37e0f10c-stale-becomes-current-within-one

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stale-becomes-current-within-one-tlc.json" staleBecomesCurrentWithinOne --main merge_window_deep --init init --step stepWithin1 --heap 16G --workers 8 --timeout 18690 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-within-one-idffcda758-holder-eventually-released-within-one

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holder-eventually-released-within-one-tlc.json" holderEventuallyReleasedWithinOne --main merge_window_deep --init init --step stepWithin1 --heap 16G --workers 8 --timeout 18690 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-within-one-id3b7f18e0-ready-reaches-queue-within-one

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-within-one-tlc.json" readyReachesQueueWithinOne --main merge_window_deep --init init --step stepWithin1 --heap 16G --workers 8 --timeout 18690 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-within-one-ida65f33e6-top-reaches-queue-within-one

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-within-one-tlc.json" topReachesQueueWithinOne --main merge_window_deep --init init --step stepWithin1 --heap 16G --workers 8 --timeout 18690 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-within-two-idce8793f6-stale-becomes-current-within-two

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/stale-becomes-current-within-two-tlc.json" staleBecomesCurrentWithinTwo --main merge_window_deep --init init --step stepWithin2 --heap 16G --workers 8 --timeout 23400 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-within-two-id7c732c84-holder-eventually-released-within-two

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/holder-eventually-released-within-two-tlc.json" holderEventuallyReleasedWithinTwo --main merge_window_deep --init init --step stepWithin2 --heap 16G --workers 8 --timeout 23400 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-within-two-id534ff0ef-ready-reaches-queue-within-two

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-within-two-tlc.json" readyReachesQueueWithinTwo --main merge_window_deep --init init --step stepWithin2 --heap 16G --workers 8 --timeout 23400 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-within-two-ide980a5ce-top-reaches-queue-within-two

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-within-two-tlc.json" topReachesQueueWithinTwo --main merge_window_deep --init init --step stepWithin2 --heap 16G --workers 8 --timeout 23400 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-within-three-id789d277e-top-reaches-queue-within-three

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-within-three-tlc.json" topReachesQueueWithinThree --main merge_window_deep --init init --step stepWithin3 --heap 16G --workers 8 --timeout 23400 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-within-three-id789d277e-fault-shared-head-per-member-within-three

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-within-three-tlc.json" topReachesQueueWithinThree --main merge_window_deep --init init --step stepWithin3 --heap 16G --workers 8 --timeout 26040 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-within-three-id789d277e-fault-shared-head-per-member-within-three-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-within-three-id789d277e-fault-shared-head-per-member-within-three.json"
```

### check-merge-window-row-top-reaches-queue-within-four-id4f374621-top-reaches-queue-within-four

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-within-four-tlc.json" topReachesQueueWithinFour --main merge_window_deep --init init --step stepWithin4 --heap 16G --workers 8 --timeout 23400 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-within-four-id4f374621-fault-shared-head-per-member-within-four

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/top-reaches-queue-within-four-tlc.json" topReachesQueueWithinFour --main merge_window_deep --init init --step stepWithin4 --heap 16G --workers 8 --timeout 46800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-within-four-id4f374621-fault-shared-head-per-member-within-four-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-within-four-id4f374621-fault-shared-head-per-member-within-four.json"
```

### check-merge-window-row-no-race-from-inductive-start-id3710da1c-no-race-from-inductive-start

```bash
bash .github/scripts/quint-check.sh verify violation tests/models/merge-window/merge_window_deep.qnt noRaceFromInductiveStart --main merge_window_deep --init inductiveInit --step step --steps 0 --heap 12G --timeout 150
```

### check-merge-window-row-inductive-invariant-step-id62ac07be-inductive-invariant-step

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStep --main merge_window_deep --init inductiveInit --step step --steps 1 --heap 200G --timeout 28800
```

### check-merge-window-row-inductive-invariant-step-id62ac07be-fault-approval-only-inductive-step

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh verify violation tests/models/merge-window/merge_window_deep.qnt inductiveInvariantStep --main merge_window_deep --init inductiveInit --step step --steps 1 --heap 200G --timeout 18720'
```

### check-merge-window-row-inductive-invariant-step-id62ac07be-fault-approval-only-inductive-step-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-inductive-invariant-step-id62ac07be-fault-approval-only-inductive-step.json"
```

### check-merge-window-row-holders-invariant-at-init-id31eaca05-holders-invariant-at-init

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantAtInit --main merge_window_deep --init init --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-ready-from-holders-start-idab8b71f2-holders-ready-from-holders-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersReadyFromHoldersStart --main merge_window_deep --init holdersInit --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-higher-from-holders-start-idfe2e750d-holders-higher-from-holders-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersHigherFromHoldersStart --main merge_window_deep --init holdersInit --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-conflict-from-holders-start-ida87f264f-holders-conflict-from-holders-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersConflictFromHoldersStart --main merge_window_deep --init holdersInit --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-highest-never-held-from-holders-start-id28208518-highest-never-held-from-holders-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt highestNeverHeldFromHoldersStart --main merge_window_deep --init holdersInit --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-window-never-dequeues-from-holders-start-id7fbef983-window-never-dequeues-from-holders-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt windowNeverDequeuesFromHoldersStart --main merge_window_deep --init holdersInit --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-queued-conflict-never-free-from-holders-st-id6aeccb6f-queued-conflict-never-free-from-holders-start

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt queuedConflictNeverFreeFromHoldersStart --main merge_window_deep --init holdersInit --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-start-is-empty-idc7e8a4d8-holders-start-is-empty

```bash
bash .github/scripts/quint-check.sh verify violation tests/models/merge-window/merge_window_deep.qnt holdersStartIsEmpty --main merge_window_deep --init holdersInit --step step --steps 0 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-invariant-step-environment-id7df25d6c-holders-invariant-step-environment

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantStepEnvironment --main merge_window_deep --init holdersInit --step stepEnvironment --steps 1 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-invariant-step-evaluate-idff0eee59-holders-invariant-step-evaluate

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantStepEvaluate --main merge_window_deep --init holdersInit --step stepEvaluate --steps 1 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-invariant-step-reconcile-idbec3db28-holders-invariant-step-reconcile

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantStepReconcile --main merge_window_deep --init holdersInit --step stepReconcile --steps 1 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-invariant-step-enter-id35579ca3-holders-invariant-step-enter

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantStepEnter --main merge_window_deep --init holdersInit --step stepEnter --steps 1 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-invariant-step-queue-idc4ed3165-holders-invariant-step-queue

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantStepQueue --main merge_window_deep --init holdersInit --step stepQueue --steps 1 --heap 200G --timeout 13680
```

### check-merge-window-row-holders-invariant-step-stutter-idac4dba61-holders-invariant-step-stutter

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantStepStutter --main merge_window_deep --init holdersInit --step stepStutter --steps 1 --heap 200G --timeout 13680
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-failed-holder

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-failed-holder-tlc.json" staleBecomesCurrentOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-failed-holder

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-failed-holder-tlc.json" holderEventuallyReleasedOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-failed-holder

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-failed-holder-tlc.json" readyReachesQueueOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stale-becomes-current-on-queue-only

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-queue-only-tlc.json" staleBecomesCurrentOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 70 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holder-eventually-released-on-queue-only

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-queue-only-tlc.json" holderEventuallyReleasedOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 70 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-ready-reaches-queue-on-queue-only

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-queue-only-tlc.json" readyReachesQueueOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 70 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/entry-respects-current-on-fixtures-tlc.json" entryRespectsCurrentOnFixtures holdersReadyOnFixtures holdersHigherOnFixtures holdersConflictOnFixtures highestNeverHeldOnFixtures windowNeverDequeuesOnFixtures stackNeverHoldsItselfOnFixtures queuedConflictNeverFreeOnFixtures noRaceInOneTransitionOnFixtures capRespectedOnFixtures capByRankOnFixtures giveWayOnlyPastReadGapOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 17200 --transpile-timeout 1800
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-entry-respects-current-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-ready-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-higher-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-holders-conflict-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-highest-never-held-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-window-never-dequeues-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-stack-never-holds-itself-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-queued-conflict-never-free-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-no-race-in-one-transition-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-cap-respected-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-cap-by-rank-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-give-way-only-past-read-gap-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-ready

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-higher

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-holders-conflict

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-highest-never-held

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-window-never-dequeues

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-baseline-simulate-no-race-in-one-transition

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-reconcile-dequeues-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/reconcile-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/window-never-dequeues-on-fixtures-tlc.json" windowNeverDequeuesOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-reconcile-dequeues-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-reconcile-dequeues-on-fixtures.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/lower-rank-holds.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/highest-never-held-on-fixtures-tlc.json" highestNeverHeldOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures-observes-exhaustive-holders-higher-on-fixtures

Permitted co-violation: Ignoring rank can name an unqueued holder that does not outrank the subject.

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/lower-rank-holds.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-higher-on-fixtures-tlc.json" holdersHigherOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --allow-violation '"'"'Ignoring rank can name an unqueued holder that does not outrank the subject.'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-lower-rank-holds-on-fixtures-observes-exhaustive-holders-higher-on-fixtures.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-entry-collapses-race-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-collapses-race.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/no-race-in-one-transition-on-fixtures-tlc.json" noRaceInOneTransitionOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-entry-collapses-race-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-entry-collapses-race-on-fixtures.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-ready-on-fixtures-tlc.json" holdersReadyOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-highest-never-held

Permitted co-violation: A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request's rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld --allow-violation '"'"'A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request'"'"'"'"'"'"'"'"'s rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-higher

Permitted co-violation: A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request's rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher --allow-violation '"'"'A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request'"'"'"'"'"'"'"'"'s rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-failed-holder

Permitted co-violation: A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request's rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-failed-holder-tlc.json" holderEventuallyReleasedOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal --allow-violation '"'"'A non-ready approved request can hold the highest-ranked ready request; reading a failed-check request as ready, it judges a shared head at that request'"'"'"'"'"'"'"'"'s rank and names a holder that does not outrank the member it holds; a holder whose required check failed while its approval stays is named for ever'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-entry-respects-current

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-stale-becomes-current-on-failed-holder

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-failed-holder-tlc.json" staleBecomesCurrentOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-failed-holder

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/approval-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-failed-holder-tlc.json" readyReachesQueueOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-failed-holder.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-simulate-no-race-in-one-transition.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-stale-becomes-current-on-failed-holder.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-approval-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-failed-holder.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/window-never-dequeues-on-fixtures-tlc.json" windowNeverDequeuesOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-holder-eventually-released-on-queue-only

Permitted co-violation: Removing and readmitting a queue-only-ready holder can keep its held verdict for ever; alternating queued subsets at evaluation can keep every posted snapshot stale

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-queue-only-tlc.json" holderEventuallyReleasedOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal --allow-violation '"'"'Removing and readmitting a queue-only-ready holder can keep its held verdict for ever; alternating queued subsets at evaluation can keep every posted snapshot stale'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-stale-becomes-current-on-queue-only

Permitted co-violation: Removing and readmitting a queue-only-ready holder can keep its held verdict for ever; alternating queued subsets at evaluation can keep every posted snapshot stale

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-queue-only-tlc.json" staleBecomesCurrentOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal --allow-violation '"'"'Removing and readmitting a queue-only-ready holder can keep its held verdict for ever; alternating queued subsets at evaluation can keep every posted snapshot stale'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-ready-reaches-queue-on-queue-only

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-queue-only-tlc.json" readyReachesQueueOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-entry-respects-current

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-higher

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/window-dequeues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-holder-eventually-released-on-queue-only.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-stale-becomes-current-on-queue-only.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-exhaustive-ready-reaches-queue-on-queue-only.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-window-dequeues-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/entry-respects-current-on-fixtures-tlc.json" entryRespectsCurrentOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-higher

Permitted co-violation: Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher --allow-violation '"'"'Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-highest-never-held

Permitted co-violation: Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld --allow-violation '"'"'Treating an unread issue link as absent can invent strict precedence, and so hold a ready request that has no higher ready request'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/unread-as-none.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-unread-as-none-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-conflict-on-fixtures-tlc.json" holdersConflictOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-entry-respects-current

Permitted co-violation: The fault makes every pair of heads conflict, so a ready request that the sound rule frees is held, and its place under the cap goes to a request lower in the cap's order, which posts Free and current and enters; `enter` sets `badEntry` because the sound verdict of the current facts makes that request wait for the cap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent --allow-violation '"'"'The fault makes every pair of heads conflict, so a ready request that the sound rule frees is held, and its place under the cap goes to a request lower in the cap'"'"'"'"'"'"'"'"'s order, which posts Free and current and enters; `enter` sets `badEntry` because the sound verdict of the current facts makes that request wait for the cap'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-higher

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/ignore-conflicts.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-ignore-conflicts-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/queued-conflict-never-free-on-fixtures-tlc.json" queuedConflictNeverFreeOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-entry-respects-current

Permitted co-violation: The sound rule holds the ready request whose head conflicts with a queued entry (`queueHoldFaultTest`); the faulty rule frees it, so it posts Free and current and is admissible, and `enter` sets `badEntry` because the sound `evaluateHeadIn` of the current facts still holds it

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent --allow-violation '"'"'The sound rule holds the ready request whose head conflicts with a queued entry (`queueHoldFaultTest`); the faulty rule frees it, so it posts Free and current and is admissible, and `enter` sets `badEntry` because the sound `evaluateHeadIn` of the current facts still holds it'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-higher

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-queue-hold.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-no-queue-hold-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/base-conflict-ready.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-ready-on-fixtures-tlc.json" holdersReadyOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-highest-never-held

Permitted co-violation: An approved unqueued request conflicting with the base is falsely ready and can hold the highest-ranked sound-ready request; baseConflictFaultCoViolationTest observes that hold

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/base-conflict-ready.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld --allow-violation '"'"'An approved unqueued request conflicting with the base is falsely ready and can hold the highest-ranked sound-ready request; baseConflictFaultCoViolationTest observes that hold'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/base-conflict-ready.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/base-conflict-ready.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-base-conflict-ready-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/carry-across-resolution.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-ready-on-fixtures-tlc.json" holdersReadyOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-highest-never-held

Permitted co-violation: An approval behind a conflict-resolving merge falsely makes its request ready and can hold the highest-ranked sound-ready request; resolvingMergeFaultCoViolationTest observes that hold

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/carry-across-resolution.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld --allow-violation '"'"'An approval behind a conflict-resolving merge falsely makes its request ready and can hold the highest-ranked sound-ready request; resolvingMergeFaultCoViolationTest observes that hold'"'"''
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/carry-across-resolution.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/carry-across-resolution.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd8a9dd4e-fault-carry-across-resolution-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-stale-becomes-current-on-fixtures

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-fixtures-tlc.json" staleBecomesCurrentOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-holder-eventually-released-on-fixtures

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-fixtures-tlc.json" holderEventuallyReleasedOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-ready-reaches-queue-on-fixtures

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-fixtures-tlc.json" readyReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-top-reaches-queue-on-fixtures

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-fixtures-tlc.json" topReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-ready

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-higher

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-holders-conflict

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-highest-never-held

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-window-never-dequeues

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-baseline-simulate-no-race-in-one-transition

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-fixtures-tlc.json" staleBecomesCurrentOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-fixtures

Permitted co-violation: With no reevaluation, an obsolete holder stays posted, and the top request's post never turns to a pass

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-fixtures-tlc.json" holderEventuallyReleasedOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal --allow-violation '"'"'With no reevaluation, an obsolete holder stays posted, and the top request'"'"'"'"'"'"'"'"'s post never turns to a pass'"'"''
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-top-reaches-queue-on-fixtures

Permitted co-violation: With no reevaluation, an obsolete holder stays posted, and the top request's post never turns to a pass

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-fixtures-tlc.json" topReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal --allow-violation '"'"'With no reevaluation, an obsolete holder stays posted, and the top request'"'"'"'"'"'"'"'"'s post never turns to a pass'"'"''
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-fixtures-tlc.json" readyReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-entry-respects-current

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-higher

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/own-push-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-holder-eventually-released-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-top-reaches-queue-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-exhaustive-ready-reaches-queue-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-stale-becomes-current-on-fixtures-id8884f778-fault-own-push-only-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-stale-becomes-current

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holder-eventually-released-on-fixtures

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-fixtures-tlc.json" holderEventuallyReleasedOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-ready-on-fixtures-tlc.json" holdersReadyOnFixtures holdersHigherOnFixtures holdersConflictOnFixtures highestNeverHeldOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 17200 --transpile-timeout 1800
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-ready-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold.json"
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-higher-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold.json"
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-holders-conflict-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold.json"
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-highest-never-held-on-fixtures

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-row-invariants-hold.json"
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-fixtures-tlc.json" holderEventuallyReleasedOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-ready-on-fixtures

Permitted co-violation: Retaining a previous hold after refreshing the facts can keep a blocker whose required checks failed or whose request closed.

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-ready-on-fixtures-tlc.json" holdersReadyOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --allow-violation '"'"'Retaining a previous hold after refreshing the facts can keep a blocker whose required checks failed or whose request closed.'"'"''
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-higher-on-fixtures

Permitted co-violation: Retaining a previous hold after the facts change can keep a blocker that no longer outranks the current subject.

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-higher-on-fixtures-tlc.json" holdersHigherOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --allow-violation '"'"'Retaining a previous hold after the facts change can keep a blocker that no longer outranks the current subject.'"'"''
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-conflict-on-fixtures

Permitted co-violation: Retaining a previous hold after the base changes can keep a blocker whose directional conflict edge no longer exists.

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-conflict-on-fixtures-tlc.json" holdersConflictOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --allow-violation '"'"'Retaining a previous hold after the base changes can keep a blocker whose directional conflict edge no longer exists.'"'"''
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-highest-never-held-on-fixtures

Permitted co-violation: Retaining a previous hold after a blocker becomes unready can leave the now-highest ready request held.

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/highest-never-held-on-fixtures-tlc.json" highestNeverHeldOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --allow-violation '"'"'Retaining a previous hold after a blocker becomes unready can leave the now-highest ready request held.'"'"''
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-stale-becomes-current

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/never-release-holder.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-ready-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-higher-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-holders-conflict-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-highest-never-held-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-holder-eventually-released-on-fixtures-idab406f5d-fault-never-release-holder-on-fixtures-observes-exhaustive-stale-becomes-current.json"
```

### check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-stale-becomes-current

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 600 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-ready-reaches-queue-on-fixtures

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-fixtures-tlc.json" readyReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-never-queues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-fixtures-tlc.json" readyReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures-observes-exhaustive-stale-becomes-current

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/entry-never-queues.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_fast.qnt "$RUNNER_TEMP/traces/stale-becomes-current-tlc.json" staleBecomesCurrent --main merge_window_fast_holder --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-ready-reaches-queue-on-fixtures-id6d89349e-fault-entry-never-queues-on-fixtures-observes-exhaustive-stale-becomes-current.json"
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-top-reaches-queue-on-fixtures

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-fixtures-tlc.json" topReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-entry-respects-current

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-ready

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-higher

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-holders-conflict

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-highest-never-held

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-window-never-dequeues

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-baseline-simulate-no-race-in-one-transition

```bash
bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-fixtures-tlc.json" topReachesQueueOnFixtures --main merge_window_checks --init init --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-higher

Permitted co-violation: Each request at a shared head keeps its own verdict, so a request below the top is held by one that does not outrank the top

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersHigher --allow-violation '"'"'Each request at a shared head keeps its own verdict, so a request below the top is held by one that does not outrank the top'"'"''
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-entry-respects-current

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 entryRespectsCurrent'
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-ready

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersReady'
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-conflict

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 holdersConflict'
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-highest-never-held

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 highestNeverHeld'
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-window-never-dequeues

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 windowNeverDequeues'
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-no-race-in-one-transition

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/shared-head-per-member.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh hold tests/models/merge-window/merge_window_checks.qnt --main merge_window_full --init init --step step --samples 50000 --steps 30 --timeout 6300 noRaceInOneTransition'
```

### check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-higher.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-entry-respects-current.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-ready.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-holders-conflict.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-highest-never-held.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-window-never-dequeues.json" "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-fixtures-id995eaf06-fault-shared-head-per-member-on-fixtures-observes-simulate-no-race-in-one-transition.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/entry-respects-current-on-stacks-tlc.json" entryRespectsCurrentOnStacks holdersReadyOnStacks holdersHigherOnStacks holdersConflictOnStacks highestNeverHeldOnStacks windowNeverDequeuesOnStacks stackNeverHoldsItselfOnStacks noRaceInOneTransitionOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 17200 --transpile-timeout 1800
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-entry-respects-current-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-holders-ready-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-holders-higher-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-holders-conflict-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-highest-never-held-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-window-never-dequeues-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-stack-never-holds-itself-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-no-race-in-one-transition-on-stacks

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-same-stack-alias-on-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/stack-never-holds-itself-on-stacks-tlc.json" stackNeverHoldsItselfOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-same-stack-alias-on-stacks-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-same-stack-alias-on-stacks.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-per-layer-rank-on-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/per-layer-rank.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holders-higher-on-stacks-tlc.json" holdersHigherOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-per-layer-rank-on-stacks-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-per-layer-rank-on-stacks.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-no-stacks-on-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-stacks.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/stack-never-holds-itself-on-stacks-tlc.json" stackNeverHoldsItselfOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-no-stacks-on-stacks-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-no-stacks-on-stacks.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-top-layer-only-on-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/top-layer-only.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/entry-respects-current-on-stacks-tlc.json" entryRespectsCurrentOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-top-layer-only-on-stacks-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-idd0b9cae3-fault-top-layer-only-on-stacks.json"
```

### check-merge-window-row-stale-becomes-current-on-stacks-id27cbf149-stale-becomes-current-on-stacks

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-stacks-tlc.json" staleBecomesCurrentOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-on-stacks-id2fb28c4e-holder-eventually-released-on-stacks

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-stacks-tlc.json" holderEventuallyReleasedOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-on-stacks-idb53f6d5c-ready-reaches-queue-on-stacks

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-stacks-tlc.json" readyReachesQueueOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-top-reaches-queue-on-stacks

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-stacks-tlc.json" topReachesQueueOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-no-inheritance-on-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-inheritance.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-stacks-tlc.json" topReachesQueueOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 130 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-no-inheritance-on-stacks-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-no-inheritance-on-stacks.json"
```

### check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-same-stack-alias-deadlock-on-stacks

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/same-stack-alias.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-stacks-tlc.json" topReachesQueueOnStacks --main merge_window_checks --init stackInit --step step --heap 16G --workers 8 --timeout 12900 --transpile-timeout 1800 --temporal'
```

### check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-same-stack-alias-deadlock-on-stacks-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-top-reaches-queue-on-stacks-idcd25b97c-fault-same-stack-alias-deadlock-on-stacks.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id037519cb-row-invariants-hold

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/race_bounds.qnt "$RUNNER_TEMP/traces/no-race-in-depth-one-tlc.json" noRaceInDepthOne --main race_bounds --init boundedInit --step depthOne --heap 16G --workers 8 --timeout 17200 --transpile-timeout 1800
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id037519cb-no-race-in-depth-one

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id037519cb-row-invariants-hold.json"
```

### check-merge-window-row-no-race-in-depth-two-id7142fdf1-no-race-in-depth-two

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/race_bounds.qnt "$RUNNER_TEMP/traces/no-race-in-depth-two-tlc.json" noRaceInDepthTwo --main race_bounds --init boundedInit --step depthTwo --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/race_bounds.qnt "$RUNNER_TEMP/traces/entry-respects-current-in-depth-three-tlc.json" entryRespectsCurrentInDepthThree holdersReadyInDepthThree holdersHigherInDepthThree holdersConflictInDepthThree highestNeverHeldInDepthThree windowNeverDequeuesInDepthThree stackNeverHoldsItselfInDepthThree queuedConflictNeverFreeInDepthThree capRespectedInDepthThree capByRankInDepthThree giveWayOnlyPastReadGapInDepthThree --main race_bounds --init boundedInit --step depthThree --heap 16G --workers 8 --timeout 17200 --transpile-timeout 1800
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-entry-respects-current-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-holders-ready-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-holders-higher-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-holders-conflict-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-highest-never-held-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-window-never-dequeues-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-stack-never-holds-itself-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-queued-conflict-never-free-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-cap-respected-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-cap-by-rank-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-give-way-only-past-read-gap-in-depth-three

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-race-bounds-qnt-race-bounds-bounded-id3ac1de82-row-invariants-hold.json"
```

### check-merge-window-row-stale-becomes-current-on-failed-holder-ideff5ba5e-stale-becomes-current-on-failed-holder

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-failed-holder-tlc.json" staleBecomesCurrentOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-on-failed-holde-id5c42247e-holder-eventually-released-on-failed-holder

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-failed-holder-tlc.json" holderEventuallyReleasedOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-on-failed-holder-id25cf047a-ready-reaches-queue-on-failed-holder

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-failed-holder-tlc.json" readyReachesQueueOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-on-failed-holder-id632dcfbf-top-reaches-queue-on-failed-holder

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-failed-holder-tlc.json" topReachesQueueOnFailedHolder --main temporal_scenarios --init scenarioInit --step failedHolderStep --heap 16G --workers 8 --timeout 60 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-stale-becomes-current-on-queue-only-id805148d5-stale-becomes-current-on-queue-only

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/stale-becomes-current-on-queue-only-tlc.json" staleBecomesCurrentOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 70 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-holder-eventually-released-on-queue-only-idc9561c44-holder-eventually-released-on-queue-only

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/holder-eventually-released-on-queue-only-tlc.json" holderEventuallyReleasedOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 70 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-ready-reaches-queue-on-queue-only-ida7675094-ready-reaches-queue-on-queue-only

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/ready-reaches-queue-on-queue-only-tlc.json" readyReachesQueueOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 70 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-top-reaches-queue-on-queue-only-ide2a2aedf-top-reaches-queue-on-queue-only

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/temporal_scenarios.qnt "$RUNNER_TEMP/traces/top-reaches-queue-on-queue-only-tlc.json" topReachesQueueOnQueueOnly --main temporal_scenarios --init queueOnlyInit --step queueOnlyStep --heap 16G --workers 8 --timeout 70 --transpile-timeout 1800 --temporal
```

### check-merge-window-row-some-gave-way-deep-ida53edb34-some-gave-way-deep

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_deep.qnt "$RUNNER_TEMP/traces/not-some-gave-way-deep-tlc.json" 'not(someGaveWayDeep)' --main merge_window_deep --init init --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold

```bash
bash .github/scripts/quint-check.sh tlc hold tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/cap-respected-on-cap-gap-tlc.json" capRespectedOnCapGap capByRankOnCapGap giveWayOnlyPastReadGapOnCapGap windowNeverDequeuesOnCapGap --main merge_window_checks --init capGapInit --step step --heap 16G --workers 8 --timeout 17200 --transpile-timeout 1800
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-cap-respected-on-cap-gap

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-cap-by-rank-on-cap-gap

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-give-way-only-past-read-gap-on-cap-gap

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-window-never-dequeues-on-cap-gap

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-row-invariants-hold.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-no-cap-on-cap-gap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/no-cap.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/cap-respected-on-cap-gap-tlc.json" capRespectedOnCapGap --main merge_window_checks --init capGapInit --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-no-cap-on-cap-gap-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-no-cap-on-cap-gap.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-cap-lowest-first-on-cap-gap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/cap-lowest-first.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/cap-by-rank-on-cap-gap-tlc.json" capByRankOnCapGap --main merge_window_checks --init capGapInit --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-cap-lowest-first-on-cap-gap-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-cap-lowest-first-on-cap-gap.json"
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-early-give-way-on-cap-gap

```bash
python3 .github/scripts/model-results.py patched tests/models/merge-window/faults/early-give-way.patch -- bash -e -o pipefail -c 'bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/give-way-only-past-read-gap-on-cap-gap-tlc.json" giveWayOnlyPastReadGapOnCapGap --main merge_window_checks --init capGapInit --step step --heap 16G --workers 8 --timeout 1800 --transpile-timeout 1800'
```

### check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-early-give-way-on-cap-gap-complete-matrix

```bash
bash .github/scripts/model-outcomes.sh require "$RUNNER_TEMP/model-results/check-merge-window-row-holds-merge-window-checks-qnt-merge-window-ide6a1b88e-fault-early-give-way-on-cap-gap.json"
```

### check-merge-window-row-some-gave-way-on-cap-gap-id9e6bab02-some-gave-way-on-cap-gap

```bash
bash .github/scripts/quint-check.sh tlc violation tests/models/merge-window/merge_window_checks.qnt "$RUNNER_TEMP/traces/not-some-gave-way-on-cap-gap-tlc.json" 'not(someGaveWayOnCapGap)' --main merge_window_checks --init capGapInit --step step --heap 16G --workers 8 --timeout 240 --transpile-timeout 1800
```

### check-merge-window-row-holders-invariant-step-remove-tail-id6471c4f6-holders-invariant-step-remove-tail

```bash
bash .github/scripts/quint-check.sh verify hold tests/models/merge-window/merge_window_deep.qnt holdersInvariantStepRemoveTail --main merge_window_deep --init holdersInit --step stepRemoveTail --steps 1 --heap 200G --timeout 13680
```

## Reporting checked commits

The shared results action takes the tested SHA only from an archived manager-API Job record.
The Job name/UID and full commit annotation stay bound to the outcome and its checked HEAD.
The standard Actions artifact route retains that record before its Job is retired.
Snapshot discovery verifies the exact artifact's repository, workflow, event, owning run, and that the default branch holds the run's commit.
The newest authorized snapshot cannot silently fall back after corruption or a read failure.
Only unacknowledged checks of the newest record of each row are reported; Dispatch's stored-result lines acknowledge them.
Dispatch accepts an older subject only from the standalone deep workflow on the default branch and only when it is an ancestor of the reporting run.
The existing attestation retains the authenticated reporting run while its subject names the checked commit.
Ordinary CI keeps its existing commit binding and error codes.
This capability requires the updated server and the event's configured results identity.
No live deployment or proof result is claimed.
