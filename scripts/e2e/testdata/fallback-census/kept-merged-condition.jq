# At a head that runs the kept facts, a merge that fell back because its pull request is recorded
# (its in-transaction read found it, `condition`) is R2's, left out as for a synchronize, a close
# and a dequeue (Verification v41).
include "census"; healthy, facts("./internal/workflow"; "PullRequestMerged"; "shared"; "-"; 5),
  facts("./internal/workflow"; "PullRequestMerged"; "shared"; "condition"; 3)
