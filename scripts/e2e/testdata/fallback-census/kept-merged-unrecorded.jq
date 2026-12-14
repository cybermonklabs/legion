# At a head that runs the kept facts, a merge of an unrecorded pull request that fell back as
# unrecorded counts, as a close's does (Verification v41): three of the eight merges that began
# shared fail the rule for fewer than 20.
include "census"; healthy, facts("./internal/workflow"; "PullRequestMerged"; "shared"; "-"; 5),
  facts("./internal/workflow"; "PullRequestMerged"; "shared"; "unrecorded"; 3)
