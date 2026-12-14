# A merge of a pull request the daemon does not record runs exclusive at this head, through its
# scope's LGT03: R2's fallback, left out at a head that does not run the kept facts of R6, as for a
# close and a dequeue (Verification v41).
include "census"; healthy, facts("./internal/workflow"; "PullRequestMerged"; "shared"; "-"; 5),
  facts("./internal/workflow"; "PullRequestMerged"; "shared"; "unrecorded"; 3)
