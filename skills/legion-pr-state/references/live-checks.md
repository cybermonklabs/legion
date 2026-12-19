# Live checks

Read it before you mark or record a live `after_merge` or `default_branch` check.

1. **Mark live checks only where compatible.**
   For a live `after_merge` or `default_branch` check, use `subject=production`, or `subject=graph` for Dispatch's stored graph.
   Add `program` only when `dispatch deploys --repo <repo>` lists the applicable program.
   If none is listed, or either attribute is refused, write neither attribute.
   Unmarked checks keep ordinary branch semantics.

2. **Record a live observation at the current program deploy commit shown by `dispatch results`.**
   A live pass requires that deploy to contain the merge.
   For a `production` or `graph` check, if no deploy exists or none contains the merge, record a failed live result at the merge commit.
   State the missing deploy evidence, not an unobserved behaviour failure.
   Dispatch then reads the live check as not known.
   For any other check, missing deploy evidence is no result: record what you observed.
   The look verdict is separate: production missing the merge can mean `pending`.
   With no `after_merge` check, invent no result for one, and name the gap.
   The newest eligible observation at the current program deploy decides, including fail after pass.
   Keep earlier valid observations: supersession needs no retraction, and retraction corrects false evidence.
   Other `after_merge` results need a commit containing the merge on a compared branch.
   A new deployment or changed observation input requires a new live observation.
   Unchanged pre-merge inputs retain the unaffected-carry rule of step 4 of `skill://legion-pr-state/references/check-results.md`.
