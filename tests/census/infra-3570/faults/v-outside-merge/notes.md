# v-outside-merge (and v-outside-merge-combined): fault controls

Each patch below is for v-outside-merge; the rows of v-outside-merge-combined name the same patch.
The two checks have the same text, run and negative control, so both name the same faults.
Every fault fails its own assertion of `TestTaskTesterFailureOfAnOutsideMergeLeavesItAndTheTestedWorkMerges`, except 3.2, which shares the assertion of 2.

- 1: mutant 1.patch; the return decision ignores the qualifying integration of K, so the failure against integrated K returns K ("integrated K returned after the failure").
- 2: mutant 2.patch; the recorder turns a tester's failure into a plain pass before its failure handling, so F's failure against integrated K records no defect ("recorded defects [], want one naming K").
- 3 is split into 3.1 (the failed report is lost) and 3.2 (the defect is lost); each has its own row.
- 3.1: mutant 3.1.patch; the workflow read drops a failed tester report whose decision stands as a pass, while the defect stays. The test fails at "Dispatch did not keep F's failed report with its pass of F standing" with Report <nil>.
- 3.2 shares 2.patch: the defect assertion ("recorded defects [], want one naming K") is the visible failure of a lost defect. A mutant that only skipped the defect insert, with the decision unchanged, was seen failing at that same assertion with the same line; only 2.patch is kept.
- 4: mutant 4.patch; the merge task of a tested source waits while the tester's standing report is a failure, so after the failure against integrated K F's merge task never becomes ready ("F's merge task is not ready after the failure against integrated K").
