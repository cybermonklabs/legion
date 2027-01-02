# v-review-pass (and v-review-pass-combined): fault controls

Each patch below is for v-review-pass; the rows of v-review-pass-combined name the same patch.
The two checks differ only in version: their text, run and negative control are the same words, so both name faults 1 and 2.

- 1: mutant 1.patch; the workflow read takes a failed review report as a pass once a GitHub approval of the reported head was submitted after the report (the round decided by GitHub's reviews, as spec v129 has it). Only the person's approval comes after the failed report, so it ends the first round: `review-pass-first` fails at "the authored failure did not retain its original verdict or held acceptance" with Decision pass.
- 2: mutant 2.patch; the review round's wait counts merge-only checks as running checks. One patch, two control rows: `review-pass-merge-only` fails because the second round of the first run waits for merge-window and Dispatch verification (checks_pending, report decision waiting), and `TestReviewChecksUseTheBoundHeadEvenAfterMerge` fails at "only the H2 merge check remains".
- The map's `none` treatment row for TestComposedWorkflowsLive with no case is removed from both files: each case of that test runs in a target of its own, and the four review-pass cases already have bazel rows on their own targets.
